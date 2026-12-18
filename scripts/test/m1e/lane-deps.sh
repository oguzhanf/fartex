#!/bin/sh
# Installs the engine and the tools that a lane needs. Runs at image build.
set -eu
family=$1
runtime=$2
case "$family" in
debian)
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    common="bash ca-certificates minisign curl socat openssh-server openssh-client procps iproute2 iptables kmod xz-utils jq e2fsprogs util-linux sudo busybox python3"
    if [ "$runtime" = docker ]; then
        # shellcheck disable=SC2086
        apt-get install -y -qq --no-install-recommends $common docker.io docker-cli docker-compose
    else
        # shellcheck disable=SC2086
        apt-get install -y -qq --no-install-recommends $common podman catatonit nftables docker-compose fuse-overlayfs uidmap slirp4netns passt netavark aardvark-dns
    fi
    rm -rf /var/lib/apt/lists/*
    ;;
fedora)
    common="bash ca-certificates minisign curl socat openssh-server openssh-clients procps-ng iproute iptables kmod xz jq e2fsprogs util-linux sudo findutils busybox python3"
    if [ "$runtime" = docker ]; then
        # shellcheck disable=SC2086
        dnf -y -q --setopt=timeout=30 --setopt=retries=5 install $common moby-engine docker-compose
    else
        # shellcheck disable=SC2086
        dnf -y -q --setopt=timeout=30 --setopt=retries=5 install $common podman podman-compose docker-compose fuse-overlayfs shadow-utils slirp4netns passt netavark aardvark-dns nftables
    fi
    dnf clean all
    ;;
alpine)
    common="bash ca-certificates minisign curl socat openssh openssh-server procps iproute2 iptables kmod xz jq e2fsprogs util-linux sudo coreutils findutils busybox-extras python3"
    if [ "$runtime" = docker ]; then
        # shellcheck disable=SC2086
        apk add --no-cache $common docker docker-cli-compose
    else
        # shellcheck disable=SC2086
        apk add --no-cache $common podman docker-cli-compose fuse-overlayfs shadow-uidmap slirp4netns passt netavark aardvark-dns nftables
    fi
    ;;
ubuntu)
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    common="bash ca-certificates minisign curl socat openssh-server openssh-client procps iproute2 iptables kmod xz-utils jq e2fsprogs util-linux sudo busybox python3"
    if [ "$runtime" = docker ]; then
        # shellcheck disable=SC2086
        apt-get install -y -qq --no-install-recommends $common docker.io docker-compose-v2
    else
        # shellcheck disable=SC2086
        apt-get install -y -qq --no-install-recommends $common podman catatonit nftables docker-compose-v2 fuse-overlayfs uidmap slirp4netns passt netavark aardvark-dns
        # podman compose looks for docker-compose in PATH; Ubuntu installs it only as a Docker CLI plugin.
        ln -s /usr/libexec/docker/cli-plugins/docker-compose /usr/local/bin/docker-compose
    fi
    rm -rf /var/lib/apt/lists/*
    ;;
*)
    echo "unknown family $family" >&2
    exit 1
    ;;
esac
