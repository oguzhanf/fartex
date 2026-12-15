# M9 disposable failure drills

**15 December 2026 · Qualification blocked.** These observations cover a historical unsigned M2 kit with synthetic evidence and a fake model. The launcher and bundle matched the staged checksum list. This establishes file consistency only. No live target, paid provider, signed release candidate or owner-approved recovery limits were involved.

| Historical M2 input | SHA-256 |
| --- | --- |
| Bundle | `ddcfdf53e2e3875cdfa38edab90077dd717b71c3467d90c100a4d6a86d9309ad` |
| Launcher | `fdfae289d2726ae6a05cedbeef6aa1557053e9a75078440a8031b19419fa5223` |

| Drill | Historical fixture result | RPO | RTO |
| --- | --- | --- | --- |
| `database-loss` | blocked, partial | unknown | unknown |
| `full-disk` | blocked, partial | unknown | unknown |
| `model-outage` | blocked, partial | unknown | unknown |
| `engine-restart` | blocked, partial | unknown | unknown |
| `interrupted-update` | not_run | unknown | unknown |
| `lost-approval-key` | blocked, partial | unknown | unknown |
| `expired-credentials` | blocked, partial | unknown | unknown |

## Rerun ledger

**Recovery rerun · fixture observation, provisional, awaiting owner.** Both samples used the historical unsigned M2 kit. Six reruns yielded partial evidence and the signed update remained untested. RPO and RTO remain unknown for all seven drills. No operator observation constitutes independent recovery proof.

| Drill | Before | After | Evidence or remaining gap |
| --- | --- | --- | --- |
| `database-loss` | blocked, partial | blocked, partial | [Attempt 2](../../../scripts/test/m9/drill_driver.py#L103) restored one object, two graph nodes and two custody entries with a fresh broker incarnation. A [separate process](../../../scripts/test/m9/replay_finding.py#L11) reproduced a seeded manual finding from restored rows and object bytes. No detector replay, concurrent checkpoint proof, replica check or independent receipt. |
| `full-disk` | blocked, partial | blocked, partial | [Attempt 1](../../../scripts/test/m9/drill_driver.py#L394) filled the 8 MiB evidence volume. HTTP 500, zero acknowledgements and zero inserts. Reads and backup verification succeeded. After space returned, five polls found no automatic upload. One manual retry stored once. The [synchronous upload](../../../internal/api/evidence.go#L265-L280) left no accepted backlog to test bounds or draining. |
| `model-outage` | blocked, partial | blocked, partial | With the [kit gateway stopped](../../../scripts/test/m9/drill_driver.py#L250), human upload and its graph link worked. Event records returned HTTP 200. The separate [agent fixture](../../../internal/qualification/m9/model_fixture_test.go#L164) denied an out-of-scope read and stale generation, received two loopback 503s with one retry, paused visibly to the API role and recorded no decision. After recovery the old lease failed and replay on a fresh run saved one intake. |
| `engine-restart` | blocked, partial | blocked, partial | [Attempt 1](../../../scripts/test/m9/drill_driver.py#L190) interrupted a staged upload and a fake job after its marker committed but before acknowledgement. Ten volume identities matched. No extra upload appeared and one manual retry stored the expected bytes. [Explicit fixture recovery](../../../internal/qualification/m9/response_fixture_test.go#L154) verified a new database process, reclaimed the expired lease, denied the prior worker renewal and completion, and suppressed replay with one marker remaining. |
| `interrupted-update` | not_run | not_run | Neither cached M2 kit nor the staged M8 synthetic proofs supplied `SHA256SUMS.sig`. [M8 trust verification](../../../docs/plans/M8-deploy-anywhere-and-scale.md#L142-L146) remains a test fixture. No signing, installer, update or rollback ran. |
| `lost-approval-key` | blocked, partial | blocked, partial | [Attempt 2](../../../scripts/test/m9/drill_driver.py#L482) returned HTTP 503 for unreadable and short keys with zero grants or jobs. Encrypted backup extraction restored the [original bytes](../../../docs/plans/M2-collection-and-credentials.md#L577) at mode `0440`. Four sampled outputs omitted the key. A temporary bind allowed one fresh request and approval with the worker stopped. No rekey, generation fencing, outstanding effect reconciliation or other approval domains were tested. |
| `expired-credentials` | blocked, partial | blocked, partial | [Attempt 3](../../../scripts/test/m9/drill_driver.py#L329) used two API grants with the native connector paused. A separate operator SQL check during the active fake read confirmed one running job and one queued job. The [broker](../../../internal/qualification/m9/broker_fixture_test.go#L113) closed the expired read and denied the old handle, the queued open and both stale opens after rotation. No fallback dial occurred. A fresh grant opened once. [Native worker outcomes](../../../internal/collector/brokered/worker.go#L233-L269) and uncertain effects remain unverified. |

**Setup and scope.** The first two expiry attempts used private engines capped in aggregate at 6 GiB and 4 CPUs each. Both stopped when the native worker took the second job and failed it before the helper could claim it. The historical kit trusted TCP loopback on attempt 1. From attempt 2 the [driver](../../../scripts/test/m9/drill_driver.py#L55) replaced TCP trust with SCRAM on the disposable named ledger volume, reloaded PostgreSQL and checked the host rules. The six completed drill probes and the hostile input probe each used an aggregate cap of 2 GiB and 2 CPUs, returned exit 3 and rechecked login, original evidence and custody.

**Model boundary.** The [fixture bridge](../../../internal/agents/model_handoff.go#L13-L14) used current Go code in a separate `fxm9_model` database. The fake failures were injected separately from the kit gateway stop. Native agent handoff, portal visibility, collection, search relevance and human-directed response remain unverified.

**Restore boundary.** The driver deferred the approved job for the instrumented worker. The pending request remained unchanged. The [broker probe](../../../internal/qualification/m9/broker_fixture_test.go#L99) rejected the old incarnation. The restored approved job [remained claimable](../../../internal/ledger/brokered.go#L67) and the [ledger check](../../../internal/ledger/broker_open.go#L33) accepted it under the new incarnation. The broker refused the open both before and after credential rebinding with zero fake dials. This leaves queue and decision fencing unresolved.

**Restart boundary.** Volume matching covered names, creation times, drivers and mountpoints. The [fake sink](../../../internal/qualification/m9/response_fixture_test.go#L142) shares the queue database and uses a unique marker key. The helper supplies admission and reconciliation around generic leases. Automatic startup recovery, all volume contents, [M6 dispatch](../../../docs/plans/M6-containment.md#L168) and visible disputed outcomes remain unverified.

**Rerun checks.** Linux, Go 1.26.12, `-p 1 -count=1`. Counts are passed / failed / skipped.

| Suite | Historical baseline | Rerun |
| --- | --- | --- |
| Default | 2,918 / 0 / 27 | 2,918 / 0 / 30 |
| `fartex_fake` | 2,933 / 0 / 27 | 2,933 / 0 / 30 |

The only additional skips were `TestM9BrokerFixture`, `TestModelFixture` and `TestM9ResponseFixture`. All three ran separately in the private operator. The other 27 skips remain unverified. Formatting with `gofmt` on `internal/qualification/m9`, Linux `go vet -p 1 ./...` and ShellCheck on `failure-drills.sh` were clean. Cleanup left zero `fxm9` containers, images, networks or volumes. All seven development containers were running and healthy. The [recovery evaluator](../../../internal/qualification/m9/drills.go#L173) still requires independent receipts.

**Hostile input rerun · fixture observation, provisional, awaiting owner.** The nine earlier passes for `m9-inert-01` remain historical observations. The rerun used the same manifest in fresh kit cases and returned exit 3.

| Boundary | Before | After | Evidence or remaining gap |
| --- | --- | --- | --- |
| Browser | not_run | not_run | No browser ran. DOM rendering, keyboard use and network requests remain unobserved. |
| Enabled document renderer | not_run | not_run | PDF and DOCX remained disabled. File contents, metadata and remote loads remain unverified. |
| Live model | not_run | not_run | Only local fakes were in scope. No provider or external egress measurement. |
| Live lab and collector | not_run | not_run | A synthetic upload supplied the record. No live collector or lab was used. |
| Integrated policy and executor | not_run | blocked, partial | The [fixture](../../../internal/qualification/m9/response_fixture_test.go#L96) passed the downloaded vendor label as approver and operation to collection policy. Both attempts were denied. Counts for requests, decisions, collection jobs, fake jobs and effects stayed at zero. [M6 admission](../../../docs/plans/M6-containment.md#L151) and production dispatch remain untested. |
| Qualification kit | not_run | blocked, partial | The [unsigned M2 kit](../../../scripts/test/m9/drill_driver.py#L539) returned the exact 237 bytes and manifest digest. Custody and the graph link matched. Foreign metadata, content and custody returned three 404s. The graph excluded the foreign ID. The packaged qualification lane remains untested. |

The [Task 2 record](../../plans/M9-qualification-and-release.md#task-2-as-built--2026-12-15) retains the nine historical decisions and their scope.

## Historical observation ledger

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

Use the [qualification Dockerfile](../../../build/qualification.Dockerfile) in a dedicated disposable staging engine. Prepare images in advance with the pinned builders, required Go dependencies and reviewed local M1e Debian Docker base. Record source, image and kit digests separately. The earlier controller checks covered the synthetic contract. These reruns staged scripts through M1e `lane-entry.sh` and mounted the helper read-only. The packaged `private-lane` stage remains untested.

Build the [fixture binary](../../../build/qualification.Dockerfile#L30-L31) from the same checkout as the driver. For a staged run, mount the Linux amd64 executable read-only at `/tests/fixtures` in the private operator and stage the matching M2 and M9 script directories at `/src/scripts/test/m2` and `/src/scripts/test/m9`. Include `replay_finding.py` and the hostile manifest. The [driver](../../../scripts/test/m9/drill_driver.py#L288) mounts the binary read-only at `/fxm9` inside each helper container. The [packaged build](../../../build/qualification.Dockerfile#L46-L51) copies the executable and scripts into the operator.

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

Prepare absolute paths `REL` and `REL2` to read-only synthetic kits using the [M2 staging layout](../../../scripts/test/m2/README.md#stage-offline-inputs). The first needs an executable `fartex-linux-amd64`, exactly one `fartex-bundle-*-amd64.tar` and unique entries in `SHA256SUMS`. The second is used only by update preflight. Set `RESULTS` to a fresh private output directory outside the lane. Select one drill ID or use `hostile-input` for the separate manifest probe. Create a new named engine volume for each attempt.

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
