#!/usr/bin/env bats
#
# doxcat starts rpc.statd and chronyd in the Ubuntu Genesis image, and each daemon reads state
# that Debian puts in other places than EL.
#
# Debian builds nfs-utils with the state directory /var/lib/nfs, so rpc.statd and sm-notify
# read /var/lib/nfs/sm and /var/lib/nfs/sm.bak, not /var/lib/nfs/statd/sm. The Ubuntu
# chrony.conf names keyfile /etc/chrony/chrony.keys and leapsectz right/UTC. When the image
# carries none of these, each daemon logs a failure at start.
#
# The test runs the module's install() against a fake build root and reads the paths it asks
# dracut to install, and the chrony.conf it leaves in the image.

load 'helpers/shell_source'

record_install()
{
    local module="$1"
    sysroot="${BATS_TEST_TMPDIR}/sysroot"
    log="${BATS_TEST_TMPDIR}/install.log"
    mkdir -p "$sysroot/etc"
    : >"$log"
    (
        for helper in dracut_install inst inst_simple inst_multiple inst_binary inst_script \
                      inst_symlink inst_dir inst_hook inst_rules instmods; do
            eval "$helper() { printf '%s\n' \"\$@\" >>'$log'; return 0; }"
        done
        command_not_found_handle() { return 0; }
        dfatal() { return 0; }
        moddir="${BATS_TEST_TMPDIR}"; hostonly=''; srcmods=''
        initdir="${BATS_TEST_TMPDIR}/image"; dracutsysrootdir="$sysroot"
        mkdir -p "$initdir/etc/chrony"
        printf 'pool ntp.ubuntu.com iburst\nkeyfile /etc/chrony/chrony.keys\nleapsectz right/UTC\n' \
            >"$initdir/etc/chrony/chrony.conf"
        . "$module" >/dev/null 2>&1 || true
        install >/dev/null 2>&1 || true
    )
}

ubuntu_build_root()
{
    mkdir -p "$sysroot/usr/share/zoneinfo/right"
    printf 'TZif' >"$sysroot/usr/share/zoneinfo/right/UTC"
}

@test "the ubuntu module gives rpc.statd and sm-notify the directories of the Debian state dir" {
    MODULE="$(require_repo_file 'xCAT-genesis-base/dracut_105/ubuntu/module-setup.sh')"
    sysroot="${BATS_TEST_TMPDIR}/sysroot"
    record_install "$MODULE"
    grep -qx '/var/lib/nfs/sm' "$log"
    grep -qx '/var/lib/nfs/sm.bak' "$log"
}

@test "the ubuntu module installs the leap second zone of its build root" {
    MODULE="$(require_repo_file 'xCAT-genesis-base/dracut_105/ubuntu/module-setup.sh')"
    sysroot="${BATS_TEST_TMPDIR}/sysroot"
    ubuntu_build_root
    record_install "$MODULE"
    grep -qx '/usr/share/zoneinfo/right/UTC' "$log"
}

@test "the chrony.conf of the ubuntu image names no key file and keeps the rest" {
    # The package installs the image root-owned. A key file readable by root only makes
    # chronyd warn "Missing read access", and an absent one "Could not open keyfile".
    MODULE="$(require_repo_file 'xCAT-genesis-base/dracut_105/ubuntu/module-setup.sh')"
    record_install "$MODULE"
    conf="${BATS_TEST_TMPDIR}/image/etc/chrony/chrony.conf"
    refute_grep -q 'keyfile' "$conf"
    grep -qx 'pool ntp.ubuntu.com iburst' "$conf"
    grep -qx 'leapsectz right/UTC' "$conf"
}

@test "the ubuntu module asks for no leap second zone that its build root does not carry" {
    # From 23.10 on right/UTC is in tzdata-legacy, which the build root installs only when the
    # release carries it.
    MODULE="$(require_repo_file 'xCAT-genesis-base/dracut_105/ubuntu/module-setup.sh')"
    record_install "$MODULE"
    ! grep -qx '/usr/share/zoneinfo/right/UTC' "$log"
}
