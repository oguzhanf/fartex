# M3 Analysis and the Event Lake Implementation Plan

**Owner record, 2026-12-16.** The owner permits a Claude agent to run the M3 rendering-safety browser test. Gate B still needs evidence. Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked.

> **For implementation.** Use superpowers:subagent-driven-development after owner review. Write the named tests first and run each task's container command before and after implementation. Record the failing assertion and the passing result. Give each task a fresh review. A skipped required test leaves its check open.

**Goal.** Analysts can search and inspect the events from a complete lab run in one case, follow matches back to preserved evidence, and see when sources or processing leave gaps.

**Architecture.** Preserve originals and acquisition receipts in the evidence store. Scoped workers claim PostgreSQL jobs, normalize records and publish immutable Parquet segments through a fenced manifest. The API authorizes every read and gives private DuckDB workers bounded typed requests over eligible segments. Sigma and YARA findings feed the existing ledger and portal, while the existing Chainsaw path stays available for Windows EVTX.

**Tech stack.** Go 1.26.12, PostgreSQL 17, `parquet-go` v0.33.1, DuckDB v2.0.1, OCSF 1.10.0, Chainsaw v2.18.1, Sigma and YARA-X v1.25.0, React and TypeScript. Engine and schema pins are proposed in the decision records. Use the existing Linux container deployment, Compose profiles and installer. Qualify both Linux image architectures.

**Spec.** Apply [owner requirements](../owner-requirements.md) 6 and 7, [design goals](../design-goals.md) DG-13, DG-14, DG-16 and DG-18, then [implementation plan](../implementation-plan.md) M3, Components and Review Focus. Also apply source and processing restrictions from the [M2 plan](M2-collection-and-credentials.md) and installation contracts from the [M1e plan](M1e-install-and-deploy.md). The two private research reports supply context below the governing documents.

## Global Constraints

- Purely defensive. No hack-back, no offensive capability.
- No commercial-only software in the product. Every dependency gets a licence-register entry before it is added.
- Runs on Linux, Windows, macOS and Kubernetes, on-prem or in the cloud.
- One portal. Zero visits to an upstream tool console for any required analyst task (DG-5).
- Deploy: 15 minutes or less cold, 2 minutes or less warm, 5 wizard questions or fewer, no hand-edited configuration (DG-1, DG-2).
- Any AI model provider can be brought in. Claude is the default and the reference for testing. Every provider is reached only through the model gateway. Secrets never enter model context.
- Safety never depends on the model. Policy, approval and the executor apply the same way whichever model is in use.
- Evidence text is data. It is never treated as an instruction, by a model or by the portal.
- Every change to a monitored system goes through policy, the approval tier for that action, and the executor.
- Acceptance tests use the owner's live ARTEX deployment against the owner's isolated test lab. ARTEX never targets anything else.
- Other workloads on the build machine are never touched.
- Fable delegates coding to Codex. Claude agents may perform only independent security review and the M3 rendering-safety browser test. Agent names start with model and effort.
- All builds and tests run in containers. GitHub Actions is not used as a test runner.
- Each design goal a milestone touches is checked by a test or a measured lab step.

## Review Focus

| Focus | Gate |
|---|---|
| 1. Hostile text in evidence, portal portion | Synthetic hostile fields stay text in all existing and new views, accessibility labels, graph renderers, clipboard, downloads, CSV and CLI diagnostics. URLs carried by evidence stay plain text. Evidence navigation uses authorized, server-issued IDs. Tasks 7, 8, 9 and 11. |
| 5. Clocks disagree | Preserve raw claimed time, offset, precision, clock basis, observed/ingest times and uncertainty separately. Place unknown time in a visible group. Only disjoint uncertainty intervals establish temporal precedence. A pagination key orders display rows and carries no causal meaning. Tasks 1, 3, 5, 9 and 11. |
| 6. Evidence outpaces processing | Accept bounded work, retain durable originals and deferred intent, expose authorized lag, exercise disk exhaustion, cgroup termination and retry, and reconcile every accepted item or explicit gap. Tasks 2, 4, 8, 10 and 11. |

## Baseline and authority

| Area | Starting point and consequence |
|---|---|
| Detection | `internal/detect/engine.go` defines `Engine.Analyse(ctx context.Context, path string, emit func(Match) error) (Stats, error)`. Chainsaw emits matches, so nonmatching EVTX records need their own parser path. `internal/detect/normalize/` projects matched entities and edges. Keep rule attribution, current M1 runs and existing findings. |
| Collection and custody | `internal/collector/worker.go` preserves enrolled output. `internal/collector/brokered/custody.go`, `internal/evidence/acquisition_manifest.go` and `internal/ledger/brokered.go` implement restricted capture, signed receipts and lease-aware commits. Reuse native acquisition and `(*evidence.Store).OpenRecorded(context.Context, string, int64) (*evidence.Reader, error)` for eligible derived work. Recheck authorization before opening and publishing. Add no acquisition or download rights by indexing. |
| Ledger | `internal/ledger/jobs.go` has skip-locked claims, attempts, retry and heartbeats. Its ordinary lease writes check owner and state. M3 needs generation and live-expiry checks at write time. `internal/ledger/detection_batch.go` has bounded findings, occurrences, entities and edges. `internal/ledger/detection_read.go` pages the existing findings and occurrence timeline. |
| API and portal | `internal/api/session.go` registers `/events` as case SSE and `/timeline` as finding occurrences. Both stay compatible. `CaseWorkspace.tsx`, `TimelinePanel.tsx`, `useTimeline.ts`, `text.ts`, `Shown.tsx` and graph helpers provide the base UI and text primitives. Case membership and evidence-processing/disclosure permissions must constrain new results, statistics, negative results, exports and invalidations. |

| Governing conflict or scope difference | Resolution |
|---|---|
| First report prefers replay without a live exercise. The follow-up asks for a live exercise. | Owner 19 and the master exit test govern. This research run uses synthetic data. An authorized live exercise is a future exit gate. |
| First report makes the owner's Claude use conditional on a free grant. The follow-up uses an approved Claude route. | Owner 5, 17 and 26 govern. Claude is the owner's reference, provider access stays behind the gateway, and the software licence gate applies to software. |
| First report recommends DFIR-IRIS as durable case owner and proposes OpenRelik when worker orchestration grows and Timesketch for a collaborative timeline. | Follow-up and master use a native PostgreSQL case ledger and project portal. M3 keeps the ledger queue and native timeline. IRIS, OpenRelik and Timesketch remain optional future integrations. |
| Follow-up selects Keycloak for OIDC. The master specifies the API's session boundary, with SSO in Team. | Preserve existing first-party sessions here and qualify Team SSO in its deployment milestone. |
| First report suggests OCSF and an ECS projection where needed. The M3 row specifies OCSF. | Implement OCSF and defer ECS to a consumer with a demonstrated requirement. |
| Components specifies embedded DuckDB. Production Go binaries are currently static with CGO off, and the packaged CLI is dynamic. | Propose embedding the engine in a private query-side process, preserve static Go binaries and take placement and packaging to the owner. |
| Components and M1 preserve pinned SigmaHQ DRL-1.1 content. This spike requires clearly open-source candidates. | Evaluate newly proposed code with only open-source engines and synthetic rules. Preserve M1 attribution and carry the documented conditional baseline to the owner before selecting new rule content. |

The first report's deployment drill timings start at case receipt and include a verified artifact. Measure the design-goal cold/warm installer-to-portal clocks independently. Research allows optional fee-free proprietary sensors under applicable terms. The open-source candidate gate here applies to added M3 candidates. The master assigns shared search and scale deployment profiles to M8 and graph assertion semantics to M4.

## Owner decisions

| Decision | Recommended default | Reversal cost / gate |
|---|---|---|
| Event lake writer and DuckDB placement | Pure-Go Parquet writer plus a dedicated DuckDB query executable with prepared bindings; qualify `duckdb-go` confined to that executable. Keep the API and normalizer `CGO_ENABLED=0`. See [lake spike](../decisions/M3-event-lake.md). | Replace writer behind Task 4's contract and check old segments. A SQL engine/process swap requires Task 5 security and performance requalification. Approve isolated embedding and, if needed, a minimal dynamic runtime for that image. The CLI remains a comparator until a safe typed binding path is qualified. |
| Schema, mappings and scope | Pin the OCSF tag in the [mapping spike](../decisions/M3-ocsf.md). Start with explicit class mappings, a generic fallback, preserved native records and separate mapping, parser and lake schema versions. Treat restricted or unclassified material as ineligible until approved for that use. | Build a new mapping generation from originals, compare counts and mapping losses, atomically activate and keep old references resolvable. Changing scope also requires invalidating projections or rebuilding under the new scope. |
| Detection engines and rule content | Keep Chainsaw for EVTX and add a small allowlisted Sigma-to-SQL subset for normalized sources and YARA-X scanning of approved stored evidence. Approve exact pack pins, licences and attribution. See [detection spike](../decisions/M3-detection.md). | Recompile and replay rule packs, compare known matches and gaps, and retain old run metadata. Removing live packs or changing attribution requires explicit historical handling. Change YARA engine behind a typed adapter and rerun parity/limit tests. |
| Queue, limits and disk reserve | PostgreSQL plus generation fencing and transactional intake. Start qualification with 128 queued or active jobs per case, 1,000 globally, two normalizers, one scanner, one query per runner, 45 s lease, 10 s heartbeat and a 10% or 1 GiB free-space floor, whichever is larger. See [worker spike](../decisions/M3-worker-backpressure.md). | Threshold changes are configuration after load and failure tests. An external queue requires moving leases and recovery state while preserving a transactional outbox and reconciliation path. Tune defaults against target provisioned storage and the measured fixture before release. |
| Hostile outputs and export | Adopt the [text spike](../decisions/M3-hostile-text.md) rules. Enable a bounded safe CSV for authorized filtered results with visible escaping, a safe header, and spreadsheet formula neutralization. Native evidence uses the existing attachment path. | The formatter and export are replaceable. Previously downloaded CSV cannot be recalled. Test legacy fields and preserve custody access for exact bytes. |
| Qualification envelope | Approve representative sources, concurrency, case sizes, clocks, and the protected run receipt and ground truth. Qualify both architectures and the DG-13 limits at a named hardware and workload envelope. | Raising the envelope requires fresh measurements. Live approval follows the private S1 process; replay remains repeatable evidence. |

## Shared execution rules

- Use a reviewed source snapshot for every image. Keep scope-specific data, logs and credentials in the disposable test environment. `fxm3-testdb:dev` is the future test image built from the `dbtest` stage of `build/api.Dockerfile`. For browser tests use `fxm3-browser:dev` from Task 7. Future Docker commands presume these task-scoped images and `FXM3_NET` are already prepared in the isolated qualification environment. Set `FARTEX_TEST_DB_URL` from that environment and reject skipped required database tests. Current spikes have their own commands and use only transient resources.
- Use the next free ledger migration number. Task 2 reserves `0021_m3_analysis_queue.sql`, Task 4 reserves `0022_m3_lake_manifest.sql`, Task 6 reserves `0023_m3_detection_provenance.sql` against current head 0020. Reconfirm the head before assigning numbers. Use separate least-privilege logins, additive migrations and fresh/upgrade tests. Keep runtime writers away from existing append-only audit, custody and case events except through authorized operations.
- Scope a segment to one source evidence grant and one mapping generation. Keep the raw object and SHA-256 in custody and record an exact source locator. A segment is derived, reproducible and disposable. Preserve original retention, holds and access policy for derived copies and indexes. Never mount the restricted originals into the query runner. Encrypt and isolate derived storage consistent with deployment policy. Cleanup must honor readers and legal holds.
- Give analysts observed source coverage, unknown coverage, parsed, skipped, queued, deferred, failed and complete states with discrete stable reason codes. A zero result is qualified by the selected window and visible coverage. The API never sends raw backend errors. Limit job payloads to opaque IDs and bounded version keys. Keep credentials, raw text and local paths out of queue messages.
- M3 creates no new model tools. Existing finding and event projections must apply scope, redaction and lineage to M3-derived material. Separate authorization covers local parsing, rule scanning, disclosure in API/UI, download/export and any model use.

| Parallel group | Join condition |
|---|---|
| 1 Event/time, 2 Queue, 7 Text | Owner acceptance in 0. Separate file ownership. |
| 3 Normalization, 4 Parquet, 6 Detection adapters | 3 needs 1. 4 needs 1 and 2. 6 uses a fixture segment while 3 and 4 are underway, then integrates through 5. |
| 5 Query, 9 Portal construction | 5 uses 4's fixture segment. 9 uses the 8 route contract and 7 text projection. |
| 8 API, 9 Portal integration, 10 Fleet | 8 consumes 2, 5 and 7, and 9 integrates after 8. 10 needs 2–6. Serialize intersecting route, roles and migration edits at the specified join points. |
| 11 Exit qualification | Integrate every lane first. Owner and live lab are required for the live result. |

## Tasks

### Task 0. Approve spike decisions and qualification gates

**Serves** DG-13, DG-14, DG-16, DG-18. Owner 6, 7. **Needs owner.** Blocks product work. The live lab is unnecessary for review of the spike measurements.

**Files and interfaces.** Review the five linked decision records and [S4](../decisions/S4-licence-register.md). Create `scripts/test/m3/qualification.json` and `internal/analysis/qualification_test.go` during implementation. No Go service interface is introduced. Pin candidate per architecture, fixture size and digest, engine options, limits, representative query workload, expected coverage and artifact licence status.

- [ ] `TestM3QualificationPins` rejects a missing license or pin, missing architecture, absent tests for RF1/5/6, and a live claim whose receipt is synthetic or absent. Freeze search and portal workload assumptions and record all unmeasured lanes.
- [ ] Review the embedded-engine placement, processing scope, rule pack terms, retention, pressure limits, and run authorization. Sign off the plan before feature coding.

**Container command.** `docker run --rm fxm3-testdb:dev go test ./internal/analysis -count=1 -run '^TestM3Qualification'`

### Task 1. Define event identity, coverage and time

**Serves** DG-13, DG-18. Owner 6, 7. **After 0.** Parallel with 2 and 7.

**Files and interfaces.** Create `internal/analysis/{event,time,event_test,time_test}.go`. Implement `func EventID(ref RawRef) string`, `func ResolveTime(input TimeInput) EventTime`, and `func ProvenBefore(a, b EventTime) bool`. `RawRef` carries `CaseID, EvidenceID, SHA256, Format, Locator string`, `Size int64`. Locators identify a channel/record ordinal or structured path/record offset within the exact object. `TimeInput` carries `Claimed, Zone, Basis string`, `ObservedAt, IngestedAt time.Time`, `Correction, Precision time.Duration`, `ErrorBound *time.Duration`. `EventTime` has `Claimed, Zone, Basis string`, `BestUTC, EarliestUTC, LatestUTC *time.Time`, `ObservedAt, IngestedAt time.Time`, `Precision time.Duration`. Preserve unknown bounds and reject unverified default zone, ambiguous local timestamp and impossible clock values. Subtract measured source offset, widen by precision and measured error. `Event` carries `Ref RawRef`, `ID, SourceID, ParserVersion, SchemaVersion, MappingVersion string`, `Time EventTime`, `ClassUID int32`, `Fields map[string]string`, and bounded `OCSF json.RawMessage`. `Coverage` carries `Parsed, Fallback, Skipped uint64`, verified ranges, reason codes and unknown coverage. Digest a domain-separated encoding of case, evidence object and locator for identity; keep the mapping generation independent.

- [ ] `TestM3EventIdentity` preserves an ID across retry/remap, separates distinct source evidence and locators even for identical bytes, and confirms rejection of invalid or ambiguous locators at validation.
- [ ] `TestM3TimeBounds` verifies explicit offsets, DST ambiguity, measured positive/negative drift, equal or overlapping intervals, missing clock basis, skewed arrival order and bounds at filter edges. Only strictly separated bounds return true from `ProvenBefore`.

**Container command.** `docker run --rm fxm3-testdb:dev go test ./internal/analysis -count=1 -run '^TestM3(EventIdentity|TimeBounds)$'`

### Task 2. Fence the queue and bound admission

**Serves** DG-13, DG-14, DG-18. Owner 6, 7. **After 0.** Parallel with 1 and 7. Independent security review of SQL privileges and fencing.

**Files and interfaces.** Create `internal/analysis/work.go`, `internal/ledger/{analysis_queue,analysis_queue_db_test}.go` and `internal/ledger/migrations/0021_m3_analysis_queue.sql`. Update `internal/ledger/{jobs,roles,roles_upgrade_db_test}.go` and `cmd/fartex-api/migrate.go`. Reuse ordinary `ClaimJob` ordering and M2 brokered generation precedents without changing collection authorization or existing callers. Define `WorkSpec{CaseID, EvidenceID, Kind, Revision string; EstimatedBytes int64}`, `Admission{State, JobID, Reason string; RetryAt *time.Time}`, `Lease{JobID, CaseID, EvidenceID, Kind, Worker, Revision string; Generation int64; ExpiresAt time.Time}`, `Pressure{FreeBytes, ReservedBytes int64; Healthy bool}`, `Outcome{State, Reason string; RetryAt *time.Time}` and `Progress` with visible pending, deferred, active, failed and covered counts, oldest pending UTC, last covered UTC, and reason codes. `(*ledger.DB)` produces `AdmitAnalysis(ctx context.Context, spec analysis.WorkSpec) (analysis.Admission, error)`, `ClaimAnalysis(ctx context.Context, kind, worker string, limits analysis.Pressure) (*analysis.Lease, error)`, `RenewAnalysis(ctx context.Context, lease analysis.Lease) (analysis.Lease, error)`, `FinishAnalysis(ctx context.Context, lease analysis.Lease, result analysis.Outcome) error` and `AnalysisProgress(ctx context.Context, caseID, actorID string) (analysis.Progress, error)`.

- [ ] `TestM3AdmissionAtomic` races writers at both quotas, checks one job per intent, fairness across cases, durable deferred intent and separate rejection before upload acceptance. Commit reserve/capacity and intent in one narrow transaction. Persist at most one pending intent per kind and revision per authorized evidence. Limit versions per case and total evidence admission separately, so deferred work has a bound. Dispatch deferred items without polling scans of the entire evidence list.
- [ ] `TestM3LeaseFence` stops an attempt, lets it expire before and after replacement, reuses the worker name and rejects both stale renew and stale terminal writes. PostgreSQL supplies current time and a monotonic generation. Lease retry delay is bounded, includes jitter, and expiry/exhaustion includes both queued and running states. A serialized commit must verify generation, kind, worker, scope and live expiry before committing.
- [ ] `TestM3QueueRoleAndLag` verifies role-restricted claims, evidence and actor filtering for counts, bounded lease attempts, debounced case invalidations on progress state changes and idempotent redispatch. DB unavailability stops admission and claim. Existing readers keep the last known status visibly marked stale.

**Container command.** `docker run --rm --network "$FXM3_NET" -e FARTEX_TEST_DB_URL fxm3-testdb:dev go test ./internal/ledger ./cmd/fartex-api -count=1 -p 1 -run '^TestM3(AdmissionAtomic|LeaseFence|QueueRoleAndLag)$'`

### Task 3. Parse and normalize authorized source records

**Serves** DG-13, DG-14, DG-18. Owner 6, 7. **After 1.** Parallel with 2, 4 and 7 once their direct dependencies pass. No live access for implementation tests.

**Files and interfaces.** Create `internal/analysis/ocsf/{normalize,evtx,linux,kubernetes,imported,normalize_test,fixtures_test}.go`, `deploy/analysis/ocsf-pin.json` and `deploy/analysis/mappings.json`. Consume `analysis.RawRef`, `analysis.TimeInput` and `OpenRecorded`. `func Normalize(ctx context.Context, input Input, src io.ReaderAt, size int64, emit func(analysis.Event) error) (analysis.Coverage, error)` returns coverage even when parsing is partial. `Input` holds `Ref analysis.RawRef`, validated source identity, format, mapping pin, and clock metadata. Use existing bounded EVTX framing in `internal/detect/evtx/evtx.go` where the interface fits. Keep true detection and provenance distinct. Don't use a match emitter as an all-event parser. Treat fixed Linux state snapshots as observations, Kubernetes control-plane audit as distinct from pod logs, and unknown imports as explicit fallback or unsupported according to the pinned crosswalk. Avoid archive extraction in the query runner and honor M2's staging bounds and restricted classification before parsing.

- [ ] `TestM3NormalizeSourceMatrix` feeds Windows Security/System/Sysmon and collector exports, Linux journal/audit/state, Kubernetes events and pod log records, and recognized native export fixtures. Verify class and field semantics, loss accounting, all eligible records including nonmatches, stable locators that resolve to exact originals, and manifest/parser/mapping pin provenance. Count unsupported and malformed rows with reasons.
- [ ] `TestM3NormalizeBounds` aborts on cancellation and decompression limits, never emits partial invalid rows, and covers unknown class, access denial and uncertain time. Verify archived restricted bytes never reach this ordinary parser. Versioned mapping replay produces a new derived generation with stable raw references.

**Container commands.** `docker run --rm fxm3-testdb:dev go test ./internal/analysis/ocsf -count=1 -run '^TestM3Normalize'` and `docker run --rm fxm3-detect-test:dev go test ./internal/detect/chainsaw -count=1 -run '^TestM3EVTXDumpCoverage$'`. Build the latter from the new `m3-testenv` stage of `build/detect.Dockerfile` using `testsrc` and the existing pinned binary from `fetch`. Use generated EVTX only in this lane.

Use `internal/detect/chainsaw/{dump,dump_test}.go` for an all-record `(*Dumper).Dump(ctx context.Context, path string, emit func(json.RawMessage) error) (DumpCoverage, error)` adapter. The candidate invokes pinned Chainsaw `dump --jsonl` on one generated input path. Run structural checks first and maintain a separate gap for each reported or structurally unreadable chunk. Count eligible records against the framing report, and fail or record a gap when a locator cannot be reconciled. `TestM3EVTXDumpCoverage` requires exact positive and nonmatching record counts and detects missing or repeated ordinals and malformed JSONL. [Pinned Chainsaw source](https://raw.githubusercontent.com/WithSecureOpenSource/chainsaw/v2.18.1/src/main.rs)

`evidence.Reader` is streaming. For a parser that needs `io.ReaderAt`, create `internal/analysis/ocsf/input.go` with `func StageVerified(ctx context.Context, store *evidence.Store, ref analysis.RawRef, scratchDir string, maxBytes int64) (*os.File, error)`. It uses `(*evidence.Store).CopyToExpect(ctx context.Context, hash, dest string, maxBytes, recordedSize int64) (int64, error)` into a generated private path, opens one read-only descriptor and leaves unlinking to the attempt's scratch cleanup. Validate recorded size and current authority before staging. Extend `TestM3NormalizeBounds` to exercise integrity and size failure before decoding.

### Task 4. Publish immutable Parquet segments and manifests

**Serves** DG-13, DG-14, DG-18. Owner 6, 7. **After 1 and 2.** Parallel with 3 and 7. Independent review of file and publication boundaries.

**Files and interfaces.** Create `internal/analysis/segment.go`, `internal/analysis/parquet/{writer,writer_test}.go`, `internal/ledger/{lake_manifest,lake_manifest_db_test}.go` and `internal/ledger/migrations/0022_m3_lake_manifest.sql`. `Segment` carries `ID, CaseID, EvidenceID, GenerationID, ScopeRevision, SHA256, StorageKey, SchemaVersion, MappingVersion string`, `Rows, Bytes int64` and bounded clock statistics. `func OpenWriter(ctx context.Context, root *os.Root, spec BuildSpec) (*Writer, error)`, `(*Writer).Append(ctx context.Context, batch []analysis.Event) error`, `(*Writer).Seal(ctx context.Context) (analysis.Segment, error)`, `(*Writer).Abort() error`, and `(*ledger.DB).PublishSegment(ctx context.Context, lease analysis.Lease, segment analysis.Segment, coverage analysis.Coverage) error`. `BuildSpec` binds lease scope, deterministic segment ordinal, version, maximum rows and bytes. Use bounded row groups and Zstd according to spike results. Keep segment paths generated and validate checksum, rows and size. Use file `fsync`, atomic rename and parent directory `fsync` before fenced manifest publication. No discovery by scanning user paths or opening unpublished files. An expired worker may leave an orphan only. Recover via deterministic identity, hash/version check and bounded orphan sweep after grace/reader protection. Final activation makes one fully accounted generation visible per evidence, with explicit partial status where appropriate. Prior generation stays readable to authorized links/cursors while retained.

- [ ] `TestM3ParquetReadback` compares schema, values, max row groups, time bounds and digest across new and prior generation samples. Cross-check on the query image in Task 5. Reject mixed case, evidence and scope before file publication.
- [ ] `TestM3ManifestCrashAndDiskFull` forces ENOSPC during write, sync and rename, lost lease after rename, ambiguous database commit and incomplete generation. Assert zero orphan visibility, correct restart totals, old generation readability and originals unchanged. Distinguish query scratch limits from evidence disk exhaustion.

**Container command.** `docker run --rm --network "$FXM3_NET" -e FARTEX_TEST_DB_URL fxm3-testdb:dev go test ./internal/analysis/parquet ./internal/ledger -count=1 -p 1 -run '^TestM3(ParquetReadback|ManifestCrashAndDiskFull)$'`

`(*ledger.DB).ActivateLakeGeneration(ctx context.Context, lease analysis.Lease, generationID string, coverage analysis.Coverage) error` validates the ordered segment set and its durable checksums and makes it visible in the same transaction as normalization completion and the authorized invalidation record. Keep a retryable intent until the activation commits. Verify ambiguous outcomes by generation ID. Evidence or scope retirement invalidates matching manifests before background cleanup.

### Task 5. Run bounded, authorized event queries

**Serves** DG-13, DG-14, DG-18. Owner 6, 7. **Contract after 1, implementation after 4.** Parallel with 3, 6 and 7 using the fixture segment contract. Independent query isolation review.

**Files and interfaces.** Create `internal/analysis/query.go`, `internal/lakequery/{client,broker,runner,sql,runner_test,integration_test}.go`, `cmd/fartex-lake-query/main.go` and `build/lake-query.Dockerfile`. `Query` has `From, To *time.Time`, `IncludeUnknown bool`, `EqualField, EqualValue, Contains string`, `Limit int`, `Cursor string`. `QueryPage` provides `Events []Event`, `NextCursor string`, `Coverage Coverage`, `SnapshotID string`. `Snapshot` binds actor, case, scope revision and bounded authorized manifest IDs. Implement `(*ledger.DB).QuerySnapshot(ctx context.Context, caseID, actorID string, q analysis.Query) (analysis.Snapshot, error)` and `(*ledger.DB).RecheckQuerySnapshot(ctx context.Context, snap analysis.Snapshot) error` in `internal/ledger/lake_query.go`. `(*lakequery.Client).Search(ctx context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error)` dispatches an authenticated private request, and `(*lakequery.Client).GetEvent(ctx context.Context, snap analysis.Snapshot, eventID string) (analysis.Event, error)` uses authorized files and the exact ID. A short-lived opaque keyset binds filter, snapshot and actor, sorts known rows by UTC estimate and stable event ID, and puts uncertain/unknown time in a distinct display state. Bound snapshot cardinality, time window, scanned bytes, parallel queries, response bytes and deadline. Recheck authority/snapshot on every page and before response publication. Surface a stale cursor explicitly. Return incomplete coverage at the limit or require a narrower query. Bind every scalar parameter; a substring is literal, including `%` and `_`. Use approved fields, fixed SQL templates and an enumerated manifest path resolver. No analyst SQL.

- [ ] `TestM3QueryIsolation` validates cross-case, cross-source and post-revocation denial in returns, cursors, counts, coverage, caches and read cancellation. Test crafted scalar values, paths, traversal, symlinks, loads and network accesses against the hardened process. Verify the allowed Parquet scan as a positive control. Remove external extensions and autoload/install, lock settings, block unrestricted file reads at the engine and mount boundary, and deny child egress. Stage only authorized files for a query in the engine's private view. Keep the broker's request channel separate from the runner's network namespace.
- [ ] `TestM3QueryCommonWorkload` compares interval overlap, equality and literal substring, and checks stable pagination across equal stamps, concurrent append and scope change. `IncludeUnknown` adds a separate unknown-time group, including records with no justified bounds. The portal requests it by default. On seeded 1M/10M data record cold/warm time-range, equality and substring distributions, rows, memory peak and engine behavior at cgroup limit. Reject any named DG-13 common query exceeding 1 s within the approved qualification workload. Record other workloads separately.

For the local profile use an authenticated broker and an engine worker on a private Unix socket with filesystem access limited to its request scope. Use separate engine and broker service identities. Open an isolated engine context for each scope. Supply exact staged Parquet paths and disable external access, extension auto-install and autoload, community and unsigned extensions and persistent secrets. Lock settings with no analyst-controlled exceptions. Test a normal local Parquet scan as the positive control and reject unregistered file, extension and configuration operations. Verify a pinned minimal runtime for any native libc dependencies. [DuckDB configuration](https://www.duckdb.org/docs/2.0/configuration/overview)

**Container command.** `docker run --rm --network "$FXM3_NET" -e FARTEX_TEST_DB_URL -e FXM3_QUERY_URL fxm3-testdb:dev go test ./internal/lakequery -count=1 -run '^TestM3Query'` Use the prepared `fxm3-lake-query:dev` candidate with `FXM3_QUERY_URL` set to its private test endpoint.

### Task 6. Evaluate Sigma and YARA and preserve detection provenance

**Serves** DG-13, DG-14, DG-18. Owner 6, 7. **After 1 and 2.** Compiler and scanner adapters run in parallel with 3 and 4. End-to-end uses 5. Independent rule and worker security review.

**Files and interfaces.** Create `internal/analysis/detection.go`, `internal/detect/lakesigma/{compile,engine,compile_test,engine_test}.go`, `internal/detect/yara/{runner,runner_test}.go`, `internal/ledger/{lake_detection,lake_detection_db_test}.go`, `internal/ledger/migrations/0023_m3_detection_provenance.sql`, `cmd/fartex-yara/main.go`, `build/yara.Dockerfile`, `deploy/analysis/rule-packs.json` and first-party licensed synthetic `deploy/analysis/qualification-rules/{sigma.yml,yara.yar}`. Define `FindingMatch` with `RuleID, RuleDigest, RuleVersion, EngineVersion, MappingVersion, CanonicalDetectorID, EventID string`, `Authors []string`, `Ref RawRef`, and optional typed file-match byte offsets. `func Compile(pack RulePack, fields FieldMap) (Program, CompileReport, error)` accepts vetted YAML and compiles a bounded typed predicate plan, identifying unsupported rules and modifiers. `(*lakesigma.Engine).Evaluate(ctx context.Context, snap analysis.Snapshot, program Program, emit func(analysis.FindingMatch) error) (analysis.Coverage, error)` delegates approved predicates to Task 5's runner via `(*lakequery.Client).Evaluate(ctx context.Context, snap analysis.Snapshot, plan analysis.RulePlan, emit func(analysis.FindingMatch) error) (analysis.Coverage, error)`. Define `RulePlan` in `internal/analysis/detection.go`, and add its adapter in `internal/lakequery/rules.go` in this task. `(*yara.Runner).Scan(ctx context.Context, ref analysis.RawRef, src io.Reader, emit func(analysis.FindingMatch) error) (analysis.Coverage, error)` accepts verified, eligible bytes and pinned rule IDs, using generated filenames in private scratch. `(*ledger.DB).AddLakeMatches(ctx context.Context, lease analysis.Lease, matches []analysis.FindingMatch) error` verifies evidence, versions and live lease and projects to the existing findings and occurrences. Preserve M1 attribution and entity/edge semantics. Merge engines on a reviewed canonical detector-equivalence ID and exact locator only. Where equivalence is unknown, show both with independent provenance and avoid calling them independent corroboration.

- [x] `TestM3SigmaSemantics` compares equality, wildcard escaping, absent/null, case folding, numeric width, boolean combinations and allowed modifiers with a fixture oracle. Reject unsupported correlation or regex and show explicit coverage by rule and source. Verify rule metadata and bound match output; count truncated matches visibly.
- [x] `TestM3YaraSandbox` checks correct positive and negative controls, timeout, malformed input, output cap and memory failure. Run as non-root with read-only input, no network, no container socket and no credentials. Use a private request channel, supervisor deadline and bounded scratch and outputs. A timeout or failure produces a partial or failed receipt.
- [x] `TestM3DetectionLineage` replays overlapping Chainsaw and lake results and rejects stale writes. Prove one equivalent occurrence with separate engine receipts, correct evidence links and author credits, and existing finding/timeline/graph reads. Compare rule-set seconds and count parity on synthetic 1M/10M events and approved synthetic file samples.

**Container command.** `docker run --rm --network "$FXM3_NET" -e FARTEX_TEST_DB_URL -e FXM3_QUERY_URL -e FXM3_YARA_URL fxm3-testdb:dev go test ./internal/detect/lakesigma ./internal/detect/yara ./internal/ledger -count=1 -p 1 -run '^TestM3(Sigma|Yara|DetectionLineage)'`

Compile vetted YAML with the existing `go.yaml.in/yaml/v4` pin during pack preparation. Reject duplicate keys, aliases, unknown fields and unbounded inputs. Use a typed, versioned compiled form at runtime. Keep generated first-party pack fixtures under the project licence. Reuse the S4 review for selected content and preserve rule authorship in every match and export.

### Task 7. Harden existing text surfaces and CSV primitives

**Serves** DG-13, DG-16, DG-18. Owner 6, 7. **After 0.** Parallel with 1–6 where their dependencies permit. Independent review of browser sinks.

**Files and interfaces.** Create `internal/safetext/{projection,projection_test}.go`, `internal/analysis/export/{csv,csv_test}.go`, `internal/api/hostile_text_test.go`, `internal/launcher/hostile_text_test.go`, `web/portal/src/hostileText.test.tsx`, `scripts/test/m3/{browser.Dockerfile,hostile.browser.mjs}`. Update `internal/safetext/safetext.go`, `internal/api/{cases,collections,evidence,brokered_download,entities,events,findings,graph,investigations,reach}.go`, `internal/launcher/up.go`, `web/portal/src/{text.ts,Shown.tsx,ui.tsx,detect.ts,evidence-text.test.ts,text.test.ts}`, `web/portal/src/workspace/{FindingInspector,Inspector,tables,TimelinePanel}.tsx` and `web/portal/src/graph/{GraphView,HostsMap,Cards}.tsx`. Review all other sites in the [sink inventory](../decisions/M3-hostile-text.md) with the same fixture suite. `func Project(s string, maxRunes, maxBytes int) (Text, error)` returns bounded typed plain runs, visible escape codepoints and truncation flag. `func Terminal(s string, maxBytes int) string` escapes terminal controls. `func WriteCSV(ctx context.Context, w io.Writer, header []string, next func(context.Context) ([]string, error), maxRows int) error` uses fixed server-owned headings and safe spreadsheet cells with explicit caps. Use `encoding/csv` for delimiter, quote and newline correctness, and visibly prefix every untrusted text cell with `Text: ` before quoting. Keep project-owned evidence links separate from displayed text. Retain the original attachment bytes and set safe names, `attachment` and `nosniff`. [OWASP browser output controls](https://cheatsheetseries.owasp.org/cheatsheets/Cross_Site_Scripting_Prevention_Cheat_Sheet.html) · [OWASP CSV injection](https://community.owasp.org/attacks/CSV_Injection)

- [ ] `TestM3HostileAPIFrames` passes HTML, URL schemes, bidi marks, byte expansion, controls and malicious keys through JSON/SSE, downloads, nested fields, errors and authorization-sensitive routes. Assert bounded output and stable identity, no raw active control bytes, no header injection, invisible or literal escape-lookalike distinction in typed fields, safe attachment, and byte-exact custody reads. Keep compatibility for authorized legacy response shapes.
- [ ] `TestM3CSVFormulaAndTerminal` checks cell quoting and formula prefix handling after leading whitespace or controls, visible ESC/CSI/OSC/C1 in logs, coherent UTF-8 and byte caps. Preserve a separately authorized exact-byte route to originals.
- [ ] `hostile.browser.mjs` opens each view in the sink inventory and asserts zero script execution, remote image/navigation fetches or attacker-controlled anchors. Check display, tooltip, accessibility names, Canvas labels, clipboard, downloads, keyboard focus and truncation on mixed RTL and LTR fixtures.

**Container commands.** `docker run --rm fxm3-testdb:dev go test ./internal/safetext ./internal/analysis/export ./internal/api ./internal/launcher -count=1 -run '^TestM3(Hostile|CSVFormulaAndTerminal)'` and `docker run --rm --network "$FXM3_NET" -e FXM3_PORTAL_URL fxm3-browser:dev node /tests/hostile.browser.mjs`. Pin and register the exact browser runner and browser distribution before addition.

### Task 8. Expose search, chronology, progress and export through the API

**Serves** DG-13, DG-14, DG-16, DG-18. Owner 6, 7. **After 2, 5 and 7.** Parallel with 6 and UI construction under the route contract. Independent authorization review.

**Files and interfaces.** Create `internal/api/{analysis_routes,analysis_views,analysis_routes_db_test}.go`. Update `internal/api/{session,server,events,evidence}.go`. Consume Task 2 progress, Task 5 query and Task 7 output contracts. `type EventReader interface { Search(context.Context, analysis.Snapshot, analysis.Query) (analysis.QueryPage, error); GetEvent(context.Context, analysis.Snapshot, string) (analysis.Event, error) }`. Register `GET /api/v1/cases/{id}/event-records`, `GET /api/v1/cases/{id}/event-records/{event}`, `GET /api/v1/cases/{id}/event-records.csv` and `GET /api/v1/cases/{id}/analysis-progress`. Search accepts `from`, `to`, `equal_field`, `equal_value`, `contains`, `include_unknown`, `limit`, and `cursor`. Default to 100 rows and cap at 200. Return `{items, next_cursor, coverage, snapshot_id}` with time bounds and authorized raw locators. Detail returns one event with its evidence reference. Progress returns `{state, pending, deferred, active, failed, covered, oldest_pending_at, last_covered_at, reason}`. Use the same query for the event timeline and retain the existing finding occurrence route. Materialize at most 10,000 export rows within a 16 MiB bound. Recheck authorization before sending the buffer and return a filter-too-wide response if either cap would be exceeded. Return bounded client-safe errors and `Retry-After` for saturation. Invalidate progress and event queries by case SSE with no raw content. Distinguish pending, partial, unavailable and complete/empty.

- [x] `TestM3AnalysisRouteScope` checks anonymous and cross-case denial, hidden source leakage via counts/timing-independent response shape, poisoned IDs, forged cursor, revocation before serialization/export and authorized evidence pivots. Verify cache behavior, attachment headers and stale cursor status.
- [x] `TestM3ProgressAndTimelineAPI` checks admitted, deferred, blocked disk, failed, retried, unknown time, partial and completed states, read-only stale visibility during worker outage, valid UTC offset display data, correct limit and retry status, and unchanged existing finding timeline and SSE framing.

**Container command.** `docker run --rm --network "$FXM3_NET" -e FARTEX_TEST_DB_URL fxm3-testdb:dev go test ./internal/api -count=1 -run '^TestM3(AnalysisRouteScope|ProgressAndTimelineAPI)$'`

### Task 9. Show events, clock uncertainty and processing lag in the case

**Serves** DG-13, DG-14, DG-16, DG-18. Owner 6, 7. **After 1 and 7.** Parallel with 6 and 8 using the route contract. Integration after 8.

**Files and interfaces.** Create `web/portal/src/analysisApi.ts`, `web/portal/src/workspace/{EventSearch,EventInspector,AnalysisProgress}.tsx`, `web/portal/src/workspace/{useEventSearch,eventChronology,analysisPagination.test,analysisChronology.test}.ts` and `scripts/test/m3/analysis.browser.mjs`. Update `web/portal/src/workspace/{CaseWorkspace,TimelinePanel,tables}.tsx`, `web/portal/src/{events.ts,styles/app.css}`. Consume the Task 8 API. Produce `fetchEvents(caseId: string, query: EventQuery, signal: AbortSignal): Promise<EventPage>` and `fetchAnalysisProgress(caseId: string, signal: AbortSignal): Promise<AnalysisProgressView>` in `analysisApi.ts`. Reuse `DataTable`, current case selection, evidence inspector routing, and authorized SSE invalidation. Show a dense result table, visible timezone, elapsed time plus UTC watermark for lag, reusable filters and no modal wait. Preserve last successful data during a recoverable query with stale status. On case switch or revocation, cancel reads and clear scoped cached content. In a timeline, show estimate and range together when known, unknown time separately, and group overlapping visible entries as order uncertain. Carry overlap across page boundaries and never infer causal ordering from sort order. Use known, targeted, authenticated and compromised only for their distinct meanings.

- [ ] `analysisPagination.test.ts` verifies stale filter/case replies cannot overwrite current rows, cursor cancellation restores focus, and committed SSE invalidation refreshes only affected state.
- [ ] `analysisChronology.test.ts` verifies explicit zone, overlap across cursor pages, unknown time, DST fixtures and out-of-order arrivals. Use accessible text cues and semantic severity/state color, no decorative motion.
- [x] `analysis.browser.mjs` times user input to responsive paint (100 ms), common request to presented result (1 s) and committed finding to paint (2 s), checks state changes, density at 13-inch viewport, and evidence pivot, and confirms a stalled search leaves case and portal controls usable. Log individual timings along with p50/p95 and the worst observed value in the tested workload. See Gate C in the [synthetic browser rerun](#as-built--synthetic-browser-rerun-15-december-2026) for the fixture samples and percentiles.

**Container commands.** `docker run --rm fxm3-portal:dev npm test -- analysisPagination analysisChronology` and `docker run --rm --network "$FXM3_NET" -e FXM3_PORTAL_URL fxm3-browser:dev node /tests/analysis.browser.mjs`. Build `fxm3-portal:dev` from the `portal` stage of `build/api.Dockerfile` using the reviewed future implementation snapshot.

### Task 10. Wire the fleet into deployment and exercise pressure recovery

**Serves** DG-13, DG-14, DG-18. Owner 6, 7. **After 2–6.** Parallel with 8 and 9. No live targets. Independent install, isolation and recovery review.

**Files and interfaces.** Create `internal/analysis/worker/{worker,worker_test}.go`, `cmd/fartex-analysis/main.go`, `build/analysis.Dockerfile`, `internal/launcher/m3_analysis_test.go` and `scripts/test/m3/{pressure.sh,stack.sh}`. Update `deploy/compose/{kit,podman}.yaml`, `internal/launcher/{compose,install,up,backup,restore}.go`, `cmd/fartex-api/migrate.go` and `scripts/release/build.sh`. A `(*Worker).Run(ctx context.Context) error` orchestrates claim, bounded read/parse batches, renew, stage, fenced publish, rules and terminal outcome. Define `func (w *Worker) RunOne(ctx context.Context) (bool, error)` for integration tests. Wire enrolled, imported and brokered eligibility after custody commit using `internal/ledger/{evidence,collections,brokered}.go` and a reconciliation pass. Add no restricted-category auto-processing. Start with fair service-level concurrency and separate pressure budgets for intake, normalization, rule scanning and query. Use dedicated network and storage permissions, read-only roots, non-root UIDs, no worker socket, capped scratch and memory per lane. Start and stop analysis independently of existing case/custody access. Gate startup via the coordinated migration. Reconcile manifest and evidence after offline restore; include exact digests, licence obligations and rebuild instructions in release artefacts.

- [x] `TestM3FleetRecovery` kills a writer before and after publish, kills query under cgroup cap, restarts PostgreSQL and forces stale lease contention. Require one complete or explicitly partial visible generation and no duplicate findings. Query and old committed results stay available where their own resources survive. Reconcile every input with accepted, processed, deferred, failed or rejected totals.
- [ ] `TestM3InstallIntegration` verifies amd64 and arm64 digests, UID, mount ACL, egress denial, image licence artefacts, migration, install rollback and offline release/backup restore on disposable engines. The release script currently calls out an arm64 Chainsaw packaging gap. Qualify an arm64 build from the pinned source with matching-source obligations in this task before claiming an arm64 full stack.
- [x] `pressure.sh` drives sustained ingress above measured processing throughput, fills only a private bounded mount, applies a container memory limit, checks resume, and compares evidence hashes, queue bounds, retry checkpoints and portal/API progress. Keep DB state and app scratch on independently reserved capacity so disk pause can still be recorded.

**Container commands.** `docker run --rm --network "$FXM3_NET" -e FARTEX_TEST_DB_URL fxm3-testdb:dev go test ./internal/analysis/worker ./internal/launcher -count=1 -p 1 -run '^TestM3(FleetRecovery|InstallIntegration)$'` and `sh scripts/test/m3/pressure.sh` from the disposable test controller, running product checks inside its test containers.

### Task 11. Qualify the complete defender path

**Serves** DG-13, DG-14, DG-16, DG-18. Owner 6, 7, 19. **After 3, 6, 8, 9 and 10.** Synthetic and recorded replay first. Live lane needs owner approval and the lab.

**Files and interfaces.** Create `scripts/test/{m3-exit.sh,m3/Dockerfile,m3/reconcile.mjs,m3/receipt.mjs}`, `internal/analysis/m3exit/exit_test.go` and `scripts/test/m3/ground-truth.schema.json`. No production Go signature. The runner consumes authorized API/portal routes, a protected ground-truth manifest, run receipt, isolation receipt and case ID. It exports scope-safe timings, per-source reconciliation, clock cases, hostile sink results, pressure evidence and a machine-readable exit status. A protected raw evidence record is linked via its authorized server identifier.

- [ ] `TestM3ExitReconciliation` requires an independent ground-truth record for each required source and matches parser outcomes, Lake presence, search and chronological display, source locators and hashes. Catch unexplained missing sensors/events, duplicates and mislabeled temporal precedence.
- [ ] `TestM3ExitRejectsReplayAsLive` fails if the receipt is missing, names a different case or fixture mode, lacks valid scope attestation or has stale isolation. Keep isolated qualification reports and distinguish an exercise stimulus receipt from any detector assertion.

**Known gap (2026-12-16).** Despite the separate Gate C timings, [receipt.mjs:50–55](../../scripts/test/m3/receipt.mjs#L50-L55) hardcodes `skip` for `hostileBrowser`, `chronologyBrowser`, `paintTimings` and `arm64`. The controller reports `incomplete` and `milestone: false`.

**Container commands.** `docker run --rm fxm3-testdb:dev go test ./internal/analysis/m3exit -count=1 -run '^TestM3Exit'` and `sh scripts/test/m3-exit.sh synthetic` in the disposable test controller before attempting the owner-authorized `live` lane.

## What can be verified without the lab

| Inputs | Check and remaining dependency |
|---|---|
| Deterministic synthetic Windows-style 1M/10M corpus, generated EVTX, Linux journal/audit, Kubernetes event/log and bounded imported-export fixtures | Normalization, raw locators, type and time bounds, SQL semantics, Parquet parity and size, process isolation, rule coverage, backpressure, crash balance and browser rendering. Can qualify the full synthetic workflow and packaging without access to the Windows lab. |
| Timestamp-preserving, authorized recorded defender-side evidence with a frozen checksum manifest | Replay original sequencing and offsets, test delayed visibility, establish parser/engine parity on recorded schema variants and verify repeatable evidence-linked results. Retain collection gaps and mark fixture coverage honestly. Use a read-authorized fixture store during future qualification. |
| Authorized full live lab run | Real collection transport and source availability, offsets and retention, event-to-ingest and ingest-to-finding with independently observed ground truth, the live portal handoff, and the M3 milestone exit. Review Focus 1 and pressure failure drills can run in disposable containers; record their results alongside the live case. |
| Disposable Linux and kind targets, macOS hardware, native arm64 runner | Source-specific transport or architecture qualification under separately authorized lanes. A Windows lab exercise cannot confirm them. Unsupported source or architecture remains explicitly unqualified. |

## M3 exit test

> A full lab run is parsed, searchable and on the timeline. Review Focus 1 (portal), 5 and 6 pass.

Deploy fartex via its installer into the isolated qualification environment. The operator supplies S1 approval and a fresh isolation receipt and records the expected model spend if the exercise uses a model. The private lab process supplies the authorized stimulus and independent ground truth. The following outline drives the defender verification only. Task 11 supplies the named scripts and Task 10 supplies the disposable pressure environment. Configure `FXM3_INPUT` as a directory holding `receipt.json` and `ground-truth.json`, `FXM3_RESULTS` as a writable result directory, `FXM3_PORTAL_URL` as the authorized test endpoint and `FXM3_SESSION_FILE` as the protected short-lived test session file. Set `FXM3_NET` to the disposable test network and load the reviewed `fxm3-exit:dev` image. Provide only opaque case IDs and ISO times in portable reports.

```sh
#!/bin/sh
set -eu
mode=${1:?pass synthetic, replay or live}
case "$mode" in synthetic|replay|live) ;; *) exit 2 ;; esac
: "${FXM3_NET:?}" "${FXM3_INPUT:?}" "${FXM3_RESULTS:?}"
: "${FXM3_PORTAL_URL:?}" "${FXM3_SESSION_FILE:?}"
exit_check() {
  docker run --rm --network "$FXM3_NET" --read-only --tmpfs /tmp:size=256m \
    -e FXM3_PORTAL_URL \
    -v "$FXM3_INPUT:/input:ro" -v "$FXM3_RESULTS:/results" \
    -v "$FXM3_SESSION_FILE:/session:ro" fxm3-exit:dev node "$@"
}
exit_check /tests/receipt.mjs "$mode" /input/receipt.json /input/ground-truth.json
exit_check /tests/reconcile.mjs "$mode" /input/ground-truth.json /results
exit_check /tests/hostile.browser.mjs /results/focus-1.json
exit_check /tests/analysis.browser.mjs /results/focus-5-and-dg13.json
sh scripts/test/m3/pressure.sh "$FXM3_RESULTS"
exit_check /tests/receipt.mjs verify-results /results "$mode"
```

Require independent expected observations to match the preserved, derived and shown counts or recorded accountable gaps. Check retained hashes after replay and pressure, expected rule matches with attribution and evidence, search and timeline visibility of nonmatches, late and uncertain clocks, portal sinks and exact query bounds. Require zero upstream-console visits for analyst work, and fail any missing test result, unrestricted disclosure or invalid live receipt. Record the lane and coverage in each result.

## As built

Task 1 uses the recommended defaults provisionally while Task 0 awaits owner acceptance. The envelope carries parser, schema and mapping versions independently. The OCSF 1.10.0 recommendation and the pure-Go Parquet writer and dedicated DuckDB query process remain decisions for their consuming tasks. Task 1 adds the analysis contracts using the standard library.

- `EventID` hashes the versioned, length-prefixed case, evidence ID, original SHA-256 and canonical record locator. `RawRef.Validate` accepts record ordinals under a relative channel or structured path, and zero-based byte offsets in an object or named member. Path components use canonical URL escaping. Parsers verify record existence and bound member-relative offsets against decoded member size.
- `Event.Validate` checks custody identity and caps an optional OCSF JSON object at 64 KiB. `Coverage` keeps mutually exclusive parsed, fallback and skipped counts, inclusive verified UTC ranges, stable reason codes and an explicit unknown-coverage flag.
- `ResolveTime` accepts an explicit RFC 3339 offset or a local timestamp with a caller-verified numeric or IANA zone. Unknown offsets, ambiguous or nonexistent local times and invalid clock inputs leave UTC time unresolved. Valid inputs retain an estimate and, when measured error is known and the endpoints are representable, closed bounds widened by precision plus measured error. `ProvenBefore` requires strict separation of valid intervals.
- The tests-only run failed compilation on missing contracts. With inert implementations in a disposable copy, `TestM3EventIdentity` reported an empty ID and accepted invalid locators. `TestM3TimeBounds` reported a missing UTC estimate and failed to prove precedence across a one-nanosecond gap. Both named tests passed with the implementation. Fourteen individual guard mutations were caught, reverted and followed by a passing run.

The resumed verification used a single reviewed checkout snapshot, one running container at a time, a 4 GiB container limit and `go test -p 2` with sequential package invocations for both module suites. The runner loaded the repository's pinned Go 1.26.12 and PostgreSQL 17.12 images under temporary `fxm3a` names. The module suites used `CGO_ENABLED=0` and disposable PostgreSQL on loopback in the same container. An initial SQL_ASCII fixture caused two Unicode-related API test failures. Both passed after recreating the fixture with UTF-8.

| Check | Result |
|---|---|
| Task 1 tests with the plan selector | 25 test and subtest passes across the two named tests, zero failed or skipped |
| Race detector on `./internal/analysis` | 25 test and subtest passes, zero failed or skipped |
| Whole module, default build | 2,086 test and subtest passes, zero failed, 15 skipped |
| Whole module, `fartex_fake` | 2,100 test and subtest passes, zero failed, 15 skipped |
| Whole-module `go vet` | Passed for Linux, Windows and Darwin amd64 |
| `gofmt` on the four Task 1 Go files | Passed |

Each module suite ran 45 package invocations, including six packages with no tests. The 15 skips in each suite were the optional kind, OpenSSH, Chainsaw and EVTX fixture tests and one script-mode test that needs the Git index. The Windows and Darwin checks were cross-vet runs. All `fxm3a` containers, images, networks and volumes were removed.

### Task 2

Task 2 uses the recommended defaults provisionally while Task 0 awaits owner acceptance. Migration 0021 reserves up to 128 queued or active jobs per case and 1,000 installation-wide. It gives normalization two concurrent leases and scanning one. The default lease is 45 seconds and the worker contract recommends a 10-second heartbeat. Storage pressure uses a caller-supplied percentage reserve, with 10% as the recommended starting value, and a configurable ledger floor of 1 GiB. The query-runner concurrency default belongs to the query runner. The migration makes the queue, original-evidence, revision, byte and lease limits owner-configurable.

The initial queue byte limits are 8 GiB per case and 64 GiB installation-wide. Original admission starts at 4,096 items and 64 GiB per case, and 16,384 items and 512 GiB installation-wide. A case can admit eight revision keys and each job gets up to 20 attempts. These additional defaults are provisional and have no production sizing measurements.

Queue capacity and durable intent share a transaction. Admission requires a committed evidence record and an explicit processing grant. An indexed deferred set redispatches as capacity opens. The intake preflight checks original size, evidence quotas and storage pressure before upload acknowledgement. Task 10 still needs to wire custody intake to the reservation transaction and reconcile already preserved evidence.

The worker logins can claim, renew and finish in their respective lanes. They acquire no direct access to evidence, jobs, audit, custody or case events. Renew and finish check scope, worker, kind, revision, generation and PostgreSQL wall-clock expiry. Scope restoration advances its generation and cannot revive a lease. Progress filters by actor and source, and exposes a coalesced change watermark and a separate visible-scope token. An unavailable response carries a stale marker so Task 8 can retain the last authorized snapshot in the reader and publish scoped SSE invalidations.

The three named queue tests failed before migration 0021 because the queue tables, functions and worker logins were absent. The recovery test also reproduced a final expired attempt that stayed pending under pressure before cleanup was moved ahead of the pressure gate. The implemented queue passed 13 tests and subtests with zero failures or skips in the UTF-8 PostgreSQL fixture. The restore allowlist accepts all 12 new function signatures and continues to reject unlisted signatures.

Verification used the pinned Go and PostgreSQL images, one 4 GiB Go test runner, and sequential package invocations with `go test -p 2`. The initial trust-mode fixture did not meet the existing migration password tests. The UTF-8 SCRAM fixture passed those tests and the separate wrong-password check. The first authenticated default suite found six missing table entries in the privilege matrix. After adding the owner-only decisions and checking both analysis roles in the matrix, the default ledger package passed all 260 tests and subtests on rerun.

| Check | Passed tests and subtests | Failed | Skipped |
|---|---:|---:|---:|
| Default whole module, including the ledger rerun | 2,121 | 0 | 15 |
| Whole module with `fartex_fake` | 2,135 | 0 | 15 |
| Race detector on analysis, ledger, launcher and the API command | 636 | 0 | 0 |

Both module builds exercised the existing collector, detector, agent and brokered reach queue tests. The skips require optional kind, OpenSSH, Chainsaw and EVTX fixtures, or a Git index. Vet passed for Linux, Windows and Darwin amd64 in both build modes, and all 12 changed Go files passed formatting checks.

Tests caught each of eight isolated queue mutations covering the case and installation job limits, lease generation, source-grant generation, worker-lane isolation, actor filtering, public execution and exhaustion under storage pressure. The restored queue passed its selector again. Cleanup left zero `fxm3q` containers, networks, volumes or images.

### Task 7

Task 7 uses the recommended hostile-text and CSV defaults provisionally while Task 0 awaits owner acceptance. The Go and portal projections share a synthetic control corpus. The Go projection distinguishes actual controls and invalid bytes from literal spellings, and both projections stop at their field limits. The CSV writer uses `Text: ` for every untrusted cell and reports the row or encoded-byte limit before emitting an oversized record.

The API retains legacy string fields and adds typed display fields for affected occurrence values. Nested JSON is capped at 64 KiB, 16 levels and 512 values. CSV accepts up to 256 columns. The API uses a fixed set of SSE event types and returns projected custody metadata with the chain result computed from the stored records. Downloads retain the existing authorization checks and byte-exact attachments, with names generated from validated identifiers. The portal shows rule references as text and only offers exact clipboard copying for a valid SHA-256.

The portal red runs caught active rule-reference links, raw invisible and timeline characters, unbounded labels, a clipboard action for malformed hashes, and an occurrence renderer that omitted typed escapes. The Go red runs caught missing projections and CSV bounds, then reproduced four API frame and metadata failures against PostgreSQL. The final portal run passed 992 tests across 72 files. TypeScript, npm audit and both bundle checks passed. Initial JavaScript measured 189,412 bytes and the lazy graph chunk measured 224,021 bytes. All nine guard mutations failed their expected tests and were restored.

The Task 7 Go selector passed 19 tests and subtests across the API, safe text and CSV packages. The launcher package reported no matching test. Formatting is clean and `go vet` passed in both build configurations.

| Whole-module Go check | Passed tests and subtests | Failed | Skipped |
|---|---:|---:|---:|
| Default build | 2,092 | 0 | 14 |
| `fartex_fake` | 2,106 | 0 | 14 |

Each configuration covered 45 packages, including six with no test files. The skips required the optional kind, OpenSSH, Chainsaw or EVTX fixtures. The totals use the successful package reruns after database recovery and the release check from the pinned Go image with Git available. Verification used one running test container at a time, a 4 GiB memory limit and sequential package invocations with `go test -p 2`.

The launcher projects Compose errors and container log records through the terminal formatter after redaction. It preserves line boundaries, displays standalone carriage returns and other invisible controls as escape tokens, and caps each projected line at 2,048 bytes. The launcher tests assert the exact terminal bytes for ANSI, OSC, carriage return, bidi and oversized input at both output paths.

The red launcher run exposed the five raw Compose outputs. After correcting the log test fixture to invoke the fake engine, a replay with the projection removed reproduced all ten output mismatches. The updated Task 7 Go selector passed 35 tests and subtests with zero failures or skips.

Tests caught three isolated launcher mutations covering both projection calls and the byte cap. The restored launcher and restore allowlist passed again.

Browser qualification remains open. The browser harness paths are outside this run's edit scope, and S4 still records a proposed browser runner without an exact distribution pin. Browser rendering, spreadsheet import or re-save, and terminal emulator behavior remain unverified.

### Task 3

Task 3 was built on the recommended Task 0 defaults while owner acceptance remains pending. It pins OCSF 1.10.0 and the Windows extension, applies explicit source-profile mappings and uses Base Event for suitable fallback records. Records with unresolved source time or insufficient class context retain a bounded envelope. The original stays in custody. Each derived row carries the original digest, exact record locator, manifest digest, source version, parser version, schema version and mapping generation. An authorized replay of the same crosswalk can use a new generation while retaining event IDs and raw references.

Normalization requires an ordinary classification and a current processing grant. The staged native decoder uses a read-only descriptor bound to a single authorized attempt. Staging verifies the custody digest and recorded size and generates its scratch path. Parsing checks cancellation, bounds records at 256 KiB, and caps structured nesting, values and string sizes. Kubernetes native bytes use the separate 128 KiB collector cap. Approved archive imports use the M2 staging and expansion limits and stream validation over members. The M2 archives remain restricted. Malformed and unsupported records produce stable coverage reasons, and unreadable EVTX chunks retain individual gaps. Coverage remains unknown where the preserved object cannot establish a source window.

| Source | Projection and mapping loss |
|---|---|
| Windows EVTX, WEF and collector JSONL | Security, System and Sysmon use verified provider, channel and event combinations. Chainsaw emits all reconciled records, including nonmatches, with original physical offsets. Native qualifiers, rendering details, duplicate structures and unprojected script or task bodies remain recoverable through custody. PowerShell fragments use the fallback. Pslist, Netstat and TaskScheduler rows describe observed state. Their native creation, socket and registration times stay separate from independently supplied sample time. |
| Linux SSH | Journal Export uses binary-aware framing. Confirmed OpenSSH authentication and sufficiently composed audit launches map to typed classes. Incomplete audit groups retain their constituent offsets and a coverage gap. Process and qualified service snapshots use observation classes. Arbitrary journal fields, message bodies, audit arguments and unsupported operation details remain in custody. |
| Kubernetes workloads | An Event series stays one row with first and last observations and the native reported count. Qualified container starts and structured application errors use specific classes. Plain pod output uses fallback coverage, and the workload profile reports the control-plane audit collection gap. Unprojected object fields and the exact original pod-log bytes remain in custody. |
| Approved imports | Qualified audit v1 and CloudTrail management operations use API Activity. The parser preserves provider and stage identity along with exact decoded member offsets. Requests, responses, session details and other unprojected provider data stay in the original. The approved M2 login shape lacks a native time and remains envelope-only. |

The tests-only runs failed on missing parser and dump contracts. Runs with inert implementations recorded failures in all three named tests. The source matrix emitted zero events, the bounds test accepted denied input and missed cancellation, and the dump test emitted zero of five framed records. A focused collector run also confirmed that all three enrolled Windows tables were initially unsupported. The pinned decoder's synthetic fixture ultimately reconciled two positive and three nonmatching records. The tests exercised offset recovery across damaged, truncated and wrapped logs.

| Focused check | Result |
|---|---|
| `^TestM3Normalize` in the API Dockerfile's `dbtest` image | 61 tests and subtests passed, zero failures or skips |
| `^TestM3EVTXDumpCoverage$` in the detection Dockerfile's `m3-testenv` image | 15 tests and subtests passed, zero failures or skips |
| Fuzzing | Eight 60-second runs passed for Windows exports and collector rows, EVTX physical framing and JSONL, Linux journal, audit and state, Kubernetes workloads, and imported JSON and archive variants |
| Mutation checks | All 14 isolated changes triggered their expected tests. Each was reverted, and both restored selectors passed. |
| Race detector | 155 tests and subtests passed across the normalization and Chainsaw packages. Seven existing Chainsaw sample integration tests skipped because the generated-fixture lane has no M1 sample corpus. |
| `gofmt` | All 10 Task 3 Go files passed |

Mutation checks covered classification, recorded size, crosswalk digest, depth, field count, string length, duplicate keys, UTF-8, short reads, Windows provider identity, audit group completion, Kubernetes pod binding, and two EVTX output guards. The temporary mutations ran against disposable container copies.

The default whole-module suite passed 2,231 tests and subtests across 46 packages, with 15 optional fixture or Git-index skips. The initial database fixture exhausted its small WAL mount. The successful default run used a fresh disk-backed UTF-8 database with SCRAM authentication.

The tagged suite reached the ledger package before the host interruption. The resumed `fartex_fake` run completed the ledger package and the six following packages. The resumed checks recorded 349 passing tests and subtests, zero failures and one Git-index skip. The resumed tests ran sequentially with `go test -p 1`, `GOMAXPROCS=2`, `GOGC=50`, two CPUs and a 2 GiB container cap. Peak container memory was 1.46 GiB.

Whole-module `go vet -p 1` passed for Linux, Windows and Darwin amd64 in both build modes in a separate container at the same resource limits. Task 3 uses the existing ledger schema. Cleanup left zero `fxm3n` containers, networks, volumes or images.

### Task 4

Task 4 uses the recommended default while Task 0 awaits owner acceptance. The writer uses the measured pure-Go `github.com/parquet-go/parquet-go v0.33.1` pin. The normal Go build stays at `CGO_ENABLED=0`. The raw object and custody SHA-256 remain the record. Segments can be rebuilt from that object and the recorded parser, OCSF schema and mapping versions. The Parquet layout uses the version 1 footer contract.

- The writer binds a normalization lease, source object and mapping generation before accepting rows. It validates source identity and exact locators and preserves claimed, observed and ingested times. Nullable UTC microseconds and a separate nanosecond remainder retain the estimate and uncertainty bounds. Zstd row groups are capped at 122,880 rows and approximately 16 MiB of projected data, with internal batches of up to 4,096 rows. Batching calls differently produces the same receipt for the same rows and build specification.
- A receipt records the file SHA-256, byte and row counts, inclusive canonical locator range, source digest and size, versions and clock statistics. The writer syncs the staged file, renames it at a generated content-bound key and syncs the parent before returning. It checks row and byte limits independently of disk pressure. ENOSPC and the reserve floor record a fenced `storage_pressure` retry. The writer enforces at least 1 GiB and honors the measured reserve supplied by the caller, with 10% as the recommended starting policy. Staging follows the caller's cancellation, and PostgreSQL decides lease expiry and scope at manifest writes.
- Migration `0022_m3_lake_manifest.sql` adds `lake_generations` and `lake_segments` and seven guarded functions. Publication and activation verify the file receipt while holding storage-key transaction locks. Activation reconciles contiguous ordinals and coverage, makes the generation current and completes the normalization intent with its scoped invalidation in one transaction. A generation-and-attempt receipt resolves a lost commit response. Authorized links can resolve retained generations. Retiring source authority hides affected generations before cleanup.
- The bounded sweep accepts generated candidates, enforces a grace period and uses an owner guard that checks for manifest references under the same storage-key lock. The caller supplies active staging, reader and legal hold protection. Task 10 owns scheduled cleanup and worker wiring. Task 5 owns DuckDB interoperability and request-level reader protection.

| Go module | Selection | Licence |
|---|---|---|
| `github.com/parquet-go/parquet-go` | Direct, `v0.33.1` | Apache-2.0 with MIT notices in embedded code |
| `github.com/andybalholm/brotli` | Indirect, `v1.3.0` | MIT for the used codec |
| `github.com/google/uuid` | Newly pinned indirect, `v1.6.0` | BSD-3-Clause |
| `github.com/klauspost/compress` | Indirect, `v1.20.5` | BSD-3-Clause, Apache-2.0 and MIT by file |
| `github.com/parquet-go/bitpack` | Indirect, `v1.1.1` | Apache-2.0 |
| `github.com/parquet-go/jsonlite` | Indirect, `v1.5.7` | MIT |
| `github.com/pierrec/lz4/v4` | Indirect, `v4.1.35` | BSD-3-Clause and BSD-2-Clause |
| `github.com/twpayne/go-geom` | Indirect, `v1.6.1` | BSD-2-Clause |
| `golang.org/x/sys` | Existing indirect updated to `v0.48.0` | BSD-3-Clause |
| `google.golang.org/protobuf` | Newly pinned indirect, `v1.36.12` | BSD-3-Clause |

The dependency-test checksums also retain `github.com/hexops/gotextdiff v1.0.3`, `github.com/DATA-DOG/go-sqlmock v1.5.2` and `github.com/xyproto/randomstring v1.0.5` under BSD-3-Clause, and `github.com/alecthomas/assert/v2 v2.10.0` and `github.com/alecthomas/repr v0.4.0` under MIT. The exact dependency graph passed the open-source licence gate. Upstream licence and patent texts are retained under `third_party/go-licenses/`, and `NOTICE` records the applicable attribution. [S4 candidate register](../decisions/S4-licence-register.md) · [Measured writer](../decisions/M3-event-lake.md)

The tests-only runs failed on missing writer and ledger contracts. Inert writer interfaces failed readback and all injected ENOSPC and floor assertions. The fresh and 0021-upgrade database assertions found schema 21 and absent manifest functions. The restore test rejected the new function entries before the allowlist was extended. The final focused run passed the named tests with a disk-backed UTF-8 PostgreSQL 17.12 fixture. It exercised a real lost COMMIT acknowledgement, a concurrent sweep and publish, an incomplete generation, exact Parquet readback and byte-exact custody preservation.

| Go test check | Passed tests and subtests | Failed | Skipped |
|---|---:|---:|---:|
| Task 4 plan selector | 51 | 0 | 0 |
| `TestM2BackupDumpObjects` | 1 | 0 | 0 |
| Whole module, default build | 2,283 | 0 | 15 |
| Whole module, `fartex_fake` | 2,297 | 0 | 15 |
| Race detector, analysis, Parquet, ledger and launcher | 681 | 0 | 0 |
| Task 4 selector after restoring all mutations | 51 | 0 | 0 |

Both whole-module builds covered 47 packages. The skips were optional kind, OpenSSH, Chainsaw and native EVTX fixture checks. Tests used the pinned Go 1.26.12 image with one Go runner at a time, a 2 GiB memory cap, two CPUs, `go test -p 1`, `GOMAXPROCS=2` and `GOGC=50`. The race detector enabled CGO in its runner. The development database was untouched.

All 12 isolated guard mutations triggered their expected assertions. They covered case, evidence, mapping, scope, disk reserve, directory sync, payload checksum, custody digest, generation version consistency, ordinal continuity, public function execution and the sweep/publication lock. The mutations ran in disposable copies. `gofmt -l` was clean for all Go source directories and `go mod verify` passed.

Whole-module `go vet -p 1` passed for Linux, Windows and Darwin amd64 in both build modes. The Windows and Darwin checks were cross-vet runs. Govulncheck v1.11.0 exited zero with no findings in reachable code or imported packages. The only module-level advisory was the existing `GO-2026-5932` in the unused `golang.org/x/crypto/openpgp` package. [Go vulnerability advisory](https://pkg.go.dev/vuln/GO-2026-5932)

Cleanup left zero `fxm3p` containers, networks, volumes or image tags. Task 5 interoperability, Task 10 deployment and a physical crash or disk-exhaustion exercise remain unverified.

### Task 5

The candidate implements the master plan’s “embedded DuckDB” component inside a separate private query executable. The API and normalizer remain buildable with `CGO_ENABLED=0`. The owner decides placement, packaging and adoption, and approval remains pending. The native build and scratch image cover Linux amd64 only. Linux arm64 was not built. [Components](../implementation-plan.md#components) · [Lake decision](../decisions/M3-event-lake.md)

- PostgreSQL captures allowed active generations, segment descriptors and coverage in a repeatable-read transaction and seals the snapshot to its actor, case and scope revision. The broker rechecks authority before and during scans and before returning results. Revocation cancels in-flight staging and execution. The process-local cursor store holds up to 64 signed keysets for two minutes. Each keyset binds the actor, filter and pinned snapshot, keeping concurrent appends out of the result set and making changed authority or replaced generations stale. Authorized empty pages keep coverage from the pinned view.
- The broker verifies a manifest-listed regular file’s identity, size and digest under the derived-storage root. A nonce-based HMAC handshake and authenticated frames protect its private Unix socket. The worker checks streamed sizes and digests again, stages generated filenames, then launches a fresh DuckDB child per scan with pipes for IPC. The child verifies Parquet row counts, footer receipts and returned row provenance. DuckDB locks its configuration with exact allowed paths and disables external access, extension install and autoload, unsigned and community extensions, and persistent secrets. Linux Landlock ABI 3 or later confines the child’s files to the request stage, spill directory and required executable and runtime libraries. Seccomp denies sockets before scanning. [Query worker build](../../build/lake-query.Dockerfile)
- Fixed prepared queries bind all filter values. Time filtering uses inclusive interval overlap at nanosecond precision. Keysets order bounded rows by UTC estimate and event ID, followed by records without justified time bounds in event-ID order. Equality is allowlisted and substring search is literal within the message field. The broker defaults to 100 rows and an eight-second deadline, with ceilings of 200 rows, 256 generations and 256 segments, a 31-day time window, 768 MiB of scanned segment bytes, an 8 MiB response and a 15-second deadline. The broker admits one scan at a time, the worker serializes requests, and each DuckDB context uses one thread, a 320 MiB engine memory limit and 48 MiB of spill.

Keep 768 MiB as the query admission ceiling. A single request can stage up to that amount alongside up to 48 MiB of spill. The 512 MiB scratch smoke profile used a 64 MiB `/tmp` tmpfs. Task 10 must provision bounded disk-backed scratch with room for staging, spill and filesystem overhead to use the full ceiling, or lower the broker’s scan budget for a memory-backed profile so staging, spill and process memory fit the cgroup.

The custom-static link uses DuckDB `v2.0.1` at commit `8d78114e90a53823803660bf821f6073ac87da8c`, `duckdb-go/v2 v2.20001.0` and `duckdb-go-bindings v0.20001.0` with `duckdb_use_static_lib,netgo,osusergo`. The official prebuilt archives remain blocked because they include TPC-H and TPC-DS. Two source builds produced matching digests for the four selected archives, the engine, Core Functions, Parquet and their generated loader. The build graph and include trace showed only those two extensions, the Go package graph contained zero prebuilt native binding packages, the ELF dependencies contained zero shared DuckDB libraries, and symbol inspection found only the two expected extension descriptors and zero TPC implementation symbols. The executable retains TPC name strings. The scratch self-test at a 512 MiB container cap read one authorized Parquet row, confirmed TPC-H and TPC-DS were absent from built-in, installed and loaded extensions, and verified that loading them and invoking their generators failed. It also checked locked settings, denied file reads, attach, export and network attempts, and OS-level denial of an outside read and socket creation. The scratch image carries project and dependency notices and the minimal Debian runtime. Distribution of that runtime requires its exact corresponding source and applicable licence terms. [Native build and licence audit](../decisions/M3-event-lake.md#task-5-minimal-duckdb-licence-audit) · [S4 licence register](../decisions/S4-licence-register.md)

Qualification used only `fxm3d` resources and one active task container at a time. The missing-contract red run failed to compile. The scaffold red run failed manifest path, checksum, bounds, deadline and authorized empty-coverage assertions. Its native cases skipped with `FXM3_QUERY_BIN` unset. The existing role-migration rerun passed as a baseline. The Go selector used `go test -p 1 -count=1` and `^TestM3Query` with a 2 GiB container cap. The IPC harness runs the broker and chrooted worker under different non-root UIDs in the single test container, sharing the disposable loopback PostgreSQL fixture. It disconnects the fixture network before tests and uses an authenticated Unix socket. Its fixture settings are `FARTEX_TEST_DB_URL`, `FXM3_QUERY_BIN`, `FXM3_QUERY_URL` and `FXM3_QUERY_KEY`. Set `FXM3_QUERY_BENCH_ROWS` for the seeded workload. Workspace rules excluded Buildx, so the pinned recipe stages ran inside managed prefixed containers with a 6 GiB native build cap. The assembled scratch root filesystem was imported and smoke-tested separately with `--network none`. Task 10 owns production deployment wiring.

The focused `^TestM3Query` run with real PostgreSQL and authenticated worker IPC passed 57 tests and subtests with zero failures or skips. Assertions caught all 20 behavior changes in disposable mutation runs, and restoration was verified. The counted scan-byte mutation failed the expected assertion after correction of a temporary fixture compile error.

The provisional DG-13 workload measured broker-to-result latency through real IPC and DuckDB with a test authority. Each query returned the first 100 rows from real Task 4 Parquet. The fixtures contained 10 and 100 disjoint segments, respectively. Once the scan finds enough ordered results for a page and its lookahead, the broker skips segments proven to contain only later rows. Each cell gives the initial request, upper median and maximum of six repeats. The retained-cache run used filesystem cache left by fixture creation. The advisory run applied per-file `FADV_DONTNEED` before each initial request, with no advice for the repeats and no global cache drop. The kernel accepted the advice and cache residency remained unmeasured.

| Seeded rows | Query | Expected matches | Retained cache, first / repeat upper median / repeat max (ms) | Cache advice, first / repeat upper median / repeat max (ms) |
|---:|---|---:|---:|---:|
| 1,000,000 | Time range | 1,000 | 101.9 / 98.0 / 104.7 | 102.4 / 97.4 / 101.1 |
| 1,000,000 | Source equality | 100,000 | 128.0 / 130.6 / 138.4 | 137.7 / 131.1 / 134.9 |
| 1,000,000 | Literal substring | 8,850 | 132.5 / 133.8 / 145.5 | 149.3 / 132.9 / 137.0 |
| 10,000,000 | Time range | 1,000 | 100.6 / 97.9 / 98.7 | 106.2 / 98.7 / 104.6 |
| 10,000,000 | Source equality | 100,000 | 130.0 / 129.4 / 130.7 | 133.2 / 131.4 / 134.4 |
| 10,000,000 | Literal substring | 88,496 | 128.1 / 129.4 / 130.6 | 134.9 / 131.6 / 132.6 |

All sampled requests finished within one second. With two CPUs and a 2 GiB cap, cumulative cgroup peaks at the end of the retained-cache runs were 343.3 MiB and 1,024.9 MiB. The advisory run carried forward the earlier 1,024.9 MiB peak through its 1M fixture and finished at 1,285.0 MiB after its 10M fixture. The cgroup included fixture construction and PostgreSQL and recorded zero memory-limit and OOM events during the seeded runs.

Whole-module checks ran against the disposable PostgreSQL fixture with `go test -p 1 -count=1`. Totals include subtests.

| Go test check | Passed | Failed | Skipped |
|---|---:|---:|---:|
| Whole module, default build | 2,339 | 0 | 16 |
| Whole module, `fartex_fake` | 2,353 | 0 | 16 |
| Race detector, analysis, ledger and lakequery | 361 | 0 | 0 |

The initial non-root suites each failed only the existing launcher test `TestACorruptRoleSecretStopsUpInsteadOfBeingReplaced`, which overwrites its own `0400` fixture. The final full-suite totals use the passing launcher runs under the container’s default UID and the non-root runs for the other packages. Skips required kind, OpenSSH, native EVTX or Chainsaw fixtures, or the Git index. All nine Task 5 Go files passed `gofmt`. `go vet` passed for the default build, `fartex_fake` and the custom-static query command. The tagged query command also compiled with `-race`.

Govulncheck v1.11.0 found zero vulnerabilities in reachable code or imported packages in both the default and custom-static module source scans. Both reported the existing module-level advisory `GO-2026-5932` in the unused `golang.org/x/crypto/openpgp` package. The tagged command source scan and exact executable scan reported zero findings. [Go vulnerability advisory](https://pkg.go.dev/vuln/GO-2026-5932)

The final native link and inspection completed in 42 seconds with a cgroup memory peak of 790,220,800 bytes. Repeated builds produced matching SHA-256 digests for the executable and scratch root filesystem tar. The final imported image size was 101,334,413 bytes. The scratch self-test passed under 512 MiB and 64 MiB cgroup caps. Deliberate worker OOM and deployment remain unverified.

The ledger applies its 256-segment cap to the authorized snapshot before filter pruning. Narrowing the query cannot recover a case whose visible active manifests exceed that cap. The scope token verifies current grants and source generations at each check. A grant revoked and restored between checks with the same visible source generations can produce the same token.

### Task 6

The qualification pack contains one Apache-2.0 Sigma rule and one Apache-2.0 YARA rule. The Sigma compiler emits bounded typed plans with rule and pack digests. The query broker uses the authenticated Task 5 IPC path and binds predicate values in the locked DuckDB worker. Match counts and omissions are recorded per rule and source. Unsupported correlation and regex produce explicit coverage gaps. [Pack manifest](../../deploy/analysis/rule-packs.json) · [Detection decision](../decisions/M3-detection.md)

Migration 0023 adds a reviewed pin registry, an owner-maintained bridge for legacy EVTX locators and immutable detection receipts. The scan writer fences custody, source grant, mapping, segment and rule identities to the live lease. Exact locators and reviewed canonical equivalence govern occurrence sharing. Separate observations retain their engine and attribution receipts. Scoped ledger discovery and receipts are available to an authorized API caller. Legacy queries preserve M1 behavior, and Task 8 supplies scoped portal routes for the new results.

The tables are `lake_detection_rules`, `lake_detection_legacy_refs` and `lake_detection_receipts`. The functions are `lake_match_event_id`, `lake_locator_order`, `lake_valid_match_locator`, `lake_add_matches`, `lake_detection_read_scope`, `lake_read_match_receipts` and `lake_find_occurrences`. The migration also adds five explicit indexes, six immutability triggers, four compatibility columns and four row security policies. It replaces the legacy occurrence uniqueness constraint with separate partial indexes and tightens two existing agent views. The restore allowlist matches all seven new signatures and the exact row-security entries. [Migration 0023](../../internal/ledger/migrations/0023_m3_detection_provenance.sql)

The YARA supervisor guards the single private request and validates the source digest, output bounds and byte ranges. The Linux amd64 image runs the locked source-built engine with a non-root identity, read-only root, no network or runtime socket, a size-bounded scratch mount and a sealed non-executable input descriptor. The selected crate digests, licence terms and notices are recorded in the detection decision and S4 register. [YARA-X audit](../decisions/M3-detection.md#task-6-yara-x-licence-audit) · [S4 register](../decisions/S4-licence-register.md#m3-research-candidates)

The tests-only run failed to compile all three new lanes, and the restore test rejected the missing signatures. Later red runs caught the missing scoped discovery interface and accepted mutation of a typed rule under an unchanged digest. The first integration passes used disk-backed PostgreSQL 17.12 with UTF-8 encoding. The native YARA run passed 17 tests and subtests with zero failures or skips. It verified a 12-second stalled input deadline and a scanner failure under a 64 MiB process address-space limit. Separate root and writable-root runs were rejected. The Rust build took 7 minutes 29 seconds with two jobs, peaked at 3,733,250,048 bytes and recorded zero cgroup OOM events. [Native YARA results](../decisions/M3-detection.md#task-6-yara-x-licence-audit)

| Go test check | Passed | Failed | Skipped |
|---|---:|---:|---:|
| Focused portable Sigma, YARA, lineage and restore | 67 | 0 | 2 |
| Whole module, default build | 2,373 | 0 | 23 |
| Whole module, `fartex_fake` | 2,387 | 0 | 23 |
| Race detector on the touched packages | 739 | 0 | 7 |
| Native YARA sandbox | 17 | 0 | 0 |
| Native DuckDB IPC, lineage, query regression and restore | 115 | 0 | 0 |
| Native DuckDB IPC, lineage, query regression and restore with race detector | 115 | 0 | 0 |
| Synthetic 1M and 10M Sigma parity | 6 | 0 | 0 |

Totals include subtests. The whole-module skips cover optional kind, OpenSSH, native EVTX and Chainsaw fixtures, a Git-index check, and native query and scanner cases that require their isolated executable harnesses. The race skips are the native query and scanner cases. Both whole-module vet configurations and formatting on the touched Go files passed. Govulncheck 1.11.0 found zero vulnerabilities in reachable code or imported packages and reported the pre-existing module-only advisory in `golang.org/x/crypto`. [GO-2026-5932](https://pkg.go.dev/vuln/GO-2026-5932)

Named assertions caught 21 independent mutations in disposable source copies. They covered Sigma case folding, wildcard width, decimal equality, boolean logic, regex coverage, source and compiled digests, ledger author and rule digest pins, segment identity, locator equivalence, source revocation, actor scope, canonical paths, ordered file offsets, occurrence deduplication and unknown-time projection, and YARA custody, rule ID, byte ranges and output bounds. The wide-page discovery assertion caught the duplicate-occurrence mutation on rerun. The restored portable suite again passed 67 tests and subtests with zero failures and the same two native-worker skips.

The unchanged Task 5 recipe built the DuckDB v2.0.1 source archives with two jobs and a 6 GiB cap. The custom-static query link and tagged vet passed. The read-only scratch image passed its self-test with no network. The authenticated IPC suite passed the 15 Sigma, 42 lineage, 57 query and one restore tests and subtests against the isolated worker and UTF-8 PostgreSQL fixture.

One equality rule matched the independent oracle on both synthetic corpora. The timings include the authenticated broker and worker scan and use the cache retained after fixture creation. Fixture construction is excluded from the scan timings.

| Rows | Requests | Matched | Emitted | Truncated | Scan time |
|---:|---:|---:|---:|---:|---:|
| 1,000,000 | 1 | 8,850 | 1 | 8,849 | 3.002 s |
| 10,000,000 | 10 | 88,496 | 10 | 88,486 | 29.627 s |

Each 10M batch completed in 2.946–2.978 seconds. A single 10M request reached the existing 15-second deadline and returned `query_unavailable` before emitting a result. The final parity container peaked at 1,700,642,816 bytes under its 2 GiB cap and recorded zero cgroup OOM events. The YARA synthetic file controls returned one match with exact offsets for the positive sample and zero for the negative sample. Native qualification covers Linux amd64.

The test harness removed its five named containers, three image tags and four volumes. The `fxm3s` Docker listings returned zero objects, and all seven development containers were running after cleanup.

### Task 8

The API consumes the Task 2 progress and Task 5 snapshot contracts through the scoped ledger and `EventReader`. The production adapter is `lakequery.Client`, which delegates to the private query worker through its broker. Fleet configuration and worker startup are part of Task 10. The API stays buildable with `CGO_ENABLED=0`. This task uses the existing schema through migration 0023.

The route prefix is `/api/v1/cases/{id}`, where `{id}` is the case UUID. Requests use the existing session cookie. Event search and event chronology use the same `/event-records` collection, ordered by bounded UTC estimate then event ID, followed by entries without justified time bounds ordered by event ID. Clock ranges may overlap. Sort order alone establishes no precedence. The existing finding timeline and finding occurrence endpoints retain their contracts.

| Method and path suffix | Request and successful response |
| --- | --- |
| `GET /event-records` | Accepts the filters below, `limit` (integer 1–200, default 100) and `cursor` (opaque string). Returns `{items: EventRecord[], next_cursor: string\|null, coverage: Coverage, snapshot_id: string\|null}`. A missing snapshot means there is no admitted scope for the actor. |
| `GET /event-records/{event}` | `{event}` is the lowercase 64-digit hexadecimal event ID. Returns a single `EventRecord` with the detail fields described below. |
| `GET /event-records.csv` | Accepts the same filters. The server chooses paging and rejects `limit` and `cursor`. Returns UTF-8 `text/csv` with `Content-Disposition: attachment; filename="event-records.csv"`, `nosniff`, `Content-Length`, `X-Fartex-Coverage` (state) and `X-Fartex-Coverage-Unknown` (`true` or `false`). The caller should display the coverage headers. The server buffers at most 10,000 data rows and 16 MiB, including the header in the byte limit. |
| `GET /analysis-progress` | Returns `{state, pending, deferred, active, failed, covered, oldest_pending_at, last_covered_at, reason}`. Counts are nonnegative integers from visible jobs. Both timestamps are UTC RFC 3339 strings or `null`. `reason` is a stable code or `null`. |

- Filters are `from` and `to` (inclusive interval overlap, RFC 3339 with explicit offset, at most 31 days when both are present), `equal_field` and `equal_value` (literal equality), `contains` (literal search of message), and `include_unknown` (`true` or `false`, default `false`). The equality field allowlist is `source_id`, `event_id`, `evidence_id`, `source_format`, `mapping_version`, `parser_version`, and `schema_version`. Filter values are valid UTF-8 up to 4,096 bytes each. Supply each parameter at most once, and URL-encode a positive UTC offset as `%2B`. Replay the same search parameters with the returned cursor. Cursors bind the actor, case, filters and pinned snapshot, expire within two minutes and may be evicted earlier. Restart from page one after `stale_cursor`.
- An `EventRecord` contains `id`, `source_id`, `parser_version`, `schema_version`, `mapping_version`, `class_uid` (integer), `ref`, `time`, `fields`, and `fields_truncated` (boolean). `ref` contains string `case_id`, `evidence_id`, `sha256`, `format`, and `locator`, and integer `size` (original bytes). Use `evidence_id` to open the existing `/api/v1/evidence/{id}` inspector and its separately authorized custody/download routes. `locator` is the canonical record or offset locator relative to that original. It is data for display and location within evidence.
- `time` contains `claimed`, `zone`, and `basis` as display text, `best_utc`, `earliest_utc`, `latest_utc`, `observed_at`, and `ingested_at` as UTC RFC 3339 strings or `null`, `precision_ns` as an integer, and `unknown` as a boolean for absent justified bounds. Display an available estimate and interval together, preserving the source claim and offset. `source_id` and the values of `fields` are display text too. Display text is `{parts: ({text: string} \| {esc: string})[], truncated: boolean}`. Render `text` as inert text and `esc` as a visible token. The list's field keys are `message`, `host`, `hostname`, `host_name`, `channel`, `event_code`, `record_id`, `user_name`, `process_name`, `service_name`, `status`, `event`, `time_lane`, and `resource_type` when present. Detail can also contain `other_fields` (array of `{name, value}` display texts) and `ocsf` (bounded display text of the normalized JSON). `fields_truncated` means some field entries were omitted. Individual text truncation is indicated independently.
- `Coverage` contains `state`, `unknown` (boolean), `parsed`, `fallback`, `skipped` (integers), `verified_ranges` (array of inclusive `{from_utc, to_utc}` UTC intervals), and `reason_codes` (array of stable strings). Coverage and progress states are `pending`, `partial`, `unavailable`, and `complete`. An empty `items` array represents confirmed empty results only with `state: "complete"` and `unknown: false`. Queueing without published data is pending, known gaps produce partial coverage, and failed or inaccessible work can be unavailable. Progress can report recorded `storage_pressure` and other worker or queue reasons. A claim held below the disk floor without a recorded outcome has no distinct ledger signal. Progress remains readable from the ledger during a query-worker outage. Clients can retain their last successful view and mark it stale on `503` while the case and source scope remain authorized.
- The progress `reason` can be `storage_pressure`, `resource_limit`, `source_unavailable`, `worker_lost`, `attempts_exhausted`, `processing_failed`, `unsupported`, `queue_capacity`, `scope_changed`, `no_coverage`, `coverage_gap`, or `coverage_limit`. Use `state` as the display fallback for a null or unfamiliar reason. Open-ended search windows have unknown coverage even when the visible committed generations have finished processing.
- CSV columns are `event_id`, `source_id`, `evidence_id`, `sha256`, `source_format`, `locator`, `best_utc`, `earliest_utc`, `latest_utc`, `claimed`, `zone`, `basis`, `class_uid`, and `message`. The CSV writer projects controls visibly and prefixes data cells with `Text: ` to neutralize formulas. The endpoint rechecks authorization after materializing the result and before sending headers or bytes.

Responses use `Cache-Control: no-store`. Error bodies have `{error: string, message: string}`. Missing or invalid sessions return `401 unauthorized`. Denied or missing cases and records and malformed IDs return `404 not_found`. Malformed filters or page size return `400 invalid_query`. `409 stale_cursor` covers invalid or outdated pagination. A detail miss in known incomplete coverage can return `409 coverage_unknown`. Bounds on scans, encoded responses or export size return `422 filter_too_wide`. Saturation and unavailable analysis reads return `503 query_unavailable` with `Retry-After: 1`. A session or ledger initialization failure can return `503 unavailable`. Search and detail have a 15-second deadline, export 25 seconds and progress five seconds. JSON bodies are capped at 8 MiB.

Subscribe to the existing `GET /api/v1/cases/{id}/events`. `event: analysis.updated` and `data: {}` invalidate event search, event chronology, and progress for the selected case. The notification carries no event ID or evidence data. Normal replay framing and legacy findings events continue to use their existing IDs. Reload after reconnect and clear cached views when case or source authorization is lost.

HTTP discovery of lake-derived finding occurrences and their detection receipts remains open. Migration 0023 supplies the scoped ledger reads. The four Task 8 routes expose event records and queue progress, and the existing finding routes preserve legacy occurrence access.

The tests-first baseline reproduced six failures because the routes were missing. Qualification used the plan's selector with `go test -p 1 -count=1` in one `fxm3a8` runner at a time, with two CPUs, 2 GiB RAM, `GOMAXPROCS=2`, and `GOGC=50`. The runner paired Go 1.26.12 with disposable disk-backed UTF-8 PostgreSQL 17.12 on loopback. The two named tests passed with 24 tests and subtests and zero failures or skips. They used the real query broker with an injected engine and exercised genuine ledger manifests, source grants, and broker cursors. Native worker IPC was outside this API qualification.

Independent authorization review checked session and membership gates, manifest provenance, cursor resumption, final checks before JSON and CSV writes, and SSE scope withdrawal. Review fixes retained invalidations across active timestamp buckets and preserved scoped progress counts when manifest capture exceeded the query limit.

| Verification | Passed | Failed | Skipped |
| --- | ---: | ---: | ---: |
| Task 8 named tests | 24 | 0 | 0 |
| Whole module, default | 2,397 | 0 | 23 |
| Whole module, `fartex_fake` | 2,411 | 0 | 23 |
| Race detector, `internal/api` | 192 | 0 | 0 |

Counts include subtests. The whole-module skips cover optional kind, OpenSSH, native EVTX, Chainsaw, query worker, scanner and Git-index fixtures. Formatting, default and `fartex_fake` vet, and the static API build passed.

Govulncheck 1.11.0 found zero reachable and zero imported-package vulnerabilities, with one module-only advisory. Named assertions caught 14 restored behavioral mutations in the disposable source copy. The CSV row test still passed when only the primitive's row guard was relaxed because the route enforced its own limit. Raising both limits by one triggered the expected failure. After restoration the named tests again passed 24 with zero failures or skips. Cleanup left zero `fxm3a8` Docker objects and all seven development containers running.

### Task 9

The case Timeline tab opens the lazy event workspace. Search and chronology share the submitted filters and a cursor snapshot, with a visible 2,000-row portal cap. Chronology displays UTC estimates with their bounds, a separate unknown-time group and order uncertainty for connected overlapping ranges across pages. The finding timeline retains its own route. The event inspector projects each evidence field through the Task 7 primitives and selects the existing evidence inspector by its validated, case-matched reference. The queue strip displays state, counts, elapsed queue lag and the last covered UTC watermark.

An ordinary recoverable query failure keeps the previous rows marked stale. The Task 8 `analysis.updated` frame can also signal a source-scope withdrawal, so the portal clears scoped rows and coalesces the revalidation when that frame arrives. Case access loss clears the view and cancels its reads. The API provides neither a total match count nor an explicit truncation flag for the capped coverage range and reason lists. The CSV action displays coverage from its check and offers a native, same-origin attachment download under the portal CSP. The contract provides no export snapshot token to bind those two requests. Each download is authorized anew by the server.

The tests-first run failed to collect the two suites because the new API and progress modules were absent. The final run used the portal stage's pinned `node:22.16.0-bookworm-slim` base in a private `fxm3p9` container with 2 GiB and two CPUs. It ran `tsc --noEmit`, `npm test -- analysisPagination analysisChronology`, `npm test`, `npm run build` and `npm audit`. The production size check passed with 189,421 entry bytes, 224,021 graph bytes and 25,041 bytes in the lazy event chunk. The full suite passed 1,017 tests across 74 files and npm audit found zero vulnerabilities.

- [x] `analysisPagination.test.ts` passed 14 tests.
- [x] `analysisChronology.test.ts` passed 11 tests.
- [ ] Complete visual and latency qualification. The original run excluded `analysis.browser.mjs`.
  2026-12-16: fixture part passed (see As-built); still open: full visual and latency qualification. Gate C verified the evidence pivot and all three timing targets. Gate D captured 16/16 eligible views across both themes. [The harness](../../scripts/test/browser/run.mjs#L195-L196) skipped Investigator for lack of fixture runs and notes, and Agents and Briefs for lack of routes.

Each mutation failed its named test and was restored in the private container copy.

- Accepted superseded replies → aborts an old filter and ignores a late response.
- Skipped cursor focus restoration → cancels the cursor request, restores focus and keeps the current page.
- Refetched twice per SSE burst → coalesces committed case frames into one refetch of only the affected analysis state.
- Retained results after source-scope invalidation → clears scoped results and cancels work before checking a source-scope update.
- Retained results after HTTP 404 → shows HTTP 404 and avoids retry loops.
- Ignored Retry-After → shows HTTP 429 and avoids retry loops.
- Appended a different cursor snapshot → keeps the original filters on a cursor page and only appends the matching snapshot.
- Treated touching ranges as disjoint → carries inclusive, transitive overlap across cursor pages and sorts out-of-order arrivals.
- Confirmed empty results with unknown coverage → calls an empty page confirmed only with complete, known coverage.
- Skipped control projection for typed text → renders the hostile corpus in event fields, keys, clock metadata, locators and references as inert text.
- Treated a clock estimate as exact → retains nanosecond bounds and never claims exact time for an unresolved clock.

Cleanup left zero `fxm3p9` containers, image tags, networks and volumes. All seven development containers were running and healthy.

### Task 10

The amd64 launcher enables the analysis overlay with `FARTEX_ANALYSIS=1`. `fartex analysis stop` and `fartex analysis start` control the worker processes independently of the case and custody services. The API configures its scoped event reader when the private query socket, derived storage and key file are configured. The query broker admits 256 MiB of input in the kit profile, with a 384 MiB tmpfs for staging, up to 48 MiB of spill and filesystem overhead.

The fleet uses migration 0024. It limits worker database access to the named roles and exact guarded function signatures, reconciles explicit processing grants, tracks pressure independently in each work lane, and pins the first-party synthetic rules. The launcher can include derived segments in an offline backup and checks manifest and original references on restore. Ordinary brokered evidence can reconcile when it already has the same case, digest and size in ordinary custody and a current processing grant. A brokered-only original still needs a custody identity bridge. Restricted originals stay outside automatic processing.

**arm64 analysis: not built, not verified**. The release signing key remains an owner decision.

Migration `0024_m3_fleet.sql` adds the guarded functions `analysis_fleet_ready()`, `analysis_work_source(uuid, uuid, uuid, text, text, text, bigint)`, `analysis_reconcile(integer, uuid, uuid)`, `analysis_reconcile_brokered(uuid, uuid, text)`, `analysis_orphan_guard(text)` and `analysis_fleet_pressure(text, boolean)`. It updates `analysis_scope_live(uuid, uuid, bigint)` and `analysis_progress(uuid, uuid)`, adds an index for pending source reconciliation and adds three state columns for reconciliation and pressure. The restore validator allows the exact new function signatures and rejects unapproved overloads. The two detection pins cover the synthetic Sigma and YARA rules.

The normalizer uses the `fartex_normalizer` login on its internal database network, a read-only evidence mount, a writable lake mount, 1 GiB RAM and 256 MiB scratch. Staged originals are capped at 224 MiB. The query process has no database login, no network interface beyond loopback, a private authenticated socket, 1 GiB RAM and 384 MiB scratch. The scan supervisor uses the `fartex_scanner` login on its own internal database network, read-only evidence and lake access, 512 MiB RAM, 32 MiB scratch and a separate 16 MiB temporary mount. Its native YARA child confines file access with Landlock and denies sockets. All three use UID and GID 65532, read-only roots, dropped capabilities and no container runtime socket.

The initial focused run had 17 passes, four failures and two skips. The recovery fixture needed the two analysis passwords set before opening its SCRAM pools. Go's tar writer emitted a PAX path record for the long content-addressed key, which the validator now accepts when it matches the canonical key. The corrected focused run had 25 passes, zero failures and three skips. It exercised writer kills before publication and after activation, a real PostgreSQL 17.12 restart on disk-backed UTF-8 storage, stale leases, scanner replay deduplication, script modes and lake archive validation. The private query controller and the two install architecture subtests account for the three skips in that run.

The original amd64 DuckDB source build and static link completed with two jobs and a 6 GiB cap. Peak memory was 2,129,207,296 bytes with zero OOM kills. The non-root, read-only native self-test had one authorized Parquet row and passed its file, socket and extension denial probes. The superseded OCI manifest digest was `sha256:fce44f22ef988f7f9292d9f5281747fbc419268444040c1f7a7556e16104d137` and its config digest was `sha256:74a8f7320fd95c8a4ceeb88a00fd8b2cc5f30c3d5ec0ed7469fa4f8f922041bc`. YARA-X 1.25.0 compiled in 7 minutes and 50 seconds at the same limits. Its peak was 4,138,610,688 bytes with zero OOM kills and the synthetic source hash matched.

The intake preflight remains outside the live upload path. Processing and reader grants still need owner provisioning. Qualification pack v2 replaces the synthetic audit rule’s unavailable `Message` field with the EVTX projection’s `channel` field. The compiler now uses the rule’s native `evtx` category directly. Sigma and its field map are v2. YARA remains v1. The unreleased 0024 migration and scanner carry matching pins for fresh databases. No new migration was added. Databases that already applied the original 0024 retain their immutable old pin and need a separate upgrade path.

The complete change set includes these paths.

- `build/{analysis,yara}.Dockerfile` and `cmd/{fartex-analysis,fartex-lake-query,fartex-yara}/main.go`
- `cmd/fartex-api/{main,migrate}.go` and `deploy/compose/{kit,podman}.yaml`
- `internal/analysis/worker/{worker,worker_test}.go` and `internal/ledger/{brokered,collections,evidence}.go`
- `internal/ledger/migrations/0024_m3_fleet.sql`
- `internal/ledger/roles_upgrade_db_test.go` for the exact function ACL matrix
- `internal/launcher/{alternatives,backup,bundlecmd,compose,engine,install,install_rollback,m3_analysis_test,ownership,restore,restore_dump_test,secrets,state,uninstall,up,update}.go`
- `internal/release/{release,release_test}.go`, `scripts/release/build.sh` and `scripts/test/m3/{evtx.py,positive.sh,pressure.sh,stack.sh}`
- `deploy/analysis/{qualification-rules/sigma.yml,rule-packs.json}`
- `docs/plans/M3-analysis-and-event-lake.md`

Outside the initial file list, the query entry point accepts the mounted IPC key and can recover a stale socket. The one-shot YARA entry point and fleet image enforce the native parser boundary and package its supervisor. The extra launcher files persist configuration and secrets, verify bundle membership and resource ownership, and cover the optional fleet during rollback, update and uninstall. The release parser and its test support complete optional image digests alongside the original core set.

The initial whole-module and race checks failed only the existing PostgreSQL role matrix and its failing subtests because the matrix had no entries for the six new functions. The default run had 2,417 passes, four failures and 26 skips. The `fartex_fake` run had 2,431 passes, four failures and 26 skips. The race run had 713 passes, four failures and four skips, with no race report.

The test selectors caught all 18 isolated mutations in disposable source copies.

- Ran a worker as root.
- Made a worker root filesystem writable.
- Made the normalization network external.
- Attached the query worker to a bridge.
- Added database configuration to the query worker.
- Made the original-evidence mount writable.
- Used the API database role for normalization.
- Allowed worker startup before the migration gate completed.
- Removed `noexec` from normalizer scratch.
- Changed the query memory limit.
- Accepted a duplicate release service.
- Accepted an incomplete optional release fleet.
- Accepted a release missing a required core service.
- Refused valid optional service digests.
- Claimed a job despite full scratch.
- Cleared the durable storage pressure flag while paused.
- Removed the operator-visible storage pressure reason.
- Accepted a stale worker lease generation.

#### Historical release and recovery results

Three unsigned local test releases used staged OCI images without clean Dockerfile builds. All 413 checksums verified for each release after the launcher refresh. Version 0.1.0 supplied the baseline, 0.2.0 the update and 0.3.0 an intentionally broken API for rollback. The real offline `TestM3InstallIntegration` recorded 2/0/1 (pass/fail/skip), counting the parent, the amd64 pass and the arm64 skip.

Only the Debian Docker lane ran. The full eight-lane matrix remains open. Earlier M1e counts are pass/fail/skip.

| Analysis | install | backup_restore | update | uninstall | Total |
| --- | --- | --- | --- | --- | --- |
| Off | 12/0/0 | 16/0/0 | 17/0/0 | 15/0/0 | 60/0/0 |
| On | 12/0/0 | 16/0/0 | 17/0/0 | 15/0/0 | 60/0/0 |

The first enabled `backup_restore` recorded 15/1/0. Rendering the base Compose files alone introduced analysis services without images. Moving the optional ownership labels into `analysis.yaml` preserved the labels and let both backup reruns pass at 16/0/0 each.

The earlier deployed pressure run published four pilot generations before the event API returned HTTP 503. Deployed fleet recovery recorded 4/2/0 with `query_unavailable`. Landlock denied DuckDB access to `/proc/self/cgroup`. The original query image was superseded.

The `fxm3g` amd64 native rebuild completed 351/351 steps with pinned DuckDB v2.0.1, unchanged build flags, two jobs and a 6 GiB cap. The rebuilt worker binary has SHA-256 `0d7f6e07b733c19e50f37e843551dc8372cdb9a6166799c4393c32150532ecc6`. The Landlock change in `cmd/fartex-lake-query/main.go` grants read-only file access to `/proc/self/cgroup`, `/sys/fs/cgroup/memory.max` and `/sys/fs/cgroup/cpu.max`.

The standalone `lake-query` service extracted from `kit.yaml` used prefixed names, a fixture secret, private PID and cgroup namespaces, UID/GID 65532:65532, a read-only root, no network and no capabilities. Limits were 1 GiB, 64 PIDs and one CPU. The baseline and `--self-test` recorded 2/0/0. Confined DuckDB read one Parquet row. The baseline could read both `/proc/self/status` and `/sys/fs/cgroup/memory.current`. The confined probe could read neither and accepts either `EACCES` or `ENOENT`.

The initial standalone run stopped before deployment because the stock launcher uses the `fartex` Compose project and fixed volume names. The subsequent private engine isolated those names from the host.

An earlier chroot fixture ran the query binary under a 1 GiB cap as UID 65532 with zero effective capabilities. Recovery recorded 6/0/0 and exercised a query stop under the cap without forcing an OOM. Pressure recorded 1/0/0 with four pilot generations in 3,402 ms and a burst of 48 in 2,207 ms. Filling 256 MiB of scratch paused processing with eight queued, 40 deferred and zero retries. All 52 became visible with zero failures or rejections and valid hashes and custody.

#### Historical Go checks

After corrections, whole-module Go tests recorded 2,423/0/26 by default and 2,437/0/26 with `fartex_fake`. The race run recorded 719/0/4 across seven packages (`internal/analysis/worker`, `internal/ledger`, `internal/launcher`, `internal/release`, `cmd/fartex-api`, `cmd/fartex-analysis` and `cmd/fartex-yara`). These runs excluded the native query build tag. Focused regressions recorded 5/0/0, ownership checks 11/0/0 and the positive and negative synthetic YARA cases 2/0/0.

All 29 files passed `gofmt` checks. Both scripts passed the mode check with `100755` in the index. `govulncheck` passed with zero reachable or imported vulnerabilities and one module-only finding.

Initial whole-module `go vet` passed on Linux by default and on Linux, Windows and Darwin with `fartex_fake`. The Windows and Darwin default runs exhausted the 2 GiB memory limit compiling the Anthropic SDK. Final targeted vet checks for `internal/launcher`, `internal/ledger` and `cmd/fartex` passed all six platform and build combinations.

#### Deployed amd64 verification on the private Debian Docker lane

**Deployed recovery and pressure passed. Release qualification remains open.** The `fxm3g` lane had a private cgroup, two CPUs, 2 GiB RAM, dedicated engine storage, no published ports and no host socket mount. The stock launcher retained its normal project and volume names inside that engine. The controller checked the local socket, hostname, engine identity and data root. Each unsigned, staged kit (0.1.0 baseline, 0.2.0 update and deliberately unhealthy 0.3.0) passed 10/10 checksums. The baseline deployed through a private loopback registry in 34 seconds with seven healthy base services and three running workers.

The rebuilt query OCI manifest is `sha256:e98a4a7aa0a20b6c024bca8d7340a9f4e8cd49f240a009545bd9da938fc1c0d8`. The verified archive SHA-256 is `2c59ff1e05f5a6041cdfa994ba51e994c873aba2625585ed1ab0602a28283323`. The worker matched the standalone binary byte for byte. The deployed `--self-test` passed under UID/GID 65532:65532 with a read-only root, no network, all capabilities dropped, one CPU and 1 GiB RAM. Confined DuckDB v2.0.1 read one Parquet row, denied TCP and outside files, and had neither TPCH nor TPCDS installed. The locked offline YARA-X 1.25.0 engine build took 7 minutes 52 seconds with two CPUs, two jobs and 6 GiB RAM.

- Deployed `TestM3FleetRecovery` initially recorded 4/2/0 because the controller expected a raw 32-byte fixture and the installation used hexadecimal. After correcting the temporary fixture representation, the rerun passed 6/0/0 in 5.32 seconds. It restarted disk-backed PostgreSQL 17.12 with UTF-8 storage and killed and restarted the deployed query process under its 1 GiB cap. No OOM was forced. The temporary fixture was removed from private tmpfs.
- Deployed `pressure.sh` passed 1/0/0. Four pilot generations took 2,239 ms and a burst of 48 took 3,482 ms. Filling the bounded normalizer scratch mount paused processing with four processed, eight queued, 40 deferred, zero failures and zero retries. All 52 were accepted, processed and visible after recovery. None failed or were rejected. API progress, original hashes and custody passed.
- Deployed `positive.sh` passed 1/0/0. The controller uploaded a synthetic EVTX file over HTTP, then the owner granted processing and reader access only for that committed test input and its case operator. HTTP event search returned one matching channel. The API database role retrieved the actor-scoped occurrence links and receipts. The owner cross-checked two persisted findings against one Sigma receipt linked to the event and one YARA receipt with the exact file byte range. Original bytes and custody verified. The receipt checks used PostgreSQL because the legacy HTTP findings route excludes lake-derived rows. This exercise covers synthetic input with explicit owner grants only.

| Analysis-enabled staged M1e | Install | Backup and restore | Update | Uninstall | Total |
| --- | --- | --- | --- | --- | --- |
| Debian Docker (pass/fail/skip) | 10/2/0 | 16/0/0 | 16/1/0 | 15/0/0 | 57/3/0 |

The staged API omitted portal assets. The install checks for a portal response on port 7780 and the sign-in page failed. The combined check for the old version running after rollback also required portal HTTP 200 and failed. Automatic rollback, restored baseline state, data and key preservation, failed image removal, healthy update, idempotency and downgrade refusal passed. The install checkbox stays open pending full portal-enabled qualification and arm64 coverage. The eight-lane matrix, signing decision, live intake preflight, grant provisioning and brokered-only custody bridge remain outstanding.

#### Current whole-module Go checks

Both runs used `go test -p 1 -count=1 -json ./...` with `GOGC=50`, `GOMAXPROCS=2`, 2 GiB RAM, two CPUs and disk-backed PostgreSQL 17 with UTF-8 storage. The second run added `-tags fartex_fake`. The default run recorded 2,421/2/26 tests and subtests (pass/fail/skip) and `fartex_fake` recorded 2,435/2/26. Each recorded 44/1/8 packages and exited 1 with zero cgroup OOM kills.

The only failures in each run were `TestM3HostileProjection/shared_control_policy` and its parent. At `internal/safetext/projection_test.go:16`, the test could not open `web/portal/src/hostile-codepoints.json` because the staged source excluded the portal. No replacement source or fixture was used.

### Task 10c

**Portal-enabled amd64 verification.** The private Debian Docker lane staged HEAD `0b687cc` with `web/` included. All three unsigned amd64 kits passed 10/10 checksum checks each. The builds used the verified retained query OCI image and a fresh YARA-X build. The portal entry measured 189,421 bytes. With analysis enabled, install passed 12/0/0 and update passed 17/0/0 (pass/fail/skip), including HTTP 200 from the restored portal after rollback. This closes the earlier missing-portal failures for this lane. Arm64 and release signing remain open.

Go 1.26.12 ran `go test -p 1 -count=1 -json ./...` against disk-backed UTF-8 PostgreSQL 17.12 with SCRAM, 2 GiB RAM, two CPUs, `GOGC=50` and `GOMAXPROCS=2`. The default run recorded 2,422/0/27 tests and subtests. With `-tags fartex_fake` the result was 2,436/0/27. Each recorded 45/0/8 packages. No OOM kills occurred. The fake run explicitly passed `TestM3HostileProjection/shared_control_policy` and skipped the Git index script-mode check because the source came from `git archive`. The individual skip reason for the default run was not retained.

**Grant provisioning awaits an owner decision.** [Migration 0021](../../internal/ledger/migrations/0021_m3_analysis_queue.sql) assigns processing grants to the migration owner. Installation creates service roles. Case creation, membership and custody commit confer no analysis permission. [Fleet reconciliation](../../internal/ledger/migrations/0024_m3_fleet.sql) consumes an enabled `analysis_sources` row per case and evidence item for normalization and scanning. The [API snapshot](../../internal/ledger/migrations/0022_m3_lake_manifest.sql) also requires an `analysis_readers` row for the individual actor and current case access. The isolated query worker receives authorized data through the broker and has no database login. The [positive fixture](../../scripts/test/m3/positive.sh) inserts both grants as owner after upload. No production lifecycle step creates those rows.

The [worker decision](../decisions/M3-worker-backpressure.md) separates source permission from membership. The [detection decision](../decisions/M3-detection.md) requires a live processing grant. Neither selects a provisioning workflow or reader set. Two options remain for the owner.

1. Provide an owner-only command to approve or withdraw processing for a specific committed ordinary case/evidence pair and separately add or remove named readers. Each new item requires explicit review.
2. Let the owner register a case policy naming approved sources and readers. Apply that policy at custody commit and reconcile grants when the policy changes. Require separate approval to backfill existing evidence.

Both options must exclude restricted and unclassified inputs, preserve revocation and generation checks, and deny access without explicit authority. No policy was selected or implemented.

**Item 3. Event counts, pinned exports and detection receipts.** Event search now returns `total_matches` for the full authorized filter before pagination, `truncated` when a next cursor exists and a `snapshot_token` for restarting the same search. The broker counts directly from sealed manifests when segment bounds and predicates suffice. Otherwise the initial request must admit all eligible segments together. If the first page has a lookahead row, DuckDB counts matches over the same verified files with the same filter. Later pages reuse the pinned count. Coverage reports `verified_ranges_total`, `reason_codes_total` and its own `truncated` flag for lists capped at 1,024 ranges and 32 reasons. The portal shows loaded and total counts, distinguishes additional pages from the 2,000-row display cap and flags incomplete coverage details.

The portal supplies the same token to both the CSV check and the attachment download. It blocks export when the token is absent or the view is stale. The CSV endpoint still accepts an unpinned request. A supplied token restarts at the first row and is distinct from a continuation cursor. Both share the broker's 64-entry process-local store, expire after two minutes and are bound to actor, case, scope revision and filter. Eviction or restart can invalidate a token earlier. Each request rechecks authority. Stale tokens return HTTP 409 `stale_cursor`. Export checks snapshot ID and token across pages and retains the 10,000-row limit and 25-second request deadline.

`GET /api/v1/cases/{id}/analysis-detections` returns actor-scoped occurrence and finding IDs with rule and engine attribution, source references, event provenance and file offsets. Optional parameters are `evidence_id`, a positive decimal occurrence `cursor` and `limit` (default 50, range 1–100). The raw query is limited to 512 bytes and the request to five seconds. Case discovery merges authorized occurrence IDs in ascending order, including file matches without active Parquet generations. More than 256 contributing sources exceeds the case discovery limit. A page reports `next_cursor` and `truncated`. Each occurrence returns at most eight receipts with `receipts_truncated` and no receipt continuation. This is a separate HTTP route. The legacy findings route is unchanged. No migration or new dependency was added.

The initial API tests found missing metadata and HTTP 404 instead of 401 for the unregistered route. Broker tests needed fields absent from the original contract. Portal pagination and chronology went from 23/4/0 to 27/0/0 (pass/fail/skip). TypeScript, Vite and the size check passed with a 189,421-byte entry. The native DuckDB worker rebuild completed 351/351 steps because both IPC and SQL changed. Focused Go tests with PostgreSQL and the real worker progressed from 81/6/0 through 85/2/0 to 87/0/0 after correcting the chroot's `/dev/null`, the segment fixture, admission timing before append to preserve scope, and the expected CSV `Text: ` prefix.

Review added `TestM3PinnedCoverage`. Three assertions initially exposed coverage drift (0/1/0). Pinned results now preserve the original coverage context through first publication and newly queued work while rechecking current access. The coverage list caps were tested at the API projection layer. Oversized coverage merges can still hit the existing ledger limit and return HTTP 422 before projection.

The final focused rerun with the real, relinked Sigma worker passed 88/0/0 tests and subtests across 2/0/0 packages with zero OOM kills. All 17 changed Go files passed `gofmt`. The deployed stack and browser checks have not been rerun since these changes.

**Item 4. Single-request Sigma parity.** The Task 6 synthetic equality rule now completes over all 100 segments (619,339,705 Parquet bytes) in one request. The regression test runs after the original ten batches and checks the 15-second deadline, exact coverage and callback count. With temporary timing markers, the original worker entered the count query about 2.0 seconds into the single request. No count completion was observed before the 15.001-second timeout. Across ten 1M batches the count alone took 1.417–1.466 seconds each, and the ordered row query repeated the predicate. Total batch time was 31.532 seconds.

The worker now uses one bound RE2 match per string predicate against a complete member of the canonical flat JSON object. Case folding applies only to the value. Wildcards consume complete JSON characters, including escapes. Numeric, missing and existence tests retain their previous paths. New oracle rows cover key case, embedded field-like text, neighboring fields, escaped quotes, newlines and Unicode escapes. The timing markers were removed before the final native link.

| Rows | Requests | Matched | Emitted | Truncated | Scan time |
|---:|---:|---:|---:|---:|---:|
| 1,000,000 | 1 | 8,850 | 1 | 8,849 | 0.824 s |
| 10,000,000 | 10 | 88,496 | 10 | 88,486 | 7.736 s |
| 10,000,000 | 1 | 88,496 | 1 | 88,495 | 7.025 s |

The focused `^TestM3SigmaSemantics$` run with both sizes passed 18 tests and subtests with zero failures, skips or OOM kills. Timings include authenticated IPC with the Linux amd64 DuckDB worker under a two-CPU, 2 GiB container limit and exclude fixture construction. The run retained filesystem cache and used disk-backed UTF-8 PostgreSQL 17.12. This sample establishes parity for the seeded rule and data only.

### Task 11

**The deployed amd64 synthetic API and pressure checks passed twice. M3 remains open.** The controller reported incomplete with exit code 3 because the real browser gates were skipped. Neither synthetic nor replay results can close M3.

The [controller](../../scripts/test/m3-exit.sh) runs inside a disposable Debian lane. Build [the checker image](../../scripts/test/m3/Dockerfile) as `fxm3i-exit:dev` from the repository root in that engine. Select `FXM3_PRIVATE_ENGINE=fxm3i`, the API service network in `FXM3_NET`, `FXM3_PORTAL_URL=http://127.0.0.1:7780` inside the verified API network namespace and an absolute controller directory in `FXM3_RESULTS`. Each attempt creates a fresh mode-specific result directory. An incomplete run exits nonzero. The pressure drill changes queue limits only in the disposable installation and creates its own synthetic case.

With no `FXM3_INPUT`, synthetic mode generates two EVTX records in one original, one matching and one nonmatching channel, and a YARA marker in unused space. It computes expected offsets and identities independently before creating explicit processing and actor reader grants. Neither provisioning option was implemented. Both records lack justified time bounds. The checker requires strict separation for precedence. The tests reject precedence for touching and unknown intervals. The route checks compare evidence-filtered search, individual lake-backed detail reads and the paged chronology API against [ground truth](../../scripts/test/m3/ground-truth.schema.json). They also check the original hash and custody, parser balance, a point query, and attributed detection receipts. This observes the API side of chronology. The browser gates remain skipped and final verification returns 3 after otherwise successful checks.

For supplied inputs, set `FXM3_CASE`, `FXM3_INPUT` and `FXM3_SESSION_FILE` (a protected cookie file). The controller reads `ground-truth.json` and `receipt.json`. The receipt combines scope and isolation using Mode, Case, Origin, TruthSHA256 (lowercase SHA-256 over exact manifest bytes), Scope (`isolated-defender`), Kind (`stimulus`), Approval (`fixture`, `recorded` or `S1` respectively), IsolationAt and Expires (RFC 3339). Recorded and live inputs require a detached raw Ed25519 signature in `receipt.sig` over the exact receipt bytes and an independently provisioned raw owner public key at `/etc/fxm3/owner.pub`. The provisional freshness window is 30 minutes and maximum receipt lifetime is one hour. Owner review of this format and the live process remains open. No key or authorization was provisioned.

The tests-first run failed to compile on missing contracts. The final Go 1.26.12 selector passed 25 tests and subtests with zero failures or skips. Each of the following isolated guard removals was caught.

| Test | Mutations caught |
| --- | --- |
| TestM3ExitReconciliation | Parser count, gap reason, result cardinality, duplicate row, unknown-time ordering, full reference and clock equality, strict precedence |
| TestM3ExitRejectsReplayAsLive | Case, mode, scope, approval, expiry, freshness, future isolation, origin, manifest digest, signature, stimulus kind |

Freshness initially survived because the lifetime limit also rejected the stale sample. A 31-minute-old sample within the permitted lifetime now fails when the freshness guard is removed. The restored selector passed.

The retained Task 10b OCI archive matched its recorded SHA-256. The SQL Git blob changed from `502569e292639b9215e888638ca9098dc41d15fa` at 0b687cc to `6e675feb3118b5b5cc99ba190e3f6297a16e3396`, and the runner and IPC also changed. The old image was excluded. The first offline attempt lacked Go and npm dependencies. The following results supersede that attempt.

#### Deployed synthetic qualification on Linux amd64

The current DuckDB v2.0.1 build completed 351/351 steps with two jobs and a 6 GiB cap. The audited static link produced worker SHA-256 `ebeb8cc6fc8b16f7e7c67c541dbb18e82c3924f4363fd5152ca02a9441ea66d5`. The OCI manifest digest is `sha256:cc12bdec5a6c5d65be2a81195090f97fe8c37d358bf084af07a55d87b40fe021`. The retained `%TEMP%\fxm3i-task11\query.oci.tar` matched SHA-256 `bdf6f8c46a99f86eda8eb91208615850f8fd599cebaa2586cfb7b8552c9dd8cf` after copying. YARA-X 1.25.0 passed the archive, lockfile, licence tree and rule checks and compiled offline in 8 minutes 17 seconds under the same limits. Both builds recorded zero OOM kills.

The unsigned staged kit passed 10/10 checksums. The stock launcher installed it with analysis enabled in an independent Debian engine with private storage, no host socket and no published host ports. Seven base services were healthy, three workers ran and the portal shell loaded. The first checker request used the Compose hostname, which the API host policy rejected. The controller now verifies the selected network and runs the reader in the API container’s network namespace using its loopback origin. The host policy and the private-engine guard remain intact.

Each of the two completed synthetic runs used a fresh case and explicit fixture processing and reader grants. Counts below are per run, including nonmatches. The application reported unknown source coverage.

| Deployed check | Pass/fail/skip | Observation |
| --- | --- | --- |
| Receipt and scope | 1/0/0 | Mode, case, origin, isolation and ground-truth digest matched |
| Custody | 1/0/0 | Valid chain and verified SHA-256 for the 69,632-byte original |
| Parser balance | 1/0/0 | 0 mapped, 2 fallback, 0 skipped at offsets 4608 and 4888 |
| Search and lake detail | 2/0/0 each | Two distinct identities matched their original references |
| Detection receipts | 2/0/0 | One attributed Sigma event and one YARA-X file range |
| Chronology API | 2/0/0 | Two one-row pages, both unknown time, zero strict pairs |
| Review Focus 5 point filter | 1/0/0 | Excluding unknown time returned zero records. No deployed known-time or drift sample |
| Review Focus 6 pressure | 1/0/0 | 4 pilot and 48 burst inputs, 8 queued and 40 deferred during pause, zero retries while paused. All 52 processed, visible and custody-verified, zero failed or rejected |
| Browser gates | 0/0/3 | Hostile sinks, visual chronology and paint latency remain open |

The first completed run measured 3,796 ms for the pilot and 3,456 ms for burst ingress. The repeat measured 2,642 ms and 2,997 ms respectively. Each reconciliation made 10 requests with zero upstream-console visits. The slowest requests took 140 ms and 143 ms respectively. These timings exclude browser paint.

#### Whole-module and portal results

Both module suites ran on a328e9a plus Task 11 using verified dependencies, Go 1.26.12 with CGO disabled, two CPUs, 2 GiB, GOMAXPROCS=2, GOGC=50, `go test -p 1 -count=1` and disposable disk-backed PostgreSQL 17.12 with UTF-8 and SCRAM. Both exited zero with no OOM kills.

| Suite | Tests pass/fail/skip | Packages or files pass/fail/skip |
| --- | --- | --- |
| Default | 2,454/0/27 | 46/0/9 |
| fartex_fake | 2,468/0/27 | 46/0/9 |
| Vitest | 1,019/0/0 | 74/0/0 |

Each Go run adds 32 passes over the 0b687cc baseline. Task 11 contributes 25. The other seven are the detections scope subtest, pinned export and search totals, pinned coverage, coverage list caps, analysis detections, export snapshot and query detail pinning. The checker command adds a package without tests. Review Focus 5 time bounds passed 18/0/0 in each build. Review Focus 6 admission, lease, lag, manifest and fleet recovery tests recorded 43/0/2 in each build. PostgreSQL restart and native query cgroup recovery required separate harnesses. The other skips cover optional kind, SSH, EVTX, Chainsaw, native worker and architecture fixtures and Git index access.

Portal npm ci, tsc --noEmit and the production build passed. Vitest includes 12 chronology, 15 pagination and seven hostile-text tests. Initial JavaScript measured 189,421 bytes and the graph chunk 224,021 bytes. No real browser was used. No authorized replay fixture was found. Live was not invoked. Arm64 remains unqualified. Grant provisioning and acceptance of the receipt format remain owner decisions. No new dependency or migration was added.

Cleanup left zero fxm3i Docker objects and all seven development containers healthy. Approval for removing the workspace scratch directory `C:\fartex\.fxm3i` failed.

### Tasks 10 and 11 follow-up — case policy and brokered originals

The owner has NOT decided either question. The orchestrator is taking the recommended option for each as a **provisional default**, because the software is unreleased and both are cheap to reverse.

[Migration 0027](../../internal/ledger/migrations/0027_analysis_bridge.sql) adds `analysis_custody` for identity references, `analysis_policies` for case settings and the private `analysis_originals` projection. Custody triggers apply grants in the committing transaction. Existing manual grants are disabled on upgrade. With no policy, no evidence is automatically processed. The [decision record](../decisions/M2-M3-brokered-analysis-bridge.md) describes the dedicated reader and withdrawal behaviour.

The case creator needs an active investigator session and current case access. GET and PUT `/api/v1/cases/{id}/analysis-policy` read and replace the policy. The source classes are `upload`, `ssh`, `kubernetes` and `import`. Readers are up to 64 eligible operator UUIDs. POST `/api/v1/cases/{id}/analysis-policy/backfill` accepts 1–32 distinct `evidence_ids` for existing eligible originals. Policy changes and approvals are audited. Only API types changed in the portal. No browser review or milestone exit is implied.

#### Ledger objects and regression checks

Migration 0027 adds six triggers. `analysis_evidence_commit` and `analysis_brokered_commit` register custody. The four `analysis_native_*` triggers keep legacy detection runs, findings, links and occurrences tied to ordinary evidence. Source and detection references use the new custody identity. Intent uniqueness includes the grant generation so explicit reapproval can schedule new work without reviving old leases.

The new guarded routines are `analysis_policy_owner`, `analysis_policy_get`, `analysis_policy_set`, `analysis_policy_backfill`, `analysis_apply_policy`, `analysis_commit_source`, `analysis_check_legacy`, `analysis_brokered_manifest` and `analysis_visible_sources`. The API role can execute only the three policy operations and scoped discovery among these additions. The migration updates `analysis_scope_live`, `analysis_admit`, `analysis_reconcile`, `analysis_reconcile_brokered`, `analysis_work_source`, `lake_invalidate_generation`, `lake_publish_segment` and `lake_add_matches`. The last two retain their existing validation bodies with checked substitutions for the original lookup.

All 18 mutations below caused the intended named test to fail in an isolated source copy. Each cell describes one caught change.

| Test | Caught | Caught | Caught |
|---|---|---|---|
| `TestAnalysisPolicyAPI` | Return 403 for a hidden case | Drop readers from PUT | Report zero approvals |
| `TestAnalysisBridgePolicy` | Omit case owner comparison | Retain old readers on upgrade | Change backfill audit action |
| `TestAnalysisBridgeBrokered` | Omit worker object ID | Classify SSH as import | Ignore matching restricted digest |
| `TestBrokeredOriginalReader` | Accept another object ID | Accept another case | Ignore manifest change |
| `TestBrokeredSSHClassification` | Ignore digest pin | Ignore journal filename | Release state object |
| `TestBrokeredReaderKit` | Allow writable original mount | Substitute restricted volume | Redirect reader to ordinary evidence |

The synthetic pressure drill installs a case-specific, temporary database trigger to reserve dispatch for the normalization pressure test. Its grants come through the owner API. The fixture removes the trigger and function on exit.

#### Bridge verification, 15 December 2026

The final synthetic controller run returned 3, incomplete. Search, detail and chronology reconciled two events, two detections and one custody original. Both times were unknown. Pressure recovered 52 of 52 with eight queued, 40 deferred and zero rejected or failed. Hostile-text browser checks, chronology browser checks, paint timings and arm64 were skipped. The installed OpenSSH and lifecycle results are in the [M2 follow-up](M2-collection-and-credentials.md#task-8-follow-up--brokered-analysis-bridge). No milestone exit is claimed.

The Task 11 query archive matched SHA-256 `bdf6f8c46a99f86eda8eb91208615850f8fd599cebaa2586cfb7b8552c9dd8cf` and its production Go sources were unchanged. The offline YARA-X build used two jobs and 6 GiB. The Go 1.26.12 suites used 2 GiB, two CPUs, GOMAXPROCS=2, GOGC=50, serial package execution, count one and disk-backed PostgreSQL 17.12 with UTF-8 and SCRAM. The first snapshot omitted the build directory and failed two Dockerfile checks. After restoring the inputs the full default rerun passed 2,522/0/27 and the fake-tag suite passed 2,536/0/27, in passed/failed/skipped order. Both recorded 47/0/9 packages. API race passed 207/0/0. Linux vet, the CGO-disabled API build and gofmt on changed files passed. Repository-wide gofmt also listed two untouched launcher files, `custody_recovery.go` and `fakeengine_test.go`.

Portal tsc passed, Vitest passed 1,019 tests and the production entry measured 189,421 bytes. No new dependency was added. Filtered host inventories showed zero remaining `fxbr` containers, images, volumes or networks and seven running healthy development containers.

### As built — synthetic browser checks, 15 December 2026

The [browser harness](../../scripts/test/browser/run.mjs) ran 21 checks across M2 and M3. Eighteen passed and three failed, including the [M2 walkthrough](M2-collection-and-credentials.md#as-built--synthetic-browser-walkthrough-15-december-2026) and both graph captures. The private disposable engine blocked egress. Chromium `156.0.8078.149` ran with both `--disable-component-update` and `--disable-background-networking` verified. The origin check recorded zero external requests. **Gate b did not run.** The hostile-text sink inventory remains unverified. No milestone exit is claimed.

**Gate c passed all six [analysis checks](../../scripts/test/browser/analysis.browser.mjs).** At 1280 × 800 with the lower panel maximized, the first event was visible, row height was 30 px, estimated capacity was 11 rows and the document had no horizontal overflow. Alternating empty and populated searches presented the expected result states. The evidence pivot preserved the SHA-256 and displayed custody information. During a stalled search, the stale-results notice appeared and the command palette and evidence tab remained usable.

Each timing is a **fixture observation, provisional, awaiting owner**. All values are milliseconds in the tested workload. The browser used two animation frames to observe a paint opportunity. The finding fixture used PostgreSQL commit timestamps for manually created findings and live browser refresh.

| Interval | Target | Samples in order | p50 | p95 | Worst |
|---|---:|---|---:|---:|---:|
| Keydown to visible input | 100 | 25, 25.9, 33.1, 18, 18.1 | 25 | 33.1 | 33.1 |
| Event request to presented result | 1,000 | 116, 120, 121, 135, 120, 135 | 120 | 135 | 135 |
| Finding commit to paint opportunity | 2,000 | 154, 1148, 625, 1119, 605 | 625 | 1148 | 1148 |

**Gate d passed 10 captures and failed two.** Overview, case, evidence with custody, search and findings passed in light and dark at 1440 × 900. Both graph checks timed out waiting for the first visible `.graph-stage canvas` at [run.mjs line 128](../../scripts/test/browser/run.mjs#L128). Graph data was visible in both failure captures. The files `m3-graph-light.png` and `m3-graph-dark.png` are exact copies of the corresponding `failure-m3-graph-<theme>.png` captures. Both results remain failures. Agents and Briefs had no portal routes and did not run. No portal defect was confirmed.

### As built — synthetic browser rerun, 15 December 2026

The `fxbw-browser3` report records 24 passes in 25 checks run with Chromium `156.0.8078.149` and zero external requests. Gate A passed cancellation after the test separated the decision from source health. Its partial job failed as unsupported with zero evidence, as recorded in the M2 rerun. **Gate B was neither implemented nor run.** These functional checks provide no hostile-text assurance. M2 and M3 remain open.

**Gate C passed all six checks** in `scripts/test/browser/analysis.browser.mjs:31–178`. At 1280 × 800 the maximized lower panel showed the first event, with 30 px rows, estimated capacity of six rows and no horizontal overflow. The evidence pivot preserved the hash and custody details. During a stalled request the stale notice appeared and case navigation and the command palette remained usable.

Each timing is a **fixture observation, provisional, awaiting owner**. Values are milliseconds to a browser paint opportunity. The manual finding interval starts at the PostgreSQL commit timestamp.

| Interval | Target | Samples in order | p50 | p95 | Worst |
|---|---:|---|---:|---:|---:|
| Keydown to visible input | 100 | 60.6, 22.5, 33.7, 33.7, 30.8 | 33.7 | 60.6 | 60.6 |
| Event request to presented result | 1,000 | 131, 135, 133, 137, 119, 121 | 131 | 137 | 137 |
| Finding commit to paint opportunity | 2,000 | 166, 1132, 593, 1182, 663 | 663 | 1182 | 1182 |

**Gate D passed 16 of 16 eligible captures** at 1440 × 900. Overview, case, evidence, search, findings, finding detail, guided collection and graph each passed in light and dark. Investigator had no synthetic runs or notes. Agents and Briefs had no portal routes. Card mode hides the first shapes canvas (`web/portal/src/styles/app.css:1322–1324`). The revised `scripts/test/browser/run.mjs:126–181` checks the visible labels canvas, evidence and finding cards and an SVG relationship. It also verifies the selected finding and evidence link, and the revoked collection fixture.

The following paths are relative to `web/portal/src`. Each screenshot pattern covers both themes. After each change the production entry measured 189,413 bytes and the graph chunk 224,021 bytes. TypeScript passed and Vitest passed 1,023 tests.

| Change | Rerun screenshots | Source and regression tests |
|---|---|---|
| D1. Reserve 300 px for graph controls and cards above the maximized timeline. | `m3-search-{light,dark}.png` | `layoutPrefs.ts:12`, `panelSize.test.ts:43–48` |
| D2. Label counts by latest analysis run and distinguish separately recorded observations. | `m3-evidence-{light,dark}.png` | `detect.ts:21–23`, `workspace/Inspector.tsx:234`, `detect.test.ts:25–28` |
| D3. Clip long labels inside the analysis pill and preserve the complete label and message on hover. | `m3-evidence-{light,dark}.png` | `workspace/tables.tsx:52–57`, `styles/app.css:905–911`, `workspace/tables.test.tsx:10–19` |
| D4. Label the graph count “Findings in graph” and reserve room for the evidence hash chip and gutters to remove the extra ellipsis. | `m3-case-{light,dark}.png`, `m3-graph-{light,dark}.png`, `m3-search-{light,dark}.png`, `m3-evidence-{light,dark}.png` | `graph/model.ts:419`, `graph/docModel.test.ts:222`, `workspace/tables.tsx:63–80`, `workspace/tables.test.tsx:5–8` |

### As built — rendering-safety browser gate, 16 December 2026

Owner allowed a Claude agent for this test, 2026-12-16. Task 7's `hostile.browser.mjs` line stays unticked.

Added `scripts/test/m3/hostile.browser.mjs`, `hostile.fixture.mjs`, `hostile.mutations.mjs`, `hostile.Dockerfile` and `hostile.sh`. The gate serves the built portal from the image by request interception and answers every `/api/v1` route with made-up JSON. The container has no network (`--network none`, 2 GiB, 2 CPUs, all capabilities dropped). Chromium `156.0.8078.149` ran with both safety flags verified. It writes `focus-1.json` and screenshots to `.private/status-page/m3h/`. `receipt.mjs` now reads `focus-1.json`: absent gives `skip`, a strictly valid all-pass file with every mutation caught gives `pass`, anything else gives `fail`. The receipt stays `incomplete` and `milestone: false`.

**What ran.** Nine payload classes (script, handler, SVG and MathML, `javascript:` and `data:` links, CSS injection, bidi and zero-width, terminal escapes, markdown, UI imitation, 6,000-character tokens) went through the case list and shell, the event search rows, chronology and event inspector, the finding timeline, findings and finding inspector, entity inspector, evidence and custody, collections, endpoints, the endpoint picker, source health and coverage strips, the CSV export form and download, clipboard copy, and the graph in card, hosts, activity and canvas-shapes levels (hostile text on canvas proven drawn). Each view was checked in light and dark for: no script ran, no element built from payload markup, no foreign link or navigation, zero off-origin or `m3h-` requests, no raw invisible character in text, tooltip, accessible name or canvas, no horizontal overflow, literal text on screen, no fake control, no style takeover, bounded titles, focus return. On the real portal: 68 checks passed, 0 failed, 0 off-origin requests.

**Not verified.** The sealed fixture does not exercise the Go projection end to end, so `TestM3HostileAPIFrames` and the CSV tests are separate. Not covered: investigator history and notes, reach approval, brokered download headers, SSE frames, upload tray, the palette, the briefs views, mixed-direction truncation measured pixel by pixel, spreadsheet import, terminal emulators, arm64, and any live or replay data. Accessible names were checked as attributes, not through the accessibility tree. The plan's `--network "$FXM3_NET"` command against a live API was not run, and `m3-exit.sh` does not yet call `hostile.sh`. Incidental, not hostile-text related and not fixed: an uncaught TypeError in `graph/relationshipLayout.ts` `relationshipAnchor` after switching graph view with a relationship in focus.

**As-built, 2026-12-16 — graph view switch.** The [regression tests](../../web/portal/src/graph/relationships.test.ts#L27) reproduced the TypeError in full and compact cards. Activity's card indices can persist for one render after Evidence trail replaces the geometry. [Relationship labels](../../web/portal/src/graph/relationshipLayout.ts#L101) now apply the same range check as the card layer before looking up routes. Both cases passed and caught all three mutations (removing the check, allowing the first invalid index and dropping all card labels). An isolated copy with locked dependencies passed all 1,073 portal tests, type checking and the production build. Entry JavaScript remained 189,824 bytes. Browser verification of this fix remains open.

### As built — required rendering checks, 16 December 2026

The [M3 controller](../../scripts/test/m3-exit.sh) now runs `hostile.sh all` after receipt validation and before reconciliation and pressure in every mode. Stage the reviewed portal build at `web/portal/dist` or set `FXM3H_DIST` to its absolute controller path. Preload the final image from `build/browser.Dockerfile` as `fxm3h-browser-base:dev` in the disposable engine before disconnecting it. The controller disables the base build fallback and writes `focus-1.json` and screenshots into the fresh result directory. The [shell regression test](../../scripts/test/m3/hostile-exit.test.sh) reproduced the missing gate before integration. With the other controller steps stubbed, a browser failure and a missing report now both stop qualification and leave the failed status intact.

The [sealed browser run](../../scripts/test/m3/hostile.browser.mjs) checks both themes for visible direction markers and inert markup in a finding's investigator note, a pending Reach approval confirmation, the upload tray, a filtered command palette result and refreshed evidence. Briefs coverage includes claims, citation support, reports, previews, deadlines and release history. A synthetic fetch stream supplies an `evidence.added` frame. The portal must display the refreshed evidence name, keep frame data out of the page and reconnect with the expected last event ID. Six new [negative controls](../../scripts/test/m3/hostile.mutations.mjs) remove visible markers in the targeted views.

The first combined run passed 90/90 browser checks with zero off-origin requests and zero script executions. It counted 17/18 mutations. The HTML control triggered both expected failures, then its overlay blocked a click into event detail. The control now finishes at the events table, where the full corpus is already present. Harness errors still fail a control.

**Final `hostile.sh all` rerun.** The built portal passed 90/90 checks across light and dark themes with zero off-origin requests and zero script executions. The light-theme controls caught 18/18 mutations with zero harness errors. Both [fixture tests](../../scripts/test/m3/hostile.fixture.test.mjs) passed.

This exercise uses synthetic responses and an in-browser stream. It does not verify live or replay data, the server's SSE transport, an actual approval or upload, investigator run history, brokered download headers, pixel-level truncation, accessibility tree output, spreadsheet or terminal behavior, or arm64. The shell test does not qualify the full disposable installation. M3 exit remains unverified.

### As built — operator query limits, 16 December 2026

The [lake broker](../../internal/lakequery/broker.go) uses the authorized actor across cases. Limits are **provisional, awaiting owner**. One scan can run per broker and an actor can hold one running or waiting request. The FIFO queue admits up to 64 distinct actors including the running one, using the existing cursor count as its bound. Once a second actor queues behind the first, the first cannot enter again ahead of it. Waiting uses the original deadline and 200 ms authority poll. The broker checks authority at handoff and retains the slot until the engine exits even if its caller cancels.

Of 64 process-local cursor slots an actor can use 56, leaving eight for others. A 10,000-row CSV at 200 rows per page needs a restart token and up to 49 continuations. Replaying a pinned position for the download reuses its continuation. Publishing a restart and continuation succeeds or fails together. Live entries are never evicted for capacity. Tokens keep the original two-minute expiry across replays. The broker rejects expired tokens on read and reclaims expired slots on admission. Restarting the broker clears its store.

The [event API](../../internal/api/analysis_routes.go) returns HTTP 429 `query_capacity` with retry guidance for either limit without identifying actors, counts or cases. The [ledger](../../internal/ledger/lake_query.go) rechecks the sealed scope in the audit transaction and records `lake.query_refused` against the requesting actor and case with only `query_capacity` as the reason. [Operator tests](../../internal/lakequery/fairness_test.go) cover saturation, atomic publication, replay, expiry, queue bounds, cancellation, deadlines and queued revocation.
