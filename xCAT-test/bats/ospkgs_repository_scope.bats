#!/usr/bin/env bats

# ospkgs installs from the osimage pkgdir. A vendor repository that the
# distribution release package left enabled must not take part in the
# transaction, whatever its file name.

load 'helpers/shell_source'

setup()
{
    [ "$(uname -s)" = Linux ] || skip 'ospkgs filesystem isolation requires Linux'
    local utility executable bwrap
    local utilities=(bash sh awk basename cat cut dirname expr grep ls mkdir rm sed sort tr uname wc)
    bwrap=$(PATH=/usr/bin:/bin type -P bwrap) || {
        echo 'Install bubblewrap to run the ospkgs test' >&2
        return 1
    }
    postscripts=$(repo_path xCAT/postscripts)
    fixture="$BATS_TEST_TMPDIR/fixture"
    mkdir -p "$fixture/bin" "$fixture/repos.d"
    sandbox=(env -i PATH=/usr/bin:/bin LC_ALL=C "$bwrap"
        --unshare-all --die-with-parent --new-session
        --ro-bind / / --tmpfs /etc --tmpfs /usr/bin --tmpfs /tmp
        --proc /proc --dev /dev --setenv PATH /usr/bin --setenv LC_ALL C)
    if PATH=/usr/bin:/bin type -P coreutils >/dev/null; then
        utilities+=(coreutils)
    fi
    for utility in "${utilities[@]}"; do
        executable=$(PATH=/usr/bin:/bin type -P "$utility") || {
            echo "Required utility is unavailable: $utility" >&2
            return 1
        }
        sandbox+=(--ro-bind "$executable" "/usr/bin/$utility")
    done

    # The names that the AlmaLinux 9 and 10 release packages use.
    cat >"$fixture/repos.d/almalinux-baseos.repo" <<'REPO'
[baseos]
name=AlmaLinux $releasever - BaseOS
mirrorlist=https://mirrors.almalinux.org/mirrorlist/$releasever/baseos
enabled=1

[baseos-debuginfo]
name=AlmaLinux $releasever - BaseOS - Debug
enabled=0
REPO
    cat >"$fixture/repos.d/almalinux-appstream.repo" <<'REPO'
[appstream]
name=AlmaLinux $releasever - AppStream
mirrorlist=https://mirrors.almalinux.org/mirrorlist/$releasever/appstream
enabled=1
REPO
    cat >"$fixture/repos.d/site-mirror.repo" <<'REPO'
[site-mirror]
name=A repository that the administrator added
baseurl=https://mirror.example.invalid/el
enabled=1
REPO

    # The fake package manager records, for each call, the repositories that
    # the call leaves enabled after --disablerepo and --enablerepo apply.
    cat >"$fixture/bin/dnf" <<'SH'
#!/usr/bin/bash
declare -A enabled=()
section=
for file in /etc/yum.repos.d/*.repo; do
    [ -f "$file" ] || continue
    while IFS= read -r line; do
        case "$line" in
            \[*\]) section=${line#[}; section=${section%]}; enabled[$section]=1 ;;
            enabled=*) enabled[$section]=${line#enabled=} ;;
        esac
    done <"$file"
done
operation=
for argument do
    case "$argument" in
        --disablerepo=*|--enablerepo=*)
            value=0
            [ "${argument%%=*}" = --enablerepo ] && value=1
            IFS=, read -r -a patterns <<<"${argument#*=}"
            for repository in "${!enabled[@]}"; do
                for pattern in "${patterns[@]}"; do
                    # shellcheck disable=SC2254
                    case "$repository" in $pattern) enabled[$repository]=$value ;; esac
                done
            done
            ;;
        -*) ;;
        *) [ -n "$operation" ] || operation=$argument ;;
    esac
done
[ "$operation" = clean ] && exit 0
used=
for repository in "${!enabled[@]}"; do
    [ "${enabled[$repository]}" = 1 ] && used="$used $repository"
done
printf '%s:%s\n' "$operation" "$(printf '%s\n' $used | sort | tr '\n' ' ')" >>/tmp/fixture/transactions
exit 0
SH
    printf '#!/usr/bin/sh\nexit 0\n' >"$fixture/bin/logger"
    printf '#!/usr/bin/sh\nexit 0\n' >"$fixture/bin/mount"
    chmod +x "$fixture/bin/"*
}

run_ospkgs()
{
    local osver=$1
    shift
    local command=("${sandbox[@]}"
        --bind "$fixture" /tmp/fixture
        --bind "$fixture/repos.d" /etc/yum.repos.d
        --ro-bind "$postscripts" /tmp/postscripts --chdir /tmp/fixture)
    local tool
    for tool in dnf logger mount; do
        command+=(--ro-bind "$fixture/bin/$tool" "/usr/bin/$tool")
    done
    command+=(
        --setenv OSVER "$osver" --setenv ARCH x86_64 --setenv NODE cn1
        --setenv NFSSERVER package-server --setenv HTTPPORT 80
        --setenv INSTALLDIR /install
        --setenv OSPKGS 'tool-one,tool-two,-tool-three'
        /usr/bin/bash /tmp/postscripts/ospkgs "$@")
    run "${command[@]}"
    if [ "$status" -ne 0 ]; then
        echo "$output" >&2
        return 1
    fi
}

expect_transactions()
{
    local repositories=$1 operation
    : >"$fixture/expected"
    for operation in upgrade install remove; do
        printf '%s:%s\n' "$operation" "$repositories" >>"$fixture/expected"
    done
    diff -u "$fixture/expected" "$fixture/transactions"
}

@test "alma9: ospkgs uses only the xCAT pkgdir repositories" {
    run_ospkgs alma9.8
    expect_transactions 'xCAT-alma9.8-path0 xCAT-alma9.8-path1 '
}

@test "alma10: ospkgs uses only the xCAT pkgdir repositories" {
    run_ospkgs alma10.1
    expect_transactions 'xCAT-alma10.1-path0 xCAT-alma10.1-path1 '
}

@test "rhels9: ospkgs uses only the xCAT pkgdir repositories" {
    run_ospkgs rhels9.6
    expect_transactions 'xCAT-rhels9.6-path0 xCAT-rhels9.6-path1 '
}

@test "keeprepo: ospkgs keeps the repositories of the node" {
    run_ospkgs alma9.8 --keeprepo
    expect_transactions 'appstream baseos site-mirror xCAT-alma9.8-path0 xCAT-alma9.8-path1 '
}
