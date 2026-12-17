#!/usr/bin/env bats
#
# The local hostname rsyslogd resolves when doxcat starts it.
#
# rsyslogd resolves the local hostname at start. Genesis boots with the kernel default
# "(none)" and the image has no /etc/hosts, so rsyslogd printed "getaddrinfo failed obtaining
# local hostname" on every Genesis console. The assertions read the hostname and /etc/hosts
# at the moment rsyslogd runs.

load 'helpers/doxcat_sandbox'

# doxcat runs /sbin/rsyslogd, which resolves to the fixture bin directory in the sandbox.
# The stub answers -v like the helper's version stub and records every other start.
# hostname is a stub too: the sandbox cannot change its own UTS name without privileges.
record_rsyslogd()
{
    local initial="$1"
    printf '%s\n' "$initial" >"$fixture/hostname"
    cat >"$fixture/bin/hostname" <<'SH'
#!/bin/sh
if [ $# -eq 0 ]; then
    cat /run/fixture/hostname
else
    printf '%s\n' "$1" >/run/fixture/hostname
fi
SH
    cat >"$fixture/bin/rsyslogd" <<'SH'
#!/bin/sh
if [ "$1" = -v ]; then
    printf 'rsyslogd 8.0\n'
    exit 0
fi
name=$(cat /run/fixture/hostname)
if [ -n "$name" ] && grep -qs "^[^#]*[[:space:]]$name\([[:space:]]\|\$\)" /etc/hosts; then
    printf '%s resolves\n' "$name" >>/run/fixture/rsyslogd-starts
else
    printf '%s unresolved\n' "$name" >>/run/fixture/rsyslogd-starts
fi
SH
    chmod 0755 "$fixture/bin/hostname" "$fixture/bin/rsyslogd"
}

@test "rsyslogd starts with a local hostname that /etc/hosts resolves" {
    setup_doxcat
    record_rsyslogd '(none)'
    add_doxcat_link eth0 BROADCAST,MULTICAST,UP ether 02:bb:cc:dd:ee:ff
    run_genesis 0 --setenv BOOTIF 01-02-bb-cc-dd-ee-ff

    [ -s "$fixture/rsyslogd-starts" ]
    if grep -qv ' resolves$' "$fixture/rsyslogd-starts"; then
        printf 'rsyslogd started with an unresolved hostname:\n%s\n' \
            "$(cat "$fixture/rsyslogd-starts")" >&2
        return 1
    fi
}

@test "doxcat keeps a hostname that is already set" {
    # dhclient-script sets the name from the lease. A Genesis restart must not replace it.
    setup_doxcat
    record_rsyslogd cn01
    add_doxcat_link eth0 BROADCAST,MULTICAST,UP ether 02:bb:cc:dd:ee:ff
    run_genesis 0 --setenv BOOTIF 01-02-bb-cc-dd-ee-ff

    [ -s "$fixture/rsyslogd-starts" ]
    [ "$(cat "$fixture/hostname")" = cn01 ]
}

@test "doxcat does not add a second localhost entry to /etc/hosts" {
    setup_doxcat
    record_rsyslogd '(none)'
    printf '127.0.0.1 localhost\n' >"$fixture/etc/hosts"
    add_doxcat_link eth0 BROADCAST,MULTICAST,UP ether 02:bb:cc:dd:ee:ff
    run_genesis 0 --setenv BOOTIF 01-02-bb-cc-dd-ee-ff

    grep -q ' resolves$' "$fixture/rsyslogd-starts"
    [ "$(grep -c localhost "$fixture/etc/hosts")" -eq 1 ]
}
