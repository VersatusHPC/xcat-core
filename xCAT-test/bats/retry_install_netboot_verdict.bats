#!/usr/bin/env bats
#
# retry_install.sh stops without a second try when the node status stays powering-on, and says the
# node never netbooted. Subiquity sends no status between powering-on and booted, so an Ubuntu node
# that netbooted and is still installing, or whose installer failed, got the same verdict as a node
# that never left its firmware.
#
# The node fetches its install configuration from the management node's web server, so the access
# log tells the two apart. The node console holds the installer's own error.

load 'helpers/shell_source'

NODE=cn01

setup()
{
    SCRIPT="$(require_repo_file 'xCAT-test/autotest/testcase/commoncmd/retry_install.sh')"
    LOG="${BATS_TEST_TMPDIR}/access.log"
    CONSOLE="${BATS_TEST_TMPDIR}/consoles/${NODE}.log"
    mkdir -p "${BATS_TEST_TMPDIR}/consoles"
    export HTTP_ACCESS_LOGS="$LOG"
    export CONSOLE_LOG_DIR="${BATS_TEST_TMPDIR}/consoles"
    printf '%s\n' '192.0.2.22 - - "GET /install/autoinst/cn01.pre HTTP/1.1" 200 13033' >"$LOG"
    printf '%s\n' 'old run: Err:5 http://security.ubuntu.com/ubuntu jammy-security InRelease' >"$CONSOLE"
}

@test "a request from an earlier run does not count as a fetch" {
    marks="$(bash -c "source '$SCRIPT'; log_marks")"
    run bash -c "source '$SCRIPT'; node_fetched_install_config $NODE '$marks'"
    [ "$status" -ne 0 ]
}

@test "a node that fetched its install configuration after the mark netbooted" {
    marks="$(bash -c "source '$SCRIPT'; log_marks")"
    printf '%s\n' '192.0.2.22 - - "GET /install/autoinst/cn01 HTTP/1.1" 200 4096' >>"$LOG"
    run bash -c "source '$SCRIPT'; node_fetched_install_config $NODE '$marks'"
    [ "$status" -eq 0 ]
}

@test "a Subiquity NoCloud fetch of the user-data counts" {
    marks="$(bash -c "source '$SCRIPT'; log_marks")"
    printf '%s\n' '192.0.2.22 - - "GET /install/autoinst/cn01/user-data HTTP/1.1" 200 8510 "-" "Cloud-Init/24.2"' >>"$LOG"
    run bash -c "source '$SCRIPT'; node_fetched_install_config $NODE '$marks'"
    [ "$status" -eq 0 ]
}

@test "a fetch by another node does not count" {
    marks="$(bash -c "source '$SCRIPT'; log_marks")"
    printf '%s\n' '192.0.2.23 - - "GET /install/autoinst/cn011 HTTP/1.1" 200 4096' >>"$LOG"
    run bash -c "source '$SCRIPT'; node_fetched_install_config $NODE '$marks'"
    [ "$status" -ne 0 ]
}

@test "the installer apt failure after the mark is reported, and the earlier run's is not" {
    marks="$(bash -c "source '$SCRIPT'; log_marks")"
    printf '%s\n' \
        '[2026-12-01T13:05:00Z] Err:7 http://security.ubuntu.com/ubuntu noble-security InRelease' \
        '[2026-12-01T13:05:01Z]   Cannot initiate the connection to security.ubuntu.com:80 - connect (101: Network is unreachable)' \
        '[2026-12-01T13:05:02Z] start: subiquity/Install/install' >>"$CONSOLE"
    run bash -c "source '$SCRIPT'; installer_errors $NODE '$marks'"
    [ "$status" -eq 0 ]
    [[ "$output" == *"Err:7 http://security.ubuntu.com"* ]]
    [[ "$output" == *"Cannot initiate the connection"* ]]
    [[ "$output" != *"old run"* ]]
    [[ "$output" != *"subiquity/Install/install"* ]]
}
