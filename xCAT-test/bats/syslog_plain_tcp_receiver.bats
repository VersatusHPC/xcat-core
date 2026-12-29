#!/usr/bin/env bats

load 'helpers/shell_source'

POLICY='global(compatibility.defaults.secure="backward-compatible")'

setup()
{
    SYSLOG="$(repo_path 'xCAT/postscripts/syslog')"
    [ -r "$SYSLOG" ] || skip "$SYSLOG is required"
    FUNCTIONS="${BATS_TEST_TMPDIR}/functions.bash"
    # enable_rsyslog_receiver calls the other two. A missing one fails the call, not the setup.
    for f in enable_rsyslog_receiver declare_plain_tcp_receiver rsyslog_knows_secure_defaults; do
        extract_shell_function "$SYSLOG" "$f" || :
    done >"$FUNCTIONS"
    grep -q '^enable_rsyslog_receiver()' "$FUNCTIONS"
    RSYSLOG_D="${BATS_TEST_TMPDIR}/rsyslog.d"
    mkdir -p "$RSYSLOG_D"
    REMOTE_CONF="$RSYSLOG_D/remote.conf"
    MAIN_CONF="${BATS_TEST_TMPDIR}/rsyslog.conf"
    # 0: the rsyslogd under test accepts compatibility.defaults.secure (8.2608 and later).
    RSYSLOG_STATUS=0
}

run_enable()
{
    rsyslogd()
    {
        return "$RSYSLOG_STATUS"
    }
    local xCATSettingsSTART="xCAT settings START"
    local xCATSettingsEND="xCAT settings END"
    source "$FUNCTIONS"
    enable_rsyslog_receiver "$REMOTE_CONF" "$MAIN_CONF"
}

# Print the number of the first line in file $2 that matches the ERE $1.
first_line()
{
    grep -n -m1 -E "$1" "$2" | cut -d: -f1
}

@test "Leap 16 remote.conf declares plain TCP before the imtcp listener" {
    cp "$(repo_path 'xCAT-test/bats/fixtures/rsyslog/leap16.0-remote.conf')" "$REMOTE_CONF"

    run run_enable

    [ "$status" -eq 0 ]
    grep -qx '$InputTCPServerRun 514 # Starts a TCP server on selected port' "$REMOTE_CONF"
    [ "$(grep -cxF "$POLICY" "$REMOTE_CONF")" -eq 1 ]
    [ "$(grep -n -m1 -xF "$POLICY" "$REMOTE_CONF" | cut -d: -f1)" -lt "$(first_line '^\$ModLoad imtcp' "$REMOTE_CONF")" ]
}

@test "rsyslog.conf with a RainerScript listener declares plain TCP before the module" {
    printf '%s\n' '#module(load="imudp")' '#input(type="imudp" port="514")' \
        '#module(load="imtcp")' '#input(type="imtcp" port="514")' >"$MAIN_CONF"

    run run_enable

    [ "$status" -eq 0 ]
    [ "$(cat "$MAIN_CONF")" = "$(printf '%s\n' 'module(load="imudp")' 'input(type="imudp" port="514")' \
        "# xCAT settings START" "$POLICY" "# xCAT settings END" \
        'module(load="imtcp")' 'input(type="imtcp" port="514")')" ]
}

@test "an rsyslogd that does not know the policy gets no global() line" {
    cp "$(repo_path 'xCAT-test/bats/fixtures/rsyslog/leap16.0-remote.conf')" "$REMOTE_CONF"
    RSYSLOG_STATUS=1

    run run_enable

    [ "$status" -eq 0 ]
    grep -qx '$InputTCPServerRun 514 # Starts a TCP server on selected port' "$REMOTE_CONF"
    run grep -q 'compatibility.defaults.secure' "$REMOTE_CONF"
    [ "$status" -eq 1 ]
}

@test "a second run does not set the policy twice" {
    cp "$(repo_path 'xCAT-test/bats/fixtures/rsyslog/leap16.0-remote.conf')" "$REMOTE_CONF"

    run run_enable
    [ "$status" -eq 0 ]
    run run_enable
    [ "$status" -eq 0 ]

    [ "$(grep -cF 'compatibility.defaults.secure' "$REMOTE_CONF")" -eq 1 ]
}

@test "a policy the administrator set in another file is kept" {
    cp "$(repo_path 'xCAT-test/bats/fixtures/rsyslog/leap16.0-remote.conf')" "$REMOTE_CONF"
    printf '%s\n' 'global(compatibility.defaults.secure="strict")' >"$RSYSLOG_D/00-site.conf"

    run run_enable

    [ "$status" -eq 0 ]
    run grep -q 'compatibility.defaults.secure' "$REMOTE_CONF"
    [ "$status" -eq 1 ]
}

@test "a configuration without a TCP listener is left without the policy" {
    printf '%s\n' '# module(load="imtcp")' '$ModLoad imudp' '$UDPServerRun 514' >"$REMOTE_CONF"
    printf '%s\n' '# xCAT test' >"$MAIN_CONF"

    run run_enable

    [ "$status" -eq 0 ]
    run grep -q 'compatibility.defaults.secure' "$REMOTE_CONF" "$MAIN_CONF"
    [ "$status" -eq 1 ]
}
