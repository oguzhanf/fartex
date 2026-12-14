#!/bin/sh
# Qualify the dispatcher against OpenSSH. Pass a disposable fxm2b dbtest image
# as the only argument to also run the Go connector against the same daemon.
set -eu

dbtest_image=${1-}
[ "$#" -le 1 ] || exit 2
case "$dbtest_image" in
    *[!a-zA-Z0-9_.:-]*|*:*:*|*:) printf 'Expected a local fxm2b dbtest image\n' >&2; exit 2 ;;
    fxm2b*|'') ;;
    *) printf 'Expected a local fxm2b dbtest image\n' >&2; exit 2 ;;
esac

case "$(uname -s)" in
    MINGW*|MSYS*)
        export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
        here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -W) ;;
    *) here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P) ;;
esac

prefix=fxm2b-ssh-$$
image=${FXM2B_SSH_IMAGE:-$prefix-image}
case "$image" in
    *[!a-zA-Z0-9_.:-]*|*:*:*|*:) printf 'Expected a local fxm2b SSH image\n' >&2; exit 2 ;;
    fxm2b*) ;;
    *) printf 'Expected a local fxm2b SSH image\n' >&2; exit 2 ;;
esac
network=$prefix-net
target=$prefix-target
client=$prefix-client
dbtest=$prefix-dbtest
made_image='' made_network='' made_target='' made_client='' made_dbtest=''

cleanup() {
    result=$?
    trap - EXIT
    if [ -n "$made_dbtest" ]; then docker rm -f "$dbtest" >/dev/null || result=1; fi
    if [ -n "$made_client" ]; then docker rm -f "$client" >/dev/null || result=1; fi
    if [ -n "$made_target" ]; then docker rm -f "$target" >/dev/null || result=1; fi
    if [ -n "$made_network" ]; then docker network rm "$network" >/dev/null || result=1; fi
    if [ -n "$made_image" ]; then docker image rm "$image" >/dev/null || result=1; fi
    exit "$result"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# Use the engine's built-in builder even if BUILDX_BUILDER is set by the caller.
if [ -z "${FXM2B_SSH_IMAGE:-}" ]; then
    DOCKER_BUILDKIT=0 BUILDX_BUILDER='' docker build --platform linux/amd64 -t "$image" "$here"
    made_image=1
fi
docker network create --internal "$network" >/dev/null
made_network=1
docker create --memory 2g --cpus 2 --pull=never --name "$target" --network "$network" "$image" sleep 900 >/dev/null
made_target=1
docker start "$target" >/dev/null
docker create --memory 2g --cpus 2 --pull=never --name "$client" --network "$network" "$image" sleep 900 >/dev/null
made_client=1
docker start "$client" >/dev/null

key_dir=/run/fxm2s-ssh
docker exec "$client" ssh-keygen -q -t ed25519 -N '' -C fxm2s-synthetic-client -f "$key_dir/client-key"
docker exec "$target" ssh-keygen -q -t ed25519 -N '' -C fxm2s-synthetic-host -f "$key_dir/host-key"
client_public=$(docker exec "$client" cat "$key_dir/client-key.pub")
printf 'restrict %s\n' "$client_public" | docker exec -i "$target" sh -c "umask 022; cat > '$key_dir/authorized_keys'"
host_public=$(docker exec "$target" cat "$key_dir/host-key.pub")
printf '%s %s\n' "$target" "$host_public" | docker exec -i "$client" sh -c "cat > '$key_dir/pin'"
docker exec "$client" ssh -V

start_sshd() {
    docker exec "$target" /usr/sbin/sshd -t -f /etc/ssh/fartex-test.conf
    docker exec "$target" /usr/sbin/sshd -E "$key_dir/sshd.log" -f /etc/ssh/fartex-test.conf
}
start_sshd

ssh_client() {
    docker exec -i "$client" timeout 8 ssh -F /dev/null -o BatchMode=yes \
        -o ConnectTimeout=3 -o StrictHostKeyChecking=yes -o UpdateHostKeys=no \
        -o "UserKnownHostsFile=$key_dir/pin" -o GlobalKnownHostsFile=/dev/null \
        -o IdentitiesOnly=yes -o IdentityAgent=none -i "$key_dir/client-key" "$@"
}

checks=0
pass() {
    checks=$((checks + 1))
    printf 'PASS %s\n' "$1"
}
fail() {
    printf 'FAIL %s\n' "$1" >&2
    exit 1
}

start=1767225600000000
end=1767229200000000
sample=1767227400000000
units=sshd.service,systemd-logind.service
destination=collector@$target

request() { printf '%s\n%s\n%s\n.' "$1" "$2" "$3"; }

# The sentinel preserves the native bytes' trailing LFs in command substitution.
expect_response() {
    label=$1 input=$2 operation=$3 status=$4 clock=$5 earliest=$6
    expected=$(cat; printf '.')
    bytes=$(printf '%s' "${expected%.}" | wc -c)
    frame=$(printf 'FARTEX-SSH-1 %s %d %s %s\n%s' "$status" "$((bytes + 0))" "$clock" "$earliest" "$expected")
    actual=$(printf '%s' "$input" | ssh_client -T "$destination" "$operation" && printf '.') || fail "$label (read failed)"
    [ "$actual" = "$frame" ] || fail "$label (frame or native bytes changed)"
    pass "$label"
}

expect_denied() {
    label=$1 want_code=$2 reason=$3
    shift 3
    code=0
    diagnostic=$("$@" 2>&1) || code=$?
    [ "$code" = "$want_code" ] || fail "$label (exit $code)"
    case "$diagnostic" in *"$reason"*) pass "$label" ;; *) fail "$label (unexpected diagnostic)" ;; esac
}

with_input() {
    input_data=$1
    shift
    printf '%s' "$input_data" | "$@"
}

expect_response 'fixed logical identity' '' identify ok 0 0 <<'EOF'
linux
brokered:linux-ssh
1
fxm2-linux-fixture-v1
EOF

journal_input=$(request "$start" "$end" "$units")
journal_input=${journal_input%.}
audit_input=$(request "$start" "$end" '')
audit_input=${audit_input%.}
expect_response 'journal preserves native bytes and filters units and UTC endpoints' "$journal_input" journal ok 0 "$start" <<'EOF'
__REALTIME_TIMESTAMP=1767225600000000
_SYSTEMD_UNIT=sshd.service
MESSAGE=fixture journal auth

__REALTIME_TIMESTAMP=1767227400000000
_SYSTEMD_UNIT=systemd-logind.service
MESSAGE=fixture journal login

EOF
expect_response 'audit preserves native bytes and filters classes and UTC endpoints' "$audit_input" audit ok 0 "$start" <<'EOF'
type=USER_AUTH msg=audit(1767225600.000:2): res=success
type=USER_LOGIN msg=audit(1767227400.125:4): res=success
EOF
expect_response 'fixed state fields and sample time' "$audit_input" state ok "$sample" 0 <<'EOF'
process	42	sshd
service	sshd.service	active
EOF

expect_denied 'shell refused' 64 'operation denied' ssh_client -T "$destination" </dev/null
expect_denied 'arbitrary command refused' 64 'operation denied' ssh_client -T "$destination" 'id' </dev/null
expect_denied 'argument to fixed operation refused' 64 'operation denied' ssh_client -T "$destination" 'journal extra' </dev/null
expect_denied 'unrelated user file via SSH refused' 64 'operation denied' \
    ssh_client -T "$destination" 'cat /var/lib/unrelated-ssh/private' </dev/null
expect_denied 'unrelated user file by restricted UID refused at the filesystem' 1 'Permission denied' \
    docker exec --user collector "$target" cat /var/lib/unrelated-ssh/private
expect_denied 'unrelated account refused' 255 'Permission denied (publickey)' ssh_client -T "unrelated@$target" identify </dev/null
expect_denied 'PTY refused' 255 'PTY allocation request failed' ssh_client -tt "$destination" identify </dev/null
expect_denied 'SFTP subsystem refused' 255 'subsystem request failed' ssh_client -T -s "$destination" sftp </dev/null
expect_denied 'direct TCP forwarding refused' 255 'administratively prohibited' \
    ssh_client -T -W 127.0.0.1:22 "$destination" </dev/null
expect_denied 'remote TCP forwarding refused' 255 'remote port forwarding failed' \
    ssh_client -T -o ExitOnForwardFailure=yes -N -R 0:127.0.0.1:22 "$destination" </dev/null
effective=$(docker exec "$target" /usr/sbin/sshd -T -f /etc/ssh/fartex-test.conf)
for setting in 'disableforwarding yes' 'allowagentforwarding no' 'x11forwarding no' \
    'allowstreamlocalforwarding no' 'permittunnel no'; do
    printf '%s\n' "$effective" | LC_ALL=C awk -v setting="$setting" '
        tolower($0) == setting { found = 1 }
        END { exit !found }
    ' || fail "effective sshd setting $setting"
done
pass 'effective daemon settings disable agent, X11, streamlocal and tunnel forwarding'

injected=$(request "$start" "$end" 'sshd.service; id')
expect_denied 'injected unit refused' 64 'operation denied' \
    with_input "${injected%.}" ssh_client -T "$destination" journal
too_long=$(request "$start" "$((start + 86400000001))" "$units")
expect_denied 'overlong UTC window refused' 64 'operation denied' \
    with_input "${too_long%.}" ssh_client -T "$destination" journal
expect_denied 'incomplete parameter frame refused' 64 'operation denied' \
    with_input "${journal_input%?}" ssh_client -T "$destination" journal
expect_denied 'identity parameters refused' 64 'operation denied' with_input unexpected ssh_client -T "$destination" identify

retained_input=$(request "$((start - 1000000))" "$((start + 1000000))" '')
expect_response 'short retention reports a distinct gap and preserves available bytes' "${retained_input%.}" audit retention 0 "$start" <<'EOF'
type=USER_AUTH msg=audit(1767225600.000:2): res=success
EOF
truncated_input=$(request "$sample" "$((end + 1000000))" "$units")
expect_response 'journal overlap reports truncation and excludes the export end' "${truncated_input%.}" journal truncated 0 "$start" <<'EOF'
__REALTIME_TIMESTAMP=1767227400000000
_SYSTEMD_UNIT=systemd-logind.service
MESSAGE=fixture journal login

EOF
post_export_input=$(request "$end" "$((end + 1000000))" '')
expect_response 'audit at and after the export end is unavailable' "${post_export_input%.}" audit unavailable 0 0 </dev/null
docker exec "$target" mv /var/lib/fartex-ssh/journal.export /var/lib/fartex-ssh/journal.missing
expect_response 'missing journal reports a distinct gap' "$journal_input" journal missing-journal 0 0 </dev/null
docker exec "$target" mv /var/lib/fartex-ssh/journal.missing /var/lib/fartex-ssh/journal.export
docker exec "$target" mv /var/lib/fartex-ssh/audit.log /var/lib/fartex-ssh/audit.missing
expect_response 'missing audit reports a distinct gap' "$audit_input" audit missing-audit 0 0 </dev/null
docker exec "$target" mv /var/lib/fartex-ssh/audit.missing /var/lib/fartex-ssh/audit.log
docker exec "$target" chmod 0600 /var/lib/fartex-ssh/audit.log
expect_response 'permission denial reports a distinct gap' "$audit_input" audit denied 0 0 </dev/null
docker exec "$target" chmod 0640 /var/lib/fartex-ssh/audit.log
docker exec "$target" chmod 0740 /var/lib/fartex-ssh
expect_response 'directory traversal denial reports a permission gap' "$journal_input" journal denied 0 0 </dev/null
docker exec "$target" chmod 0750 /var/lib/fartex-ssh

if [ -n "$dbtest_image" ]; then
    set --
    if [ "$dbtest_image" = fxm2b-go:dev ] && [ "${FXM2_PRELOADED:-}" = 1 ]; then
        set -- -v /src:/src:ro -v /go:/go:ro -v /tmp/fxm2-go-cache:/root/.cache/go-build -w /src
    fi
    docker create --memory 2g --cpus 2 --pull=never "$@" -e GOMAXPROCS=2 -e GOGC=50 \
        -e GOPROXY=off -e GOTOOLCHAIN=local -e CGO_ENABLED=0 --name "$dbtest" --network "$network" "$dbtest_image" sleep 900 >/dev/null
    made_dbtest=1
    docker start "$dbtest" >/dev/null
    docker exec "$client" cat "$key_dir/client-key" | docker exec -i "$dbtest" sh -ec 'umask 077; cat > /tmp/fxm2s-ssh-key; test -s /tmp/fxm2s-ssh-key'
    fingerprint=$(docker exec "$target" ssh-keygen -l -E sha256 -f "$key_dir/host-key.pub")
    fingerprint=$(printf '%s\n' "$fingerprint" | awk '{print $2}')
    go_result=$(docker exec -e "FXM2S_SSH_TEST_ADDR=$target:22" -e FXM2S_SSH_TEST_KEY=/tmp/fxm2s-ssh-key \
        -e "FXM2S_SSH_TEST_PIN=$fingerprint" -e FXM2S_SSH_TEST_USER=collector \
        "$dbtest" go test -p 1 ./internal/collector/brokered/ssh -v -run '^TestOpenSSHFixture$' -count=1) || {
        printf '%s\n' "$go_result" >&2
        fail 'Go connector against OpenSSH'
    }
    printf '%s\n' "$go_result"
    newline='
'
    case "$newline$go_result" in
        *"${newline}--- PASS: TestOpenSSHFixture ("*) ;;
        *) fail 'Go connector integration did not run' ;;
    esac
    pass 'Go connector against OpenSSH'
fi

docker exec "$target" ssh-keygen -q -t ed25519 -N '' -C fxm2s-synthetic-rotated -f "$key_dir/changed-key"
# Keep the client pin while replacing the key served at the same address.
docker exec "$target" sh -ec 'kill "$(cat /run/fxm2s-ssh/sshd.pid)"'
docker exec "$target" mv "$key_dir/changed-key" "$key_dir/host-key"
docker exec "$target" mv "$key_dir/changed-key.pub" "$key_dir/host-key.pub"
start_sshd
changed_code=0
changed_debug=$(ssh_client -vv -T "$destination" identify </dev/null 2>&1) || changed_code=$?
[ "$changed_code" -eq 255 ] || fail 'changed host key (unexpected exit)'
case "$changed_debug" in *'Host key verification failed'*) ;; *) fail 'changed host key (wrong failure)' ;; esac
case "$changed_debug" in
    *'Offering public key'*|*'Authentications that can continue'*) fail 'changed host key (client authenticated before verification)' ;;
esac
pass 'changed host key refused before client authentication'

printf '%s SSH checks passed\n' "$checks"
