#!/usr/bin/env bats
# nonroot_ssh.sh reads the SELinux state of a node for the hostbased_auth cases.
# A node that runs Ubuntu or Debian has no SELinux, so the script reports that the check
# does not apply. Every other node must run SELinux in enforcing mode, with auditd active,
# and must have no AVC denial for ssh-keysign or ssh.
#
# xdsh is a shell function. It prefixes each line with the node name, as xdsh does, and
# runs the remote command in a bash where cat, getenforce, systemctl and ausearch are the
# functions of the node that the test describes.

bats_require_minimum_version 1.5.0

load 'helpers/shell_source'

setup()
{
    SCRIPT="$(require_repo_file 'xCAT-test/autotest/testcase/hostbased_auth/nonroot_ssh.sh')"
}

xdsh()
{
    local node=$1 cmd=$2
    bash -c "$cmd" 2>&1 | sed "s/^/$node: /"
}

# node_el <getenforce> <auditd> <avc ssh-keysign: none|found>
node_el()
{
    NODE_OS='ID="almalinux"
ID_LIKE="rhel centos fedora"'
    NODE_ENFORCE=$1 NODE_AUDITD=$2 NODE_AVC=$3
}

node_ubuntu()
{
    NODE_OS='ID=ubuntu
ID_LIKE=debian'
    NODE_ENFORCE='' NODE_AUDITD=inactive NODE_AVC=''
}

run_nonroot_ssh()
{
    cat()
    {
        if [ "$1" = /etc/os-release ]; then echo "$NODE_OS"; else command cat "$@"; fi
    }
    getenforce()
    {
        [ -n "$NODE_ENFORCE" ] || { echo "getenforce: command not found" >&2; return 127; }
        echo "$NODE_ENFORCE"
    }
    systemctl()
    {
        echo "$NODE_AUDITD"
        [ "$NODE_AUDITD" = active ]
    }
    ausearch()
    {
        [ -n "$NODE_AVC" ] || { echo "ausearch: command not found" >&2; return 127; }
        case "$*" in
        *USER_LOGIN*) echo "type=USER_LOGIN msg=audit(1): op=login"; return 0 ;;
        *ssh-keysign*) if [ "$NODE_AVC" = found ]; then echo "type=AVC msg=audit(2): avc: denied { read } comm=\"ssh-keysign\""; return 0; fi ;;
        esac
        echo "<no matches>"
        return 1
    }
    export NODE_OS NODE_ENFORCE NODE_AUDITD NODE_AVC
    export -f xdsh cat getenforce systemctl ausearch
    bash "$SCRIPT" "$@"
}

@test "selinux reports that the check does not apply on an Ubuntu node" {
    node_ubuntu
    run run_nonroot_ssh selinux cn1
    [ "$status" -eq 0 ]
    [[ "$output" == *"HBA-SELINUX-NA: cn1"* ]]
    [[ "$output" != *HBA-SELINUX-BAD* ]]
}

@test "selinux passes an EL node in enforcing mode with auditd active" {
    node_el Enforcing active none
    run run_nonroot_ssh selinux sn1 cn1
    [ "$status" -eq 0 ]
    [[ "$output" == *"HBA-SELINUX-OK: sn1"* ]]
    [[ "$output" == *"HBA-SELINUX-OK: cn1"* ]]
    [[ "$output" != *HBA-SELINUX-NA* ]]
}

@test "selinux fails an EL node in permissive mode" {
    node_el Permissive active none
    run run_nonroot_ssh selinux cn1
    [ "$status" -eq 1 ]
    [[ "$output" == *"HBA-SELINUX-BAD: cn1 is not in enforcing mode"* ]]
}

@test "selinux fails an EL node where auditd does not run" {
    node_el Enforcing inactive none
    run run_nonroot_ssh selinux cn1
    [ "$status" -eq 1 ]
    [[ "$output" == *"HBA-SELINUX-BAD: auditd does not run on cn1"* ]]
}

@test "keysign-avc reports that the check does not apply on an Ubuntu node" {
    node_ubuntu
    run run_nonroot_ssh keysign-avc cn1
    [ "$status" -eq 0 ]
    [[ "$output" == *"HBA-AVC-NA: cn1"* ]]
}

@test "keysign-avc passes an EL node whose audit log holds no denial" {
    node_el Enforcing active none
    run run_nonroot_ssh keysign-avc cn1
    [ "$status" -eq 0 ]
    [[ "$output" == *HBA-AVC-NONE* ]]
    [[ "$output" != *HBA-AVC-NA* ]]
}

@test "keysign-avc fails an EL node whose audit log holds a denial for ssh-keysign" {
    node_el Enforcing active found
    run run_nonroot_ssh keysign-avc cn1
    [ "$status" -eq 1 ]
    [[ "$output" == *"HBA-AVC-FOUND"* ]]
}
