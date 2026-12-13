#!/bin/sh
# Image build step: add a non-root user and one downloader variant.
# Variants: plain (no curl, no GNU wget), curl, wget (GNU wget, no curl).
set -eu
variant=$1
# shellcheck source=/dev/null
. /etc/os-release
case "$ID" in
    debian|ubuntu)
        export DEBIAN_FRONTEND=noninteractive
        apt-get update -qq
        case "$variant" in
            curl) apt-get install -y -qq --no-install-recommends curl ca-certificates ;;
            wget) apt-get install -y -qq --no-install-recommends wget ca-certificates ;;
        esac
        rm -rf /var/lib/apt/lists/*
        useradd -m -u 1500 tester ;;
    alpine)
        case "$variant" in
            curl) apk add --no-cache curl ca-certificates ;;
            wget) apk add --no-cache wget ca-certificates ;;
        esac
        adduser -D -u 1500 tester ;;
    fedora)
        case "$variant" in
            curl) dnf install -y curl ;;
            wget) dnf install -y wget ;;
        esac
        # The Fedora image ships curl. The plain and wget variants must not have it.
        if [ "$variant" != curl ]; then for p in curl curl-minimal; do rpm -q "$p" >/dev/null 2>&1 && rpm -e --nodeps "$p"; done; if command -v curl >/dev/null; then exit 1; fi; fi
        dnf clean all
        useradd -m -u 1500 tester ;;
    *) echo "unsupported base $ID" >&2; exit 1 ;;
esac
