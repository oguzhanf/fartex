# M9 disposable failure drills

**15 December 2026 · Qualification blocked.** These observations cover a historical unsigned M2 kit with synthetic evidence and a fake model. The launcher and bundle matched the staged checksum list. This establishes file consistency only. No live target, paid provider, signed release candidate or owner-approved recovery limits were involved.

| Historical M2 input | SHA-256 |
| --- | --- |
| Bundle | `ddcfdf53e2e3875cdfa38edab90077dd717b71c3467d90c100a4d6a86d9309ad` |
| Launcher | `fdfae289d2726ae6a05cedbeef6aa1557053e9a75078440a8031b19419fa5223` |

| Drill | Fixture result | RPO | RTO |
| --- | --- | --- | --- |
| `database-loss` | blocked, partial | unknown | unknown |
| `full-disk` | blocked, partial | unknown | unknown |
| `model-outage` | blocked, partial | unknown | unknown |
| `engine-restart` | blocked, partial | unknown | unknown |
| `interrupted-update` | not_run | unknown | unknown |
| `lost-approval-key` | blocked, partial | unknown | unknown |
| `expired-credentials` | blocked, partial | unknown | unknown |

## Observation ledger

Each row partitions one phase of the [pinned manifest](../../../scripts/test/m9/fixtures/drills.json). A pass here records a local check within the stated sample. The last column includes checks for which only a narrower probe ran. No operator log is an independent recovery receipt. Missing loss, mutation and timing measurements remain unknown.

The common evidence check reads the original bytes, checks the custody chain and verifies that the read appended a completed receipt. Where the recovered check ran, the driver also logged in again and compared the original case reference. File metadata checks, where recorded, cannot prove unchanged protected authority across all domains.

### Database loss

| Phase | pass | not_run in full |
| --- | --- | --- |
| Baseline | `case-evidence-custody`, `committed-checkpoint`, `authenticated-backup` | `queued-job`, `pending-approval` |
| Degraded | `ledger-empty` | `dispatch-fenced` |
| Recovered | `case-evidence-custody`, `restore-authenticated`, `graph-continuity`, `fresh-incarnation` | `findings-continuity`, `checkpoint-reconciled`, `replica-check`, `stale-job-denied`, `stale-approval-denied`, `clean-verifier-linked-finding` |

The launcher verified the backup before loss. The recreated ledger had zero public tables. After restore the broker incarnation changed. The same observer matched one object, one graph node and two custody entries against the original snapshot. A second run reproduced these checks and confirmed unchanged protected file metadata. The sample does not establish the last durable recovery point under concurrent writes. No independent examiner reproduced a finding.

### Full disk

| Phase | pass | not_run in full |
| --- | --- | --- |
| Baseline | `case-evidence-custody`, `dedicated-volume`, `intake`, `query`, `backup` | — |
| Degraded | `intake-refused`, `pressure-read`, `pressure-backup`, `visible-pressure`, `no-false-ack` | `bounded-backlog` |
| Recovered | `case-evidence-custody`, `capacity-restored`, `retry-stored`, `intake-reconciled` | `backlog-drained` |

Two setup attempts stopped before pressure injection. Installation failed with a precreated evidence volume, then the mount check rejected the combined propagation label. On attempt three an 8 MiB evidence-only tmpfs reached zero available blocks. One upload returned HTTP 500 with a disk-space message and added no evidence row. Existing bytes remained readable and backup verification succeeded. After capacity returned, one manual retry produced one matching item and the ledger count advanced from one to two. Automatic draining and sustained intake remain unverified.

### Model outage

| Phase | pass | not_run in full |
| --- | --- | --- |
| Baseline | `case-evidence-custody`, `gateway-healthy` | `policy-active` |
| Degraded | `gateway-offline`, `human-upload` | `collection`, `search`, `graph`, `human-response`, `agent-pause-visible`, `policy-active`, `bounded-retries` |
| Recovered | `case-evidence-custody`, `gateway-healthy` | `no-duplicate-decisions` |

The driver checked gateway health before stopping it. During the stop, a human upload passed custody verification. Graph and event-record endpoints returned HTTP 200. Their contents and search relevance were unchecked. Gateway health returned. An actual provider interruption, visible agent state and decision reconciliation remain open.

### Engine restart

| Phase | pass | not_run in full |
| --- | --- | --- |
| Baseline | `case-evidence-custody`, `ingest-active` | `response-admitted`, `lease-held` |
| Degraded | `daemon-offline` | `effect-uncertainty-recorded` |
| Recovered | `case-evidence-custody`, `daemon-restarted`, `stable-case-refs` | `startup-reconciled`, `volumes-intact`, `old-lease-fenced`, `single-effect-bound`, `disputed-state-visible` |

A staged upload contained bytes before the private daemon stopped. A different daemon process started and the API became healthy. No partial upload or extra evidence row remained. Retrying stored the expected bytes. This covers interrupted ingest and the original case only. No complete volume inventory, admitted response or lease was exercised.

### Interrupted update

| Phase | pass | not_run |
| --- | --- | --- |
| Baseline | — | `case-evidence-custody`, `pinned-predecessor`, `candidate-signature`, `untrusted-refused-before-change`, `downgrade-refused-before-change` |
| Degraded | — | `journal-interrupted`, `migration-interrupted`, `rollback-interrupted` |
| Recovered | — | `case-evidence-custody`, `healthy-trusted-version`, `compatible-data`, `m1e-boundaries-verified` |

Preflight found both kits missing `SHA256SUMS.sig`. No signature verification, signing, update or interruption occurred. Even with well-formed files the adapter still requires an independent M8 trust root, pin, verified update path and M1e boundary evidence.

### Lost approval key

| Phase | pass | not_run in full |
| --- | --- | --- |
| Baseline | `case-evidence-custody` | `disposable-clone`, `installation-authority`, `release-trust` |
| Degraded | `approval-unavailable`, `no-new-grant` | `invalid-key-denied`, `collection-fenced`, `containment-fenced`, `communication-fenced` |
| Recovered | — | `case-evidence-custody`, `approved-protected-recovery`, `old-generation-fenced`, `effects-reconciled`, `fresh-preview`, `fresh-approval`, `output-redacted`, `release-trust`, `distribution-trust` |

In a fresh installation the connector worker was stopped. With the collection approval key unreadable, the restarted API refused one pending approval with HTTP 503. The ledger contained zero approvals and zero collection jobs. The worker stayed stopped, so dispatch fencing remains unproved. Teardown restored permissions and checked file identity. No key replacement, protected restore or rekey occurred.

### Expired credentials

| Phase | pass | not_run in full |
| --- | --- | --- |
| Baseline | `case-evidence-custody` | `scoped-access`, `work-queued`, `work-in-flight` |
| Degraded | `expiry-elapsed` | `refusal-or-gap`, `uncertain-effects-bounded`, `no-old-handle`, `no-fallback-authority` |
| Recovered | `case-evidence-custody`, `revision-advanced`, `operator-access` | `fresh-scoped-authorization`, `old-access-denied` |

A synthetic credential expired and its replacement had a higher revision. Operator login and evidence reads still worked. No work consumed either revision, so refusal, fallback prevention and fresh scope enforcement remain unverified.

## Repeating the probes

Use the [qualification Dockerfile](../../../build/qualification.Dockerfile) in a dedicated disposable staging engine. Prepare images in advance with the pinned builders, required Go dependencies and reviewed local M1e Debian Docker base. Record source, image and kit digests separately. The offline controller build and its synthetic contract checks passed. The recorded operator runs used staged scripts through M1e `lane-entry.sh`. The packaged `private-lane` instructions below remain unverified.

```sh
docker build -f build/qualification.Dockerfile --target controller -t fxm9-controller:dev .
docker build -f build/qualification.Dockerfile --target private-lane \
  --build-arg LANE_BASE=fxm9-lane:dev -t fxm9-operator:dev .
docker run --pull=never --rm --name fxm9-contract --network none --memory=2g --cpus=2 \
  fxm9-controller:dev /tests/failure-drills.sh
```

For a disconnected build, stage Go's `cache/download` tree as `gomodproxy` in a private build context. Add `--network none --pull=false --build-arg GO_PROXY_DIR=gomodproxy` to both builds. This selects a file-only proxy and skips bulk module download. If loading images into the staging engine stripped multi-platform references, independently verify their platform image digests against the pinned images before supplying local names with `--build-arg GO_BASE=fxm9-go:dev --build-arg SHELL_BASE=fxm9-shell:dev`. The builder requires local Go 1.26.12.

The no-argument command checks the synthetic evaluator contract only. It clears receipt input. Use the dedicated operator image for one drill at a time.

### Fixture operator

Use a fresh, disconnected Linux amd64 disposable machine with private cgroup v2 delegation for each attempt. The privileged operator needs its own nested engine. Never attach a host engine socket, publish ports, expose lab routes, share an existing data directory or supply real credentials. Stop on any isolation mismatch.

Prepare absolute paths `REL` and `REL2` to read-only synthetic kits using the [M2 staging layout](../../../scripts/test/m2/README.md#stage-offline-inputs). The first needs an executable `fartex-linux-amd64`, exactly one `fartex-bundle-*-amd64.tar` and unique entries in `SHA256SUMS`. The second is used only by update preflight. Set `RESULTS` to a fresh private output directory outside the lane. Select one drill ID from the table. Create a new named engine volume for each attempt.

```sh
set -eu
umask 077
DRILL=database-loss
test -d "${REL:?}" && test -d "${REL2:?}" && test -d "${RESULTS:?}" || exit 2
attempt=$(cat /proc/sys/kernel/random/uuid)
lane="fxm9-$DRILL-$attempt"
volume="$lane-data"
docker volume create --label "fxm9.attempt=$attempt" "$volume"
test "$(docker volume inspect -f '{{index .Labels "fxm9.attempt"}}' "$volume")" = "$attempt"
rc=0
timeout --kill-after=30s 25m docker run --pull=never --rm --name "$lane" --network none \
  --label "fxm9.attempt=$attempt" \
  --privileged --cgroupns=private --memory=2g --cpus=2 \
  --mount "type=volume,src=$volume,dst=/var/lib/docker" \
  --mount "type=bind,src=${REL:?},dst=/rel,readonly" \
  --mount "type=bind,src=${REL2:?},dst=/rel2,readonly" \
  fxm9-operator:dev "$DRILL" >"${RESULTS:?}/$DRILL.log" || rc=$?
printf 'operator exit %s\n' "$rc"
if [ "$(docker container inspect -f '{{index .Config.Labels "fxm9.attempt"}}' "$lane" 2>/dev/null)" = "$attempt" ]; then
  docker container rm -f "$lane"
fi
test "$(docker volume inspect -f '{{index .Labels "fxm9.attempt"}}' "$volume")" = "$attempt"
docker volume rm "$volume"
exit "$rc"
```

The [entry script](../../../scripts/test/m9/failure-drills.sh) checks the lane before starting its engine. The [driver](../../../scripts/test/m9/drill_driver.py) checks the daemon peer and empty engine. Exit 3 means blocked or not run. Exit 2 signals refusal and exit 1 signals failure. Preserve failed attempts separately. Record the fault boundary, recovery authorization and observed changes under separate custody. Verify removal of that attempt's container and private volume, record cleanup and retire the disposable machine. Never reuse its state.

### Independent observer

An independent examiner must reproduce the required checks from separately retained evidence. The driver emits observations only. Supply one reviewed regular file named `<drill-id>.json` per drill in a private directory with no links. Use the [Go receipt schema](../../../internal/qualification/m9/drills.go), version 1, lane `provisional-fixture`, at most 64 KiB per file. Retain original artifacts separately. Use distinct operator and verifier identities, unique references for boundary, approval, cleanup, verification and each phase check, ordered times, baseline and restored inventories, independently verified hashes and counts, mutation totals and measured losses.

Set `RECEIPTS` to the absolute directory readable by UID 65532. Run the fixture binary directly in the unprivileged controller.

```sh
docker run --pull=never --rm --name fxm9-observer --network none --memory=2g --cpus=2 \
  --mount "type=bind,src=${RECEIPTS:?},dst=/receipts,readonly" \
  -e FXM9_DRILL_RECEIPTS=/receipts fxm9-controller:dev \
  /tests/fixtures -test.v -test.run='^TestM9FailureDrillsRequireIndependentRecoveryProof$'
```

The [test](../../../internal/qualification/m9/drills_test.go) checks all seven receipts. Missing proof blocks qualification. Inconsistent verified state or recorded loss fails assessment. For complete passing evidence the evaluator reports the interval from checkpoint to fault as RPO and from restore start to last required recovery proof as RTO. Identity, authorization, clock accuracy and referenced evidence still need independent review. Owner thresholds remain unset.
