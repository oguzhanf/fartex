#!/bin/sh
# Offline controller only. Never run an installer or mount an engine socket.
set -eu
[ "$#" = 1 ] || exit 2
case "$1" in
    fixture|strict-fixture) ;;
    *) exit 2 ;;
esac

# go test can exit zero for skipped tests or an empty selection. Require
# the named parent and the expected number of passing rejection cases.
require_pass() {
    output=$(go test -v -p 1 -count=1 ./internal/release -run "^$1\$${3-}") || {
        printf '%s\n' "$output" >&2
        exit 1
    }
    printf '%s\n' "$output"
    printf '%s\n' "$output" | awk -v test="$1" -v expected="$2" '
        $1 == "---" && $2 == "PASS:" && $3 == test { parent++ }
        $1 == "---" && $2 == "PASS:" && index($3, test "/") == 1 { children++ }
        END { exit !(parent == 1 && children + 0 == expected) }
    ' || { echo "missing required fixture passes for $1 (expected $2 subtests)" >&2; exit 1; }
}

release_test=TestM8TrustRejectsMissingOrChangedRelease
require_pass "$release_test" 8
require_pass TestM8TrustRejectsWrongRootAndReplay 11
if [ "$1" = strict-fixture ]; then
    # The parent verifies the signed fixture before entering its rejection
    # subtests. Run just that parent again after all negatives, uncached.
    require_pass "$release_test" 0 '/^$'
    echo 'Strict synthetic signed verification passed. Owner-signed M1e lane NOT RUN.'
fi
