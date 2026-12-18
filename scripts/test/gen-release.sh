#!/bin/sh
# Builds the fake release tree under /srv. Runs inside the server container.
# Every scenario has latest and two explicitly selectable versions.
set -eu
out=${1:-/srv}
rm -rf "$out"
mkdir -p "$out"

launcher() { # $1 = release label, $2 = asset name
    cat <<LAUNCH
#!/bin/sh
# fake fartex launcher, release $1, asset $2
printf 'fake-launcher release=$1 asset=$2 args=%s\n' "\$*"
[ -z "\${FX_LOG:-}" ] || printf 'RAN release=$1 asset=$2 args=%s\n' "\$*" >>"\$FX_LOG"
LAUNCH
}

assets="fartex-linux-amd64 fartex-linux-arm64 fartex-darwin-amd64 fartex-darwin-arm64 fartex-windows-amd64.exe"

# $1 scenario, $2 dir inside scenario, $3 release label
build() {
    d=$out/$1/$2
    mkdir -p "$d"
    : >"$d/SHA256SUMS"
    for a in $assets; do
        launcher "$3" "$a" >"$d/$a"
        printf '%s  %s\n' "$(sha256sum <"$d/$a" | cut -d' ' -f1)" "$a" >>"$d/SHA256SUMS"
    done
    # Transport-only verifier stand-ins print this synthetic trusted comment.
    signed_version=$3
    if [ "$signed_version" = latest ]; then signed_version=0.1.0; fi
    printf 'fartex %s stable 1700000000 SHA256SUMS\n' "$signed_version" >"$d/SHA256SUMS.minisig"
}
# $1 scenario, $2 directory: damage the files of the Linux and Windows launchers.
scenario() {
    d=$2
    victims="fartex-linux-amd64 fartex-linux-arm64 fartex-windows-amd64.exe"
    case $1 in
        tampered) for a in $victims; do printf 'evil\n' >>"$d/$a"; done ;;
        missing) for a in $victims; do rm -f "$d/$a"; done ;;
        nosig) rm -f "$d/SHA256SUMS.minisig" ;;
        empty) for a in $victims; do
                   : >"$d/$a"
                   sed -i "s/^[0-9a-f]*  $a\$/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  $a/" "$d/SHA256SUMS"
               done ;;
        upper) awk '{ print toupper($1) "  " $2 }' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
        crlf) sed 's/$/\r/' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
        star) sed 's/  / */' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
        dup) grep 'fartex-linux-amd64\|fartex-windows' "$d/SHA256SUMS" >"$d/s"; cat "$d/s" >>"$d/SHA256SUMS"; rm "$d/s" ;;
        path) sed 's/  fartex-/  .\/fartex-/' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
        substr) sed 's/  fartex-/  xfartex-/' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
        nosum) grep -v 'fartex-linux\|fartex-windows' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
        one) sed 's/  fartex-/ fartex-/' "$d/SHA256SUMS" >"$d/s" && mv "$d/s" "$d/SHA256SUMS" ;;
    esac
}
for s in good tampered missing nosig empty upper crlf star dup path substr nosum one; do
    build "$s" latest/download latest
    build "$s" download/v0.0.1 0.0.1
    build "$s" download/v0.1.0 0.1.0
done
for s in good tampered missing nosig empty upper crlf star dup path substr nosum one; do
    for dir in latest/download download/v0.0.1 download/v0.1.0; do
        d=$out/$s/$dir
        scenario "$s" "$d"
    done
done
# A launcher at a path-suffixed name must not satisfy the exact-name rule.
# The "good" sums also carry a decoy: a valid hash for a longer name.
for dir in latest/download download/v0.0.1 download/v0.1.0; do
    printf '%s  fartex-linux-amd64.sig\n' "0000000000000000000000000000000000000000000000000000000000000000" >>"$out/good/$dir/SHA256SUMS"
done
