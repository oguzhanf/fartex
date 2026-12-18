#!/usr/bin/env bash
# Offline Linux container only. Real minisign, ephemeral keys and synthetic assets.
# Usage from the source root: bash scripts/test/installer-trust.sh sh|ps|sign
set -euo pipefail
umask 077
mode=$1
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
mkdir "$root/release" "$root/tools" "$root/home"
export HOME=$root/home FX_SOURCE=$root/release FX_LOG=$root/events FARTEX_INSTALL_DIR=$root/bin
export FARTEX_RELEASE_BASE=http://127.0.0.1:1 HTTPS_PROXY=
pin=RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L
mini=$(command -v minisign)
generate() {
    local options=()
    if { "$mini" -h 2>&1 || :; } | grep -q -- '-E '; then options=(-E); fi
    "$mini" -G -W "${options[@]}" -p "$root/$1.pub" -s "$root/$1" >/dev/null 2>&1
}
generate fixture
generate other
pub=$(tail -1 "$root/fixture.pub")
release=$FX_SOURCE
printf '{"version":"1.2.3"}\n' >"$release/release.json"
(cd "$release" && sha256sum release.json >SHA256SUMS)
if [[ $mode == sign ]]; then
    script=$root/sign.sh
    sed "s|$pin|$pub|" scripts/release/sign.sh >"$script"
    mkdir "$release/packages"
    printf 'launcher\n' >"$release/fartex-linux-amd64"
    printf 'package\n' >"$release/packages/example.deb"
    (cd "$release" && sha256sum fartex-linux-amd64 packages/example.deb release.json >SHA256SUMS)
    unset FARTEX_MINISIGN_SECRET_KEY
    if bash "$script" "$release" >"$root/out" 2>&1; then exit 1; fi
    grep -qx 'sign.sh: FARTEX_MINISIGN_SECRET_KEY is required' "$root/out"
    echo 'PASS missing signing input'
    export FARTEX_MINISIGN_SECRET_KEY=$root/other
    if bash -x "$script" "$release" >"$root/out" 2>&1; then exit 1; fi
    if grep -qF "$root/other" "$root/out" || [[ -e $release/SHA256SUMS.minisig ]]; then exit 1; fi
    echo 'PASS wrong signing key refused privately'
    export FARTEX_MINISIGN_SECRET_KEY=$root/fixture
    cp "$release/release.json" "$root/original"
    printf '{"version":"0.1.0"}\n' >"$release/release.json"
    if bash "$script" "$release" >"$root/out" 2>&1 || [[ -e $release/SHA256SUMS.minisig ]]; then exit 1; fi
    mv "$root/original" "$release/release.json"
    echo 'PASS changed release metadata refused'
    cp "$release/SHA256SUMS" "$root/original-sums"
    sed -n 's/  release\.json$/ *release.json/p' "$root/original-sums" >>"$release/SHA256SUMS"
    if bash "$script" "$release" >"$root/out" 2>&1 || [[ -e $release/SHA256SUMS.minisig ]]; then
        echo 'FAIL duplicate release metadata entry'; exit 1
    fi
    cp "$root/original-sums" "$release/SHA256SUMS"
    echo 'PASS duplicate release metadata entry refused'
    # A refusal after invoking -S would still sign an unchecked manifest.
    cat >"$root/tools/minisign" <<'EOF'
#!/bin/sh
if [ "$1" = -S ]; then echo signing >>"$FX_LOG"; fi
exec "$FX_REAL_MINI" "$@"
EOF
    chmod +x "$root/tools/minisign"
    reject_asset() {
        : >"$FX_LOG"
        if PATH="$root/tools:$PATH" FX_REAL_MINI="$mini" bash "$script" "$release" >"$root/out" 2>&1 ||
            [[ -s $FX_LOG || -e $release/SHA256SUMS.minisig ]]; then
            echo "FAIL $1 reached signing"; exit 1
        fi
        echo "PASS $1 refused before signing"
    }
    printf 'modified\n' >"$release/fartex-linux-amd64"
    reject_asset 'changed launcher'
    printf 'launcher\n' >"$release/fartex-linux-amd64"
    mv "$release/packages/example.deb" "$root/package"
    reject_asset 'missing nested asset'
    printf 'changed\n' >"$release/packages/example.deb"
    reject_asset 'changed nested asset'
    # Use matching bytes so only the path or duplicate check can reject these.
    ln -sf "$root/package" "$release/packages/example.deb"
    reject_asset 'symlink asset'
    rm "$release/packages/example.deb"
    sed 's|packages/example.deb$|../package|' "$root/original-sums" >"$release/SHA256SUMS"
    reject_asset 'parent traversal'
    cp "$root/original-sums" "$release/SHA256SUMS"
    mv "$root/package" "$release/packages/example.deb"
    mv "$release/packages" "$root/external"
    ln -s "$root/external" "$release/packages"
    reject_asset 'symlink directory'
    rm "$release/packages"
    mv "$root/external" "$release/packages"
    grep '  packages/example.deb$' "$root/original-sums" >>"$release/SHA256SUMS"
    reject_asset 'duplicate nested asset'
    cp "$root/original-sums" "$release/SHA256SUMS"
    # Simulate the build directory changing while the signer is starting.
    cat >"$root/tools/minisign" <<'EOF'
#!/bin/sh
if [ "$1" = -S ]; then echo changed >>"$FX_SOURCE/SHA256SUMS"; fi
exec "$FX_REAL_MINI" "$@"
EOF
    chmod +x "$root/tools/minisign"
    if PATH="$root/tools:$PATH" FX_REAL_MINI="$mini" bash "$script" "$release" >"$root/out" 2>&1 ||
        [[ -e $release/SHA256SUMS.minisig ]] || cmp -s "$root/original-sums" "$release/SHA256SUMS"; then
        echo 'FAIL manifest changed during signing'; exit 1
    fi
    mv "$root/original-sums" "$release/SHA256SUMS"
    echo 'PASS manifest changed during signing refused'
    bash "$script" "$release" >"$root/out" 2>&1
    grep -qx '624DB6AA91A398FD SHA256SUMS.minisig' "$root/out"
    [[ $(wc -l <"$root/out") == 1 ]]
    comment=$("$mini" -V -Q -P "$pub" -m "$release/SHA256SUMS" -x "$release/SHA256SUMS.minisig")
    [[ $comment =~ ^fartex\ 1\.2\.3\ stable\ [1-9][0-9]*\ SHA256SUMS$ ]]
    [[ $(stat -c %a "$release/SHA256SUMS.minisig") == 644 ]]
    echo 'PASS signed and verified manifest'

    # Exercise real password handling with a disposable encrypted key. Keep
    # both attempts off the terminal and never echo captured diagnostics.
    set +x
    rm "$release/SHA256SUMS.minisig"
    options=()
    if { "$mini" -h 2>&1 || :; } | grep -q -- '-E '; then options=(-E); fi
    password="fixture-$RANDOM-$RANDOM"
    export FARTEX_MINISIGN_SECRET_KEY=$root/encrypted
    printf '%s\n%s\n' "$password" "$password" |
        "$mini" -G "${options[@]}" -p "$root/encrypted.pub" -s "$root/encrypted" >/dev/null 2>&1
    encrypted_pub=$(tail -1 "$root/encrypted.pub")
    sed "s|$pin|$encrypted_pub|" scripts/release/sign.sh >"$script"
    check_private_output() {
        if grep -qF -e "$FARTEX_MINISIGN_SECRET_KEY" -e "$password" \
            -f "$FARTEX_MINISIGN_SECRET_KEY" "$root/out" "$root/err"; then
            echo 'FAIL encrypted signing exposed private input'; exit 1
        fi
        grep -Ei 'password[^:]*:' "$root/err" >/dev/null || { echo 'FAIL hidden minisign prompt'; exit 1; }
    }
    if printf '%s\n' "$password-wrong" | bash "$script" "$release" >"$root/out" 2>"$root/err" ||
        [[ -e $release/SHA256SUMS.minisig ]]; then
        echo 'FAIL incorrect signing password accepted'; exit 1
    fi
    check_private_output
    grep -qi 'wrong password' "$root/err" || { echo 'FAIL hidden minisign error'; exit 1; }
    printf '%s\n' "$password" | bash "$script" "$release" >"$root/out" 2>"$root/err"
    check_private_output
    "$mini" -V -Q -P "$encrypted_pub" -m "$release/SHA256SUMS" -x "$release/SHA256SUMS.minisig" >/dev/null
    echo 'PASS encrypted signing reports password errors privately and verifies'
    exit
fi

# Isolate PATH so the "missing" case cannot discover the real verifier.
for cmd in uname sh mkdir mktemp cat chmod mv rm grep sha256sum cp wc stat id; do
    ln -s "$(command -v "$cmd")" "$root/tools/$cmd"
done
export FX_REAL_MINI=$mini TMPDIR=$root
cat >"$root/verifier" <<'EOF'
#!/bin/sh
echo verifying >>"$FX_LOG"
if [ "$FX_CASE" = snapshot ]; then
    for arg do
        case "$arg" in "$TMPDIR"/fartex.*/SHA256SUMS) echo "$arg" >"$TMPDIR/manifest-path";; esac
    done
fi
exec "$FX_REAL_MINI" "$@"
EOF
chmod +x "$root/verifier"
ln -s "$root/verifier" "$root/tools/minisign"
case $mode in
    sh)
        # Exercise only the handover precondition, without starting a lane.
        (
            REL=$release
            new_case() { :; }
            finding() { echo "FINDING $1"; }
            skip() { echo "SKIP $1"; }
            sed -n '/^case_bootstrap() {/,/^    local srv=/{ /^    local srv=/!p; }' scripts/test/m1e/lane-cases.sh >"$root/guard"
            echo '}' >>"$root/guard"
            # shellcheck disable=SC1090
            source "$root/guard"
            case_bootstrap
        ) >"$root/result"
        grep -q '^FINDING ' "$root/result" || { echo 'FAIL missing signed handover must remain a finding'; exit 1; }
        echo 'PASS missing signed handover remains a finding'
        asset=fartex-linux-$(case $(uname -m) in aarch64) echo arm64;; *) echo amd64;; esac)
        target=$FARTEX_INSTALL_DIR/fartex
        # Record when the installer starts parsing checksums. Invalid or
        # unavailable signatures must stop before that step.
        export FX_AWK
        FX_AWK=$(command -v awk)
        cat >"$root/tools/awk" <<'EOF'
#!/bin/sh
case "$2" in asset=*)
    echo parsed >>"$FX_LOG"
    if [ "$FX_CASE" = snapshot ]; then
        # The parser must already have its input, and must not reopen this file.
        : >"$(cat "$TMPDIR/manifest-path")" || exit 1
        echo removed >>"$FX_LOG"
    fi;;
esac
exec "$FX_AWK" "$@"
EOF
        chmod +x "$root/tools/awk"
        cat >"$root/tools/curl" <<'EOF'
#!/bin/sh
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o) dest=$2; shift;;
        --max-filesize) cap=$2; shift;;
        --) url=$2; break;;
    esac
    shift
done
echo "$url" >>"$FX_LOG"
echo "${dest##*/}" >>"$FX_LOG"
echo "limits ${dest##*/} ${cap:-none} $(ulimit -f)" >>"$FX_LOG"
cp "$FX_SOURCE/${dest##*/}" "$dest"
EOF
        chmod +x "$root/tools/curl"
        sed "s|$pin|$pub|" scripts/install.sh >"$root/install.sh"
        run=(sh "$root/install.sh" --yes --no-path)
        version_arg=--version
        unsigned=--allow-unsigned
        ;;
    ps)
        asset=fartex-windows-amd64.exe
        target=$FARTEX_INSTALL_DIR/fartex.exe
        # Keep the actual verification and install control flow. Substitute only
        # the platform guard, Windows ACL setup, public key and download transport.
        # Supply a local response stream so the production byte limit and
        # file-writing loop still run, including for unknown content lengths.
        cat >"$root/response" <<'EOF'
            $name = [IO.Path]::GetFileName($Destination)
            Add-Content -LiteralPath $env:FX_LOG -Value @($Uri.AbsoluteUri, $name)
            $stream = [IO.File]::OpenRead((Join-Path $env:FX_SOURCE $name))
            $response = [pscustomobject]@{ StatusCode = 200; ContentLength = -1; Stream = $stream }
            $response | Add-Member ScriptMethod GetResponseStream { $this.Stream }
            $response | Add-Member ScriptMethod Dispose { $this.Stream.Dispose() }
EOF
        sed -e "s|$pin|$pub|" \
            -e '/^    \$isWindowsPlatform =/,/^    \$psVersion =/c\    $isWindowsPlatform = $true; $nativeArchitecture = "AMD64"; $psVersion = $PSVersionTable.PSVersion' \
            -e '/^        \$temporaryDirectory = Join-Path/,/^        \$downloadedLauncher =/c\        $temporaryDirectory = [IO.Directory]::CreateTempSubdirectory().FullName; $downloadedLauncher = Join-Path $temporaryDirectory $asset' \
            -e '/\$response = \$request.GetResponse()/r '"$root/response" \
            -e '/\$response = \$request.GetResponse()/d' \
            -e '/^function Get-ExpectedChecksum/a\    Add-Content -LiteralPath $env:FX_LOG -Value parsed; if ($env:FX_CASE -eq "snapshot") { [IO.File]::WriteAllText($checksums, ""); Add-Content -LiteralPath $env:FX_LOG -Value removed }' \
            scripts/install.ps1 >"$root/install.ps1"
        run=("$(command -v pwsh)" -NoProfile -File "$root/install.ps1" -Yes -NoPath -NoRun)
        version_arg=-Version
        unsigned=-AllowUnsigned
        ;;
    *) exit 2;;
esac
installer=$root/install.sh
if [[ $mode == ps ]]; then installer=$root/install.ps1; fi
# Exercise the same limit checks with small fixtures. Keep the normal limits
# in every other case. Each of the three assets must reach its own download.
sed -E 's/^(manifest_max_bytes=|\$manifestMaxBytes *= *)[0-9]+$/\12048/;
        s/^(signature_max_bytes=|\$signatureMaxBytes *= *)[0-9]+$/\11024/;
        s/^(launcher_max_bytes=|\$launcherMaxBytes *= *)[0-9]+$/\14096/' "$installer" >"$root/small"
printf '#!/bin/sh\necho launched >>"$FX_LOG"\n' >"$release/$asset"
cp "$release/$asset" "$root/launcher"
(cd "$release" && sha256sum "$asset" >"$root/good")
good='fartex 1.2.3 stable 1700000000 SHA256SUMS'
check() {
    local name=$1 expected=$2 comment=${3-$good} key=fixture rc=0 args=("$version_arg" v1.2.3) signing=()
    if [[ -n ${FX_TRUST_CASE:-} && $FX_TRUST_CASE != "$name" ]]; then return; fi
    export FX_CASE=$name
    local oversized= limit=
    cp "$root/launcher" "$release/$asset"
    cp "$root/good" "$release/SHA256SUMS"
    case $name in
        duplicate) cat "$root/good" >>"$release/SHA256SUMS";;
        suffix) sed -i 's/$/.sig/' "$release/SHA256SUMS";;
        wrong-key) key=other;;
        large-manifest) oversized=SHA256SUMS; limit=2048;;
        large-signature) oversized=SHA256SUMS.minisig; limit=1024;;
        large-launcher) oversized=$asset; limit=4096;;
        latest*) args=();;
        pinned-old) args=("$version_arg" v0.0.1);;
        sidecars)
            mkdir -p "$FARTEX_INSTALL_DIR"
            for file in SHA256SUMS SHA256SUMS.minisig; do
                echo unrelated >"$FARTEX_INSTALL_DIR/$file"
            done;;
        legacy) signing=(-l);;
        tab) sed -i 's/  /\t/' "$release/SHA256SUMS";;
        spaces) sed -i 's/  /   /' "$release/SHA256SUMS";;
        spaced-star) sed -i 's/  /  */' "$release/SHA256SUMS";;
        trailing) sed -i 's/$/ extra/' "$release/SHA256SUMS";;
        malformed-duplicate) sed 's/$/ extra/' "$root/good" >>"$release/SHA256SUMS";;
        unsigned-option) key=other;;
        missing) rm "$root/tools/minisign";;
        failed-verifier)
            rm "$root/tools/minisign"
            printf '#!/bin/sh\necho "%s"\nexit 1\n' "$good" >"$root/tools/minisign"
            chmod +x "$root/tools/minisign";;
        wrong-digest) sed -i 's/^[0-9a-f]*/0000000000000000000000000000000000000000000000000000000000000000/' "$release/SHA256SUMS";;
    esac
    "$mini" -S "${signing[@]}" -s "$root/$key" -m "$release/SHA256SUMS" -x "$release/SHA256SUMS.minisig" -t "$comment" >/dev/null 2>&1
    if [[ $name == legacy ]]; then
        # A genuine legacy signature, valid under the same disposable key.
        "$mini" -V -q -P "$pub" -m "$release/SHA256SUMS" -x "$release/SHA256SUMS.minisig"
        sed -n '2p' "$release/SHA256SUMS.minisig" | grep -q '^RW[QRST]'
    fi
    case $name in
        tamper) echo changed >>"$release/SHA256SUMS";;
        missing-signature) rm "$release/SHA256SUMS.minisig";;
    esac
    if [[ -n $oversized ]]; then
        cp "$installer" "$root/normal"
        cp "$root/small" "$installer"
        truncate -s "$((limit + 1))" "$release/$oversized"
    fi
    : >"$FX_LOG"
    if [[ $name == unsigned-option ]]; then
        # Unknown arguments fail before verification. First prove the same
        # install without that argument reaches minisign and rejects this key.
        PATH=$root/tools "${run[@]}" "${args[@]}" >"$root/out" 2>&1 || rc=$?
        [[ $rc == 4 && ! -e $target ]] && grep -qx verifying "$FX_LOG" || {
            echo "FAIL $mode unsigned-option verification control"; exit 1
        }
        args+=("$unsigned")
        rc=0
    fi
    PATH=$root/tools "${run[@]}" "${args[@]}" >"$root/out" 2>&1 || rc=$?
    if [[ -n $oversized ]]; then
        mv "$root/normal" "$installer"
        grep -Fxq "$oversized" "$FX_LOG" || { echo "FAIL $mode $name download never attempted"; exit 1; }
        if [[ $mode == sh ]]; then
            grep -Fxq "limits $oversized $limit $((limit / 512))" "$FX_LOG" || {
                echo "FAIL $name downloader limits missing"; exit 1
            }
        fi
    fi
    if [[ $expected == nonzero ]]; then
        [[ $rc != 0 ]]
        grep -Eiq -- "allow-?unsigned" "$root/out" || { echo "FAIL $mode $name missing option rejection"; exit 1; }
    elif [[ $rc != "$expected" ]]; then echo "FAIL $mode $name exit $rc expected $expected"; exit 1; fi
    if [[ $rc == 0 ]]; then
        grep -qx verifying "$FX_LOG"
        if [[ $name == snapshot ]]; then grep -qx removed "$FX_LOG"; fi
        if [[ $name == latest* ]]; then
            for file in SHA256SUMS SHA256SUMS.minisig "$asset"; do
                grep -Fxq "$FARTEX_RELEASE_BASE/latest/download/$file" "$FX_LOG"
            done
            awk -v version="$(cut -d' ' -f2 <<<"$comment")" '
                index($0, version) && /1700000000/ { details=NR }
                /^Installed / { installed=NR }
                END { exit !(details && installed > details) }
            ' "$root/out" || { echo "FAIL $mode $name missing verified details before installation"; exit 1; }
        fi
        cmp "$target" "$release/$asset"
        if [[ $mode == sh ]]; then
            for file in SHA256SUMS SHA256SUMS.minisig; do
                cmp "$release/$file" "$FARTEX_INSTALL_DIR/.fartex-release/$file"
                if [[ $name == sidecars ]]; then grep -qx unrelated "$FARTEX_INSTALL_DIR/$file"; fi
            done
        fi
        rm "$target"
    else
        [[ ! -e $target ]]
        if grep -qx launched "$FX_LOG"; then exit 1; fi
        case $name in
            duplicate|suffix|wrong-digest|tab|spaces|spaced-star|trailing|malformed-duplicate|large-launcher) grep -qx parsed "$FX_LOG";;
            *) if grep -qx parsed "$FX_LOG"; then echo "FAIL prematurely parsed manifest $name"; exit 1; fi;;
        esac
        if [[ $name != wrong-digest && $name != large-launcher ]] && grep -qxF "$asset" "$FX_LOG"; then echo "FAIL premature launcher download $name"; exit 1; fi
    fi
    if [[ $name == missing ]]; then
        grep -qF 'minisign -V' "$root/out"
        grep -qF "$pub" "$root/out"
        grep -qF "$asset" "$root/out"
        ln -s "$root/verifier" "$root/tools/minisign"
    fi
    if [[ $name == failed-verifier ]]; then ln -sf "$root/verifier" "$root/tools/minisign"; fi
    echo "PASS $mode $name"
}
check missing 4
check failed-verifier 4
check unsigned-option nonzero
check missing-signature 3
check large-manifest 3
check large-signature 3
check large-launcher 3
check tamper 4
check wrong-key 4
check legacy 4
check latest 0 'fartex 1.10.0 stable 1700000000 SHA256SUMS'
check latest-floor 0 'fartex 0.1.0 stable 1700000000 SHA256SUMS'
check latest-prerelease 4 'fartex 0.1.0-rc.1 stable 1700000000 SHA256SUMS'
check latest-old 4 'fartex 0.0.99 stable 1700000000 SHA256SUMS'
check pinned-old 0 'fartex 0.0.1 stable 1700000000 SHA256SUMS'
check version 4 'fartex 1.2.4 stable 1700000000 SHA256SUMS'
check channel 4 'fartex 1.2.3 beta 1700000000 SHA256SUMS'
check timestamp 4 'fartex 1.2.3 stable invalid SHA256SUMS'
check overflow 4 'fartex 1.2.3 stable 99999999999999999999 SHA256SUMS'
check product 4 'other 1.2.3 stable 1700000000 SHA256SUMS'
check filename 4 'fartex 1.2.3 stable 1700000000 other'
check extra 4 "$good extra"
check duplicate 4
check malformed-duplicate 4
check tab 4
check spaces 4
check spaced-star 4
check trailing 4
check suffix 4
check wrong-digest 4
check snapshot 0
if [[ $mode == sh ]]; then check sidecars 0; fi
check valid 0
