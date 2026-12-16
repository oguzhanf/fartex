#!/usr/bin/env bash
# In the isolated, offline Go builder, from the staged repository root.
# Failure leaves the unsigned diagnostics in OUT. Never use them for installation.
set -euo pipefail
if (( $# < 1 || $# > 2 )) || [[ ${2:---synthetic} != --synthetic ]]; then
    echo 'usage: bash scripts/release/provenance.sh OUT [--synthetic]' >&2
    exit 2
fi
export GOTOOLCHAIN=local GOPROXY=off GOWORK=off
exec go run -mod=readonly -buildvcs=false scripts/release/provenance.go "$@"
