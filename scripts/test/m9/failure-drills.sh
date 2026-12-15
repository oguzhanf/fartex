#!/bin/sh
# Zero arguments validate the contract only. One drill consumes a fresh M1e lane.
set -eu
umask 077
refuse() { printf '%s\n' 'M9 requires one known drill in a fresh disconnected private lane' >&2; exit 2; }
if [ "$#" = 0 ]; then
    [ "$(ls /sys/class/net)" = lo ] && [ ! -e /var/run/docker.sock ] &&
        [ ! -e /run/docker.sock ] || refuse
    cd /src/internal/qualification/m9
    unset FXM9_DRILL_RECEIPTS
    export FXM9_DRILL_MANIFEST=/src/scripts/test/m9/fixtures/drills.json
    printf '%s\n' 'M9 contract validation only. No infrastructure drills or release verdict.'
    name=TestM9FailureDrillsRequireIndependentRecoveryProof
    [ "$(/tests/fixtures -test.list="^$name$")" = "$name" ] || exit 1
    # shellcheck source=scripts/test/m9/require-pass.sh
    . /tests/require-pass.sh
    require_pass "$name" /tests/fixtures -test.v -test.run="^$name$"
    exit 0
fi
[ "$#" = 1 ] || refuse
case "$1" in
    database-loss|full-disk|model-outage|engine-restart|interrupted-update|lost-approval-key|expired-credentials|hostile-input) ;;
    *) refuse ;;
esac
[ -f /.dockerenv ] && [ -f /usr/local/share/fartex-m1e-test-lane ] &&
    [ -f /etc/debian_version ] && [ "$(uname -m)" = x86_64 ] &&
    [ -z "${DOCKER_HOST:-}${DOCKER_CONFIG:-}${DOCKER_CONTEXT:-}" ] &&
    [ ! -e /fxhome ] && [ ! -L /fxhome ] && [ ! -e /sys/class/net/eth0 ] || refuse
driver=/src/scripts/test/m9/drill_driver.py
# The driver validates the actual daemon peer before running any CLI.
set -- python3 -IB "$driver" "$1"
if [ ! -S /var/run/docker.sock ]; then
    [ ! -e /var/run/docker.sock ] && [ ! -e /run/docker.sock ] &&
        [ "$(ls /sys/class/net)" = lo ] && [ "$(cat /proc/self/cgroup)" = '0::/' ] || refuse
    set -- sh /usr/local/sbin/lane-entry.sh "$@"
fi
exec env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/root \
    RUNTIME_CLI=docker FARTEX_HOME=/fxhome GOMAXPROCS=2 GOGC=50 "$@"
