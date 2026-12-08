#!/usr/bin/env bats
# A node with no syslog daemon keeps its log in the journal, and the Leap 16
# media ship none. The syslog postscript then installs a service that sends the
# journal to the master. The script runs in a sandbox: /etc is a scratch
# directory, and journalctl, systemctl and logger are stubs.

bats_require_minimum_version 1.5.0

load helpers/script_sandbox

setup()
{
    setup_script_sandbox awk cat chmod cp dirname env grep mkdir mv rm sed touch tr uname
    for stub in journalctl systemctl logger; do
        printf '#!/bin/bash\necho "%s $*" >>/run/fixture/calls.log\n' "$stub" >"$fixture/bin/$stub"
        chmod 0755 "$fixture/bin/$stub"
    done
    printf '#!/bin/bash\necho "systemd-detect-virt $*" >>/run/fixture/calls.log\nexit 1\n' \
        >"$fixture/bin/systemd-detect-virt"
    chmod 0755 "$fixture/bin/systemd-detect-virt"
    cp "$(require_repo_file xCAT/postscripts/syslog)" "$(require_repo_file xCAT/postscripts/xcatlib.sh)" "$fixture/tmp/"
}

teardown()
{
    [ -z "${rx:-}" ] || kill "$rx" 2>/dev/null || true
}

run_syslog()
{
    run "${sandbox[@]}" /usr/bin/env MASTER="$1" NTYPE=compute OSVER=leap16.0 \
        XCAT_JOURNAL_FORWARD_BIN=/run/xcat-journal-forward /bin/bash /tmp/syslog
}

@test "a node with no syslog daemon sends its journal to the master" {
    run_syslog 192.0.2.1
    [ "$status" -eq 0 ]
    unit="$fixture/etc/systemd/system/xcat-journal-forward.service"
    [ -f "$unit" ] || { echo "no forwarding unit: $output"; cat "$fixture/calls.log"; return 1; }
    grep -qx 'ExecStart=/run/xcat-journal-forward 192.0.2.1 514' "$unit"
    grep -qx 'After=network-online.target' "$unit"
    grep -qx 'systemctl enable xcat-journal-forward.service' "$fixture/calls.log"
    grep -qx 'systemctl restart xcat-journal-forward.service' "$fixture/calls.log"
    [ -x "$fixture/run/xcat-journal-forward" ]
}

@test "a management node with no syslog daemon keeps its journal" {
    touch "$fixture/etc/xCATMN"
    run_syslog 192.0.2.1
    [ "$status" -eq 0 ]
    [ ! -e "$fixture/etc/systemd/system/xcat-journal-forward.service" ]
    grep -q 'logger .*-p local4.warning Install: no syslog daemon; the log stays in the journal' "$fixture/calls.log"
}

@test "a service node with no syslog daemon forwards its journal and says it cannot receive" {
    run "${sandbox[@]}" /usr/bin/env MASTER=192.0.2.1 NTYPE=service OSVER=leap16.0 \
        XCAT_JOURNAL_FORWARD_BIN=/run/xcat-journal-forward /bin/bash /tmp/syslog
    [ "$status" -eq 0 ]
    grep -qx 'ExecStart=/run/xcat-journal-forward 192.0.2.1 514' \
        "$fixture/etc/systemd/system/xcat-journal-forward.service"
    grep -q 'logger .*-p local4.warning Install: no syslog daemon; this service node cannot receive the log of its nodes' \
        "$fixture/calls.log"
}

@test "an IPv6 master is passed to the forwarder without brackets" {
    run_syslog 'fd00:172::1'
    [ "$status" -eq 0 ]
    grep -qx 'ExecStart=/run/xcat-journal-forward fd00:172::1 514' \
        "$fixture/etc/systemd/system/xcat-journal-forward.service"
}

@test "a master with a port keeps the port" {
    run_syslog '[fd00:172::1]:1515'
    grep -qx 'ExecStart=/run/xcat-journal-forward fd00:172::1 1515' \
        "$fixture/etc/systemd/system/xcat-journal-forward.service"
    run_syslog '192.0.2.1:1515'
    grep -qx 'ExecStart=/run/xcat-journal-forward 192.0.2.1 1515' \
        "$fixture/etc/systemd/system/xcat-journal-forward.service"
}

@test "the forwarder sends each line with the severity journald gave it" {
    command -v socat >/dev/null || { echo 'socat is required'; return 1; }
    run_syslog 127.0.0.1
    [ "$status" -eq 0 ]
    # This journalctl prints one line for the severity it is asked for, then exits.
    mkdir -p "$BATS_TEST_TMPDIR/path"
    cat >"$BATS_TEST_TMPDIR/path/journalctl" <<'EOF'
#!/bin/bash
for a in "$@"; do case $a in [0-7]..[0-7]) s=${a%%.*} ;; esac; done
echo "Nov 29 08:00:00 cn1 probe[7]: severity $s"
EOF
    chmod 0755 "$BATS_TEST_TMPDIR/path/journalctl"
    port=$((20000 + RANDOM % 20000))
    out="$BATS_TEST_TMPDIR/datagrams"
    socat -u "UDP4-RECV:$port,bind=127.0.0.1" "OPEN:$out,creat,append" &
    rx=$!
    sleep 1
    PATH="$BATS_TEST_TMPDIR/path:$PATH" XCAT_JOURNAL_FORWARD_RUN="$BATS_TEST_TMPDIR" \
        timeout 10 bash "$fixture/run/xcat-journal-forward" 127.0.0.1 "$port"
    sleep 1
    kill "$rx"
    run grep -o '<[0-9]*>[^<]*' "$out"
    [ "${#lines[@]}" -eq 8 ] || { echo "$output"; return 1; }
    printf '%s\n' "${lines[@]}" | grep -qx '<11>Nov 29 08:00:00 cn1 probe\[7\]: severity 3'
    printf '%s\n' "${lines[@]}" | grep -qx '<12>Nov 29 08:00:00 cn1 probe\[7\]: severity 4'
}
