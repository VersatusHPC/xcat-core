#!/usr/bin/env bats

bats_require_minimum_version 1.5.0

load 'helpers/shell_source'

# sshd reads <key> and then <key>.pub for every connection. These tests check
# the pair after each command that xcat_install_hostkey runs, because sshd can
# read it at any of those points.

setup()
{
    XCATLIB="$(require_repo_file 'xCAT/postscripts/xcatlib.sh')"
    KEY="${BATS_TEST_TMPDIR}/ssh/ssh_host_rsa_key"
    NEW="${BATS_TEST_TMPDIR}/ssh/.ssh_host_rsa_key.xcatnew"
    EVENT_LOG="${BATS_TEST_TMPDIR}/events"
    mkdir -p "${BATS_TEST_TMPDIR}/ssh"
    : >"$EVENT_LOG"
}

write_private_key()
{
    printf -- '-----BEGIN OPENSSH PRIVATE KEY-----\nid=%s\n-----END OPENSSH PRIVATE KEY-----\n' "$2" >"$1"
}

public_key_of()
{
    local id
    id="$(sed -n 's/^id=//p' "$1")"
    [ -n "$id" ] || return 1
    printf 'ssh-rsa pub-%s\n' "$id"
}

record_pair_state()
{
    if [ -e "$KEY" ] && [ -e "$KEY.pub" ] &&
        [ "$(public_key_of "$KEY")" != "$(cat "$KEY.pub")" ]; then
        printf 'mismatch: %s with %s\n' "$(sed -n 's/^id=//p' "$KEY")" "$(cat "$KEY.pub")" >>"$EVENT_LOG"
    fi
}

load_xcatlib_with_doubles()
{
    ssh-keygen()
    {
        local file=""
        record_pair_state
        while [ $# -gt 0 ]; do
            [ "$1" = "-f" ] && file="$2"
            shift
        done
        public_key_of "$file"
    }
    mv() { command mv "$@"; local rc=$?; record_pair_state; return $rc; }
    rm() { command rm "$@"; local rc=$?; record_pair_state; return $rc; }
    chmod() { command chmod "$@"; local rc=$?; record_pair_state; return $rc; }
    chown() { record_pair_state; return 0; }

    source "$XCATLIB"
}

@test "xcat_install_hostkey never shows sshd a public key of another private key" {
    write_private_key "$KEY" image
    public_key_of "$KEY" >"$KEY.pub"
    write_private_key "$NEW" mn

    load_xcatlib_with_doubles
    run -0 xcat_install_hostkey "$NEW" "$KEY"

    run -0 cat "$EVENT_LOG"
    [ "$output" = "" ]
    [ "$(cat "$KEY.pub")" = "ssh-rsa pub-mn" ]
    [ "$(sed -n 's/^id=//p' "$KEY")" = "mn" ]
    [ ! -e "$NEW" ]
    [ ! -e "$NEW.pub" ]
}

@test "xcat_install_hostkey keeps the existing pair when the new file holds no private key" {
    write_private_key "$KEY" image
    public_key_of "$KEY" >"$KEY.pub"
    printf '<error>no key</error>\n' >"$NEW"

    load_xcatlib_with_doubles
    run -1 xcat_install_hostkey "$NEW" "$KEY"

    [ "$(cat "$KEY.pub")" = "ssh-rsa pub-image" ]
    [ "$(sed -n 's/^id=//p' "$KEY")" = "image" ]
    [ ! -e "$NEW" ]
}

@test "xcat_install_hostkey writes a world-readable public key" {
    write_private_key "$NEW" mn

    load_xcatlib_with_doubles
    run -0 xcat_install_hostkey "$NEW" "$KEY"

    [ "$(stat -c %a "$KEY.pub")" = "644" ]
    [ "$(cat "$KEY.pub")" = "ssh-rsa pub-mn" ]
}
