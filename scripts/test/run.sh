#!/usr/bin/env bash
# One-command test runner for the Fartex bootstrap scripts. Needs only Docker
# (and bash on the host). Everything it creates is named fxinst-*.
#
#   scripts/test/run.sh            lint, Linux matrix, PowerShell library tests
#   scripts/test/run.sh lint       shellcheck, dash, checkbashisms, PSScriptAnalyzer
#   scripts/test/run.sh sh         install.sh matrix (debian, ubuntu, fedora, alpine)
#   scripts/test/run.sh ps         install.ps1 tests in a Linux PowerShell 7 container
#   scripts/test/run.sh windows    install.ps1 on this Windows host (harmless; see README)
#   scripts/test/run.sh clean      remove every fxinst-* container, network, volume and image
#
# Environment: FX_DISTROS="debian ubuntu fedora alpine", FX_VARIANTS="plain curl wget",
# FX_KEEP=1 keeps the server and network after the run.
set -u
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
here=$(cd "$(dirname "$0")" && pwd)
scripts=$(cd "$here/.." && pwd)
if pwd -W >/dev/null 2>&1; then  # Git Bash on Windows: Docker needs Windows paths
    here_d=$(cd "$here" && pwd -W); scripts_d=$(cd "$scripts" && pwd -W)
else
    here_d=$here; scripts_d=$scripts
fi
NET=fxinst-net; SRV=fxinst-srv; VOL=fxinst-state; HOSTPORT=${FX_HOST_PORT:-18080}
DISTROS=${FX_DISTROS:-"debian ubuntu fedora alpine"}
VARIANTS=${FX_VARIANTS:-"plain curl wget"}
declare -A BASES=([debian]=debian:stable-slim [ubuntu]=ubuntu:24.04 [fedora]=fedora:latest [alpine]=alpine:latest)
overall=0
started=0

clean_runtime() {
    docker rm -f "$SRV" >/dev/null 2>&1
    docker network rm "$NET" >/dev/null 2>&1
    docker volume rm "$VOL" >/dev/null 2>&1
}
clean_all() {
    clean_runtime
    docker images --format '{{.Repository}}:{{.Tag}}' | grep '^fxinst-' | xargs -r docker rmi -f >/dev/null 2>&1
    true
}

start_server() {
    started=1
    clean_runtime
    docker network create "$NET" >/dev/null || return 1
    docker volume create "$VOL" >/dev/null || return 1
    docker run -d --name "$SRV" --network "$NET" -p "127.0.0.1:$HOSTPORT:8080" -p "127.0.0.1:$((HOSTPORT + 1)):8081" \
        -v "$VOL:/state" -v "$here_d:/t:ro" python:3-alpine \
        sh -c 'sh /t/gen-release.sh /srv && exec python3 /t/server.py' >/dev/null || return 1
    for _ in $(seq 1 40); do
        docker exec "$SRV" wget -qO- http://127.0.0.1:8080/good/latest/download/SHA256SUMS >/dev/null 2>&1 && return 0
        sleep 0.5
    done
    echo "fake release server did not start" >&2; docker logs "$SRV" >&2; return 1
}

do_lint() {
    echo "== shellcheck -s sh"
    docker run --rm -v "$scripts_d:/s:ro" koalaman/shellcheck:stable -s sh -x /s/install.sh \
        /s/test/cases.sh /s/test/gen-release.sh /s/test/setup.sh || overall=1
    echo "== dash -n and checkbashisms"
    docker run --rm -v "$scripts_d:/s:ro" debian:stable-slim sh -c '
        set -e
        for f in /s/install.sh /s/test/cases.sh /s/test/gen-release.sh /s/test/setup.sh; do dash -n "$f"; done
        echo "dash -n: ok"
        apt-get update -qq >/dev/null && apt-get install -y -qq --no-install-recommends devscripts >/dev/null 2>&1
        checkbashisms -f /s/install.sh /s/test/cases.sh /s/test/gen-release.sh /s/test/setup.sh && echo "checkbashisms: ok"
    ' || overall=1
    echo "== PSScriptAnalyzer"
    docker run --rm -v "$scripts_d:/s:ro" mcr.microsoft.com/powershell:latest pwsh -NoProfile -Command '
        $ErrorActionPreference = "Stop"
        Install-Module PSScriptAnalyzer -RequiredVersion 1.22.0 -Force -Scope CurrentUser -Repository PSGallery
        $r = @(Invoke-ScriptAnalyzer -Path /s -Recurse -Severity Error,Warning,Information)
        $r | Format-List RuleName,Severity,ScriptName,Line,Message
        "PSScriptAnalyzer findings: $($r.Count)"
        if ($r.Count) { exit 1 }' || overall=1
}

do_sh() {
    start_server || { overall=1; return; }
    for d in $DISTROS; do
        for v in $VARIANTS; do
            tag=fxinst-$d-$v
            if ! docker build -q -t "$tag" --build-arg "BASE=${BASES[$d]}" --build-arg "VARIANT=$v" "$here_d" >/dev/null; then
                echo "== $d/$v: IMAGE BUILD FAILED"; overall=1; continue
            fi
            echo "== $d / $v"
            out=$(docker run --rm --network "container:$SRV" -v "$scripts_d:/scripts:ro" -v "$here_d:/t:ro" \
                -v "$VOL:/state:ro" -e FX_BASE=http://127.0.0.1:8080 "$tag" sh /t/cases.sh 2>&1)
            rc=$?
            printf '%s\n' "$out" | grep -v '^PASS' 
            [ "$rc" = 0 ] || overall=1
            printf '%s\n' "$out" | grep -c '^PASS' | sed "s/^/   passed: /"
        done
    done
}

do_ps() {
    [ -n "$(docker ps -q -f name=$SRV)" ] || start_server || { overall=1; return; }
    docker run --rm --network "container:$SRV" -v "$scripts_d:/scripts:ro" -v "$here_d:/t:ro" -v "$VOL:/state:ro" \
        -e FX_BASE=http://127.0.0.1:8080 mcr.microsoft.com/powershell:latest \
        pwsh -NoProfile -File /t/ps/lib.tests.ps1 || overall=1
}

do_windows() {
    [ -n "$(docker ps -q -f name=$SRV)" ] || start_server || { overall=1; return; }
    for exe in powershell.exe pwsh.exe; do
        command -v "$exe" >/dev/null 2>&1 || { echo "== $exe not found, skipped"; continue; }
        echo "== $exe"
        env -u PSModulePath "$exe" -NoProfile -File "$here_d/ps/windows.tests.ps1" -Base "http://127.0.0.1:$HOSTPORT" -Script "$scripts_d/install.ps1" || overall=1
    done
}

case "${1:-all}" in
    lint) do_lint ;;
    sh) do_sh ;;
    ps) do_ps ;;
    windows) do_windows ;;
    clean) clean_all; exit 0 ;;
    all) do_lint; do_sh; do_ps ;;
    *) sed -n '2,13p' "$0"; exit 1 ;;
esac
{ [ "${FX_KEEP:-0}" = 1 ] || [ "$started" = 0 ]; } || clean_runtime
[ "$overall" = 0 ] && echo "ALL TESTS PASSED" || echo "SOME TESTS FAILED"
exit "$overall"
