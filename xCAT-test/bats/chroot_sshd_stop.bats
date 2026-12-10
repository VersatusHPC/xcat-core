#!/usr/bin/env bats

bats_require_minimum_version 1.5.0

load 'helpers/shell_source'

setup()
{
    XCATLIB="$(repo_path 'xCAT/postscripts/xcatlib.sh')"
    [ -r "$XCATLIB" ] || skip "$XCATLIB is required"
    export XCATLIB

    EVENT_LOG="${BATS_TEST_TMPDIR}/events.log"
    TARGET="${BATS_TEST_TMPDIR}/sysimage"
    INSTALLER="${BATS_TEST_TMPDIR}/installer"
    XCAT_PROC="${BATS_TEST_TMPDIR}/proc"
    mkdir -p "$TARGET" "$INSTALLER" "$XCAT_PROC/1"
    printf 'systemd\n' >"$XCAT_PROC/1/comm"
    export EVENT_LOG TARGET INSTALLER XCAT_PROC
}

# A fake process: its pid, its comm and the directory its root links to.
fake_process()
{
    mkdir -p "$XCAT_PROC/$1"
    printf '%s\n' "$2" >"$XCAT_PROC/$1/comm"
    ln -s "$3" "$XCAT_PROC/$1/root"
}

run_stop()
{
    kill()
    {
        printf 'kill %s\n' "$*" >>"$EVENT_LOG"
        [ "$1" != "-0" ] || return 1
        return 0
    }
    sleep() { :; }
    systemd-detect-virt()
    {
        [ "$*" = "--quiet --chroot" ] || return 2
        [ "${IN_CHROOT:-no}" = yes ]
    }

    XCAT_ROOT_DIR="$TARGET"
    source "$XCATLIB"
    xcat_stop_chroot_sshd
}

@test "the kickstart chroot stops the sshd that runs in the target and keeps the installer sshd" {
    fake_process 2201 sshd "$INSTALLER"
    fake_process 3301 sshd "$TARGET"
    fake_process 3302 bash "$TARGET"

    IN_CHROOT=yes run run_stop
    [ "$status" -eq 0 ]
    [ "$(read_file_or_empty "$EVENT_LOG")" = $'kill 3301\nkill -0 3301' ]
}

@test "a booted node stops no sshd" {
    fake_process 3301 sshd "$TARGET"

    IN_CHROOT=no run run_stop
    [ "$status" -eq 0 ]
    [ "$(read_file_or_empty "$EVENT_LOG")" = "" ]
}

@test "the kickstart chroot with no sshd in the target signals nothing" {
    fake_process 2201 sshd "$INSTALLER"

    IN_CHROOT=yes run run_stop
    [ "$status" -eq 0 ]
    [ "$(read_file_or_empty "$EVENT_LOG")" = "" ]
}
