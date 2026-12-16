#!/bin/sh
set -eu
set +x
if [ "$#" -ne 1 ] || [ "$1" != fixture ] || [ "${FXM7_CASE_REF+x}${FXM7_PORTAL_URL+x}" ]; then
    echo 'M7 refuses live or unknown lanes. Only the sealed synthetic fixture is available.' >&2
    exit 1
fi
exec sh /tests/browser/run.sh --inside
