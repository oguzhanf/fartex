#!/bin/sh
# Inside the qualification test stage with a disposable fixture database.
# Browser rendering requires its own runner.
set -eu
cd /src
: "${FARTEX_TEST_DB_URL:?A disposable fixture database is required for API observations}"
# shellcheck source=scripts/test/m9/require-pass.sh
. ./scripts/test/m9/require-pass.sh
name=TestM9HostileInputStaysInertAcrossStages
for pkg in ./internal/qualification/m9 ./internal/api; do
    require_pass "$name" go test -p 1 -count=1 -v -run "^$name$" "$pkg"
done
