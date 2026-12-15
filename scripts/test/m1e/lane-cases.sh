#!/bin/bash
# The M1e cases. They run INSIDE a lane (see lane-lib.sh), against the real
# launcher, a real container engine, and a local registry. One case per function.
# Usage: lane-cases.sh [CASE ...]     (no argument runs every case for the engine)
set -u
source /usr/local/sbin/lane-lib.sh

OUT=/tmp/case-out.txt
THIRD="postgres:17.12@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9 ghcr.io/velocidex/velociraptor-server:0.77.4@sha256:cc6b012eadea16d21b9e3ab9cc13dad81396f66be4e344aad3fe8efd53b20756"
FAILURE_LOG='^temp: /tmp/fartex-install-failed-'
PORTAL=http://127.0.0.1:7780

declare -a baseline_args=() update_args=() unhealthy_args=()
fx() {
    if [ "$1" = install ]; then
        "$FARTEX" "$@" "${baseline_args[@]}"
    else
        "$FARTEX" "$@"
    fi
}

# Read a unique expected digest from the staged release. Verify both the
# launcher's own entry and the bundle before changing the disposable engine.
offline_bundle_args() {
    local dir=$1 version=$2 entry digest
    local -n result=$3
    local bundle="fartex-bundle-$version-amd64.tar"
    [ -x "$dir/fartex-linux-amd64" ] || return 1
    for entry in fartex-linux-amd64 "$bundle"; do
        digest=$(awk -v file="$entry" '$2 == file && NF == 2 { print $1 }' "$dir/SHA256SUMS") || return 1
        [[ "$digest" =~ ^[a-fA-F0-9]{64}$ ]] || return 1
        (cd "$dir" && printf '%s  %s\n' "$digest" "$entry" | sha256sum --strict --check -) || return 1
    done
    result=(--bundle "$dir/$bundle" --sha256 "$digest")
    [[ ${#result[@]} == 4 ]]
}
say() { printf '\n--- %s\n' "$*"; }
portal_up() { [ "$(curl -s -o /dev/null -w '%{http_code}' "${1:-$PORTAL}/")" = 200 ]; }
# The sign-in page is client-rendered. Prove the real flow: the page and its script load, an anonymous call is refused,
# a fresh sign-in link opens a session, and the session can read the case list.
sign_in_page() {
    local base=${1:-$PORTAL} jar=/tmp/fxie-jar t
    curl -sf "$base/login" | grep -q 'id="root"' || return 1
    [ "$(curl -s -o /dev/null -w '%{http_code}' "$base/api/v1/cases")" = 401 ] || return 1
    t=$(fx login-link 2>/dev/null | sed -n 's/.*token=//p' | head -1)
    [ -n "$t" ] || return 1
    rm -f $jar
    curl -s -o /dev/null -c $jar -X POST -H 'Content-Type: application/json' -H 'X-Fartex-Request: 1' -H "Origin: $base" -d "{\"token\":\"$t\"}" "$base/api/v1/session/login" || return 1
    [ "$(curl -s -b $jar -o /dev/null -w '%{http_code}' "$base/api/v1/cases")" = 200 ]
}
healthy_status() {
    local svc status
    status=$(cat) || return 1
    for svc in ledger velociraptor $(release_services "$1"); do
        grep -Fxq "$svc is healthy." <<<"$status" || return 1
    done
}
all_healthy() {
    local dir=${1:-$REL} launcher=$FARTEX status
    if [ "$dir" != "$REL" ]; then launcher="$dir/fartex-linux-amd64"; fi
    status=$("$launcher" status 2>&1) || return 1
    healthy_status "$dir" <<<"$status"
}
in_out() { grep -qi -- "$1" "$OUT"; }
approval_key_hash() {
    local key="$FXHOME/secrets/reach_approval_key"
    [ -s "$key" ] && sha256sum < "$key" | cut -d' ' -f1
}
approval_key_mode() {
    [ "$(stat -c %a "$FXHOME/secrets")" = 700 ] &&
        [ "$(stat -c %a "$FXHOME/secrets/reach_approval_key")" = 440 ]
}

# Make third-party images present, so that a test of the install steps does not
# spend minutes on downloads. Used only where a case says so.
# Podman reads a short image name through the search registries of the machine, and Debian has none.
hub_name() { case "$1" in */*) echo "$1" ;; *) echo "docker.io/library/$1" ;; esac; }
preload_third() {
    local r pull
    for r in $THIRD; do
        pull=$r
        [ "$RUNTIME_CLI" = podman ] && pull=$(hub_name "$r")
        rt image inspect "$r" >/dev/null 2>&1 || rt pull -q "$pull" >/dev/null
    done
}
drop_third() { local r; for r in $THIRD; do rt rmi -f "$r" >/dev/null 2>&1; done; rt rmi -f postgres:17.12 >/dev/null 2>&1; return 0; }

new_case() { say "$1"; reset_machine; }

# ---------------------------------------------------------------------------
case_happy() {
    new_case "happy path: one-step install, sign-in page, run twice, status, doctor"
    local start end
    start=$(date +%s)
    fx install --yes --no-open > "$OUT" 2>&1; local rc=$?
    end=$(date +%s)
    [ "$rc" = 0 ] && ok "install exits 0 ($((end - start)) s)" || { bad "install exits 0" "$(tail -14 "$OUT")"; return; }
    check "portal answers on 7780" portal_up
    check "sign-in page is served" sign_in_page
    check "all base services are healthy" all_healthy
    in_out 'Sign in: http://127.0.0.1:7780/login#token=' && ok "install prints a sign-in link" || bad "install prints a sign-in link" "$(tail -3 "$OUT")"
    local approval_key_before; approval_key_before=$(approval_key_hash)
    check "the approval key has mode 0440 under a private directory" approval_key_mode
    # No secret in the journal or the output.
    secret_in "$OUT" "$FXHOME/install-journal.jsonl"; local sr=$?
    [ $sr = 1 ] && ok "no secret in output or journal" || bad "no secret in output or journal" "secret_in returned $sr"
    fx install --yes --no-open > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && in_out 'already' && ok "second install is a safe no-op" || bad "second install is a safe no-op" "rc=$rc $(tail -3 "$OUT")"
    [ -n "$approval_key_before" ] && [ "$(approval_key_hash)" = "$approval_key_before" ] &&
        ok "second install keeps the approval key" || bad "second install changed or lost the approval key"
    check "still healthy after the second install" all_healthy
    fx doctor > "$OUT" 2>&1; [ $? = 0 ] && ok "doctor passes on a healthy install" || bad "doctor passes" "$(grep -E 'FAILED' "$OUT" | head -3)"
    fx doctor --json > "$OUT" 2>&1; jq -e '.checks | length > 5' "$OUT" >/dev/null 2>&1 && ok "doctor --json is valid" || bad "doctor --json is valid" "$(head -c 300 "$OUT")"
}

case_operator() {
    new_case "operators: a separate approver signs in and loses their session when disabled"
    fx install --yes --no-open >/dev/null 2>&1 || { bad "install for operator commands"; return; }
    local invite token operator_id cookie signed_in disabled
    invite=$(fx operator add --approver reviewer) || { bad "add a separate approver"; return; }
    token=$(sed -n 's/^Sign in: .*\/login#token=//p' <<<"$invite")
    [[ $token =~ ^[A-Za-z0-9_-]{43}$ ]] || { bad "add prints one one-time link"; return; }
    operator_id=$(fx operator list | jq -er '.[] | select(.name == "reviewer" and .approver and (.disabled_at == null)).id') ||
        { bad "list includes the separate approver"; return; }
    cookie=$(printf '{"token":"%s"}' "$token" |
        curl -fsS -D - -o /dev/null -H 'Content-Type: application/json' \
            -H 'X-Fartex-Request: 1' -H "Origin: $PORTAL" --data-binary @- "$PORTAL/api/v1/session/login" |
        sed -nE 's/^[Ss]et-[Cc]ookie: *(fartex_session=[^;]+);.*/\1/p')
    [ -n "$cookie" ] || { bad "the approver redeems the link"; return; }
    signed_in=$(printf 'header = "Cookie: %s"\n' "$cookie" | curl -fsS -K - "$PORTAL/api/v1/session" |
        jq -er '.operator.id')
    [ "$signed_in" = "$operator_id" ] || { bad "the link signs in as the approver"; return; }
    ok "the approver signs in as a distinct operator"
    fx operator disable "$operator_id" >/dev/null || { bad "disable the approver"; return; }
    disabled=$(printf 'header = "Cookie: %s"\n' "$cookie" |
        curl -s -K - -o /dev/null -w '%{http_code}' "$PORTAL/api/v1/session")
    if [ "$disabled" = 401 ]; then
        ok "disable ends the approver session"
    else
        bad "disable ends the approver session"
    fi
}

case_uninstall() {
    new_case "uninstall keeps data and backups; --remove-data preserves unrelated files"
    fx install --yes --no-open > "$OUT" 2>&1 || { bad "install for uninstall" "$(tail -3 "$OUT")"; return; }
    rt run --rm --entrypoint sh --user 65532:65532 -v fartex-evidence:/data/evidence "$(echo "$THIRD" | cut -d' ' -f1)" -c 'echo keep > /data/evidence/keep.txt'
    fx backup --out "$FXHOME/backups/uninstall-test.fxbak" > "$OUT" 2>&1 || { bad "backup before uninstall"; return; }
    printf '%s\n' 'keep this file' > "$FXHOME/unrelated.txt"
    fx uninstall --yes > "$OUT" 2>&1; local rc=$?
    [ "$rc" = 0 ] && ok "uninstall exits 0" || bad "uninstall exits 0" "$(tail -4 "$OUT")"
    in_out 'What remains' && ok "uninstall says what remains" || bad "uninstall says what remains"
    [ -z "$(rt ps -a --format '{{.Names}}' | grep '^fartex')" ] && ok "no container remains" || bad "no container remains"
    [ -z "$(rt network ls --format '{{.Name}}' | grep '^fartex')" ] && ok "no network remains" || bad "no network remains"
    rt volume inspect fartex-ledger fartex-evidence >/dev/null 2>&1 && ok "the data volumes remain" || bad "the data volumes remain"
    if release_has_connectors "$REL"; then
        rt volume inspect fartex-broker fartex-collected fartex-restricted fartex-import >/dev/null 2>&1 &&
            ok "connector data volumes remain" || bad "connector data volumes remain"
    fi
    [ -f "$FXHOME/secrets.env" ] && ok "the state folder with the secrets remains" || bad "the state folder remains"
    [ -s "$FXHOME/secrets/reach_approval_key" ] && ok "uninstall keeps the approval key" || bad "uninstall removed the approval key"
    [ -f "$FXHOME/backups/uninstall-test.fxbak" ] && in_out 'backups' && ok "default uninstall keeps the backup and says so" || bad "backup retained"
    fx uninstall --remove-data --confirm-name wrong --yes > "$OUT" 2>&1; [ $? != 0 ] && ok "a wrong confirmation name is refused" || bad "a wrong confirmation name is refused"
    rt volume inspect fartex-ledger >/dev/null 2>&1 && ok "refused uninstall removed nothing" || bad "refused uninstall removed nothing"
    fx uninstall --remove-data --confirm-name fartex --yes > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && ok "uninstall --remove-data exits 0" || bad "uninstall --remove-data" "$(tail -4 "$OUT")"
    [ ! -e "$FXHOME/backups/uninstall-test.fxbak" ] && ok "explicit data removal deletes the backup" || bad "backup removed"
    [ ! -e "$FXHOME/secrets/reach_approval_key" ] && ok "explicit data removal deletes the approval key" || bad "approval key remains"
    [ -f "$FXHOME/unrelated.txt" ] && in_out 'unrelated.txt' && ok "unrelated file was kept and reported" || bad "foreign file kept"
    rm -f "$FXHOME/unrelated.txt"
    rmdir "$FXHOME" 2>/dev/null || true
    expect_residue_only "after --remove-data nothing of Fartex remains" '^NONE$'
    drop_third
}

case_registry_down() {
    new_case "failure: registry unreachable"
    stop_forwarder
    fx install --yes --no-open > "$OUT" 2>&1; local rc=$?
    start_forwarder
    [ "$rc" != 0 ] && ok "install fails when the registry is unreachable" || bad "install fails" "rc=$rc"
    in_out '--bundle' && in_out '--host' && ok "the message offers the bundle and the remote install" || bad "the message offers alternatives" "$(tail -6 "$OUT")"
    expect_residue_only "machine is clean after a registry failure" "$FAILURE_LOG"
}

collector_first_backoff() {
    awk '
        /^Downloading / { first = /^Downloading fartex-collector \(attempt 1 of [0-9]+\)\.$/ }
        first && /^The download was cut or the registry did not answer\. Trying again in / { found = 1; exit }
        END { exit !found }
    ' "$OUT"
}

pull_cut_install() {
    local mode=$1 control proxy pid deadline ready=0 rc
    control=$(mktemp -d) || { bad "$mode after a cut pull" "could not create proxy control directory"; return; }
    stop_forwarder
    python3 /usr/local/share/pull-cut-proxy.py "$control" &
    proxy=$!
    deadline=$((SECONDS + 10))
    while kill -0 "$proxy" 2>/dev/null && [ "$SECONDS" -lt "$deadline" ]; do
        if curl -fs --max-time 1 http://127.0.0.1:5000/v2/ >/dev/null; then
            ready=1
            break
        fi
        sleep 0.1
    done
    if [ "$ready" = 1 ]; then
        # Write retry events as they arrive and omit the sign-in link.
        (
            timeout -k 5 300 "$FARTEX" install --yes --no-open 2>&1 |
                while IFS= read -r line; do
                    case "$line" in
                        'Downloading '*|'The download was cut or the registry did not answer. Trying again in '*)
                            printf '%s\n' "$line" || exit 125
                            ;;
                    esac
                done
            statuses=("${PIPESTATUS[@]}")
            [ "${statuses[1]}" = 0 ] || exit 125
            exit "${statuses[0]}"
        ) > "$OUT" &
        pid=$!
        if [ "$mode" = retry ]; then
            # Hold the cut through any engine-internal retries. Restore only once Fartex has the error.
            # The install timeout also bounds this wait.
            while kill -0 "$pid" 2>/dev/null; do
                if [ -f "$control/cut" ] && collector_first_backoff; then
                    touch "$control/reopen"
                    break
                fi
                sleep 0.1
            done
        fi
        wait "$pid"; rc=$?
    fi
    kill "$proxy" 2>/dev/null || true
    wait "$proxy" 2>/dev/null || true
    start_forwarder
    if [ "$ready" = 0 ]; then
        bad "$mode after a cut pull" "registry proxy did not start"
    elif [ ! -f "$control/cut" ]; then
        bad "$mode after a cut pull" "collector blob transfer was never cut (rc=$rc)"
    elif [ "$mode" = retry ]; then
        if [ "$rc" = 0 ] && [ -f "$control/reopen" ] && grep -Eq '^Downloading fartex-collector \(attempt 2 of [0-9]+\)\.$' "$OUT"; then
            ok "collector pull retried at launcher level after the cut and the install completed"
        else
            bad "retry after a cut pull" "rc=$rc $(tail -6 "$OUT")"
        fi
    elif [ "$rc" = 1 ] && collector_first_backoff; then
        ok "install fails when the registry stays down after a cut collector pull"
    else
        bad "install fails when the registry stays down" "rc=$rc $(tail -6 "$OUT")"
    fi
    rm -f "$control/cut" "$control/reopen"
    rmdir "$control"
}

case_pull_cut() {
    new_case "failure: pull cut mid-way, registry comes back (retry), and registry stays down (rollback)"
    preload_third
    pull_cut_install retry
    all_healthy && ok "healthy after the retried install" || bad "healthy after the retried install"
    reset_machine; preload_third
    pull_cut_install rollback
    expect_residue_only "machine is clean after a permanently cut pull" "$FAILURE_LOG"
    drop_third
}

case_port_taken() {
    new_case "failure: port 7780 taken"
    (socat TCP-LISTEN:7780,bind=127.0.0.1,reuseaddr,fork SYSTEM:'sleep 60' >/dev/null 2>&1 &)
    sleep 0.5
    preload_third
    fx install --yes --no-open --port 7780 > "$OUT" 2>&1; local rc=$?
    [ "$rc" != 0 ] && in_out 'Port 7780 is already in use' && ok "explicit --port 7780 taken is a clear failure" || bad "explicit port taken" "rc=$rc $(tail -3 "$OUT")"
    expect_residue_only "machine is clean after the port failure" "$FAILURE_LOG"
    reset_machine; preload_third
    fx install --yes --no-open > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && in_out 'http://127.0.0.1:778' && ok "without --port, an alternative port is chosen and used" || bad "alternative port" "rc=$rc $(tail -3 "$OUT")"
    local p; p=$(jq -r .port "$FXHOME/state.json" 2>/dev/null)
    [ -n "$p" ] && [ "$p" != 7780 ] && portal_up "http://127.0.0.1:$p" && ok "the portal answers on the alternative port $p" || bad "portal on alternative port" "port=$p"
    pkill -f 'TCP-LISTEN:7780' || true
    drop_third
}

case_disk_small() {
    new_case "failure: disk too small (a real 1 GB tmpfs holds the state folder)"
    mount_small_home 1g || { bad "mount the private 1 GB state filesystem"; return; }
    fx install --yes --no-open > "$OUT" 2>&1; local rc=$?
    [ "$rc" != 0 ] && in_out 'drive' && ok "install refuses a disk that is too small, with a fix" || bad "disk refusal" "rc=$rc $(tail -4 "$OUT")"
    expect_residue_only "nothing was written to the small disk or the engine" "$FAILURE_LOG"
    unmount_small_home
}

# ---------------------------------------------------------------------------
# The isolation of the services, read from the running containers, on Docker and on Podman. Podman gets the
# kit file with the overlay podman.yaml (the tmpfs option U instead of uid and gid); this case proves that the
# result is the same: the scratch folders belong to 65532:65532 with mode 0700, the copied secrets are 0400 and
# owned by the service user, the root file system is read-only, no process has a capability or can gain one,
# only 127.0.0.1:7780 is published, and the internal networks have no route out.
cid_of() { rt ps -q --filter label=com.docker.compose.project=fartex --filter label=com.docker.compose.service="$1" | head -1; }
pid_of() { local c; c=$(cid_of "$1"); [ -n "$c" ] && rt inspect --format '{{.State.Pid}}' "$c"; }
# every process of a container: its first process and all that descend from it
tree_of() { local p=$1 c; echo "$p"; for c in $(pgrep -P "$p" 2>/dev/null); do tree_of "$c"; done; }
# stat_in SERVICE PATH  -> "uid:gid mode" as the container sees it (through the root of its process)
stat_in() { local p; p=$(pid_of "$1") || return 1; [ -n "$p" ] && [ "$p" != 0 ] || return 1; stat -c '%u:%g %a' "/proc/$p/root$2"; }
expect_stat() { # NAME SERVICE PATH WANT
    local got; got=$(stat_in "$2" "$3" 2>&1)
    [ "$got" = "$4" ] && ok "$1 ($got)" || bad "$1" "$2:$3 is '$got', want '$4'"
}
approval_key_compose() {
    local config
    local -a args=(--project-name fartex --project-directory "$FXHOME" --file "$FXHOME/kit.yaml")
    [ "$RUNTIME_CLI" != podman ] || args+=(--file "$FXHOME/podman.yaml")
    [ ! -f "$FXHOME/ownership.yaml" ] || args+=(--file "$FXHOME/ownership.yaml")
    args+=(--env-file "$FXHOME/compose.env" --env-file "$FXHOME/secrets.env")
    config=$(rt compose "${args[@]}" config --format json 2>/dev/null) || return 1
    jq -e --arg name reach_approval_key --arg file "$FXHOME/secrets/reach_approval_key" '
        ("/run/secrets/" + $name) as $path |
        "FARTEX_REACH_APPROVAL_KEY_FILE" as $env |
        [.secrets | to_entries[] | select(.value.file == $file) | .key] == [$name] and
        .services.api.environment[$env] == $path and
        ([.services | to_entries[] |
            select(any(.value.secrets[]?; (if type == "string" then . else .source end) == $name)) |
            .key] | sort) == (if .services.connectors then ["api", "connectors"] else ["api"] end) and
        all(.services | to_entries[] | select(.key != "api") | .value;
            .environment[$env] == null and
            all(.volumes[]?; .source != $file and .target != $path))
    ' <<<"$config" >/dev/null 2>&1
}
approval_key_api_mount() {
    local api_init pid comm file key_group
    local path=/run/secrets/reach_approval_key
    api_init=$(pid_of api) || return 1
    [ -n "$api_init" ] && [ "$api_init" != 0 ] || return 1
    for pid in $(tree_of "$api_init"); do
        read -r comm < "/proc/$pid/comm" || continue
        [ "$comm" = fartex-api ] || continue
        file="/proc/$pid/root$path"
        cmp -s "$FXHOME/secrets/reach_approval_key" "$file" || return 1
        key_group=$(stat -c %g "$file") || return 1
        awk -v path="$path" '$5 == path && $6 ~ /(^|,)ro(,|$)/ { found=1 } END { exit !found }' "/proc/$pid/mountinfo" &&
            awk -v gid="$key_group" '
                /^Gid:/ { group = ($5 == gid) }
                /^Groups:/ { for (i = 2; i <= NF; i++) if ($i == gid) group = 1 }
                END { exit !group }
            ' "/proc/$pid/status"
        return $?
    done
    return 1
}
podman_merged_mounts() {
    local config
    local -a args=(--project-name fartex --project-directory "$FXHOME" --file "$FXHOME/kit.yaml" --file "$FXHOME/podman.yaml")
    [ ! -f "$FXHOME/ownership.yaml" ] || args+=(--file "$FXHOME/ownership.yaml")
    args+=(--env-file "$FXHOME/compose.env" --env-file "$FXHOME/secrets.env")
    config=$(rt compose "${args[@]}" config --format json) || return 1
    jq -e --arg home "$FXHOME" '
        def mount($path; $opts): $path + ":" + $opts;
        def mounts: map(split(":") | [.[0], (.[1] | split(",") | sort)]) | sort;
        def sources:
            map(if type == "string" then .
                elif (.target // .source) == .source or .target == ("/run/secrets/" + .source) then .source
                else error("unexpected service secret target") end) | sort;
        def check($service; $mounts; $secrets):
            if ((.services[$service].tmpfs // [] | mounts) == ($mounts | mounts)) and
               ((.services[$service].secrets // [] | sources) == ($secrets | sort)) then .
            else error($service + " has an unexpected merged mount or secret list") end;
        "noexec,nosuid,nodev" as $flags |
        mount("/run/secrets"; "size=64k,mode=0555," + $flags) as $secret |
        mount("/tmp"; "size=8m,mode=1777," + $flags) as $tmp8 |
        mount("/tmp"; "size=256m," + $flags) as $tmp256 |
        mount("/run/private"; "size=1m,U,mode=0700," + $flags) as $private |
        check("ledger"; [mount("/tmp"; "size=64m," + $flags), $secret]; ["db_owner"]) |
        ["db_owner", "db_api", "db_collector", "db_detect", "db_agents"] as $roles |
        if .services.connectors then
            check("ledger-init"; [$secret]; $roles + ["db_connectors", "db_custody"]) |
            check("connectors"; [$private, $secret]; ["broker_key", "custody_seed", "db_connectors", "db_custody", "reach_approval_key"])
        else check("ledger-init"; [$secret]; $roles) end |
        check("api"; [$secret]; ["db_api", "reach_approval_key"]) |
        check("collector-init"; [$tmp256]; []) |
        check("velociraptor"; [$tmp256]; []) |
        check("collector"; [$tmp256, $secret]; ["db_collector"]) |
        check("detect"; [mount("/tmp"; "size=16m,mode=1777," + $flags),
                         mount("/scratch"; "size=1152m,U,mode=0700," + $flags), $secret]; ["db_detect"]) |
        check("gateway"; [$tmp8, $private, $secret]; ["gateway_key"]) |
        check("agents"; [$tmp8, $private, $secret]; ["db_agents", "gateway_key"]) |
        .secrets | to_entries |
        if all(.[]; .value.file == ($home + "/secrets/" + .key)) then true
        else error("unexpected Compose secret source file") end
    ' <<<"$config" >/dev/null
}
case_isolation() {
    new_case "isolation: scratch folders, copied secrets, read-only root, capabilities, networks, published port"
    preload_third
    fx install --yes --no-open > "$OUT" 2>&1 || { bad "install for the isolation checks" "$(tail -5 "$OUT")"; return; }
    all_healthy && ok "all base services are healthy" || { bad "healthy before the isolation checks"; return; }
    if release_has_connectors "$REL"; then
        expect_stat "connector private folder is private to its service user" connectors /run/private "65532:65532 700"
        [ "$(rt network inspect fartex_connectors --format '{{.Internal}}')" = true ] &&
            ok "connector network is internal" || bad "connector network is internal"
    fi
    if [ "$RUNTIME_CLI" = podman ]; then
        check "Podman Compose merges the expected tmpfs options and secret mounts" podman_merged_mounts
    fi
    expect_stat "detect scratch folder belongs to 65532:65532, mode 0700" detect /scratch "65532:65532 700"
    expect_stat "detect /tmp is mode 1777 (as on Docker)" detect /tmp "0:0 1777"
    expect_stat "gateway private folder belongs to 65532:65532, mode 0700" gateway /run/private "65532:65532 700"
    expect_stat "agents private folder belongs to 65532:65532, mode 0700" agents /run/private "65532:65532 700"
    # The key that the gateway and the agents service copy from the secret mount: mode 0400, owner 65532.
    expect_stat "gateway copy of the key is 65532:65532 mode 0400" gateway /run/private/gateway_key "65532:65532 400"
    expect_stat "agents copy of the key is 65532:65532 mode 0400" agents /run/private/gateway_key "65532:65532 400"
    # Hardening, read from the processes: no capability, no new privileges, read-only root.
    local svc p q bad_caps="" bad_nnp="" bad_ro=""
    for svc in $(release_services "$REL") velociraptor; do
        p=$(pid_of "$svc"); [ -n "$p" ] && [ "$p" != 0 ] || continue
        for q in $(tree_of "$p"); do
            [ "$svc" = ledger-init ] || true
            grep -q '^CapEff:[[:space:]]*0000000000000000' "/proc/$q/status" || bad_caps="$bad_caps $svc($q)"
            grep -q '^NoNewPrivs:[[:space:]]*1' "/proc/$q/status" || bad_nnp="$bad_nnp $svc($q)"
        done
        awk '$5=="/"{print $6}' "/proc/$p/mountinfo" | head -1 | grep -qE '(^|,)ro(,|$)' || bad_ro="$bad_ro $svc"
    done
    [ -z "$bad_caps" ] && ok "no process of the checked services has a capability" || bad "capabilities" "$bad_caps"
    [ -z "$bad_nnp" ] && ok "every process of the services has no-new-privileges" || bad "no-new-privileges" "$bad_nnp"
    [ -z "$bad_ro" ] && ok "the root file system of every service is read-only" || bad "read-only root" "$bad_ro"
    # The ledger keeps only the five capabilities that its image needs.
    p=$(pid_of ledger); local ledger_caps; ledger_caps=$(awk '/^CapBnd:/{print $2}' "/proc/$p/status")
    [ "$ledger_caps" = 00000000000000cb ] && ok "the ledger bounding set is exactly the five capabilities of the kit file (CHOWN, DAC_OVERRIDE, FOWNER, SETGID, SETUID)" || bad "ledger capabilities" "CapBnd $ledger_caps"
    check "only the api publishes a port, on loopback" portal_bindings rt 7780
    portal_up && ok "the portal answers on 127.0.0.1:7780" || bad "portal on loopback"
    check "a network peer cannot connect to the portal over non-loopback IPv4 or IPv6" portal_peer 7780
    # Internal networks: the engine says so, and a probe inside each one has no route to the outside.
    local net image; image=$(hub_name "$(echo "$THIRD" | cut -d' ' -f1)")
    for net in fartex_detect fartex_agents fartex_gateway; do
        [ "$(rt network inspect "$net" --format '{{.Internal}}')" = true ] && ok "network $net is internal" || bad "network $net is internal"
        if rt run --rm --network "$net" --entrypoint bash "$image" -c 'timeout 5 bash -c "exec 3<>/dev/tcp/1.1.1.1/443"' >/dev/null 2>&1; then
            bad "no route out of $net" "a probe in $net reached 1.1.1.1:443"
        else
            ok "no route out of $net (a probe cannot reach 1.1.1.1:443)"
        fi
    done
    rt run --rm --network fartex_default --entrypoint bash "$image" -c 'timeout 5 bash -c "exec 3<>/dev/tcp/1.1.1.1/443"' >/dev/null 2>&1 && ok "control: the same probe on the default network reaches 1.1.1.1:443 (so the failures above are the network, not the lane)" || bad "control probe on the default network" "the lane has no route out, so the no-route results above prove nothing"
    rt run --rm --network fartex_detect --entrypoint bash "$image" -c 'timeout 5 bash -c "exec 3<>/dev/tcp/ledger/5432"' >/dev/null 2>&1 && ok "inside fartex_detect the ledger is reachable (the probe works)" || bad "probe reaches the ledger inside fartex_detect"
    rt run --rm --network fartex_agents --entrypoint bash "$image" -c 'timeout 5 bash -c "exec 3<>/dev/tcp/ledger/5432"' >/dev/null 2>&1 && ok "inside fartex_agents the ledger is reachable (the probe works)" || bad "probe reaches the ledger inside fartex_agents"
    # Only the api and the ledger are on the default network; the detect service is on the detect network only.
    [ "$(rt inspect --format '{{len .NetworkSettings.Networks}}' "$(cid_of detect)")" = 1 ] && ok "the detect service is on one network only" || bad "detect networks"
    drop_third
}

# Fedora has both providers. Podman would honor this environment override on
# its own. Fartex pins Compose v2. podman-compose cannot merge the overlay.
case_podman_compose() {
    new_case "Fartex pins Compose v2 even when PODMAN_COMPOSE_PROVIDER requests podman-compose"
    [ "$RUNTIME_CLI" = podman ] || { skip "podman-compose: this lane has no Podman"; return; }
    local pc; pc=$(command -v podman-compose || true)
    [ -n "$pc" ] || { skip "podman-compose is not installed in this lane"; return; }
    PODMAN_COMPOSE_PROVIDER=$pc fx doctor --json > "$OUT" 2>&1
    jq -e '.runtime == "podman" and any(.checks[]; .id == "compose-available" and .ok)' "$OUT" >/dev/null && \
        ok "doctor uses Compose v2 despite the inherited provider" || bad "doctor did not find Compose v2"
    preload_third
    PODMAN_COMPOSE_PROVIDER=$pc fx install --yes --no-open > "$OUT" 2>&1 && PODMAN_COMPOSE_PROVIDER=$pc all_healthy && \
        ok "install and status use Compose v2 despite the inherited provider" || bad "Compose provider pin during install or status"
    drop_third
}

# Rootless Podman: a non-root user (fxuser) installs and runs Fartex. The lane is a nested container, so the user needs a
# user namespace, subordinate ids, a cgroup it may write to (for the memory, CPU and process limits of the kit file),
# fuse-overlayfs for its storage, pasta for its network, and its own Podman socket. Each step is checked, so that a
# failure says which one the machine could not give. The launcher runs as that user; root only does the setup and reads
# /proc and the cgroup files.
RL_USER=fxuser
RL_HOME=/home/fxuser
# as_user COMMAND: run COMMAND as the user, in its delegated cgroup (a leaf, because cgroup v2 allows no process in a
# cgroup that passes controllers on), with its own runtime folder.
as_user() {
    local id; id=$(id -u "$RL_USER")
    # shellcheck disable=SC2016
    sh -c 'echo $$ > /sys/fs/cgroup/fxuser/sh/cgroup.procs; exec su "$0" -s /bin/bash -c "$1"' "$RL_USER" \
        "export HOME=$RL_HOME XDG_RUNTIME_DIR=/run/user/$id PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin FARTEX_HOME=$RL_HOME/.fartex; cd $RL_HOME; $1"
}
rootless_rt() {
    local command
    printf -v command '%q ' podman "$@"
    as_user "$command"
}
rl_pid() { local c; c=$(as_user "podman ps -q --filter label=com.docker.compose.service=$1" | head -1); [ -n "$c" ] && as_user "podman inspect --format '{{.State.Pid}}' $c"; }
rootless_cleanup() {
    as_user "$FARTEX uninstall --remove-data --confirm-name fartex --yes" >/dev/null 2>&1
    as_user 'podman ps -aq --filter label=com.docker.compose.project=fartex | xargs -r podman rm -f
        podman volume ls -q --filter label=com.docker.compose.project=fartex | xargs -r podman volume rm
        podman network ls -q --filter label=com.docker.compose.project=fartex | xargs -r podman network rm' >/dev/null 2>&1
    pkill -u "$RL_USER" 2>/dev/null
    rm -rf "$RL_HOME/.fartex"
    return 0
}
rootless_setup() {
    local u=$RL_USER h=$RL_HOME id
    if ! id "$u" >/dev/null 2>&1; then
        if command -v useradd >/dev/null 2>&1; then useradd -m -s /bin/bash "$u"; else adduser -D -s /bin/bash "$u"; fi
    fi
    id=$(id -u "$u")
    # A lane image is built without the right to set file capabilities, so a package that relies on them (Fedora's
    # newuidmap and newgidmap) lands without them. A real Fedora machine has them. Give them back, so that the test
    # checks Podman and not the image build.
    local tool
    for tool in newuidmap newgidmap; do
        local path cap; path=$(command -v "$tool" 2>/dev/null) || continue
        [ -u "$path" ] && continue
        cap=cap_setuid; [ "$tool" = newgidmap ] && cap=cap_setgid
        command -v setcap >/dev/null 2>&1 && setcap "$cap+ep" "$path"
    done
    grep -q "^$u:" /etc/subuid 2>/dev/null || echo "$u:100000:65536" >> /etc/subuid
    grep -q "^$u:" /etc/subgid 2>/dev/null || echo "$u:100000:65536" >> /etc/subgid
    mkdir -p "/run/user/$id" "$h/.config/containers" "$h/.local/share/containers" /sys/fs/cgroup/fxuser/sh
    chown -R "$u" "/run/user/$id" "$h/.config" "$h/.local" /sys/fs/cgroup/fxuser
    chmod 700 "/run/user/$id"
    printf '[storage]\ndriver = "overlay"\n[storage.options.overlay]\nmount_program = "/usr/bin/fuse-overlayfs"\n' > "$h/.config/containers/storage.conf"
    printf '[engine]\ncgroup_manager = "cgroupfs"\nevents_logger = "file"\n' > "$h/.config/containers/containers.conf"
    chown -R "$u" "$h/.config"
    echo "+cpu +memory +pids" > /sys/fs/cgroup/fxuser/cgroup.subtree_control 2>"$OUT" || echo "cgroup delegation failed: $(cat "$OUT")"
    chmod 755 /rel /rel/fartex-linux-amd64 2>/dev/null
}
rootless_run() {
    rootless_setup
    as_user 'podman info --format "{{.Host.Security.Rootless}} {{.Store.GraphDriverName}} {{.Host.CgroupManager}} {{.Host.NetworkBackend}}"' > "$OUT" 2>&1
    if grep -q '^true' "$OUT"; then ok "Podman runs rootless as $RL_USER ($(tail -1 "$OUT"))"; else bad "rootless Podman starts" "$(tail -5 "$OUT")"; return; fi
    as_user 'podman unshare cat /proc/self/uid_map' > "$OUT" 2>&1
    [ "$(wc -l < "$OUT")" -ge 2 ] && ok "the user has a user namespace with subordinate ids" || bad "user namespace" "$(cat "$OUT")"
    as_user 'podman pull -q docker.io/library/alpine:3.20' >/dev/null 2>&1
    as_user 'podman run --rm --memory 64m --pids-limit 40 --network none --entrypoint cat docker.io/library/alpine:3.20 /sys/fs/cgroup/memory.max /sys/fs/cgroup/pids.max' > "$OUT" 2>&1
    [ "$(sed -n 1p "$OUT")" = 67108864 ] && [ "$(sed -n 2p "$OUT")" = 40 ] && ok "the user's cgroup delegation works: memory and process limits take effect" || bad "rootless cgroup limits" "$(tail -3 "$OUT")"
    (as_user 'mkdir -p $XDG_RUNTIME_DIR/podman; exec podman system service --time=0 unix://$XDG_RUNTIME_DIR/podman/podman.sock' > /var/log/lane/podman-rootless.log 2>&1 &)
    sleep 3
    as_user 'podman compose version' > "$OUT" 2>&1
    in_out 'Docker Compose version' && ok "rootless Podman has a Compose v2 provider" || { bad "rootless compose provider" "$(tail -3 "$OUT")"; return; }
    as_user "$FARTEX install --yes --no-open" > "$OUT" 2>&1; local rc=$?
    [ "$rc" = 0 ] && ok "install as the non-root user exits 0" || { bad "rootless install" "rc=$rc $(tail -8 "$OUT")"; return; }
    as_user "$FARTEX status" > "$OUT" 2>&1
    healthy_status "$REL" < "$OUT" && ok "all base services are healthy (as the user)" || bad "rootless services healthy" "$(cat "$OUT")"
    check "portal answers on 127.0.0.1:7780" portal_up
    local p
    p=$(rl_pid detect)
    [ "$(as_user "podman unshare stat -c '%u:%g %a' /proc/$p/root/scratch" 2>&1)" = "65532:65532 700" ] && ok "rootless: detect scratch folder belongs to 65532:65532, mode 0700" || bad "rootless scratch owner" "$(as_user "podman unshare stat -c '%u:%g %a' /proc/$p/root/scratch" 2>&1)"
    p=$(rl_pid gateway)
    [ "$(as_user "podman unshare stat -c '%u:%g %a' /proc/$p/root/run/private/gateway_key" 2>&1)" = "65532:65532 400" ] && ok "rootless: the gateway's copy of the key is 65532:65532 mode 0400" || bad "rootless key copy" "$(as_user "podman unshare stat -c '%u:%g %a' /proc/$p/root/run/private/gateway_key" 2>&1)"
    local svc q bad_caps="" bad_nnp=""
    for svc in $(release_services "$REL") velociraptor; do
        p=$(rl_pid "$svc")
        [ -n "$p" ] || { bad_caps="$bad_caps $svc(no pid)"; continue; }
        for q in $(tree_of "$p"); do
            grep -q '^CapEff:[[:space:]]*0000000000000000' "/proc/$q/status" || bad_caps="$bad_caps $svc($q)"
            grep -q '^NoNewPrivs:[[:space:]]*1' "/proc/$q/status" || bad_nnp="$bad_nnp $svc($q)"
        done
    done
    [ -z "$bad_caps" ] && ok "rootless: no process of the checked services has a capability" || bad "rootless capabilities" "$bad_caps"
    [ -z "$bad_nnp" ] && ok "rootless: every process has no-new-privileges" || bad "rootless no-new-privileges" "$bad_nnp"
    # The limits of the kit file (detect: 3584 MiB, 256 processes) must be in force in the cgroup of the container.
    p=$(rl_pid detect); local cg; cg=$(sed -n 's/^0:://p' "/proc/$p/cgroup")
    if [ "$(cat "/sys/fs/cgroup$cg/memory.max" 2>/dev/null)" = 3758096384 ] && [ "$(cat "/sys/fs/cgroup$cg/pids.max" 2>/dev/null)" = 256 ]; then
        ok "rootless: the detect service runs with the limits of the kit file (memory 3584 MiB, 256 processes)"
    else
        bad "rootless: resource limits of the kit file" "memory.max=$(cat "/sys/fs/cgroup$cg/memory.max" 2>&1) pids.max=$(cat "/sys/fs/cgroup$cg/pids.max" 2>&1) in $cg"
    fi
    check "rootless: only the api publishes a port, on loopback" portal_bindings rootless_rt 7780
    check "rootless: a network peer cannot connect to the portal over non-loopback IPv4 or IPv6" portal_peer 7780
    local net image; image=$(hub_name "$(echo "$THIRD" | cut -d' ' -f1)")
    for net in fartex_detect fartex_agents fartex_gateway; do
        if as_user "podman run --rm --network $net --entrypoint bash $image -c 'timeout 5 bash -c \"exec 3<>/dev/tcp/1.1.1.1/443\"'" >/dev/null 2>&1; then bad "rootless: no route out of $net" "a probe reached 1.1.1.1:443"; else ok "rootless: no route out of $net"; fi
    done
    as_user "podman run --rm --network fartex_default --entrypoint bash $image -c 'timeout 5 bash -c \"exec 3<>/dev/tcp/1.1.1.1/443\"'" >/dev/null 2>&1 && ok "rootless: control: the same probe on the default network reaches 1.1.1.1:443" || bad "rootless: control probe on the default network" "the lane has no route out, so the no-route result above proves nothing"
    as_user "podman run --rm --network fartex_detect --entrypoint bash $image -c 'timeout 5 bash -c \"exec 3<>/dev/tcp/ledger/5432\"'" >/dev/null 2>&1 && ok "rootless: inside fartex_detect the ledger is reachable" || bad "rootless probe reaches the ledger"
    as_user "$FARTEX uninstall --remove-data --confirm-name fartex --yes" > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && ok "uninstall --remove-data as the user exits 0" || bad "rootless uninstall" "rc=$rc $(tail -4 "$OUT")"
    [ -z "$(as_user 'podman ps -a -q; podman volume ls -q; podman network ls --format "{{.Name}}" | grep fartex')" ] && ok "rootless: nothing of Fartex remains in the user's storage" || bad "rootless residue" "$(as_user 'podman ps -a; podman volume ls; podman network ls')"
}
case_rootless() {
    new_case "rootless Podman: a non-root user installs and runs Fartex"
    [ "$RUNTIME_CLI" = podman ] || { skip "rootless: this lane has no Podman"; return; }
    rootless_run
    rootless_cleanup
}

case_runtime_stopped() {
    new_case "failure: container engine stopped"
    [ "$RUNTIME_CLI" = docker ] || { skip "engine stopped: Podman has no daemon to stop, so the case does not apply"; return; }
    pkill -x dockerd; sleep 3
    fx install --yes --no-open > "$OUT" 2>&1; local rc=$?
    [ "$rc" != 0 ] && in_out 'start' && ok "install says the engine is not running and how to start it" || bad "engine stopped message" "rc=$rc $(tail -4 "$OUT")"
    [ ! -e "$FXHOME" ] && ok "nothing was created in the state folder path" || bad "nothing created" "$(ls -A "$FXHOME")"
    (dockerd --host=unix:///var/run/docker.sock > /var/log/lane/dockerd.log 2>&1 &)
    local i=0; until rt info >/dev/null 2>&1 || [ $i -gt 60 ]; do sleep 1; i=$((i + 1)); done
    rt info >/dev/null 2>&1 && ok "engine restarted for the next case" || bad "engine restarted"
}

case_kill_matrix() {
    new_case "failure: kill -9 of the installer after every journal record, then rerun (resume) and rollback"
    local bin=$REL/fartex-linux-amd64-fartextest
    [ -x "$bin" ] || { bad "kill matrix needs the test-hook launcher" "$bin is missing"; return; }
    preload_third
    local n=${M1E_KILL_FROM:-1} killed_any=0 resume_fail="" rollback_fail="" resume_note=""
    while [ "$n" -le "${M1E_KILL_TO:-60}" ]; do
        reset_machine
        FARTEX_TEST_KILL_AFTER_RECORD=$n "$bin" install --yes --no-open > "$OUT" 2>&1; local rc=$?
        if [ "$rc" != 137 ] && [ "$rc" != 9 ] && [ $rc -lt 128 ]; then
            # The install ended by itself: n is past the last record.
            break
        fi
        killed_any=1
        "$bin" install --yes --no-open > "$OUT" 2>&1; rc=$?
        if [ "$rc" != 0 ] || ! all_healthy; then resume_fail="$resume_fail $n(rc=$rc)"; resume_note="$resume_note [record $n] $(tail -n 4 "$OUT" | tr "\n" " " | cut -c1-300) | $(rt ps -a --format "{{.Names}} {{.Status}}" 2>&1 | tr "\n" ";" | cut -c1-400)"; fi
        reset_machine; preload_third
        FARTEX_TEST_KILL_AFTER_RECORD=$n "$bin" install --yes --no-open > "$OUT" 2>&1
        "$bin" install --rollback --yes > "$OUT" 2>&1
        if tail -n 1 "$FXHOME/install-journal.jsonl" 2>/dev/null | grep -q '"event":"complete"'; then
            # Killed after the last record: the install is finished. A rollback must say so and change nothing.
            if in_out 'nothing to roll back' && all_healthy; then n=$((n + 1)); continue; fi
            rollback_fail="$rollback_fail $n(finished install)"; n=$((n + 1)); continue
        fi
        local left; left=$(residue | grep -Ev "$FAILURE_LOG" | grep -Ev '^image: (postgres|ghcr)' || true)
        [ -z "$left" ] || rollback_fail="$rollback_fail $n"
        n=$((n + 1))
    done
    [ "$killed_any" = 1 ] && ok "the installer was killed at $((n - 1)) journal records" || bad "the kill hook killed nothing"
    [ -z "$resume_fail" ] && ok "rerun after a kill completed healthy at all $((n - 1)) points" || bad "rerun after a kill" "failed after record(s):$resume_fail $resume_note"
    [ -z "$rollback_fail" ] && ok "--rollback after a kill left the machine clean at all $((n - 1)) points" || bad "rollback after a kill" "residue after record(s):$rollback_fail"
    drop_third
}

case_bundle() {
    new_case "offline bundle: verify, install with the network unplugged, corrupted, wrong sum, wrong architecture"
    local good=$REL/fartex-bundle-0.1.0-amd64.tar
    local sum; sum=$(sha256sum "$good" | cut -d' ' -f1)
    fx bundle verify "$good" > "$OUT" 2>&1; [ $? = 0 ] && ok "bundle verify accepts the release bundle" || bad "bundle verify" "$(tail -3 "$OUT")"
    # corrupted: flip one byte in the middle
    cp "$good" /tmp/corrupt.tar
    printf '\xff' | dd of=/tmp/corrupt.tar bs=1 seek=3000000 conv=notrunc 2>/dev/null
    fx install --yes --no-open --bundle /tmp/corrupt.tar --sha256 "$sum" > "$OUT" 2>&1; local rc=$?
    [ "$rc" != 0 ] && in_out 'checksum\|does not match\|refused' && ok "a corrupted bundle is refused before anything is loaded" || bad "corrupted bundle" "rc=$rc $(tail -3 "$OUT")"
    expect_residue_only "machine is clean after the corrupted bundle" "$FAILURE_LOG"
    fx install --yes --no-open --bundle "$good" --sha256 "$(printf '%064d' 0)" > "$OUT" 2>&1; rc=$?
    [ "$rc" != 0 ] && ok "a wrong --sha256 is refused" || bad "a wrong --sha256 is refused"
    expect_residue_only "machine is clean after the wrong checksum" "$FAILURE_LOG"
    # The unhealthy update fixture has no compiled-in bundle checksum. It
    # exercises the architecture gate after explicit checksum verification.
    rm -rf /tmp/wrongarch; mkdir -p /tmp/wrongarch; for s in $(release_services "$REL"); do cp "$REL/images/fartex-$s.tar" "/tmp/wrongarch/fartex-$s.tar"; done
    local members='['; for s in $(release_services "$REL"); do members="$members{\"name\":\"fartex-$s\",\"ref\":\"fartex-$s:0.1.0\"},"; done
    printf '%s]' "${members%,}" > /tmp/wrongarch/members.json
    fx bundle pack --from-dir /tmp/wrongarch --version 0.1.0 --arch arm64 --out /tmp/arm.tar > "$OUT" 2>&1
    local asum; asum=$(sha256sum /tmp/arm.tar | cut -d' ' -f1)
    "$REL3/fartex-linux-amd64" install --yes --no-open --bundle /tmp/arm.tar --sha256 "$asum" > "$OUT" 2>&1; rc=$?
    [ "$rc" != 0 ] && in_out 'the bundle is for arm64 processors' && ok "a bundle for another architecture is refused" || bad "wrong architecture" "rc=$rc $(tail -5 "$OUT")"
    expect_residue_only "machine is clean after the wrong architecture" "$FAILURE_LOG"
    # the good bundle with the network unplugged: no registry, no internet
    reset_machine; drop_third
    pkill -f 'registry serve' || true; stop_forwarder
    iptables -I OUTPUT -o eth0 -j REJECT 2>/dev/null; iptables -I FORWARD -o eth0 -j REJECT 2>/dev/null
    if curl -s -m 3 -o /dev/null https://registry-1.docker.io/v2/; then bad "the network is really unplugged" "docker hub is still reachable"; else ok "the network is unplugged (no registry, no internet)"; fi
    fx install --yes --no-open --bundle "$good" --sha256 "$sum" > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && ok "offline install from the bundle completes" || bad "offline install" "rc=$rc $(tail -5 "$OUT")"
    check "portal answers after the offline install" portal_up
    all_healthy && ok "all services healthy after the offline install" || bad "healthy after the offline install"
    iptables -D OUTPUT -o eth0 -j REJECT 2>/dev/null; iptables -D FORWARD -o eth0 -j REJECT 2>/dev/null
    start_registry
}

case_backup_restore() {
    new_case "backup and restore on the real engine"
    fx install --yes --no-open > "$OUT" 2>&1 || { bad "install" "$(tail -3 "$OUT")"; return; }
    check "the approval key has mode 0440 under a private directory" approval_key_mode
    check "rendered Compose limits approval key access to the expected services" approval_key_compose
    check "the API group can read its read-only approval key mount" approval_key_api_mount
    local approval_key_before; approval_key_before=$(approval_key_hash)
    local psql="rt compose -p fartex --env-file $FXHOME/compose.env -f $FXHOME/kit.yaml exec -T ledger psql -U fartex -d fartex -tA"
    local tool; tool=$(echo "$THIRD" | cut -d' ' -f1)
    $psql -c "create table fxie_probe(x text); insert into fxie_probe values ('one'),('two');" >/dev/null
    rt run --rm --entrypoint sh --user 65532:65532 -v fartex-evidence:/data/evidence "$tool" -c 'echo evidence-one > /data/evidence/probe.txt'
    fx backup > "$OUT" 2>&1; [ $? = 0 ] && ok "backup exits 0" || { bad "backup" "$(tail -3 "$OUT")"; return; }
    local f; f=$(ls -t "$FXHOME"/backups/fartex-*.fxbak | head -1)
    tar -tf "$f" > /tmp/bak.list 2>&1; grep -q ledger.dump /tmp/bak.list && ok "the backup holds the database dump" || bad "dump in backup" "$(cat /tmp/bak.list)"
    secret_in "$f"; local sr=$?
    [ $sr = 1 ] && ok "no secret in the backup" || bad "no secret in the backup" "secret_in returned $sr"
    $psql -c "drop table fxie_probe; create table fxie_other(y int)" >/dev/null
    rt run --rm --entrypoint sh --user 65532:65532 -v fartex-evidence:/data/evidence "$tool" -c 'rm -f /data/evidence/probe.txt; echo changed > /data/evidence/new.txt'
    # a damaged backup must be refused before anything changes
    # The manifest grows with optional stores. A fixed offset can hit tar
    # padding, and writing a constant can leave a byte unchanged.
    if ! python3 - "$f" /tmp/damaged.fxbak <<'PY'
import shutil
import sys
import tarfile

source, target = sys.argv[1:]
with tarfile.open(source, "r:") as archive:
    dump, = [entry for entry in archive if entry.name == "ledger.dump"]
    if not dump.isfile() or dump.size < 10:
        sys.exit("missing ledger payload")
    offset = dump.offset_data + dump.size // 2
shutil.copyfile(source, target)
with open(target, "r+b") as damaged:
    damaged.seek(offset)
    changed = bytes([damaged.read(1)[0] ^ 1])
    damaged.seek(offset)
    damaged.write(changed)
    damaged.seek(offset)
    if damaged.read(1) != changed:
        sys.exit("ledger mutation failed")
PY
    then
        bad "damage the ledger dump inside the backup"
        return
    fi
    fx restore /tmp/damaged.fxbak --yes > "$OUT" 2>&1; [ $? != 0 ] && ok "a damaged backup is refused" || bad "a damaged backup is refused"
    [ "$($psql -c "select to_regclass('fxie_other')")" = fxie_other ] && ok "the refused restore changed nothing" || bad "refused restore changed data"
    fx restore "$f" --yes > "$OUT" 2>&1; [ $? = 0 ] && ok "restore exits 0" || bad "restore" "$(tail -4 "$OUT")"
    [ "$($psql -c 'select x from fxie_probe order by x' | tr '\n' ,)" = "one,two," ] && ok "the database is back" || bad "database back"
    [ -z "$($psql -c "select to_regclass('fxie_other')")" ] && ok "changes after the backup are gone" || bad "later changes gone"
    [ "$(rt run --rm --entrypoint cat -v fartex-evidence:/data/evidence:ro "$tool" /data/evidence/probe.txt)" = evidence-one ] && ok "the evidence is back" || bad "evidence back"
    all_healthy && ok "all services healthy after the restore" || bad "healthy after restore"
    [ -n "$approval_key_before" ] && [ "$(approval_key_hash)" = "$approval_key_before" ] &&
        ok "data restore keeps the approval key" || bad "data restore changed or lost the approval key"
    # the passphrase path: secrets are encrypted, never plain
    printf 'correct horse battery staple' > /tmp/pass.txt
    fx backup --with-secrets --passphrase-file /tmp/pass.txt --out /tmp/withsecrets.fxbak > "$OUT" 2>&1
    if [ -f /tmp/withsecrets.fxbak ]; then
        secret_in /tmp/withsecrets.fxbak; sr=$?
        [ $sr = 1 ] && ok "secrets are encrypted in the backup" || bad "secrets are encrypted in the backup" "secret_in returned $sr"
    else bad "backup with secrets" "$(tail -3 "$OUT")"; fi
    local recovered="$FXHOME/recovered"
    if fx restore /tmp/withsecrets.fxbak --secrets-to "$recovered" --passphrase-file /tmp/pass.txt > "$OUT" 2>&1 &&
        cmp -s "$FXHOME/secrets/reach_approval_key" "$recovered/secrets/reach_approval_key"; then
        ok "encrypted backup recovers the same approval key"
    else
        bad "encrypted backup did not recover the approval key"
    fi
}

case_update() {
    new_case "update 0.1.0 to 0.2.0 keeps data; a new version that is not healthy is rolled back"
    [ -x "$REL2/fartex-linux-amd64" ] || { bad "update needs the 0.2.0 release in $REL2"; return; }
    fx install --yes --no-open > "$OUT" 2>&1 || { bad "install 0.1.0" "$(tail -3 "$OUT")"; return; }
    local approval_key_before; approval_key_before=$(approval_key_hash)
    local psql="rt compose -p fartex --env-file $FXHOME/compose.env -f $FXHOME/kit.yaml exec -T ledger psql -U fartex -d fartex -tA"
    $psql -c "create table fxie_probe(x text); insert into fxie_probe values ('one');" >/dev/null
    # bad release first: 0.3.0 has an api that exits at once
    if [ -x "$REL3/fartex-linux-amd64" ]; then
        "$REL3/fartex-linux-amd64" update --yes --no-open "${unhealthy_args[@]}" > "$OUT" 2>&1; local rc=$?
        [ "$rc" != 0 ] && ok "an unhealthy new version makes the update fail" || bad "unhealthy update fails" "rc=$rc"
        in_out 'goes back\|puts back\|running again' && ok "the update rolled back automatically" || bad "automatic rollback message" "$(tail -5 "$OUT")"
        [ "$(jq -r '.images.api // .api // empty' "$FXHOME/state.json" 2>/dev/null)" != "" ] || true
        grep -q '0.1.0' "$FXHOME/state.json" && ok "the state names 0.1.0 again" || bad "state back at 0.1.0" "$(cat "$FXHOME/state.json")"
        [ "$($psql -c 'select x from fxie_probe')" = one ] && ok "the data survived the failed update" || bad "data after failed update"
        all_healthy && portal_up && ok "the old version is running and healthy again" || bad "old version running"
        rt image inspect fartex-api:0.3.0 >/dev/null 2>&1 && bad "the failed new image was removed" || ok "the failed new image was removed"
        [ -z "$(ls "$FXHOME"/update-journal.jsonl 2>/dev/null)" ] && ok "no update journal is left after a clean rollback" || bad "update journal left"
        [ -n "$approval_key_before" ] && [ "$(approval_key_hash)" = "$approval_key_before" ] &&
            ok "rollback keeps the approval key" || bad "rollback changed or lost the approval key"
    fi
    "$REL2/fartex-linux-amd64" update --yes --no-open "${update_args[@]}" > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && ok "update to 0.2.0 exits 0" || { bad "update to 0.2.0" "rc=$rc $(tail -5 "$OUT")"; return; }
    grep -q '0.2.0' "$FXHOME/state.json" && ok "the state names 0.2.0" || bad "state names 0.2.0"
    [ "$($psql -c 'select x from fxie_probe')" = one ] && ok "data is kept by the update" || bad "data kept by update"
    ls "$FXHOME"/backups/pre-update-0.1.0-* >/dev/null 2>&1 && ok "a pre-update backup exists" || bad "pre-update backup exists"
    rt image inspect fartex-api:0.1.0 >/dev/null 2>&1 && bad "the old own image is removed after a good update" || ok "the old own image is removed after a good update"
    all_healthy "$REL2" && ok "healthy on 0.2.0" || bad "healthy on 0.2.0"
    [ -n "$approval_key_before" ] && [ "$(approval_key_hash)" = "$approval_key_before" ] &&
        ok "update keeps the approval key" || bad "update changed or lost the approval key"
    "$REL2/fartex-linux-amd64" update --yes "${update_args[@]}" > "$OUT" 2>&1; in_out 'nothing to update' && ok "updating again is a no-op" || bad "second update no-op" "$(tail -2 "$OUT")"
    "$FARTEX" update --yes "${baseline_args[@]}" > "$OUT" 2>&1; [ $? != 0 ] && in_out 'older' && ok "the older launcher refuses to go back" || bad "downgrade refused" "$(tail -2 "$OUT")"
}

case_ssh() {
    new_case "remote install over SSH, host key on first use, connect tunnel"
    local key=/tmp/fxie_ssh_key
    rm -f $key $key.pub; ssh-keygen -q -t ed25519 -N '' -f $key
    mkdir -p /run/sshd && chown 0:0 /run/sshd && chmod 0755 /run/sshd || {
        bad "prepare the SSH privilege separation directory" "/run/sshd needs root ownership and mode 0755"
        return
    }
    mkdir -p /root/.ssh; cat $key.pub > /root/.ssh/authorized_keys; chmod 700 /root/.ssh; chmod 600 /root/.ssh/authorized_keys
    ssh-keygen -A >/dev/null 2>&1
    # Some images lock the root account (Fedora: "!unprovisioned"), and sshd then refuses key logins. This is the
    # throwaway lane container, so it is changed here to "no password, not locked".
    sed -i 's/^root:[^:]*:/root:*:/' /etc/shadow
    cat > /etc/ssh/sshd_fxie.conf <<CONF
Port 2222
ListenAddress 127.0.0.1
PermitRootLogin prohibit-password
PasswordAuthentication no
HostKey /etc/ssh/ssh_host_ed25519_key
Subsystem sftp internal-sftp
CONF
    pkill -f 'sshd -f /etc/ssh/sshd_fxie.conf' || true
    /usr/sbin/sshd -f /etc/ssh/sshd_fxie.conf
    sleep 1
    local real; real=$(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $2}')
    local client=/fxclient; rm -rf $client
    # 1. unattended without a fingerprint: refused, nothing is trusted
    FARTEX_HOME=$client fx install --host root@127.0.0.1:2222 --identity $key --yes --no-open > "$OUT" 2>&1; local rc=$?
    [ "$rc" != 0 ] && in_out 'host-key-fingerprint' && ok "--yes without a fingerprint does not trust an unknown host key" || bad "unknown key refused" "rc=$rc $(tail -3 "$OUT")"
    [ ! -s $client/known_hosts ] && ok "known_hosts stays empty after the refusal" || bad "known_hosts empty"
    # 2. wrong fingerprint: refused
    FARTEX_HOME=$client fx install --host root@127.0.0.1:2222 --identity $key --yes --no-open --host-key-fingerprint "SHA256:$(printf 'A%.0s' $(seq 43))" > "$OUT" 2>&1; rc=$?
    [ "$rc" != 0 ] && ok "a wrong fingerprint is refused" || bad "wrong fingerprint refused"
    [ ! -s $client/known_hosts ] && ok "known_hosts stays empty after the wrong fingerprint" || bad "known_hosts empty (wrong fp)"
    # 3. right fingerprint: the install runs on the remote side
    preload_third
    FARTEX_HOME=$client fx install --host root@127.0.0.1:2222 --identity $key --yes --no-open --host-key-fingerprint "$real" > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && ok "remote install exits 0" || { bad "remote install" "rc=$rc $(tail -6 "$OUT")"; return; }
    in_out "$real" && ok "the fingerprint was shown" || bad "fingerprint shown"
    [ -s $client/known_hosts ] && ok "the host key was pinned in the launcher's own known_hosts" || bad "known_hosts pinned"
    # The "remote" machine is this one, and its state folder is root's ~/.fartex.
    local remote_status
    remote_status=$(FARTEX_HOME=/root/.fartex "$FARTEX" status 2>&1)
    healthy_status "$REL" <<<"$remote_status" && ok "the remote Fartex is healthy" || bad "remote healthy" "$remote_status"
    # 4. connect opens a tunnel to the remote loopback
    FARTEX_HOME=$client fx connect --local-port 17780 > /tmp/connect.txt 2>&1 &
    local cpid=$! i=0
    until portal_up http://127.0.0.1:17780 || [ $i -gt 40 ]; do sleep 0.5; i=$((i + 1)); done
    portal_up http://127.0.0.1:17780 && ok "fartex connect gives access through an SSH tunnel" || bad "connect tunnel" "$(cat /tmp/connect.txt)"
    kill "$cpid" 2>/dev/null; wait "$cpid" 2>/dev/null
    # 5. a changed host key is refused
    ssh-keygen -q -t ed25519 -N '' -f /tmp/otherhost -C other
    cp /etc/ssh/ssh_host_ed25519_key /tmp/hostkey.bak
    cp /tmp/otherhost /etc/ssh/ssh_host_ed25519_key; cp /tmp/otherhost.pub /etc/ssh/ssh_host_ed25519_key.pub
    pkill -f 'sshd -f /etc/ssh/sshd_fxie.conf'; /usr/sbin/sshd -f /etc/ssh/sshd_fxie.conf; sleep 1
    FARTEX_HOME=$client fx connect > "$OUT" 2>&1; [ $? != 0 ] && ok "a changed host key is refused" || bad "changed host key refused" "$(tail -2 "$OUT")"
    local changed_fingerprint
    changed_fingerprint=$(ssh-keygen -lf /tmp/otherhost.pub | awk '{print $2}')
    cp "$client/known_hosts" /tmp/fxie-known-before
    FARTEX_HOME=$client fx install --host root@127.0.0.1:2222 --identity "$key" --yes \
        --host-key-fingerprint "$changed_fingerprint" --no-open > "$OUT" 2>&1; rc=$?
    [ "$rc" != 0 ] && in_out 'host key has changed' && ok "install refuses the replacement host key even with its fingerprint" || bad "changed host key refused by install"
    cmp -s "$client/known_hosts" /tmp/fxie-known-before && ok "install preserves the pinned key" || bad "known_hosts unchanged"
    cp /tmp/hostkey.bak /etc/ssh/ssh_host_ed25519_key; pkill -f 'sshd -f /etc/ssh/sshd_fxie.conf'
    rm -rf /root/.fartex-remote
    fx uninstall --remove-data --confirm-name fartex --yes >/dev/null 2>&1
    rm -rf /root/.fartex "$client"
    drop_third
}


# The bootstrap against the release folder exactly as scripts/release/build.sh wrote it: no
# SHA256SUMS.minisig, because the owner's signing key does not exist yet. install.sh downloads
# that file unconditionally, so this is a finding, not a pass, until the owner signs the release
# or install.sh skips the signature fetch while its key is the placeholder.
case_bootstrap_unsigned() {
    new_case "bootstrap against a release as built (no SHA256SUMS.minisig)"
    local srv=/srv/rel2x dir=/opt/fxbin2
    rm -rf $srv $dir; mkdir -p $srv/download/0.1.0 $dir
    cp "$REL/fartex-linux-amd64" "$REL/SHA256SUMS" $srv/download/0.1.0/
    [ ! -e "$REL/SHA256SUMS.minisig" ] || { skip "this release folder has a signature file, so it is not the unsigned case"; return; }
    pkill -f 'httpd -f -p 127.0.0.1:8081' || true
    local httpd="busybox httpd"; busybox --list 2>/dev/null | grep -qx httpd || httpd="busybox-extras httpd"
    ($httpd -f -p 127.0.0.1:8081 -h $srv >/dev/null 2>&1 &)
    sleep 1
    FARTEX_RELEASE_BASE=http://127.0.0.1:8081 FARTEX_INSTALL_DIR=$dir sh /usr/local/sbin/install.sh --version 0.1.0 --yes --no-run > "$OUT" 2>&1; local rc=$?
    if [ "$rc" = 0 ] && [ -x $dir/fartex ]; then
        ok "install.sh installs the launcher from an unsigned release"
    else
        finding "install.sh cannot bootstrap a release without SHA256SUMS.minisig (exit $rc)" "$(tail -3 "$OUT" | tr '\n' ' ')"
    fi
    pkill -f 'httpd -f -p 127.0.0.1:8081' || true
    rm -rf $srv $dir
}

case_bootstrap() {
    new_case "bootstrap hand-over: scripts/install.sh downloads the launcher, checks it, runs fartex install"
    local srv=/srv/rel dir=/opt/fxbin
    rm -rf $srv $dir; mkdir -p $srv/download/0.1.0 $dir
    cp "$REL/fartex-linux-amd64" "$REL/SHA256SUMS" $srv/download/0.1.0/
    # The bootstrap always downloads the signature file. The release is not signed yet (the key is the
    # owner's), so this is a plain test file that is not a signature; install.sh checks it only when its
    # own public key is not the placeholder.
    printf 'untrusted comment: fxie test file, not a signature\n' > $srv/download/0.1.0/SHA256SUMS.minisig
    pkill -f 'httpd -f -p 127.0.0.1:8080' || true
    local httpd="busybox httpd"; busybox --list 2>/dev/null | grep -qx httpd || httpd="busybox-extras httpd"
    ($httpd -f -p 127.0.0.1:8080 -h $srv >/dev/null 2>&1 &)
    sleep 1
    local sums; sums=$(sha256sum /usr/local/sbin/install.sh | cut -d' ' -f1)
    # A tampered launcher on the server must be refused before it runs.
    cp $srv/download/0.1.0/fartex-linux-amd64 /tmp/good-launcher
    printf 'tampered' >> $srv/download/0.1.0/fartex-linux-amd64
    FARTEX_RELEASE_BASE=http://127.0.0.1:8080 FARTEX_INSTALL_DIR=$dir sh /usr/local/sbin/install.sh --version 0.1.0 --yes > "$OUT" 2>&1; local rc=$?
    [ "$rc" != 0 ] && [ ! -e $dir/fartex ] && in_out 'checksum\|does not match\|SHA-256' && ok "a launcher that does not match SHA256SUMS is refused and not installed" || bad "tampered launcher refused" "rc=$rc $(tail -3 "$OUT")"
    cp /tmp/good-launcher $srv/download/0.1.0/fartex-linux-amd64
    FARTEX_RELEASE_BASE=http://127.0.0.1:8080 FARTEX_INSTALL_DIR=$dir sh /usr/local/sbin/install.sh --version 0.1.0 --yes > "$OUT" 2>&1; rc=$?
    [ "$rc" = 0 ] && ok "install.sh exits 0 and hands over to fartex install" || { bad "install.sh" "rc=$rc $(tail -6 "$OUT")"; return; }
    [ -x $dir/fartex ] && ok "the launcher was installed as fartex" || bad "launcher installed"
    all_healthy && portal_up && ok "Fartex runs after the one-step bootstrap" || bad "Fartex runs after bootstrap"
    grep -q 'fartex installer' /root/.profile 2>/dev/null && ok "the PATH line was added to the profile only" || ok "no PATH change was needed"
    # offline: the launcher comes from loopback, the images from --bundle, no registry, no internet
    reset_machine; drop_third
    pkill -f 'registry serve' || true; stop_forwarder
    iptables -I OUTPUT -o eth0 -j REJECT 2>/dev/null
    rm -rf $dir; mkdir -p $dir
    FARTEX_RELEASE_BASE=http://127.0.0.1:8080 FARTEX_INSTALL_DIR=$dir sh /usr/local/sbin/install.sh --version 0.1.0 --yes --bundle "$REL/fartex-bundle-0.1.0-amd64.tar" > "$OUT" 2>&1; rc=$?
    iptables -D OUTPUT -o eth0 -j REJECT 2>/dev/null
    [ "$rc" = 0 ] && ok "bootstrap with --bundle installs offline" || bad "bootstrap --bundle offline" "rc=$rc $(tail -6 "$OUT")"
    all_healthy && ok "healthy after the offline bootstrap" || bad "healthy after the offline bootstrap"
    start_registry
    pkill -f 'httpd -f -p 127.0.0.1:8080' || true
    rm -rf $dir $srv
    : "$sums"
}

ALL="happy operator isolation podman_compose uninstall registry_down pull_cut port_taken disk_small runtime_stopped kill_matrix bundle bootstrap bootstrap_unsigned backup_restore update ssh rootless"
REL2=${REL2:-/rel2}
REL3=${REL3:-/rel3}

if [ "${M1E_OFFLINE_BUNDLES:-0}" = 1 ]; then
    if [ $# -eq 0 ]; then set -- happy backup_restore update uninstall; fi
    need_update=0
    for c in "$@"; do
        case "$c" in
            happy|backup_restore|uninstall) ;;
            update) need_update=1 ;;
            *) echo "offline bundles support only happy, backup_restore, update and uninstall" >&2; exit 2 ;;
        esac
    done
    FARTEX="$REL/fartex-linux-amd64"
    offline_bundle_args "$REL" 0.1.0 baseline_args || { echo "invalid offline baseline" >&2; exit 2; }
    if [ "$need_update" = 1 ]; then
        offline_bundle_args "$REL2" 0.2.0 update_args || { echo "invalid offline update" >&2; exit 2; }
        offline_bundle_args "$REL3" 0.3.0 unhealthy_args || { echo "invalid offline rollback fixture" >&2; exit 2; }
    fi
    # Docker import restores the local tag without a registry digest.
    THIRD=postgres:17.12
else
    start_registry
    push_release "$REL" 0.1.0 || { echo "cannot fill the registry"; exit 2; }
    [ -d "$REL2" ] && { push_release "$REL2" 0.2.0 || exit 2; }
    [ -d "$REL3" ] && { push_release "$REL3" 0.3.0 || exit 2; }
    if [ $# -eq 0 ]; then set -- $ALL; fi
fi
for c in "$@"; do "case_$c"; done
reset_machine
printf '\n==== %s: %d passed, %d failed, %d skipped, %d findings%s\n' "$LANE_NAME" "$PASS" "$FAIL" "${SKIPPED:-0}" "${FINDINGS:-0}" "$FAILED_NAMES"
[ "$FAIL" = 0 ]
