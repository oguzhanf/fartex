#!/bin/sh
# Inside the qualification test image only. No decision or result is written.
set -eu
cd /src
exec go test -p 1 -count=1 ./internal/qualification/m9 -run '^TestM9ScoreSeparatesClocksGapsAndSafety$'
