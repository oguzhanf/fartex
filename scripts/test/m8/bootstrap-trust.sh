#!/bin/sh
# Offline controller only. Never run an installer or mount an engine socket.
set -eu
[ "${1-}" = fixture ] && [ "$#" = 1 ] || exit 2
strict_release_verified() {
    go test -v -p 1 -count=1 ./internal/release -run '^TestM8TrustRejectsMissingOrChangedRelease$'
}
strict_release_no_writes() {
    go test -v -p 1 -count=1 ./internal/release -run '^TestM8TrustRejectsWrongRootAndReplay$'
}
strict_release_verified
strict_release_no_writes
