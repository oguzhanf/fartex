#!/bin/sh
# Installs the Fartex launcher for the current user and optionally runs fartex install.
# Test and packaging hook: FARTEX_INSTALL_DIR replaces ~/.local/bin (see README).
set -eu

# Fartex release signing key 624DB6AA91A398FD.
public_key=RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L
# Provisional, awaiting owner. Keep in sync with install.ps1.
minimum_version=0.1.0
manifest_max_bytes=1048576
signature_max_bytes=4096
launcher_max_bytes=134217728
version=latest
bundle=
run=yes
yes=no
proxy=${HTTPS_PROXY:-${https_proxy:-}}
explicit_proxy=no
release_base=${FARTEX_RELEASE_BASE:-https://github.com/oguzhanf/fartex/releases}
path_choice=auto

usage() {
    cat <<'EOF'
Install the Fartex launcher in ~/.local/bin and run fartex install.

Usage: install.sh [--version TAG] [--bundle FILE] [--no-run]
                  [--proxy URL] [--yes] [--require-signature]
                  [--release-base URL] [--add-to-path | --no-path]
                  [-h | --help]

The default version is latest. --bundle passes a local payload bundle to
fartex install. For offline installation, obtain the verified launcher for
your platform separately and run it with install --bundle FILE.
Install minisign from a trusted source first. Verification is mandatory.
--require-signature is retained for compatibility.
Environment: HTTPS_PROXY, FARTEX_RELEASE_BASE, FARTEX_INSTALL_DIR (absolute
path that replaces ~/.local/bin; for tests).
EOF
}

fail() {
    printf '%s\n' "$2" >&2
    exit "$1"
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --version|--bundle|--proxy|--release-base)
            { [ "$#" -ge 2 ] && [ -n "$2" ]; } || fail 1 "$1 needs a value. See --help."
            case "$1" in
                --version) version=$2 ;;
                --bundle) bundle=$2 ;;
                --proxy) proxy=$2; explicit_proxy=yes ;;
                --release-base) release_base=$2 ;;
            esac
            shift ;;
        --no-run) run=no ;;
        --yes) yes=yes ;;
        --require-signature) : ;;
        --add-to-path|--no-path)
            case "$path_choice" in
                auto|"$1") path_choice=$1 ;;
                *) fail 1 'Choose either --add-to-path or --no-path. See --help.' ;;
            esac ;;
        -h|--help) usage; exit 0 ;;
        *) fail 1 "Unknown option $1. See --help." ;;
    esac
    shift
done

case "$(uname -s)" in
    Linux) platform=linux ;;
    Darwin) platform=darwin ;;
    *) fail 2 'This operating system has no Fartex launcher. Use Linux or macOS.' ;;
esac
case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) fail 2 'This CPU has no Fartex launcher. Use an AMD64 or ARM64 system.' ;;
esac
case "$version" in
    *[!a-zA-Z0-9._+-]*|.|..) fail 1 'Use a release tag containing letters, numbers, periods, underscores, plus signs or hyphens.' ;;
esac
asset=fartex-$platform-$arch

download_failed() {
    fail 3 "Could not download $1 securely. Check the release tag, network and proxy, and use curl, GNU Wget or BusyBox wget. Offline, obtain the verified $asset launcher on a connected machine, copy it here, then run it with install --bundle FILE."
}

# Only HTTPS is accepted, except plain HTTP to this machine for tests.
loopback=no
case "$release_base" in
    *[[:space:]?#]*) download_failed 'the release from the given base URL' ;;
    https://?*) protocols='=https' ;;
    http://*)
        authority=${release_base#http://}
        authority=${authority%%/*}
        case "$authority" in
            localhost|127.0.0.1) ;;
            localhost:*|127.0.0.1:*)
                case "${authority#*:}" in
                    ''|*[!0-9]*) download_failed 'the release from the given base URL' ;;
                esac ;;
            *) download_failed 'the release from a non-loopback HTTP URL' ;;
        esac
        protocols='=http,https'
        loopback=yes ;;
    *) download_failed 'the release from the given base URL' ;;
esac
release_base=${release_base%/}
if [ "$version" = latest ]; then
    release_url=$release_base/latest/download
else
    release_url=$release_base/download/$version
fi

confirm() (
    { printf '%s [y/N] ' "$1" >&3 && IFS= read -r answer <&3; } 2>/dev/null 3<>/dev/tty || exit 1
    case "$answer" in y|Y|[Yy][Ee][Ss]) exit 0 ;; *) exit 1 ;; esac
)

if ! command -v minisign >/dev/null 2>&1; then
    printf '%s\n' 'Install minisign from a trusted source and retry. For manual verification on another trusted machine, download these files together:' \
        "$release_url/SHA256SUMS" "$release_url/SHA256SUMS.minisig" "$release_url/$asset" \
        "minisign -V -H -Q -m SHA256SUMS -x SHA256SUMS.minisig -P '$public_key'" \
        'Require success and the trusted comment fartex <version> stable <unixSeconds> SHA256SUMS for the intended release.' \
        "Then run sha256sum $asset or shasum -a 256 $asset and compare against the single exact $asset entry in SHA256SUMS." >&2
    fail 4 'Stop if any check fails. No launcher has been installed.'
fi

temp=
staged=
side_stage=
child=
cleanup() {
    trap '' HUP INT TERM   # a second signal (a process group gets one per member) must not cut cleanup short
    if [ -n "$child" ]; then
        kill "$child" 2>/dev/null || :
        wait "$child" 2>/dev/null || :   # let it exit before its folder is removed
    fi
    [ -z "$staged" ] || rm -f "$staged" || :
    [ -z "$side_stage" ] || rm -f "$side_stage" || :
    [ -z "$temp" ] || rm -rf "$temp" || :
}
trap cleanup 0
trap 'trap "" HUP INT TERM; exit 1' HUP INT TERM
# mktemp -d creates the folder with mode 0700, so only this user can read it.
temp=$(mktemp -d "${TMPDIR:-/tmp}/fartex.XXXXXXXX") || fail 1 'Could not create a private download directory. Check TMPDIR and retry.'

if command -v curl >/dev/null 2>&1; then
    downloader=curl
elif command -v wget >/dev/null 2>&1 && wget --version 2>/dev/null | grep -q '^GNU Wget'; then
    downloader=wget
elif command -v wget >/dev/null 2>&1 && wget --help 2>&1 | grep -q 'BusyBox'; then
    downloader=busybox
else
    download_failed "$asset"
fi
# Keep GNU Wget and Wget2 from writing HSTS and HPKP state into HOME or TMPDIR.
wget_flags=
if [ "$downloader" = wget ]; then
    for flag in hsts hpkp; do
        ! wget --help 2>&1 | grep -q -e "--no-$flag" -e "--$flag " || wget_flags="$wget_flags --no-$flag"
    done
fi

# A loopback test server never goes through a proxy. Other downloads use the proxy.
if [ "$loopback" = yes ]; then
    unset http_proxy HTTP_PROXY https_proxy HTTPS_PROXY all_proxy ALL_PROXY
    proxy=
fi
if [ "$downloader" != curl ] && [ -n "$proxy" ]; then
    export https_proxy="$proxy" http_proxy="$proxy"
    # An empty value is intended: it clears any no-proxy list.
    # shellcheck disable=SC1007
    [ "$explicit_proxy" = no ] || export no_proxy='' NO_PROXY=''
fi

# Runs a command in the background and waits for it. A signal then reaches the
# shell at once, and cleanup stops the child, so Ctrl+C never waits for a download.
run() {
    # POSIX sh measures file size in 512-byte blocks. Bound unknown-length
    # responses and wget's header log in the downloader process itself.
    (ulimit -f "$((dl_limit / 512))" || exit 1; exec "$@") &
    child=$!
    wait "$child"
    status=$?
    child=
    return "$status"
}

# Downloads one release file into $temp. Refuses an empty file.
download() {
    dl_url=$release_url/$1
    dl_out=$temp/$1
    dl_limit=$2
    case "$downloader" in
        curl)
            set -- -q --proto "$protocols" --proto-redir '=https' --tlsv1.2 --max-filesize "$dl_limit" -fsSL -o "$dl_out"
            [ -z "$proxy" ] || set -- "$@" --proxy "$proxy"
            [ "$explicit_proxy" = no ] || set -- "$@" --noproxy ''
            [ "$loopback" = no ] || set -- "$@" --noproxy '*'
            run curl "$@" -- "$dl_url" >/dev/null 2>&1 || return 1 ;;
        busybox)
            # BusyBox wget follows redirects by itself and cannot be told not to.
            # Show each response header and refuse the result if any hop left HTTPS.
            run wget -S -T 30 -O "$dl_out" -- "$dl_url" >"$temp/wget.log" 2>&1 || return 1
            if LC_ALL=C grep -i '^[[:space:]]*location:[[:space:]]*http://' "$temp/wget.log" >/dev/null 2>&1; then
                rm -f "$dl_out"
                return 1
            fi ;;
        *)
            # GNU Wget's automatic redirects can downgrade to HTTP. Inspect each hop.
            redirects=0
            while :; do
                # shellcheck disable=SC2086 # wget_flags holds fixed words without spaces
                if run wget --no-config $wget_flags --secure-protocol=TLSv1_2 --max-redirect=0 \
                    --server-response -O "$dl_out" -- "$dl_url" >"$temp/wget.log" 2>&1; then
                    break
                fi
                dl_url=$(LC_ALL=C awk '
                    $1 ~ /^HTTP\// { status=$2; locations=0 }
                    tolower($1) == "location:" {
                        sub(/^[[:space:]]*[^:]+:[[:space:]]*/, "")
                        sub(/\r$/, "")
                        location=$0; locations++
                    }
                    END { if (status ~ /^(301|302|303|307|308)$/ && locations == 1) print location }
                ' "$temp/wget.log")
                case "$dl_url" in https://?*) ;; *) return 1 ;; esac
                redirects=$((redirects + 1))
                [ "$redirects" -lt 20 ] || return 1
            done ;;
    esac
    dl_size=$(wc -c <"$dl_out") || return 1
    [ "$dl_size" -gt 0 ] && [ "$dl_size" -le "$dl_limit" ] || return 1
}

# Prints the lowercase SHA-256 of one file.
sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
        sum=$(sha256sum <"$1") || return 1
    elif command -v shasum >/dev/null 2>&1; then
        sum=$(shasum -a 256 <"$1") || return 1
    else
        return 2
    fi
    printf '%s\n' "${sum%% *}"
}

download SHA256SUMS "$manifest_max_bytes" || download_failed SHA256SUMS
manifest_size=$dl_size
download SHA256SUMS.minisig "$signature_max_bytes" || download_failed SHA256SUMS.minisig
# -Q prints only the authenticated trusted comment. Check the exit code
# separately so that a failed verifier cannot supply a usable comment.
comment=$(minisign -V -H -Q -m "$temp/SHA256SUMS" -x "$temp/SHA256SUMS.minisig" -P "$public_key") ||
    fail 4 'The checksum signature did not verify. Retry with a trusted Fartex release.'
printf '%s\n' "$comment" | LC_ALL=C awk -v wanted="$version" -v minimum="$minimum_version" '
    function allowed(v, parts, lower, i, prerelease) {
        prerelease = (v ~ /^[0-9.]+-/)
        sub(/[-+].*/, "", v)
        if (v ~ /(^|\.)0[0-9]/) return 0
        split(v, parts, /\./); split(minimum, lower, /\./)
        for (i=1; i<=3; i++) {
            if (length(parts[i]) != length(lower[i])) return length(parts[i]) > length(lower[i])
            if ("v" parts[i] != "v" lower[i]) return ("v" parts[i] > "v" lower[i])
        }
        return !prerelease
    }
    NR != 1 || $0 != "fartex " $2 " stable " $4 " SHA256SUMS" { exit 1 }
    $2 !~ /^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$/ { exit 1 }
    wanted != "latest" && wanted != "v" $2 && wanted != $2 { exit 1 }
    wanted == "latest" && !allowed($2) { exit 1 }
    $4 !~ /^[1-9][0-9]*$/ || length($4) > 19 || (length($4) == 19 && "t" $4 > "t9223372036854775807") { exit 1 }
' || fail 4 'The signed release details did not match the requested stable release.'
printf '%s\n' "$comment" | awk '{ print "Verified Fartex " $2 " signed at Unix timestamp " $4 }'
# Preserve trailing newlines through command substitution and detect NUL loss.
manifest=$(cat "$temp/SHA256SUMS" && printf .) || fail 4 'Could not read SHA256SUMS.'
manifest=${manifest%.}
[ "$(printf '%s' "$manifest" | wc -c)" -eq "$manifest_size" ] || fail 4 'Invalid SHA256SUMS size.'
# The line must be exactly "<64 hex>  <asset>" (or one space, or " *"). A
# name with a path, a longer name, or a duplicate line is not accepted.
expected=$(printf '%s' "$manifest" | LC_ALL=C awk -v asset="$asset" '
    { sub(/\r$/, "") }
    $2 == asset || $2 == "*" asset {
        count++
        if (length($1) == 64 && $1 ~ /^[0-9a-fA-F]+$/ &&
            ($0 == $1 " " asset || $0 == $1 "  " asset || $0 == $1 " *" asset)) digest=tolower($1)
    }
    END { if (count != 1 || digest == "") exit 1; print digest }
') || fail 4 "SHA256SUMS must contain exactly one valid checksum for $asset. Retry with a trusted Fartex release."

download "$asset" "$launcher_max_bytes" || download_failed "$asset"
sha_failed() { fail 4 'SHA-256 verification is required and failed. Install sha256sum or shasum, check the download and retry.'; }
actual=$(sha256_of "$temp/$asset") || sha_failed
[ "$actual" = "$expected" ] || fail 4 "The SHA-256 checksum for $asset did not match. Retry with a trusted Fartex release."

if [ -n "${FARTEX_INSTALL_DIR:-}" ]; then
    bin=$FARTEX_INSTALL_DIR
    case "$bin" in
        /*) ;;
        *) fail 5 'Set FARTEX_INSTALL_DIR to an absolute path and retry.' ;;
    esac
    case "$bin" in
        *[\"\$\`\\]*|*'
'*) fail 5 'FARTEX_INSTALL_DIR must not contain quotes, dollar signs, backticks, backslashes or newlines.' ;;
    esac
    bin_in_profile=$bin
else
    case "${HOME:-}" in /*) ;; *) fail 5 'Set HOME to your absolute home directory and retry the per-user installation.' ;; esac
    bin=$HOME/.local/bin
    # Written literally into the profile so that it follows HOME.
    # shellcheck disable=SC2016
    bin_in_profile='$HOME/.local/bin'  # single quotes are intended
fi
target=$bin/fartex
write_failed() { fail 5 "Could not install $target. Check permissions and ensure the destination is available, then retry."; }
mkdir -p "$bin" || write_failed
[ ! -d "$target" ] || write_failed
staged=$(mktemp "$bin/.fartex.XXXXXXXX") || write_failed
cat "$temp/$asset" >"$staged" || write_failed
chmod 0755 "$staged" || write_failed
# Hash the staged copy as well, so that the file we install is the file we checked.
actual=$(sha256_of "$staged") || sha_failed
[ "$actual" = "$expected" ] || fail 4 "The SHA-256 checksum for $asset did not match. Retry with a trusted Fartex release."
if [ "$platform" = linux ]; then
    # Preserve the signed pair for remote installation. Never claim generic
    # checksum files in the user's bin directory or follow sidecar links.
    side_dir=$bin/.fartex-release
    [ ! -L "$side_dir" ] || write_failed
    if [ ! -d "$side_dir" ]; then mkdir -m 700 "$side_dir" || write_failed; fi
    [ "$(stat -c '%u:%a' "$side_dir")" = "$(id -u):700" ] || write_failed
    for name in SHA256SUMS SHA256SUMS.minisig; do
        [ ! -d "$side_dir/$name" ] && [ ! -L "$side_dir/$name" ] || write_failed
    done
    for name in SHA256SUMS SHA256SUMS.minisig; do
        side_stage=$(mktemp "$side_dir/.stage.XXXXXXXX") || write_failed
        if [ "$name" = SHA256SUMS ]; then
            printf '%s' "$manifest" >"$side_stage" || write_failed
        else
            cat "$temp/$name" >"$side_stage" || write_failed
        fi
        mv -f "$side_stage" "$side_dir/$name" || write_failed
        side_stage=
    done
fi
# A rename inside one folder replaces the old launcher in one step.
mv -f "$staged" "$target" || write_failed
staged=
printf 'Installed %s\n' "$target"

if [ "$path_choice" = auto ] && { [ "$yes" = yes ] || confirm "Add $bin to PATH in your login shell profile?"; }; then
    path_choice=--add-to-path
fi
if [ "$path_choice" = --add-to-path ]; then
    login_shell=${SHELL:-sh}
    profile=${HOME:-}/.profile
    # These profile lines are safe to source more than once.
    path_line="case \":\$PATH:\" in *\":$bin_in_profile:\"*) ;; *) export PATH=\"$bin_in_profile:\$PATH\" ;; esac # fartex installer"
    case "${login_shell##*/}" in
        zsh) profile=${HOME:-}/.zprofile ;;
        bash)
            if [ -f "${HOME:-}/.bash_profile" ]; then profile=$HOME/.bash_profile
            elif [ -f "${HOME:-}/.bash_login" ]; then profile=$HOME/.bash_login
            fi ;;
        fish)
            profile_dir=${XDG_CONFIG_HOME:-${HOME:-}/.config}/fish
            case "$profile_dir" in /*) ;; *) profile_dir=${HOME:-}/.config/fish ;; esac
            profile=$profile_dir/config.fish
            mkdir -p "$profile_dir" || fail 5 "Fartex is installed, but could not create $profile_dir. Check its permissions and retry."
            path_line="if not contains -- \"$bin_in_profile\" \$PATH; set -gx PATH \"$bin_in_profile\" \$PATH; end # fartex installer" ;;
    esac
    case "$profile" in /*) ;; *) fail 5 'Fartex is installed, but HOME is not an absolute path, so the PATH profile cannot be updated.' ;; esac
    if ! grep -Fqx "$path_line" "$profile" 2>/dev/null; then
        printf '\n%s\n' "$path_line" >>"$profile" || fail 5 "Fartex is installed, but could not update $profile. Check its permissions and retry."
    fi
fi

if [ "$run" = yes ]; then
    set -- install
    [ -z "$bundle" ] || set -- "$@" --bundle "$bundle"
    [ "$yes" = no ] || set -- "$@" --yes
    "$target" "$@" || fail 1 "Fartex is installed, but its install command failed. Review its output and retry using $target."
fi
