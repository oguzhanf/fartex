#!/bin/sh
# Test cases for install.sh. Runs inside a clean container as a non-root user.
# Needs FX_BASE (fake release server on this container's loopback) and /state.
# Usage: cases.sh   (prints PASS/FAIL per case, exits 1 if any failed)
FX_BASE=${FX_BASE:-http://127.0.0.1:8080}
S=/scripts/install.sh
root=$(mktemp -d)
trap 'rm -rf "$root"' 0

# The matrix isolates transport and staging. installer-trust.sh separately
# exercises real cryptography, wrong keys and verifier absence.
mkdir "$root/tools"
cat >"$root/tools/minisign" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$FX_LOG.mini"
while [ "$#" -gt 0 ]; do
    if [ "$1" = -x ]; then cat "$2"; exit; fi
    shift
done
exit 1
EOF
chmod +x "$root/tools/minisign"
PATH=$root/tools:$PATH
export PATH

have() { command -v "$1" >/dev/null 2>&1; }
if have curl; then DL=curl
elif have wget && wget --version 2>/dev/null | grep -q '^GNU Wget'; then DL=wget
elif have wget && wget --help 2>&1 | grep -q BusyBox; then DL=busybox
else DL=none; fi

die() { printf 'ASSERT: %s\n--- script output:\n' "$*"; cat "$W/out" 2>/dev/null; exit 1; }
setup() {
    W=$(mktemp -d "$root/w.XXXXXX")
    mkdir "$W/home" "$W/tmp" "$W/shim"
    BIN=$W/home/.local/bin; T=$BIN/fartex; : >"$W/launcher.log"
    : >"$W/out"; REL=good; BASEURL=; SCRIPT=$S; XENV=; SHELLV=/bin/sh
}
# inst ARGS... : run the installer; no TTY; sets rc.
inst() {
    # XENV is deliberately split into words (NAME=value pairs without spaces).
    # shellcheck disable=SC2086
    ( cd "$W" && env HOME="$W/home" TMPDIR="$W/tmp" FX_LOG="$W/launcher.log" SHELL="$SHELLV" \
        PATH="$W/shim:$PATH" FARTEX_RELEASE_BASE="${BASEURL:-$FX_BASE/$REL}" $XENV \
        sh "$SCRIPT" "$@" ) </dev/null >"$W/out" 2>&1
    rc=$?
}
rc_is() { [ "$rc" = "$1" ] || die "exit code $rc, wanted $1"; }
exists() { [ -e "$1" ] || die "missing $1"; }
absent() { [ ! -e "$1" ] || die "unexpected $1"; }
has() { grep -qF -- "$1" "$2" || die "$2 lacks '$1'"; }
lacks() { ! grep -qF -- "$1" "$2" || die "$2 contains '$1'"; }
tmp_clean() { [ -z "$(ls -A "$W/tmp")" ] || die "temp folder left behind: $(ls -lAR "$W/tmp")"; }
no_launch() { [ ! -s "$W/launcher.log" ] || die "launcher ran: $(cat "$W/launcher.log")"; }
nothing_installed() { absent "$T"; if [ -d "$BIN" ]; then [ -z "$(ls -A "$BIN")" ] || die "leftovers in bin: $(ls -A "$BIN")"; fi; }
installed_files() {
    [ "$(LC_ALL=C ls -A "$BIN")" = "$(printf '.fartex-release\nfartex')" ] || die "unexpected files in bin"
    [ "$(stat -c %a "$BIN/.fartex-release")" = 700 ] || die 'sidecar folder is not private'
    exists "$BIN/.fartex-release/SHA256SUMS"
    exists "$BIN/.fartex-release/SHA256SUMS.minisig"
}
count() { n=$(grep -cF -- "$1" "$2" 2>/dev/null); echo "${n:-0}"; }
shim() { # shim NAME 'body' : create a PATH shim
    printf '#!/bin/sh\n%s\n' "$2" >"$W/shim/$1"; chmod +x "$W/shim/$1"
}
real_uname=$(command -v uname)

# ---- cases that need no download ------------------------------------------
c_help() { setup; inst --help; rc_is 0; has 'Usage: install.sh' "$W/out"; has FARTEX_INSTALL_DIR "$W/out"; }
c_bad_options() {
    setup
    inst --bogus; rc_is 1
    inst --version; rc_is 1
    inst --add-to-path --no-path; rc_is 1
    inst --version 'v1;touch x'; rc_is 1
    inst --version ../x; rc_is 1
    absent "$W/x"; nothing_installed
}
c_unsupported_arch() {
    setup
    shim uname "case \"\$1\" in -m) echo riscv64 ;; *) exec $real_uname \"\$@\" ;; esac"
    inst; rc_is 2; has 'no Fartex launcher' "$W/out"; nothing_installed; tmp_clean
}
c_unsupported_os() {
    setup
    shim uname "case \"\$1\" in -s) echo FreeBSD ;; *) exec $real_uname \"\$@\" ;; esac"
    inst; rc_is 2; nothing_installed
}
c_non_https_refused() {
    setup
    for b in http://example.com/r http://127.0.0.1.evil.example/r 'http://127.0.0.1@evil.example/r' \
             http://localhost:80x/r ftp://127.0.0.1/r file:///etc/passwd 'https://' 'http://127.0.0.1/r?x=1' 'foo'; do
        BASEURL=$b; inst; [ "$rc" = 3 ] || die "base '$b' gave exit $rc, wanted 3"
        nothing_installed; tmp_clean
    done
}
c_unsigned_option_refused() {
    setup
    inst --allow-unsigned; rc_is 1
    nothing_installed; no_launch; tmp_clean
}
c_no_downloader() {
    [ "$DL" = none ] || return 0
    setup
    inst --no-run; rc_is 3; has 'Could not download' "$W/out"; nothing_installed; tmp_clean
}

# ---- cases that download ---------------------------------------------------
c_happy() {
    setup
    inst; rc_is 0
    exists "$T"; [ "$(stat -c %a "$T")" = 755 ] || die "mode is $(stat -c %a "$T")"
    has 'args=install' "$W/launcher.log"; has 'asset=fartex-linux-amd64' "$W/launcher.log"
    lacks '--yes' "$W/launcher.log"
    has "Installed $T" "$W/out"; tmp_clean
    absent "$W/home/.profile"
    installed_files
    has '0.1.0' "$W/out"
    has '1700000000' "$W/out"
    "$T" probe | grep -q 'args=probe' || die 'installed launcher does not run'
}
c_no_run() { setup; inst --no-run; rc_is 0; exists "$T"; no_launch; tmp_clean; }
c_passes_flags() {
    setup
    inst --bundle /x/b.tar --yes; rc_is 0
    has 'args=install --bundle /x/b.tar --yes' "$W/launcher.log"
}
c_pinned_version() {
    setup
    inst --version v0.0.1; rc_is 0; has 'release=0.0.1' "$W/launcher.log"
    inst --version v0.1.0; rc_is 0; has 'release=0.1.0' "$W/launcher.log"
    setup
    inst; rc_is 0; has 'release=latest' "$W/launcher.log"
}
c_sidecar_symlink() {
    setup
    mkdir -p "$BIN" "$W/unrelated"
    ln -s "$W/unrelated" "$BIN/.fartex-release"
    inst; rc_is 5; absent "$T"; no_launch; tmp_clean
    [ -z "$(ls -A "$W/unrelated")" ] || die 'wrote through a directory link'
}
c_arm64_selects_arm64_asset() {
    setup
    shim uname "case \"\$1\" in -m) echo aarch64 ;; *) exec $real_uname \"\$@\" ;; esac"
    inst; rc_is 0; has 'asset=fartex-linux-arm64' "$W/launcher.log"
}
c_tampered() {
    setup; REL=tampered
    inst; rc_is 4; has 'did not match' "$W/out"
    nothing_installed; no_launch; tmp_clean
}
c_missing_asset() {
    setup; REL=missing
    inst; rc_is 3; nothing_installed; no_launch; tmp_clean
}
c_missing_signature_file() { setup; REL=nosig; inst; rc_is 3; nothing_installed; tmp_clean; }
c_unknown_version() { setup; inst --version v9.9.9; rc_is 3; nothing_installed; tmp_clean; }
c_empty_download() { setup; REL=empty; inst; rc_is 3; nothing_installed; no_launch; tmp_clean; }
c_checksum_line_traps() {
    for r in dup path substr nosum; do
        setup; REL=$r; inst; [ "$rc" = 4 ] || die "scenario $r gave exit $rc, wanted 4"
        nothing_installed; no_launch; tmp_clean
    done
}
c_checksum_line_forms() {
    for r in upper crlf star one; do
        setup; REL=$r; inst; [ "$rc" = 0 ] || die "scenario $r gave exit $rc, wanted 0"
        exists "$T"
    done
}
c_redirect_to_http_refused() {
    setup; BASEURL=$FX_BASE/redirhttp
    inst; rc_is 3; nothing_installed; no_launch; tmp_clean
}
c_toctou_staged_file_rechecked() {
    setup
    real_chmod=$(command -v chmod)
    shim chmod "$real_chmod \"\$@\" || exit \$?; for last; do :; done; echo evil >>\"\$last\""
    inst; rc_is 4; nothing_installed; no_launch; tmp_clean
}
c_readonly_home() {
    setup; chmod 555 "$W/home"
    inst; chmod 755 "$W/home"
    rc_is 5; has 'Could not install' "$W/out"; no_launch; tmp_clean
}
c_target_is_directory() {
    setup; mkdir -p "$T"
    inst; rc_is 5; no_launch; tmp_clean
}
c_home_not_absolute() {
    setup; XENV=HOME=relative
    inst; rc_is 5; tmp_clean
}
c_install_dir_override() {
    setup; XENV="FARTEX_INSTALL_DIR=$W/custom bin"
    # a space is allowed; an env word-split would break it, so pass it by wrapper
    XENV=; mkdir "$W/custom dir"
    ( cd "$W" && env HOME="$W/home" TMPDIR="$W/tmp" FX_LOG="$W/launcher.log" FARTEX_INSTALL_DIR="$W/custom dir/b" \
        FARTEX_RELEASE_BASE="$FX_BASE/good" sh "$S" --no-path ) </dev/null >"$W/out" 2>&1; rc=$?
    rc_is 0; exists "$W/custom dir/b/fartex"; absent "$T"; has 'args=install' "$W/launcher.log"
    XENV=FARTEX_INSTALL_DIR=relative/dir; inst; rc_is 5
    # shellcheck disable=SC2016 # a literal dollar sign is the point
    XENV='FARTEX_INSTALL_DIR=/tmp/a$b'; inst; rc_is 5
    absent "$T"
}
c_no_tty_optional_defaults_no() {
    setup
    printf 'export KEEP=1\n' >"$W/home/.profile"; before=$(cksum <"$W/home/.profile")
    inst --no-run; rc_is 0
    [ "$before" = "$(cksum <"$W/home/.profile")" ] || die '.profile changed without consent'
    for f in .bash_profile .zprofile .bash_login; do absent "$W/home/$f"; done
    absent "$W/home/.config"
}
c_no_path_flag_wins() {
    setup
    inst --yes --no-path --no-run; rc_is 0; absent "$W/home/.profile"
}
c_add_to_path_once() {
    setup
    inst --add-to-path --no-run; rc_is 0
    [ "$(count 'fartex installer' "$W/home/.profile")" = 1 ] || die 'expected exactly one marked line'
    inst --add-to-path --no-run; rc_is 0
    [ "$(count 'fartex installer' "$W/home/.profile")" = 1 ] || die 'second run added another line'
    inst --yes --no-run; rc_is 0
    [ "$(count 'fartex installer' "$W/home/.profile")" = 1 ] || die '--yes run added another line'
    has '.local/bin' "$W/home/.profile"
    # sourcing twice must not duplicate the PATH entry
    p=$(env -i HOME="$W/home" PATH=/usr/bin:/bin sh -c '. "$HOME/.profile"; . "$HOME/.profile"; echo "$PATH"')
    case "$p" in "$W/home/.local/bin:/usr/bin:/bin") ;; *) die "bad PATH after sourcing: $p" ;; esac
}
c_add_to_path_other_shells() {
    setup; SHELLV=/usr/bin/zsh; inst --add-to-path --no-run; rc_is 0; exists "$W/home/.zprofile"
    setup; SHELLV=/bin/bash; : >"$W/home/.bash_profile"; inst --add-to-path --no-run; rc_is 0
    has 'fartex installer' "$W/home/.bash_profile"; absent "$W/home/.profile"
    setup; SHELLV=/usr/bin/fish; inst --add-to-path --no-run; rc_is 0
    has 'fartex installer' "$W/home/.config/fish/config.fish"
}
c_rerun_replaces_atomically() {
    setup
    inst --no-run --version v0.0.1; rc_is 0; cp "$T" "$W/A"
    inst --no-run; rc_is 0; cp "$T" "$W/B"
    a=$(cat "$W/A"); b=$(cat "$W/B")
    [ "$a" != "$b" ] || die 'test launchers are identical'
    ( while [ ! -e "$W/stop" ]; do
          # read the launcher once, then compare the copy (two opens would race)
          if c=$(cat "$T" 2>/dev/null); then
              [ "$c" = "$a" ] || [ "$c" = "$b" ] || echo PARTIAL >>"$W/reader"
          else echo MISSING >>"$W/reader"; fi
      done ) &
    reader=$!
    i=0
    while [ "$i" -lt 8 ]; do
        inst --no-run --version v0.0.1; rc_is 0
        inst --no-run; rc_is 0
        i=$((i + 1))
    done
    : >"$W/stop"; wait "$reader"
    [ ! -s "$W/reader" ] || die "launcher was missing or partial during replace: $(sort "$W/reader" | uniq -c)"
    [ "$(cat "$T")" = "$b" ] || die 'final launcher is not the latest'
    installed_files
}
c_interrupt_leaves_no_temp() {
    sig=$1
    setup; BASEURL=$FX_BASE/slow
    before=$(cat /state/slow-hits 2>/dev/null | wc -l)
    ( cd "$W" && env HOME="$W/home" TMPDIR="$W/tmp" FX_LOG="$W/launcher.log" PATH="$PATH" \
        FARTEX_RELEASE_BASE="$BASEURL" timeout -s "$sig" 4 sh "$S" ) </dev/null >"$W/out" 2>&1
    rc=$?
    after=$(cat /state/slow-hits 2>/dev/null | wc -l)
    [ "$((after))" -gt "$((before))" ] || die 'the download never started, so the interrupt test proved nothing'
    [ "$rc" != 0 ] || die 'script finished although interrupted'
    tmp_clean; nothing_installed; no_launch
}
c_interrupt_int() { c_interrupt_leaves_no_temp INT; }
c_interrupt_term() { c_interrupt_leaves_no_temp TERM; }
c_proxy_honoured() {
    setup
    n0=$(cat /state/proxy-hits 2>/dev/null | wc -l)
    BASEURL=https://fartex.invalid/releases; XENV=HTTPS_PROXY=http://127.0.0.1:8081
    inst; rc_is 3
    n1=$(cat /state/proxy-hits 2>/dev/null | wc -l)
    [ "$((n1))" -gt "$((n0))" ] || die 'upper-case HTTPS_PROXY was not used'
    XENV=https_proxy=http://127.0.0.1:8081; inst; rc_is 3
    n2=$(cat /state/proxy-hits 2>/dev/null | wc -l)
    [ "$((n2))" -gt "$((n1))" ] || die 'lower-case https_proxy was not used'
    XENV=; inst --proxy http://127.0.0.1:8081; rc_is 3
    n3=$(cat /state/proxy-hits 2>/dev/null | wc -l)
    [ "$((n3))" -gt "$((n2))" ] || die '--proxy was not used'
    nothing_installed; no_launch; tmp_clean
}
c_proxy_not_used_for_loopback() {
    setup; XENV=HTTPS_PROXY=http://127.0.0.1:9; inst --no-run; rc_is 0; exists "$T"
}
c_signature_real_key() {
    setup
    inst --no-run --require-signature; rc_is 0; exists "$T"
    has '-H' "$W/launcher.log.mini"
    has '-P RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L' "$W/launcher.log.mini"
    has 'SHA256SUMS.minisig' "$W/launcher.log.mini"
    setup
    shim minisign 'echo "fartex 0.1.0 stable 1700000000 SHA256SUMS"; exit 1'
    inst --yes; rc_is 4; has 'did not verify' "$W/out"; nothing_installed; no_launch; tmp_clean
    shim minisign 'exit 0'
    inst --yes; rc_is 4; nothing_installed; no_launch; tmp_clean
}
c_private_temp_folder() {
    [ "$DL" = curl ] || return 0
    setup
    shim curl "for a; do :; done; d=\$(dirname \"\$(printf '%s\n' \"\$@\" | grep -A1 '^-o\$' | tail -1)\"); ls -ld \"\$d\" >>\"\$FX_LOG.dir\"; exec $(command -v curl) \"\$@\""
    inst --no-run; rc_is 0
    case "$(head -1 "$W/launcher.log.dir")" in drwx------*) ;; *) die "temp folder not private: $(cat "$W/launcher.log.dir")" ;; esac
}

failed=0; ran=0
run() {
    ran=$((ran + 1))
    if ( "$@" ) >"$root/log" 2>&1; then printf 'PASS %s\n' "$1"
    else failed=$((failed + 1)); printf 'FAIL %s\n' "$1"; sed 's/^/    /' "$root/log"; fi
}
printf 'downloader=%s\n' "$DL"
if [ -n "${FX_CASES:-}" ]; then   # stress mode: FX_CASES="c_interrupt_term c_happy" FX_REPEAT=20
    n=0
    while [ "$n" -lt "${FX_REPEAT:-1}" ]; do for c in $FX_CASES; do run "$c"; done; n=$((n + 1)); done
    printf 'SUMMARY ran=%s failed=%s\n' "$ran" "$failed"; [ "$failed" = 0 ]; exit
fi
for c in c_help c_bad_options c_unsupported_arch c_unsupported_os c_non_https_refused \
         c_unsigned_option_refused c_no_downloader; do run $c; done
if [ "$DL" != none ]; then
    for c in c_happy c_no_run c_passes_flags c_pinned_version c_arm64_selects_arm64_asset c_tampered \
             c_missing_asset c_missing_signature_file c_unknown_version c_empty_download c_sidecar_symlink \
             c_checksum_line_traps c_checksum_line_forms c_redirect_to_http_refused \
             c_toctou_staged_file_rechecked c_readonly_home c_target_is_directory c_home_not_absolute \
             c_install_dir_override c_no_tty_optional_defaults_no c_no_path_flag_wins c_add_to_path_once \
             c_add_to_path_other_shells c_rerun_replaces_atomically c_interrupt_int c_interrupt_term \
             c_proxy_honoured c_proxy_not_used_for_loopback c_signature_real_key c_private_temp_folder; do
        run $c
    done
fi
printf 'SUMMARY ran=%s failed=%s\n' "$ran" "$failed"
[ "$failed" = 0 ]
