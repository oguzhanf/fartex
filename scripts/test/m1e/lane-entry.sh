#!/bin/sh
# Starts the container engine inside the lane and waits until it answers.
# Then it runs the command it was given (the driver gives "sleep infinity").
set -eu
mkdir -p /var/log/lane

# cgroup v2: the engine needs the root cgroup of the container to hold no process
# and to pass its controllers on. This is what the docker:dind image does too.
if [ -f /sys/fs/cgroup/cgroup.controllers ]; then
    mkdir -p /sys/fs/cgroup/init
    xargs -rn1 < /sys/fs/cgroup/cgroup.procs > /sys/fs/cgroup/init/cgroup.procs 2>/dev/null || true
    sed -e 's/ / +/g' -e 's/^/+/' < /sys/fs/cgroup/cgroup.controllers > /sys/fs/cgroup/cgroup.subtree_control 2>/dev/null || true
fi

# The engine is the one the lane was started for. A Compose package can pull the other engine in as well.
if [ "${RUNTIME_CLI:-docker}" = docker ] && command -v dockerd >/dev/null 2>&1; then
    (dockerd --host=unix:///var/run/docker.sock > /var/log/lane/dockerd.log 2>&1 &)
    i=0
    until docker info >/dev/null 2>&1; do
        i=$((i + 1))
        [ "$i" -lt 60 ] || { echo "dockerd did not start" >&2; tail -20 /var/log/lane/dockerd.log >&2; exit 1; }
        sleep 1
    done
elif [ "${RUNTIME_CLI:-}" = podman ] && command -v podman >/dev/null 2>&1; then
    # Some kernels lack the nft_fib module that netavark uses.
    # Install the fallback only in the disposable test image and after
    # checking whether the kernel supports the rule netavark needs.
    if [ -f /.dockerenv ] && [ -f /usr/local/share/fartex-m1e-test-lane ] && command -v nft >/dev/null 2>&1; then
        if printf 'table inet fxprobe { chain c { type nat hook prerouting priority -100; fib daddr type local accept } }' | nft -f - >/dev/null 2>&1; then
            nft delete table inet fxprobe >/dev/null 2>&1
        else
            install -m 0755 /usr/local/share/nft-shim.sh /usr/local/sbin/nft
            echo "lane: nft_fib is missing in this kernel, so the nft shim is installed"
        fi
    fi
    mkdir -p /run/podman
    # The test registry in the lane speaks plain HTTP on loopback. Some Podman packages (Debian) do not
    # treat that as insecure by themselves. This is a setting of the test lane only.
    mkdir -p /etc/containers/registries.conf.d
    printf '[[registry]]\nlocation = "127.0.0.1:5000"\ninsecure = true\n' > /etc/containers/registries.conf.d/050-fxix-local.conf
    (podman system service --time=0 unix:///run/podman/podman.sock > /var/log/lane/podman.log 2>&1 &)
    sleep 2
fi
echo "lane ready"
exec "$@"
