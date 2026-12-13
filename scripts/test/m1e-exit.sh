#!/usr/bin/env bash
# M1e exit test. Runs everything that this machine can run and says plainly what
# it could not run. The verdict is PASS only when every item ran and passed.
#
#   scripts/test/m1e-exit.sh [--lanes "debian-docker ubuntu-docker ..."] [--jobs N]
#                            [--kill-lanes "debian-docker ..."] [--out DIR] [--reuse-release] [--skip-repro]
#
# What it does, in order:
#   1. go vet and go test of the launcher, release and command packages, in a container.
#   2. shellcheck of the bootstraps and the release and test scripts, in a container.
#   3. A reproducible release build, twice; the two SHA256SUMS must be equal. Then the
#      0.2.0 release (the update target) and a 0.3.0 release that is not healthy
#      (the rollback case), and the launcher with the kill hook for the kill matrix.
#   4. Every lane: a Linux distribution with a real container engine inside a
#      privileged container (scripts/test/m1e/run-lane.sh). Each lane runs all cases:
#      install, second install, uninstall, registry down, pull cut, port taken, disk too
#      small, engine stopped, kill -9 after every journal record, offline bundle,
#      bootstrap hand-over, backup and restore, update and automatic rollback, remote
#      install over SSH.
#   5. A fixed list of items that cannot run here (no macOS, no Windows 11 clean
#      machine, no arm64 emulation, no signing key). They are printed as NOT RUN, and
#      the verdict then cannot be PASS.
#
# Everything this script creates is named fxie-*. It never touches another container,
# image, network or volume, and never the fartex compose project of the host.
set -uo pipefail
export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
lanes="debian-docker ubuntu-docker fedora-docker alpine-docker fedora-podman debian-podman alpine-podman ubuntu-podman"
# The kill matrix (kill -9 after every journal record, about 40 minutes) runs in these lanes only.
kill_lanes="debian-docker debian-podman"
cases_without_kill="happy isolation podman_compose uninstall registry_down pull_cut port_taken disk_small runtime_stopped bundle bootstrap bootstrap_unsigned backup_restore update ssh rootless"
jobs=2
prefix=${M1E_PREFIX:-fxie}
out=${TMPDIR:-/tmp}/$prefix-exit
reuse=0
skip_repro=0
while [ $# -gt 0 ]; do
    case $1 in
    --lanes) lanes=$2; shift 2 ;;
    --jobs) jobs=$2; shift 2 ;;
    --kill-lanes) kill_lanes=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    --reuse-release) reuse=1; shift ;;
    --skip-repro) skip_repro=1; shift ;;
    *) echo "unknown option $1" >&2; exit 2 ;;
    esac
done
mkdir -p "$out"
win() { if pwd -W >/dev/null 2>&1; then (cd "$1" && pwd -W); else (cd "$1" && pwd); fi; }
repo_d=$(win "$repo")

results=()
note() { results+=("$1|$2|${3:-}"); printf '%-8s %s%s\n' "$1" "$2" "${3:+  ($3)}"; }

# ---------------------------------------------------------------- 1. Go checks
golang=golang:1.26.12-bookworm
gorun() {
    docker run --rm -v "$repo_d:/src" -v "$prefix-gocache":/go -v "$prefix-gobuild":/root/.cache/go-build \
        -w /src "$golang" "$@"
}
echo "== 1. go vet and go test"
if gorun sh -c 'if [ -n "$(gofmt -l cmd internal)" ]; then echo "gofmt: these files are not formatted:"; gofmt -l cmd internal; exit 1; fi; go vet ./... && go test ./...' >"$out/go.log" 2>&1; then
    note PASS "gofmt, go vet and go test of the whole module (database tests skip without FARTEX_TEST_DB_URL)"
else
    note FAIL "gofmt, go vet and go test of the whole module" "see $out/go.log"
fi
if docker run --rm -v "$repo_d:/src" -v "$prefix-gocache":/go -v "$prefix-gobuild":/root/.cache/go-build -w /src -e CGO_ENABLED=1 "$golang" \
    go test -race -count=1 ./internal/launcher/... ./internal/release/... ./cmd/fartex/... >"$out/race.log" 2>&1; then
    note PASS "go test -race of the launcher, release and command packages"
else
    note FAIL "go test -race" "see $out/race.log"
fi
if gorun sh -c 'GOOS=windows go vet ./internal/launcher/... ./internal/release/... ./cmd/fartex/... && GOOS=darwin go vet ./internal/launcher/... ./internal/release/... ./cmd/fartex/...' >"$out/crossvet.log" 2>&1; then
    note PASS "go vet for windows and darwin (compiles; not run there)"
else
    note FAIL "go vet for windows and darwin" "see $out/crossvet.log"
fi

# ---------------------------------------------------------------- 2. shellcheck
echo "== 2. shellcheck"
if docker run --rm -v "$repo_d:/mnt:ro" koalaman/shellcheck:stable -x -S warning \
    /mnt/scripts/install.sh /mnt/scripts/release/build.sh /mnt/scripts/release/sign.sh \
    /mnt/scripts/release/packages.sh /mnt/scripts/test/m1e/lane-lib.sh /mnt/scripts/test/m1e/lane-cases.sh \
    /mnt/scripts/test/m1e/run-lane.sh /mnt/scripts/test/m1e/lane-entry.sh /mnt/scripts/test/m1e/lane-deps.sh /mnt/scripts/test/m1e/nft-shim.sh /mnt/scripts/test/m1e-exit.sh >"$out/shellcheck.log" 2>&1; then
    note PASS "shellcheck (warnings and above) of the bootstrap and the release and test scripts"
else
    note FAIL "shellcheck" "see $out/shellcheck.log"
fi

# ---------------------------------------------------------------- 3. releases
echo "== 3. releases"
export FARTEX_REGISTRY=127.0.0.1:5000/fartex SOURCE_DATE_EPOCH=0
build() { # version dir
    RELEASE_TEST_BINARY=1 bash "$repo/scripts/release/build.sh" "$1" "$2" >"$out/build-$(basename "$2").log" 2>&1
}
r1=$out/rel1 r2=$out/rel2 r3=$out/rel3
if [ "$reuse" = 0 ] || [ ! -f "$r1/SHA256SUMS" ]; then
    rm -rf "$r1" "$r1-test" "$r2" "$r2-test" "$r3" "$r3-test"
    build 0.1.0 "$r1" && build 0.2.0 "$r2" &&
        bash "$here/m1e/make-bad-release.sh" "$r2" "$r3" "$r3-test" 0.3.0 >"$out/build-rel3.log" 2>&1
fi
if [ -f "$r1/SHA256SUMS" ] && [ -f "$r2/SHA256SUMS" ] && [ -f "$r3/SHA256SUMS" ]; then
    (cd "$r1" && sha256sum -c SHA256SUMS >"$out/sums1.log" 2>&1) && note PASS "release 0.1.0 checksums verify" || note FAIL "release 0.1.0 checksums" "see $out/sums1.log"
else
    note FAIL "releases 0.1.0, 0.2.0 and the unhealthy 0.3.0 were not built" "see $out/build-*.log"
fi
if [ "$skip_repro" = 1 ]; then
    note "NOT RUN" "reproducible build (the same release built twice gives the same SHA256SUMS)" "--skip-repro"
else
    rm -rf "$out/repro"
    if RELEASE_TEST_BINARY=0 bash "$repo/scripts/release/build.sh" 0.1.0 "$out/repro" >"$out/build-repro.log" 2>&1 &&
        diff -q "$r1/SHA256SUMS" "$out/repro/SHA256SUMS" >/dev/null; then
        note PASS "the same release built twice gives the same SHA256SUMS ($(wc -l <"$r1/SHA256SUMS") lines)"
    else
        note FAIL "reproducible build" "see $out/build-repro.log"
    fi
fi

# ---------------------------------------------------------------- 4. lanes
echo "== 4. lanes: $lanes"
run_lane() {
    local lane=$1 distro runtime cases=""
    case " $kill_lanes " in *" $lane "*) ;; *) cases=$cases_without_kill ;; esac
    distro=${lane%%-*}
    runtime=${lane#*-}
    M1E_REL=$r1 M1E_REL_TEST=$r1-test M1E_REL2=$r2 M1E_REL3=$r3 \
        bash "$here/m1e/run-lane.sh" "$distro" "$runtime" $cases >"$out/lane-$lane.log" 2>&1
    echo $? >"$out/lane-$lane.rc"
}
running=0
for lane in $lanes; do
    rm -f "$out/lane-$lane.rc"
    run_lane "$lane" &
    running=$((running + 1))
    if [ "$running" -ge "$jobs" ]; then wait -n; running=$((running - 1)); fi
done
wait
for lane in $lanes; do
    summary=$(grep -E '^==== ' "$out/lane-$lane.log" | tail -1)
    findings=$(grep -E '^FINDING ' "$out/lane-$lane.log" | sed 's/^FINDING [^:]*: //' | head -5)
    if [ -z "$summary" ]; then
        note FAIL "lane $lane did not finish" "see $out/lane-$lane.log"
        continue
    fi
    if [ "$(cat "$out/lane-$lane.rc" 2>/dev/null)" = 0 ]; then
        note PASS "lane $lane: ${summary#==== }"
    else
        note FAIL "lane $lane: ${summary#==== }" "see $out/lane-$lane.log"
    fi
    while IFS= read -r line; do [ -n "$line" ] && note FINDING "lane $lane: $line"; done <<<"$findings"
done

# ---------------------------------------------------------------- 5. not run
echo "== 5. items that cannot run on this machine"
note "NOT RUN" "macOS: no Mac is available (launcher built for darwin/amd64 and arm64, never run)"
note "NOT RUN" "Windows 11 clean machine: install, WSL2 path and PowerShell 5.1 bootstrap need machine changes this test must not make"
note "NOT RUN" "arm64 images and arm64 offline bundle: not built (detect needs an arm64 Chainsaw), no arm64 emulation here"
note "NOT RUN" "release signature: the minisign key is the owner's and is kept offline; scripts/release/sign.sh is the hook"
note "NOT RUN" "Docker Desktop, Rancher Desktop, Colima: not installed by Fartex and not available here"

# ---------------------------------------------------------------- verdict
fail=0 notrun=0 findings=0
for r in "${results[@]}"; do
    case ${r%%|*} in FAIL) fail=$((fail + 1)) ;; "NOT RUN") notrun=$((notrun + 1)) ;; FINDING) findings=$((findings + 1)) ;; esac
done
{
    echo
    echo "M1e exit test: $((${#results[@]} - fail - notrun - findings)) passed, $fail failed, $findings open findings, $notrun not run"
    if [ "$fail" -gt 0 ]; then
        echo "VERDICT: FAIL"
    elif [ "$notrun" -gt 0 ] || [ "$findings" -gt 0 ]; then
        echo "VERDICT: NOT PASS. Everything that ran passed, but $findings finding(s) are open and $notrun item(s) could not run (all listed above)."
    else
        echo "VERDICT: PASS"
    fi
} | tee "$out/exit-report.txt"
[ "$fail" = 0 ] && [ "$notrun" = 0 ] && [ "$findings" = 0 ]
