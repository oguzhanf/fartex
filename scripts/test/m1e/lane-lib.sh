#!/bin/bash
# Helpers that run INSIDE a lane (a privileged container with an engine in it).
# The outer lane is isolated from the host engine. Every test helper running
# inside it uses the lane's own engine, network namespace and registry.
# shellcheck disable=SC2034

REL=${REL:-/rel}
FARTEX=${FARTEX:-$REL/fartex-linux-amd64}
FXHOME=${FXHOME:-/fxhome}
export FARTEX_HOME=$FXHOME
RUNTIME_CLI=${RUNTIME_CLI:-docker}
rt() { "$RUNTIME_CLI" "$@"; }
REGISTRY_ROOT=/var/lib/fxie-registry

# Start the registry on 5001 and a plain TCP forwarder on 5000. The tests cut
# the forwarder to simulate a registry that dies in the middle of a pull.
start_registry() {
    mkdir -p "$REGISTRY_ROOT" /etc/fxie
    cat > /etc/fxie/registry.yml <<YML
version: 0.1
storage:
  filesystem:
    rootdirectory: $REGISTRY_ROOT
  delete:
    enabled: true
http:
  addr: 127.0.0.1:5001
log:
  level: warn
YML
    pgrep -f 'registry serve' >/dev/null || (registry serve /etc/fxie/registry.yml > /var/log/lane/registry.log 2>&1 &)
    start_forwarder
    local i=0
    until curl -sf http://127.0.0.1:5001/v2/ >/dev/null; do
        i=$((i + 1)); [ "$i" -lt 20 ] || { echo "registry did not start" >&2; return 1; }
        sleep 0.5
    done
}

start_forwarder() {
    pgrep -f 'TCP-LISTEN:5000' >/dev/null && return 0
    (socat TCP-LISTEN:5000,bind=127.0.0.1,reuseaddr,fork TCP:127.0.0.1:5001 > /dev/null 2>&1 &)
    sleep 0.5
}

stop_forwarder() { pkill -f 'TCP-LISTEN:5000' || true; }

# Engine port listings work even when rootful Podman uses NAT without a local
# listening socket. Cross-check any actual listeners as well.
portal_bindings() {
    local engine=$1 port=$2 api ids id ports listeners seen=''
    local project=com.docker.compose.project=fartex service=com.docker.compose.service=api
    api=$("$engine" ps -q --filter "label=$project" --filter "label=$service") || return 1
    [ -n "$api" ] || { echo 'the API container is missing'; return 1; }
    ids=$("$engine" ps -q --filter "label=$project") || return 1
    for id in $ids; do
        ports=$("$engine" port "$id") || return 1
        if [ "$id" = "$api" ]; then
            seen=yes
            case "$(LC_ALL=C sort <<<"$ports")" in
                "$port/tcp -> 127.0.0.1:$port"|"$port/tcp -> 127.0.0.1:$port"$'\n'"$port/tcp -> [::1]:$port") ;;
                *) printf 'unexpected API port mappings:\n%s\n' "$ports"; return 1 ;;
            esac
        elif [ -n "$ports" ]; then
            printf 'unexpected mappings for %s:\n%s\n' "$id" "$ports"
            return 1
        fi
    done
    [ -n "$seen" ] || { echo 'the API container is missing from the project'; return 1; }
    listeners=$(ss -H -ltn "sport = :$port") || return 1
    printf '%s\n' "$listeners" | awk -v port="$port" '
        NF && $4 != "127.0.0.1:" port && $4 != "[::1]:" port { print; failed=1 }
        END { exit failed }
    '
}

peer_tcp() {
    LC_ALL=C ip netns exec "$1" timeout 3 bash -c 'exec 3<>"/dev/tcp/$1/$2"' bash "$2" "$3"
}

# Give the lane and a peer their own dual-stack subnet. Probe the actual eth0
# addresses too when present. Separate TCP listeners prove the peer can reach
# each destination over the same path before testing the portal port.
portal_peer() (
    local port=$1 peer=fxix-portal-peer host_if=fxix-peer-host peer_if=fxix-peer-veth
    local host4=198.18.64.1 host6=fd42:6678:6978::1
    local addr control response status ctl4='' ctl6='' host_added='' try eth4_info eth6_info
    local -a eth4 eth6
    eth4_info=$(ip -4 -o addr show dev eth0 scope global) || return 1
    eth6_info=$(ip -6 -o addr show dev eth0 scope global) || return 1
    mapfile -t eth4 < <(awk 'NF {sub(/\/.*/, "", $4); print $4}' <<<"$eth4_info")
    mapfile -t eth6 < <(awk 'NF {sub(/\/.*/, "", $4); print $4}' <<<"$eth6_info")
    [ "${#eth4[@]}" -gt 0 ] || { echo 'the lane has no non-loopback IPv4 address on eth0'; return 1; }
    clean_peer() {
        [ -z "$ctl4" ] || kill "$ctl4" 2>/dev/null || true
        [ -z "$ctl6" ] || kill "$ctl6" 2>/dev/null || true
        [ -z "$host_added" ] || ip link del "$host_if" 2>/dev/null || true
        ip netns del "$peer"
    }
    ip netns add "$peer" || return 1
    trap clean_peer EXIT
    ip link add "$host_if" type veth peer name "$peer_if" netns "$peer" || return 1
    host_added=yes
    ip addr add "$host4/30" dev "$host_if" || return 1
    ip -6 addr add "$host6/64" dev "$host_if" nodad || return 1
    ip link set "$host_if" up || return 1
    ip -n "$peer" addr add 198.18.64.2/30 dev "$peer_if" || return 1
    ip -n "$peer" -6 addr add fd42:6678:6978::2/64 dev "$peer_if" nodad || return 1
    ip -n "$peer" link set "$peer_if" up || return 1
    for addr in "${eth4[@]}"; do ip -n "$peer" route add "$addr/32" via "$host4" || return 1; done
    for addr in "${eth6[@]}"; do ip -n "$peer" -6 route add "$addr/128" via "$host6" || return 1; done
    socat TCP4-LISTEN:17781,reuseaddr,fork EXEC:/bin/true & ctl4=$!
    socat TCP6-LISTEN:17782,reuseaddr,fork EXEC:/bin/true & ctl6=$!
    for addr in "$host4" "${eth4[@]}" "$host6" "${eth6[@]}"; do
        case "$addr" in *:*) control=17782 ;; *) control=17781 ;; esac
        for try in 1 2 3; do
            response=$(peer_tcp "$peer" "$addr" "$control" 2>&1) && break
            [ "$try" -lt 3 ] || { echo "control connection to [$addr]:$control failed: $response"; return 1; }
            sleep 0.1
        done
        if response=$(peer_tcp "$peer" "$addr" "$port" 2>&1); then
            echo "a peer successfully opened TCP to [$addr]:$port"
            return 1
        else
            status=$?
        fi
        if [ "$status" -ne 124 ] && { [ "$status" -ne 1 ] || [[ "$response" != *'Connection refused'* ]]; }; then
            echo "unexpected TCP probe result for [$addr]:$port ($status): $response"
            return 1
        fi
    done
)

# Push one OCI image archive into the registry byte for byte, so that the
# manifest digest in the registry equals the digest the launcher has compiled in.
# usage: push_oci ARCHIVE REPOSITORY TAG
push_oci() {
    local archive=$1 repo=$2 tag=$3 dir
    dir=$(mktemp -d)
    tar -xf "$archive" -C "$dir"
    local manifest_digest
    manifest_digest=$(jq -r '.manifests[0].digest' "$dir/index.json")
    local blob
    for blob in "$dir"/blobs/sha256/*; do
        [ "$(basename "$blob")" = "${manifest_digest#sha256:}" ] && continue
        push_blob "$repo" "$blob" || { rm -rf "$dir"; return 1; }
    done
    local mfile="$dir/blobs/sha256/${manifest_digest#sha256:}"
    local mtype
    mtype=$(jq -r '.mediaType' "$mfile")
    curl -sf -X PUT -H "Content-Type: $mtype" --data-binary "@$mfile" "http://127.0.0.1:5001/v2/$repo/manifests/$tag" >/dev/null || { rm -rf "$dir"; return 1; }
    rm -rf "$dir"
}

push_blob() {
    local repo=$1 file=$2 digest location
    digest="sha256:$(basename "$file")"
    location=$(curl -sf -i -X POST "http://127.0.0.1:5001/v2/$repo/blobs/uploads/" | tr -d '\r' | sed -n 's/^[Ll]ocation: //p')
    case "$location" in http*) ;; *) location="http://127.0.0.1:5001$location" ;; esac
    curl -sf -X PUT --data-binary "@$file" -H "Content-Type: application/octet-stream" "${location}&digest=$digest" >/dev/null
}

# Older kits predate connectors. Honor a declared image even if its archive
# is absent so pushing an incomplete release fails.
release_has_connectors() {
    [ -f "$1/images/fartex-connectors.tar" ] ||
        { [ -f "$1/release.json" ] && jq -e '.images.connectors != null' "$1/release.json" >/dev/null; }
}
release_services() {
    echo 'api collector detect gateway agents'
    if release_has_connectors "$1"; then echo connectors; fi
}

# Push the base images of each release into the registry as fartex/<name>.
push_release() {
    local dir=${1:-$REL} version=${2:-0.1.0} svc
    for svc in $(release_services "$dir"); do
        push_oci "$dir/images/fartex-$svc.tar" "fartex/fartex-$svc" "$version" || { echo "push of $svc failed" >&2; return 1; }
    done
}

# ---- cleanliness -----------------------------------------------------------

# Offline loads can leave Podman's local tags qualified with Docker Hub.
fartex_image_repo='((localhost/|docker\.io/library/)?fartex-|127\.0\.0\.1:5000/fartex/)'

# Everything Fartex may leave behind on the machine, one finding per line.
residue() {
    local home=${1:-$FXHOME}
    $RUNTIME_CLI ps -a --format '{{.Names}}' 2>/dev/null | grep -E '^(fartex|fxix)' | sed 's/^/container: /'
    $RUNTIME_CLI network ls --format '{{.Name}}' 2>/dev/null | grep -E '^fartex' | sed 's/^/network: /'
    $RUNTIME_CLI volume ls --format '{{.Name}}' 2>/dev/null | grep -E '^fartex' | sed 's/^/volume: /'
    $RUNTIME_CLI images --digests --format '{{.Repository}}:{{.Tag}}@{{.Digest}}' 2>/dev/null | grep -E "^$fartex_image_repo" | sed 's/^/image: /'
    if [ -e "$home" ]; then
        find "$home" -mindepth 1 2>/dev/null | sed 's/^/file: /'
    fi
    ls /tmp/fartex-install-* /tmp/fartex-* 2>/dev/null | sed 's/^/temp: /'
    grep -l 'fartex installer' /root/.profile /root/.bashrc /root/.zshrc 2>/dev/null | sed 's/^/profile: /'
}

# Remove everything a test may have left, so that the next test starts clean.
reset_machine() {
    $RUNTIME_CLI ps -aq --filter label=com.docker.compose.project=fartex 2>/dev/null | xargs -r $RUNTIME_CLI rm -f >/dev/null 2>&1
    $RUNTIME_CLI network ls -q --filter label=com.docker.compose.project=fartex 2>/dev/null | xargs -r $RUNTIME_CLI network rm >/dev/null 2>&1
    $RUNTIME_CLI volume ls -q --filter label=com.docker.compose.project=fartex 2>/dev/null | xargs -r $RUNTIME_CLI volume rm >/dev/null 2>&1
    $RUNTIME_CLI images --format '{{.ID}} {{.Repository}}' 2>/dev/null | grep -E " $fartex_image_repo" | cut -d' ' -f1 | sort -u | xargs -r $RUNTIME_CLI rmi -f >/dev/null 2>&1
    rm -rf "$FXHOME" /tmp/fartex-install-failed-* /tmp/fartex-* 2>/dev/null
    sed -i '/fartex installer/d' /root/.profile /root/.bashrc 2>/dev/null
    unmount_small_home
    return 0
}

# A real small disk: a tmpfs of the given size at $FXHOME.
mount_small_home() {
    mkdir -p "$FXHOME"
    mount -t tmpfs -o "size=$1,mode=0700" tmpfs "$FXHOME"
}
unmount_small_home() { mountpoint -q "$FXHOME" && umount "$FXHOME"; return 0; }

# ---- result bookkeeping ----------------------------------------------------

PASS=0
FAIL=0
FAILED_NAMES=""
LANE_NAME=${LANE_NAME:-lane}

ok() { PASS=$((PASS + 1)); printf 'PASS %s: %s\n' "$LANE_NAME" "$1"; }
safe_detail() { sed -E 's@https?://[^[:space:]]+/login[#?]token=[^[:space:]]+@[sign-in link omitted]@g' <<<"$1"; }
bad() { FAIL=$((FAIL + 1)); FAILED_NAMES="$FAILED_NAMES|$1"; printf 'FAIL %s: %s\n    %s\n' "$LANE_NAME" "$1" "$(safe_detail "${2:-}")"; }
skip() { SKIPPED=$((${SKIPPED:-0} + 1)); printf 'SKIP %s: %s\n' "$LANE_NAME" "$1"; }

# check NAME COMMAND...   runs the command; PASS when it succeeds
check() {
    local name=$1; shift
    local out
    if out=$("$@" 2>&1); then ok "$name"; else bad "$name" "$(printf '%s' "$out" | tail -5)"; fi
}

# expect_clean NAME   passes when the machine has no residue
expect_clean() {
    local name=$1 found
    found=$(residue)
    if [ -z "$found" ]; then ok "$name"; else bad "$name" "$(printf '%s' "$found" | head -8 | tr '\n' ';')"; fi
}

# expect_residue_only NAME PATTERN   passes when the only residue matches PATTERN
expect_residue_only() {
    local name=$1 pattern=$2 found
    found=$(residue | grep -Ev "$pattern" || true)
    if [ -z "$found" ]; then ok "$name"; else bad "$name" "$(printf '%s' "$found" | head -8 | tr '\n' ';')"; fi
}

# secret_values prints every secret of the installation, one per line: the
# database password of secrets.env and the content of the files in secrets/.
secret_values() {
    sed -n 's/^FARTEX_DB_PASSWORD=//p' "$FXHOME/secrets.env" 2>/dev/null
    local f
    for f in "$FXHOME"/secrets/*; do
        [ -f "$f" ] && tr -d '\n' < "$f" && echo
    done
}

# secret_in FILE...: succeeds when any secret appears in any of the files. It
# fails the check when there are no secrets to look for (a vacuous test).
secret_in() {
    local n=0 s
    while IFS= read -r s; do
        [ "${#s}" -ge 16 ] || continue
        n=$((n + 1))
        grep -aqF -- "$s" "$@" 2>/dev/null && return 0
    done < <(secret_values)
    [ "$n" -gt 0 ] || { echo "no secrets were found to look for" >&2; return 2; }
    return 1
}
# finding: a verified gap in the product or the release, not a harness problem. It is not a pass. The
# lane summary counts it and the exit test prints it under the verdict.
finding() { FINDINGS=$((${FINDINGS:-0} + 1)); printf 'FINDING %s: %s\n    %s\n' "$LANE_NAME" "$1" "$(safe_detail "${2:-}")"; }
