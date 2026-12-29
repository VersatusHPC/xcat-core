#!/usr/bin/env bats
#
# A diskless node with the USB NIC of a BMC host interface ends "degraded": NetworkManager starts
# DHCP on that NIC, gets no lease, and NetworkManager-wait-online fails. The image gets a
# NetworkManager file that leaves the USB class drivers of a BMC gadget unmanaged.

load 'helpers/shell_source'

setup()
{
    SCRIPT="$(require_repo_file 'xCAT-server/share/xcat/netboot/imgutils/bmc_usb_nic_unmanaged.sh')"
    ROOTIMG="${BATS_TEST_TMPDIR}/rootimg"
    mkdir -p "$ROOTIMG/etc"
    CONF="$ROOTIMG/etc/NetworkManager/conf.d/90-xcat-bmc-usb-nic.conf"
}

@test "the image gets a NetworkManager file that leaves the BMC USB drivers unmanaged" {
    run sh "$SCRIPT" "$ROOTIMG"
    [ "$status" -eq 0 ]
    [ -f "$CONF" ]
    grep -qx 'managed=0' "$CONF"
    for d in cdc_ether cdc_ncm cdc_eem rndis_host; do
        grep -q "^match-device=.*driver:$d" "$CONF"
    done
}

@test "the file has one device section, so NetworkManager reads it" {
    sh "$SCRIPT" "$ROOTIMG"
    [ "$(grep -c '^\[device' "$CONF")" -eq 1 ]
}

@test "a second run writes the same file" {
    sh "$SCRIPT" "$ROOTIMG"
    first="$(cat "$CONF")"
    sh "$SCRIPT" "$ROOTIMG"
    [ "$(cat "$CONF")" = "$first" ]
}

@test "no rootimg is an error and writes nothing" {
    run sh "$SCRIPT" "${BATS_TEST_TMPDIR}/missing"
    [ "$status" -ne 0 ]
    [ ! -e "${BATS_TEST_TMPDIR}/missing" ]
}

# genimage runs the compute postinstall with the image root as $1. The postinstall finds the
# helper under $XCATROOT, so the source tree stands in for /opt/xcat.
@test "the EL and openEuler compute postinstalls write the file into the image" {
    local root
    root="$(repo_root)"
    for script in rh/compute.rhels8.x86_64.postinstall rh/compute.rhels9.x86_64.postinstall \
        rh/compute.rhels10.x86_64.postinstall openeuler/compute.openeuler.postinstall; do
        rm -rf "$ROOTIMG" && mkdir -p "$ROOTIMG/etc"
        run env XCATROOT="$root/xCAT-server" bash "$root/xCAT-server/share/xcat/netboot/$script" \
            "$ROOTIMG" 9 x86_64 compute "${BATS_TEST_TMPDIR}/workdir"
        [ "$status" -eq 0 ] || { echo "$script: exit $status: $output" >&2; return 1; }
        grep -qx 'managed=0' "$CONF" || { echo "$script: no NetworkManager file" >&2; return 1; }
    done
}
