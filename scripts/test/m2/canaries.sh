#!/bin/sh
# Only synthetic fixture captures. Never echo a path, matching bytes or a secret.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
exec python3 -B "$here/qualify.py" scan "$@"
