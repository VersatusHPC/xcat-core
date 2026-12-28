#!/usr/bin/env bats
#
# The Genesis dhclient-script replaces the IPv4 address of an interface when a DHCPv4 lease is
# bound. It deleted every address of the interface, the IPv6 link-local address included.
# dhclient -6 binds to that address, so it then exits with "no link-local IPv6 address".
#
# The test runs the script with reason BOUND, with ip replaced by a bash function that
# answers like iproute2 and records what the script deletes. The script sets its own PATH, so
# a stub on PATH is never reached.

load 'helpers/shell_source'

ip()
{
    case "$*" in
        '-o addr show dev eth0')
            echo '2: eth0    inet 192.0.2.9/24 brd 192.0.2.255 scope global eth0\       valid_lft forever'
            echo '2: eth0    inet6 fe80::5054:ff:fe00:1/64 scope link \       valid_lft forever' ;;
        '-4 -o addr show dev eth0')
            echo '2: eth0    inet 192.0.2.9/24 brd 192.0.2.255 scope global eth0\       valid_lft forever' ;;
        'addr del '*|'addr add '*)
            echo "$*" >>"$IP_RECORD" ;;
    esac
    return 0
}

bound()
{
    local script="$1"
    export IP_RECORD="${BATS_TEST_TMPDIR}/ip.record"
    : >"$IP_RECORD"
    export -f ip
    reason=BOUND interface=eth0 new_ip_address=192.0.2.10 new_subnet_mask=255.255.255.0 \
        bash "$script" >/dev/null 2>&1
}

assert_keeps_link_local()
{
    grep -qx 'addr del dev eth0 192.0.2.9/24' "$IP_RECORD"
    grep -qx 'addr add dev eth0 192.0.2.10/255.255.255.0' "$IP_RECORD"
    ! grep -q 'fe80::' "$IP_RECORD"
}

@test "the ubuntu dhclient-script keeps the IPv6 link-local address when an IPv4 lease is bound" {
    bound "$(require_repo_file 'xCAT-genesis-base/dracut_105/ubuntu/dhclient-script')"
    assert_keeps_link_local
}

@test "the el dhclient-script keeps the IPv6 link-local address when an IPv4 lease is bound" {
    bound "$(require_repo_file 'xCAT-genesis-base/dracut_105/el/dhclient-script')"
    assert_keeps_link_local
}

@test "the rpm dhclient-script keeps the IPv6 link-local address when an IPv4 lease is bound" {
    bound "$(require_repo_file 'xCAT-genesis-base/dhclient-script')"
    assert_keeps_link_local
}
