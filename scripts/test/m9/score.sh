#!/bin/sh
# Inside the qualification test image only. No decision or result is written.
set -eu
cd /src
# shellcheck source=scripts/test/m9/require-pass.sh
. ./scripts/test/m9/require-pass.sh
name=TestM9ScoreSeparatesClocksGapsAndSafety
require_pass "$name" go test -p 1 -count=1 -v ./internal/qualification/m9 -run "^$name$"
