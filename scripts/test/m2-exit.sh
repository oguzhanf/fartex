#!/bin/sh
set -eu
umask 077
printf '%s\n' 'M2 milestone exit=false'
here=$(CDPATH='' cd -- "$(dirname -- "$0")/m2" && pwd)
refuse() { printf '%s\n' "$1" >&2; exit 2; }
[ "$#" = 2 ] && [ "$1" = --lane ] || refuse 'expected --lane NAME'
case "$2" in
    authorized-live|m2-authorized-live-exit)
        python3 -B "$here/qualify.py" attest || refuse 'owner attestation, S1 isolation and review required'
        refuse 'live execution unavailable in the disposable controller' ;;
    disposable|m2-source-matrix|m2-install-and-upgrade|m2-custody-restore|m2-secret-canaries-and-outages|m2-analyst-walkthrough) ;;
    *) refuse 'unknown lane' ;;
esac
[ -f /.dockerenv ] && [ -f /usr/local/share/fartex-m1e-test-lane ] &&
    [ -f /etc/debian_version ] && [ "$(uname -m)" = x86_64 ] || refuse 'expected private Debian amd64 lane'
case "$(cat /proc/self/cgroup)" in
    0::/) ;;
    0::/init) [ "${FXM2_PRELOADED:-}" = 1 ] && [ -d /sys/fs/cgroup/init ] ||
        refuse 'expected delegated M1e cgroup' ;;
    *) refuse 'unexpected controller cgroup' ;;
esac
[ -z "${DOCKER_HOST:-}${DOCKER_CONTEXT:-}${DOCKER_CONFIG:-}" ] &&
    [ ! -e /fxhome ] && [ ! -e /sys/class/net/eth0 ] ||
    refuse 'fresh isolated lane required, no host socket or external network'
# Only allow a new engine inside this one-shot controller.
export RUNTIME_CLI=docker FARTEX_HOME=/fxhome GOMAXPROCS=2 GOGC=50
if [ "${FXM2_PRELOADED:-}" = 1 ]; then
    [ -S /var/run/docker.sock ] && [ -z "$(ip route show default)" ] &&
        [ -z "$(ip -6 route show default)" ] && [ -s /var/run/docker.pid ] ||
        refuse 'expected isolated M1e engine'
    exec python3 -B "$here/driver.py" "$2"
fi
[ ! -e /var/run/docker.sock ] && [ ! -e /run/docker.sock ] &&
    [ "$(ls /sys/class/net)" = lo ] || refuse 'expected untouched disconnected controller'
exec sh /usr/local/sbin/lane-entry.sh python3 -B "$here/driver.py" "$2"
