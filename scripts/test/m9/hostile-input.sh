#!/bin/sh
# Inside the qualification test stage with a disposable fixture database.
# Browser rendering requires its own runner.
set -eu
cd /src
: "${FARTEX_TEST_DB_URL:?A disposable fixture database is required for API observations}"
exec go test -p 1 -count=1 -v -run '^TestM9HostileInputStaysInertAcrossStages$' ./internal/qualification/m9 ./internal/api
