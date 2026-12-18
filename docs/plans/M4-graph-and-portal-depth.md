# M4 Graph and Portal Depth Implementation Plan

**Owner record, 2026-12-16.** The owner selected Cytoscape.js with fartex's own label layer. The other 25 Task 0 choices remain undecided. Renderer qualification and implementation remain open. Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked.

> **For implementation.** Use superpowers:subagent-driven-development after owner review. Write the named tests first and run each task's container command before and after implementation. Record the failing assertion and passing result. Give each task a fresh review. A skipped required test leaves its check open.

**Goal.** An analyst follows a growing, evidence-linked incident graph and can take over an unfamiliar case and find the next decision in one portal.

**Architecture.** PostgreSQL retains assertions, identity claims and committed case revisions. The API projects authorized graph data at a known revision and uses existing case SSE to signal changes. An original case workspace uses that projection for the graph, table and outline alongside replay, handoff and the decision queue.

**Tech stack.** Go, PostgreSQL 17, TypeScript, React and the existing case SSE, session boundary, installer and CSS tokens. The shipped Sigma.js 3.0.3 and Graphology 0.26.0 with project-owned Canvas, SVG and HTML layers are the S6 baseline. Implement Cytoscape.js with fartex's own label layer after the remaining gates.

**Spec.** Apply [owner requirements](../owner-requirements.md) 11 and 12, then [design goals](../design-goals.md) DG-6 to DG-8, DG-15, DG-17, DG-19 and DG-23, then the [implementation plan](../implementation-plan.md) M4 row, exit test, Components, Review Focus and S6. Preserve existing DG-9, DG-10 and DG-13 checks where related surfaces change. Apply the standing owner rules for labels and screenshots and the [portal workspace spec](../design/portal-workspace.md). The private reports *Defensive DFIR agent research* and *DFIR agent portal graph and briefings* supply context below those authorities. Follow the [M3 plan](M3-analysis-and-event-lake.md) format and named dependency contracts.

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
| 5. Clocks disagree | Preserve raw claimed time, offset, basis, bounds and recorded time. Require disjoint uncertainty intervals for temporal precedence and independent evidence for causality. Late arrival must preserve earlier case knowledge. Tasks 1, 5, 7, 8 and 10. |
| 1. Hostile text in evidence, M3 regression | Reasons and names stay inert in Canvas, SVG, HTML, copied text and accessibility names. Only authorized typed IDs supply evidence navigation. Tasks 3, 4, 7, 8 and 10. |
| Identity and scoped visibility | Distinct same-named domain hosts, untrusted aliases and recycled addresses cannot silently join. Reversal restores original identities and links. Live, historical and paged views enforce current visibility. Tasks 1–5 and 8. |
| Workspace and handoff | Graph alone supports path and status. The top decision remains visible. Keyboard and screen-reader views use the same facts, and the owner sees screenshots of completed UI. Tasks 4 and 6–10. |

## Baseline and authority

| Area | Starting point and consequence |
|---|---|
| Portal | [CaseWorkspace](../../web/portal/src/workspace/CaseWorkspace.tsx#L83) owns Trail, Activity, Hosts, selection and the inspector. [Keymap](../../web/portal/src/keymap.ts), [commands](../../web/portal/src/commands.ts) and [Palette](../../web/portal/src/shell/Palette.tsx) provide navigation. Keep the shell, graph, text primitives and existing analyst entry points. The current evidence and finding tables do not cover all graph relationships. |
| Labels and layout | [RelationshipTools](../../web/portal/src/graph/RelationshipTools.tsx#L27) persists the button and keyboard preference. [relationshipLayout](../../web/portal/src/graph/relationshipLayout.ts#L95) drops labels below the zoom threshold and on collision, and [GraphView](../../web/portal/src/graph/GraphView.tsx#L648) clears labels during movement on large views. Hosts has a separate label placer. Trail reuses slots but can allocate more lanes. [Activity](../../web/portal/src/graph/activityLayout.ts#L175) shifts old rows for insertion. M4 keeps the coordinates of existing nodes when new nodes arrive and couples visible lines to labels. |
| Identity | [M1c rules](../decisions/M1c-entity-rules.md) document first-label matching. [normalize.Host](../../internal/detect/normalize/normalize.go#L153) splits at the first dot on line 166 and uses the first label in the key on line 172. Same-named hosts in different domains collapse. [Extract](../../internal/detect/normalize/extract.go#L35) uses that host for event edges and path keys. [Detection](../../internal/detect/worker.go#L430) compares that key with the collecting endpoint. Repair both identity and comparison while retaining forwarded-log uncertainty. |
| Ledger | [Detection batch](../../internal/ledger/detection_batch.go#L110) writes findings, occurrences, entities, counted edges and bounded sources. The existing edge schema accepts three certainty words, while [the normalizer](../../internal/detect/normalize/extract.go#L81) emits observed or inferred and batching combines edges across source records. Add versioned assertions and preserve custody, finding and occurrence IDs. |
| API and stream | [Graph](../../internal/api/graph.go#L62) returns a whole document capped at 5,000 nodes and a live ETag. [Events](../../internal/api/events.go#L37) sends committed case events with a numeric resume ID and access rechecks. [Entity detail](../../internal/api/entities.go#L36) already pages findings and neighbors. M4 supplies revisioned reads and authorized deltas without broadening scope. |

| Governing conflict or scope difference | Resolution |
|---|---|
| Workspace section 4 labels edges on hover or selection and the current renderer culls labels. | The standing owner rule governs. Every connection has a nonempty plain-language label. With labels on, every drawn line has a visible label, including during movement. The explicit off state hides visual labels while keeping inspector and equivalent text. |
| Master and workspace name Sigma.js with Graphology. The follow-up considers alternatives. | S6 compares shipped Sigma.js, a separately pinned Sigma.js candidate and Cytoscape.js. The owner selected Cytoscape.js with fartex's own label layer on 2026-12-16. |
| Follow-up proposes a starting density for story nodes. | The master and DG-17 govern active-path default and one-key whole-case access. The suggested density is a research hypothesis. DG-23 adds the full table and outline equivalent beyond the workspace's node table. |
| First report prefers replay instead of a live exercise and proposes external case-management tooling. | Owner 11, 12 and 19 and the master govern. Use native case data, one portal, a live lab exit and separate repeatable replay. |
| First report makes Claude access conditional on a grant. | Owner 5, 17 and 26 govern provider and software boundaries. M4 consumes existing run and approval state. Agent changes, new response actions and briefing release belong to their own milestones. |
| Workspace section 8 allows 200 kB initial JavaScript. The executable gate reserves headroom. | Keep the 190,000-byte limit for the entry and static imports. Update the size gate to allow a separate lazy graph chunk for Cytoscape.js and the fartex label layer. S6 measured an increase over Sigma 3 of about 349 KB raw / 114 KB gzip. The full lazy GraphView chunk measured 573,230 raw bytes, above the old 260,000-byte graph limit. No new numeric ceiling was set. Measure production bundles with the [size checker](../../web/portal/scripts/check-size.mjs#L1). |

## Owner decisions

| Decision | Recommended default | Reversal cost / gate |
|---|---|---|
| Renderer and workload | Qualify Cytoscape.js with fartex's own label layer under [S6](../decisions/S6-graph-renderer.md). Approve exact candidate and runner pins via [S4](../decisions/S4-licence-register.md). Approve the benchmark environment and decide whether numeric frame-time, memory or label-cost limits are needed. The sources set no numeric limits for those measures. | Swap adapter without data migration, then repeat S6, label and keyboard checks, bundle budgets and screenshot review. |
| Dense graphs | Start labels on. Show the active path, then fold or suppress a line/label pair together where space is limited. Offer one-key whole case, expansion and table/outline traversal. Use solid Observed, dashed Inferred and dotted Possible. | Changing density or view policy affects display only and requires renewed motion, trace and accessibility checks. |
| Identity and review authority | Auto-resolve same stable ID within the registered authority where validity and provenance agree. Require scoped reviewer confirmation for merges from weaker claims and require reasons and evidence. | Approve supported identifier authorities and reviewer role before writes. Undo a merge with a revision. A different auto-resolution policy also needs reprojection. |
| Replay and handoff | Offer explicit incident-time and committed-revision modes and an explicit durable personal last-look marker. Inherit existing case/evidence retention. Where no replay window/page limit is specified, choose it during qualification. | Change limits and checkpoints without changing assertions. History already removed under retention cannot be recovered by a presentation change. |
| Attention policy | Rank current approvals, contradictions and blocked agents by explicit urgency and impact. Interrupt once when an item becomes both actionable and time-critical. Use no deadline lacking a source. | Approve classification and interruption channel. Changing them requires rank and deduplication tests. |
| Live scoring and visuals | Approve protected required path steps, minimum status facts, unknowns, permitted graph interactions and screenshot matrix before the exercise. Time the two answers together. | Changing the scored view or rubric may require a fresh, unbriefed analyst and a new measured attempt. |

## Shared execution rules

- All commands below are for future implementation and qualification. Use a reviewed source snapshot, disposable PostgreSQL 17, test network FXM4_NET and protected FARTEX_TEST_DB_URL. Reject skipped required tests. Keep protected artifacts and credentials in the disposable environment.
- M3 fleet uses 0024. Reserve 0025 for assertions, 0026 for identity and 0027 for handoff. Recheck the migration head before each task. Use additive migrations and test both fresh install and upgrade. Keep current callers and grants working.
- Use existing case-row locking before graph revision allocation, atomic projection/invalidation commits, and current evidence visibility before exposing endpoints, counts, provenance, cursors or tags. Scope all handles to case, actor and access fingerprint. Clear cached data on switching cases or losing access. Do not treat evidence text or derived text as instructions or navigation URLs.
- Case status, certainty, review state, collection freshness and verified containment are distinct. Where a fact lacks recorded verification, show the unknown. Mark the upgrade baseline as the earliest reconstructed history and disclose older gaps.
- Keep the workspace's persistent shell, dense text and tables, resizable inspector and dark/light palette. Pass the named browser checks, then show screenshots to the owner before closing each UI change.
- The approved private S1 process supplies the live stimulus and isolation receipt. Run defender-side verification only. State expected model spend before a live exercise. Record synthetic, recorded and live lanes separately.

| Parallel group | Join condition |
|---|---|
| 0 Qualification and S6 | Owner approves plan, gates and renderer evidence before production implementation. Browser only. |
| 1 Assertions, 2 Identity | Implement identity/normalization fixtures in parallel against 1's type contract. Transactional join after 1. |
| 3 API, 4 Graph, 6 Queue, 8 Equivalent | 3 follows 1–2. 4 and 8 can build against shared fixture projection and join after 3. 6 can build ranking and UI fixtures before 3, then join for scoped routes. |
| 5 Replay, 7 Handoff, 9 Palette | 5 joins 3–4. 7 follows 3 and 6 and reuses 5 for historical links. 9 starts manifest fixtures after 0 and joins 4–8. Serialize integration edits on shared API routes, workspace, shell, styles and refresh code. |
| 10 Exit qualification | Join all tasks. Browser for all lanes, owner and lab for live. |

## Tasks

### Task 0. Approve S6, contracts and qualification

**Serves** DG-6 to DG-8, DG-15, DG-17, DG-19 and DG-23. Owner 11, 12. **Needs owner and browser.** No M3 or lab dependency.

**Files and interfaces.** Review [S6](../decisions/S6-graph-renderer.md) and S4. Create `scripts/test/m4/{qualification.json,qualification.test.mjs,browser.Dockerfile,package.json,package-lock.json}` during implementation. Qualification JSON holds exact pins, fixture digest, migration head, case and browser envelope, owner choices, accessibility matrix and protected rubric reference. No production Go or TypeScript interface.

- [ ] **Write first.** `qualification.test.mjs` test `requires measurement and approved gates` rejects absent pins or evidence, a replay receipt marked live, missing qualification lanes and changed source thresholds.
- [ ] Run S6, present the results and screenshots, and resolve owner choices before product work. Build the task images below from the reviewed snapshot. Pin the M4 browser to the approved S6 Chromium distribution for comparable measurements.

**Container commands.** Run the [S6 build and browser commands](../decisions/S6-graph-renderer.md). Then use `docker build -f build/api.Dockerfile --target dbtest -t fxm4-db:dev .`, `docker build -f build/api.Dockerfile --target portal -t fxm4-portal:dev .`, `docker build -f scripts/test/m4/browser.Dockerfile -t fxm4-browser:dev .` and `docker run --rm fxm4-browser:dev node --test /tests/qualification.test.mjs`. The browser image copies M4 scripts to /tests and pins its browser runtime.

**As-built, 2026-12-15 — evidence only.** The [S6 browser evidence](../decisions/S6-graph-renderer.md#evidence-2026-12-15) uses the Debian harness, disposable portal builds and synthetic fixed-slot probes under `scripts/test/s6`. The migration head observed was `0038_brief_review_fixes.sql`. Recheck numbering before any future migration. [Qualification](../../scripts/test/m4/qualification.json) records the observed envelope separately from owner choices. All choices remain null. The [gate](../../scripts/test/m4/qualification.test.mjs) must fail while choices remain unresolved. The synthetic comparison is incomplete. No product changes, live exercise, wall-display qualification or downstream implementation are included. Task 0 remains open.

**As-built, 2026-12-16 — evidence only.** The [S6 still audit](../decisions/S6-graph-renderer.md#still-audit-2026-12-16) verified all 36 originals. The six untimed detail views show native dots with shared fixture names. **Sigma 4 fails visual parity.** Its extra unlabelled native lines fall outside shared canvas counts and caption checks. Retain its timing and memory observations but exclude them from like-for-like comparisons. All renderers ran. No timings were rerun. Task 0 remains open.

**As-built, 2026-12-16 — second synthetic study.** The [S6 DOM input study](../decisions/S6-graph-renderer.md#evidence-2026-12-16) separates shared overlay work from native rendering. The [CDP control](../decisions/S6-graph-renderer.md#input-control-and-measurement-boundary) traced 50 requested moves to 17 delivered packets and 17 pan samples in one Sigma 3 warm-up. All 12 first-repetition growth timing trials using scheduled DOM events recorded 144 receipts each. All 432 insertions across the matching timing and memory trials preserved prior positions, camera, selection and focus. Native captions failed parity in all 24 stills trials. The corrected Sigma 4 overlay omits native edges, and the shared overlay admits zero whole-view lines across all candidates. Sigma 4 and Cytoscape still exceed the GraphView size limit. Task 0 remains open. These results do not qualify product behaviour, hardware graphics or live service latency.

**Final coverage, 2026-12-16.** Each variant recorded [26 of 150 timing trials and 26 of 150 separate memory trials](../decisions/S6-graph-renderer.md#coverage-and-time-budget). All recorded inputs were complete. Each pass covered two focused 5,000-node repetitions, one whole-view repetition plus a second Sigma 4 pair and one growth repetition. The smaller stationary sizes remain unmeasured. The overlay had three passing timing trials and five passing memory trials, all Cytoscape. The native probes had none. [Gate outcomes](../decisions/S6-graph-renderer.md#gate-outcomes-across-measured-stages) remain provisional. The 18 verified native stills at `.private/status-page/shots/s6n-*.png` contain 12 focused labels-on/off views and six detail views across both themes at 1440 × 900. Whole views remain in the evidence directories only. Task 0 remains open.

### Task 1. Version assertions and retain evidence lineage

**Serves** DG-17, DG-23, DG-9 and DG-10. Owner 11, 12. **The orchestrator chose to do backend work for Tasks 1–3 before Task 0.** Task 0 remains pending. M3 Task 1 **Define event identity, coverage and time**, Task 6 **Evaluate Sigma and YARA and preserve detection provenance** for native locators and lake lineage. Existing ingestion remains independently testable. No browser or lab.

**Files and interfaces.** Create `internal/ledger/{assertions,assertions_db_test,graph_history,graph_history_db_test}.go` and `internal/ledger/migrations/0025_m4_assertions.sql`. Update `internal/ledger/{detection_types,detection_batch,graph,events,roles,cases,collections,evidence,brokered,lake_detection}.go` and `cmd/fartex-api/migrate.go`. Consume `AddDetectionMatches(ctx context.Context, runID string, matches []DetectionMatch, maxEvents int) (AddMatchesResult, error)`, `lockCase(ctx context.Context, tx pgx.Tx, caseID string) error` and `analysis.ProvenBefore(a, b analysis.EventTime) bool`. This task has no TypeScript surface. Proposed ledger types and functions follow.

~~~go
type Certainty string // observed, inferred, possible
type ReviewState string // unreviewed, accepted, disputed, rejected, superseded
type GraphRevision int64
type SupportRef struct {
    Kind, ObjectID, EvidenceID, Locator string
}
type Reasoning struct {
    RuleID, Version, Explanation string
    Premises []SupportRef
}
type AssertionInput struct {
    ID, SourceID, TargetID, Predicate, IdempotencyKey string
    Certainty Certainty
    Review ReviewState
    EventTime analysis.EventTime
    Evidence []SupportRef
    Reason *Reasoning
    Expected GraphRevision
}
type Assertion struct {
    AssertionInput
    CaseID, ActorID string
    Revision GraphRevision
    RecordedAt time.Time
}
type GraphMutation struct {
    Nodes []GraphNode
    Assertions []AssertionInput
    RemoveNodeIDs, RemoveAssertionIDs []string
    CaseStatus *string
    Coverage []GraphCoverage
}
type GraphCoverage struct {
    SourceID, State, ReasonCode string
    Evidence []SupportRef
}
func appendGraphRevision(ctx context.Context, tx pgx.Tx, caseID, actorID string, at time.Time, change GraphMutation) (GraphRevision, error)
func (db *DB) RecordAssertions(ctx context.Context, caseID, actorID string, inputs []AssertionInput) (GraphRevision, error)
func (db *DB) ReadAssertion(ctx context.Context, caseID, actorID, id string, at GraphRevision) (Assertion, error)
~~~

Commit input, versions and a payload-free `graph.changed` case event together. Bind endpoints and explicitly typed source references to the case, grant and original locator. Validate closed predicate vocabulary and direction, expected version on correction, evidence for observed, and actionable linked reasoning with named derivation and evidence or premise references for inferred and possible. Keep the certainty and review state independent. Preserve contradictory revisions and audit citations, keep occurrence counts separately, and deduplicate retries and shared evidence families by immutable source/locator. Legacy joins cite recoverable exact sources. When lineage cannot be reconstructed, show a gap and keep the unsupported connection out of the graph.

Use `appendGraphRevision` for standalone `RecordAssertions` writes and for existing writers that collect all changes from a source transaction into one revision. Capture durable case status, collection/evidence/finding/entity nodes, graph provenance, retained coverage and later identity overlay changes. Take the case lock before revision allocation. For existing cases, write a checkpoint from one locked snapshot and start history there. Replay reads onward from the checkpoint using revisions, including tombstones and status changes. Keep heartbeat and progress counters that lack durable history in the live view. Mark historical values unavailable where no version exists. Scope projection and replay at read time to current visibility.

- [x] **Write first.** `TestM4AssertionLineage` proves two deliveries of one evidence family count once, distinct sources remain distinct, rule revision attribution survives, time bounds persist, inferred/possible without resolvable grounding fail and acceptance cannot turn inference into observation.
- [x] **Write first.** `TestM4AssertionAtomicUpgrade` covers fresh and legacy schema, existing findings/occurrences and independent opposite assertions, stale correction, concurrent writers, rollback, and case/actor scope over evidence, endpoint and read revision. No revision or SSE invalidation survives a failed transaction.
- [x] **Write first.** `TestM4GraphHistoryCompleteness` changes collection status, appends evidence and a finding, and changes the durable case status after the checkpoint. Assert that the older revision retains its original nodes, provenance, coverage and case status, the new revision shows changes once, and neither head includes a rolled-back change. Check retries, concurrent acquisition and detection writes, and that live heartbeat state stays out of replay.

**Container command.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/ledger -count=1 -p 1 -run '^TestM4(Assertion|GraphHistoryCompleteness)'`

#### As built. Task 1

The backend work is independent of the renderer choice. The owner has not approved the change in sequence. At this stage the renderer decision, S6 and browser qualification were open. The owner later selected the renderer only. M3 fleet occupied 0024, so [migration 0025](../../internal/ledger/migrations/0025_m4_assertions.sql) adds the graph ledger. Identity uses 0026 and handoff reserves 0027.

**Storage and access.** `graph_revisions` holds case checkpoints and deltas. `graph_assertions` holds immutable versions and their citations. `graph_current` holds the latest durable projection used to compute changes. All three tables have row security enabled and no direct runtime grants. The migration pins function search paths and revokes public execution. The restore allowlist and privilege tests cover all three tables and the following functions.

| Service roles with direct execution | Functions |
|---|---|
| `fartex_api` | `graph_visible`, `graph_retry`, `graph_read_assertions`, `graph_head`, `graph_history` |
| `fartex_api`, `fartex_detect` | `graph_store_assertion` |
| `fartex_api`, `fartex_detect`, `fartex_collector` | `graph_capture` |
| None | `graph_node_kind`, `graph_direction`, `graph_assertion_direction`, `graph_refs`, `graph_reference`, `graph_assertion_visible`, `graph_capture_source` |

**Implementation choices.**

- The shared [ledger migrator](../../internal/ledger/migrate.go) checkpoints existing cases inside the 0025 transaction so command-line and embedded upgrades use the same locked baseline. `GraphAt` returns a `GraphSnapshot` at a case revision, with zero selecting the head. Replay applies tombstones and rechecks current access. `Reconstructed` marks the upgrade boundary. Earlier states cannot be recovered. Missing legacy lineage produces a gap.
- Durable case, endpoint, collection, evidence, detection and assertion writes capture changes under the case lock with a payload-free `graph.changed` ledger event. `SetCaseStatus` requires a visible case and its creator. Endpoint renames and detection transitions, including retries of older rulesets, enter history. Heartbeats and transfer counters stay live. Deferred triggers on brokered audit, lake receipts and generation changes capture the final transaction state without granting custody or scanner services direct graph access. Existing service roles and their provisioning remain unchanged.
- Each rule and version retains its citation. The projection counts support once per evidence ID and original locator for each relationship, certainty and review state. Beyond the occurrence sample, the original match key anchors the citation. Only a new legacy edge row consumes the run's edge budget. `GraphReceipt` preserves lake detector attribution and `GraphCoverage.Detail` carries retained coverage. Native time bounds survive when supplied. Legacy timestamps alone establish no clock error bound. Temporal ordering and causality remain for replay work.

**Verification.** The tests-only run failed to compile on missing assertion and history types and functions. `TestM2BackupDumpObjects` rejected the new function signatures before the restore allowlist changed. Review added three failing regressions. An assertion could cite a tombstoned endpoint, a citation without an aggregate edge consumed the run budget, and retrying an older ruleset produced no new status revisions. All three passed after correction. The final focused run reported **14 passed, 0 failed, 0 skipped**, including subtests. `gofmt` passed.

The tests caught all four deliberate mutations. They detected ignoring analysis reader revocation, disabling the expected revision check on correction, freezing case status at `open` and allowing `runs_as` from process to process. A populated PostgreSQL 17.12 `pg_dump` and `pg_restore` round trip matched one revision, four current items and one assertion. Scoped replay and the assertion read succeeded after restore.

**Final suites.** Tests ran serially with Go 1.26.12 and disk-backed PostgreSQL 17.12 using UTF-8 and SCRAM, with a 2 GiB memory limit and two CPUs. The default suite recorded **2,494 passed, 0 failed, 27 skipped**. The `fartex_fake` suite recorded **2,508 passed, 0 failed, 27 skipped**. Linux `go vet ./...` passed and `gofmt` was clean.

**Remaining scope.** This task covers ledger reads and committed invalidations. The scoped HTTP and SSE contract belongs to Task 3. No renderer, portal, browser or live lab work was performed.

### Task 2. Resolve identity and make merges reversible

**Serves** DG-17, DG-23 and DG-10. Owner 11, 12. **After 0 for fixtures, after 1 for the write path.** M3 Tasks 1 and 3 **Parse and normalize authorized source records** for canonical locators and authority inputs, M3 Task 6 for replaying detection lineage. No browser or lab for regression tests.

**Files and interfaces.** Create `internal/ledger/{identity,identity_db_test}.go` and `internal/ledger/migrations/0026_m4_identity.sql`. Update `internal/detect/normalize/{normalize,extract,normalize_test,normalize_secfix_test}.go`, `internal/detect/{worker,worker_secfix_test,hostmismatch_secfix_test}.go`, `internal/ledger/{entities,detection_batch,graph,roles}.go` and `cmd/fartex-api/migrate.go`. Consume Task 1's `SupportRef`, `GraphRevision` and assertions. In `internal/detect/normalize/normalize.go` preserve the `Host(string) (ledger.EntityInput, bool)` and `HostKey(string) string` signatures for existing callers and add `HostWithScope(name string, scope ledger.IdentityScope) (ledger.EntityInput, bool)` and `CompareHostClaims(left, right ledger.IdentityClaim) ledger.HostComparison`. In `extract.go` add `ExtractWithScope(ev Event, scope ledger.IdentityScope) Result`. No TypeScript change in this task.

~~~go
type IdentityScope struct {
    Authority, ObservationScope, Vantage string
}
type HostComparison string // same, different, unknown
type IdentityClaim struct {
    EntityID, Kind, Value string
    Scope IdentityScope
    ValidFrom, ValidUntil *time.Time
    Evidence SupportRef
}
type MergeInput struct {
    LeftID, RightID, Reason, IdempotencyKey string
    Expected GraphRevision
    Evidence []SupportRef
}
type MergeRecord struct {
    ID, CanonicalID, ActorID string
    Input MergeInput
    Revision GraphRevision
    ReversedAt *GraphRevision
}
func (db *DB) RecordIdentityClaims(ctx context.Context, caseID, actorID string, claims []IdentityClaim) (GraphRevision, error)
func (db *DB) MergeEntities(ctx context.Context, caseID, actorID string, input MergeInput) (MergeRecord, error)
func (db *DB) ReverseEntityMerge(ctx context.Context, caseID, actorID, mergeID string, expected GraphRevision, reason string) (MergeRecord, error)
~~~

Use a versioned, bounded key. Normalize case and DNS trailing dots, preserve the complete valid qualified name, and scope it to its DNS authority when known. An unaffiliated short name is confined to its source or observation scope. A short name may resolve to a qualified name only with a time-valid trusted binding. Treat names and IP addresses as claims when stronger identity is available. Preserve canonical IP text, keep invalid dotted numeric text distinct, and use vantage and validity rather than assuming shared or reassigned addresses identify a host. Scope directory stable IDs to their identity authority, with account names as aliases. Use a source-provided process instance ID under its host or an evidenced boot/session and start; paths alone identify a program/file reference, with path-based edges inferred. Compare collection sender and event claims as same, different or unknown and retain both. A forwarded record can name another system without proving collection corruption or alias identity.

Keep physical rows, assertions, findings and original foreign keys stable. A merge is an authority-checked, evidence-linked, revisioned equivalence overlay with deterministic canonical selection. Reject disjoint identities or conflicting validity, absent permissions, cross-case/kind input and stale inputs. Suspicion produces a Possible relation with evidence. Reversal appends a revision, recomputes affected components from active merge records, and restores original IDs, citation paths and independent aliases. Backfill prior rows from preserved source evidence and explicit locators with a deterministic generation key. Keep ambiguous first-label rows visible as legacy ambiguous, without routing their combined historical relationships onto any guessed host. Store old-to-new lineage and reconcile counts and unavailable portions before atomic cutover.

- [x] **Write first.** `TestM4HostAuthority` and `TestM4HostComparison` cover two domains with one short name, qualification and case, valid/invalid dotted numeric forms, address vantage/reuse, no guessed short/FQDN equality, trusted alias validity, forwarded and missing sender context, and two comparable different qualified claims.
- [x] **Write first.** `TestM4IdentityMergeReverse` covers authorization, competing concurrent review, retries, transitive merge/reversal, historical vs current visibility and identity under subsequent observations. `TestM4IdentityUpgrade` verifies recoverable legacy claims split from original evidence, unrecoverable claims stay visibly ambiguous, and related findings, records and counts reconcile without duplicated graph sources.
- [x] **Write first.** `TestM4HostMismatchEndToEnd` checks known-different vs unknown in worker commits and retains observable host provenance.

**Container command.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/detect/normalize ./internal/detect ./internal/ledger -count=1 -p 1 -run '^TestM4(Host|Identity)'`

#### As built. Task 2

**Storage and access.** [Migration 0026](../../internal/ledger/migrations/0026_m4_identity.sql) adds three append-only tables for observations and review decisions (`identity_claims`, `identity_merges`, `identity_reversals`) and a fourth table, `identity_lineage`, for legacy occurrence reconciliation. All four have row security enabled and no direct runtime grants. The migration pins function search paths and revokes public execution.

| Service roles with direct execution | Functions |
|---|---|
| `fartex_api` | `identity_change`, `identity_visible_merges` |
| `fartex_detect` | `identity_detect_claims` |
| None | `identity_evidence_visible`, `identity_component`, `identity_check_claim`, updated `graph_direction` |

**Identity choices and limits.**

- [HostWithScope](../../internal/ledger/identity_types.go) preserves the full qualified DNS name and authority in versioned keys. [Extraction](../../internal/detect/normalize/extract.go) scopes short names to the evidence item and addresses to the vantage and record. A valid Sysmon process GUID identifies an instance under its host. Path-only relationships remain inferred.
- The [worker](../../internal/detect/worker.go) retains the sender, event host and `CompareHostClaims` result in occurrence provenance. Only `different` sets the mismatch flag. The worker has no trusted binding source for `CompareBoundHosts` and supplies no verified directory authority or ID. When a caller supplies both directory inputs, the detector records evidence-linked account aliases and the authority-scoped stable key across batches. Operator claims do not trigger automatic merges.
- [RecordIdentityClaims, MergeEntities and ReverseEntityMerge](../../internal/ledger/identity.go) require the case creator with current access pending a reviewer-role decision. Under the case lock, new decisions check the expected revision, visible evidence and a reason. Merges reject incompatible kinds, conflicting stable identities and disjoint validity. A `possible_alias` assertion records a hypothesis only. Each change commits a revision and an empty `graph.changed` event. Replay rebuilds components from currently visible links active at that revision and selects the lowest ID in each. Reversal preserves original rows and citations.
- The [upgrade](../../internal/ledger/identity_upgrade.go) marks original hosts as legacy ambiguous. It recovers a separate qualified host only when a retained occurrence supplies a matching first label, unambiguous `Computer` or `source_computer` and verified locator. It preserves existing relationships and records unrecovered occurrences and unsampled balances under deterministic keys. A count discrepancy rolls back the migration.

**Verification.** All five named checks failed before implementation. Qualified hosts and their paths collapsed across domains, equivalent or incomparable names triggered mismatches, and a different computer went unflagged. The merge test could not compile without the new interface and the upgrade test found zero applications of 0026. The backup object check also rejected the new objects.

Review reproduced three failures. Revoking A–B blocked reversal of a still-visible B–C link, detector batches lost account aliases, and JSON null attributes prevented legacy ambiguity marking. After correction the focused normalization, detection, ledger and launcher runs passed twice. Formatting passed.

- [x] The tests caught all 15 deliberate mutations. The trusted binding mutation survived the first run. After the binding test was strengthened, it caught the mutation on rerun.
- [x] The full ledger suite passed after the review fixes in 158.154 seconds.

### Task 3. Serve authorized revisioned graph snapshots and changes

**Serves** DG-17, DG-23, DG-9 and DG-13. Owner 11, 12. **After 1–2.** M3 Task 7 **Harden existing text surfaces and CSV primitives**, Task 8 **Expose search, chronology, progress and export through the API** for protected text and event lookup. No browser or lab for API tests.

**Files and interfaces.** Create `internal/ledger/{graph_projection,graph_projection_db_test}.go`, `internal/api/{graph_projection,graph_projection_db_test}.go` and `web/portal/src/{graphApi.ts,graphApi.test.ts}`. Update `internal/api/{session,events,graph,entities}.go` and `web/portal/src/events.ts`. Consume Tasks 1–2 and `(*DB).ReachCaseAccess(ctx context.Context, caseID, actorID string) (registered bool, fingerprint string, err error)` and the source grant/evidence lookup behind existing authorized routes. In a ledger projection, use decimal-string revision handles at HTTP boundaries to avoid numeric precision loss. Zero Go revision selects live where the request permits it.

~~~go
type GraphQuery struct {
    At GraphRevision
    FocusID, Cursor string
    Whole bool
    Limit int
}
type GraphProjection struct {
    Revision GraphRevision
    Nodes []GraphNode
    Edges []Assertion
    Coverage []GraphCoverage
    CaseStatus, NextCursor string
    KnownFrom, RecordedAt time.Time
}
type GraphChanges struct {
    After, Through GraphRevision
    Reset bool
    UpsertNodes []GraphNode
    UpsertEdges []Assertion
    RemoveNodeIDs, RemoveEdgeIDs []string
    Coverage []GraphCoverage
    CaseStatus string
}
func (db *DB) ReadGraphProjection(ctx context.Context, caseID, actorID string, query GraphQuery) (GraphProjection, error)
func (db *DB) ReadGraphChanges(ctx context.Context, caseID, actorID string, after GraphRevision, limit int) (GraphChanges, error)
~~~

~~~ts
export type Revision = string;
export type Certainty = "observed" | "inferred" | "possible";
export type ReviewState = "unreviewed" | "accepted" | "disputed" | "rejected" | "superseded";
export interface EvidenceLink { kind: string; objectId: string; evidenceId: string | null; locator: string | null }
export interface GraphTime { claimed: string; zone: string; basis: string; bestUtc: string | null; earliestUtc: string | null; latestUtc: string | null; observedAt: string; ingestedAt: string; precisionNs: string }
export interface GraphCoverage { sourceId: string; state: string; reasonCode: string; evidence: readonly EvidenceLink[] }
export interface GraphAssertion { id: string; sourceId: string; targetId: string; predicate: string; label: string; certainty: Certainty; review: ReviewState; revision: Revision; recordedAt: string; time: GraphTime; evidence: readonly EvidenceLink[]; reason: { ruleId: string; version: string; explanation: string; premises: readonly EvidenceLink[] } | null }
export interface GraphQuery { at?: Revision; focusId?: string; cursor?: string; whole?: boolean; limit?: number }
export interface GraphProjection { revision: Revision; nodes: readonly GraphDocNode[]; edges: readonly GraphAssertion[]; coverage: readonly GraphCoverage[]; caseStatus: string; nextCursor: string | null; knownFrom: string; recordedAt: string }
export interface GraphChanges { after: Revision; through: Revision; reset: boolean; upsertNodes: readonly GraphDocNode[]; upsertEdges: readonly GraphAssertion[]; removeNodeIds: readonly string[]; removeEdgeIds: readonly string[]; coverage: readonly GraphCoverage[]; caseStatus: string }
export function fetchGraphProjection(caseId: string, query: GraphQuery, signal: AbortSignal): Promise<GraphProjection>;
export function fetchGraphChanges(caseId: string, after: Revision, signal: AbortSignal): Promise<GraphChanges>;
export function fetchGraphAssertion(caseId: string, id: string, at: Revision, signal: AbortSignal): Promise<GraphAssertion>;
~~~

Use `GraphDocNode` from `api.ts`. Register `GET /api/v1/cases/{id}/graph/projection`, `GET /api/v1/cases/{id}/graph/changes` and `GET /api/v1/cases/{id}/graph/assertions/{assertion}`, and scoped identity review routes `POST /api/v1/cases/{id}/graph/merges` and `POST /api/v1/cases/{id}/graph/merges/{merge}/reverse` using Task 2 inputs. Use explicit camel-case DTO keys matching TypeScript and bounded responses. Use typed product captions from a server-owned predicate catalogue, including provenance and groups, with no unknown relationship masquerading as observed activity. Old API paths retain their wire format and gain current-authorization regression checks. Snapshot the access-filtered graph and revision in one read. An opaque page cursor binds actor, scope fingerprint, revision, sort and filters. Keep invalidations on existing case SSE authorized and content-free. Accept legitimate revision jumps, return reset on a discontinuity/expired cursor or changed scope, and resnapshot without reusing scoped cached data. Check authorization before calculating visible counts/ETag and before serving a cached or historical view. Every graph representation excludes edges whose endpoints or required supporting references cannot be disclosed.

- [x] **Write first.** `TestM4GraphScope` denies anonymous, foreign case, restricted evidence, hidden counts/tags, forged cursor, unscoped merge reviewer and replay after revocation. Assert unavailable visible sources get an honest coverage state without disclosing hidden records.
- [x] **Write first.** `TestM4GraphDeltaConverges` races snapshot reads and writes, checks duplicate and skipped invalidations, and verifies reset and resnapshot after a gap. The resulting graph matches a fresh visible graph. `TestM4GraphLegacyScope` checks the existing routes and case stream.
- [ ] **Portal.** Verify reconnect and add the `graphApi.test.ts` test `drops stale scope and revision replies` to check newest-request handling, cancellation on case switch and reset.

**Container commands.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/api ./internal/ledger -count=1 -p 1 -run '^TestM4Graph'` and `docker run --rm fxm4-portal:dev npm test -- graphApi`

#### As built. Task 3 backend

The [HTTP handlers](../../internal/api/graph_projection.go) and [ledger projection](../../internal/ledger/graph_projection.go) reuse 0025 and 0026 without a new migration. The five routes share the prefix `/api/v1/cases/{id}/graph`. Revisions are positive decimal strings on the wire. Omitting `at` on the first projection page selects the head. `knownFrom` is the time of revision 1, which can be the upgrade checkpoint.

| Route under the shared prefix | Contract |
|---|---|
| `GET /projection` | Accepts `at`, `focusId`, `whole`, `cursor` and `limit`. Focus selects the node and incident edges. With `whole=true` the focus must still be visible but does not narrow the graph. |
| `GET /changes` | Supply `after` and the matching `scope` receipt. Optional `limit` bounds the delta. Apply upserts and removals, replace coverage and case status, then retain `through` and the new receipt. |
| `GET /assertions/{assertion}` | Requires `at`. Returns the visible projected assertion, including its label, citations and any reasoning. |
| `POST /merges` | Requires two entity IDs, reason, evidence, idempotency key and expected revision. |
| `POST /merges/{merge}/reverse` | Requires reason and expected revision. Both decision responses omit the reviewer ID. |

**Access and replay.** An active investigator needs current read membership for a registered case or creator status for an unregistered case. Identity decisions additionally require the case creator. Reads check membership and evidence visibility in a repeatable-read transaction, including historical reads. The handlers recheck the session, actor and membership fingerprint after encoding and send `no-store`. Legacy graph and entity views derive counts, tags and pages from visible data. Case SSE rechecks access and sends `graph.changed` with `{}` even during replay. Event IDs and graph revisions are separate.

**Pages and changes.** The default limit is 500 primary rows and the maximum is 5,000. Pages return nodes, then assertions, then coverage. Edge endpoints accompany their edges outside that count. Coverage stays case-wide within the reader's scope even with a focus. Visible evidence without status or recorded coverage gets `unknown` with reason `unavailable`. Responses above 16 MiB return HTTP 413.

- A signed cursor binds the case, actor, membership, visible snapshot, revision, position, filters and page size. An invalidated cursor returns HTTP 409 `graph_reset`. Only the last page of an unfocused snapshot issues a `scope` receipt. Focused results and pages with a continuation return an empty string.
- HTTP changes always use `ReadScopedGraphChanges`. Omitting the receipt returns `reset: true` even if another tab read that revision. A changed scope, process restart, unavailable base, future revision or oversized delta also requires a fresh snapshot. Only the ledger convenience method `ReadGraphChanges` can reuse an unambiguous receipt from its in-memory cache of up to 1,024 case, actor and revision keys. It caches no graph data.
- The ledger compares two complete visible projections in one transaction, so revision jumps are valid. The delta budget includes all current coverage. Page limits bound output while each read still builds the full visible projection.

**Labels and provenance.** `GraphPredicateLabel` supplies directional captions for activity, provenance, possible aliases and groups. The projection excludes unknown predicates and missing endpoints. It represents visible collection, evidence and finding joins as observed, unreviewed assertions with deterministic IDs. An `involves` join with more than 32 supporting references cites the finding, with individual supports available separately. Each snapshot stamps these joins with its own revision and recording time as a witness to the relationship. Even unchanged joins can therefore fill a delta and force a reset. `showText` renders controls in object IDs and locators safely, which can prevent an exact round trip of the raw citation.

**Verification.** The initial ledger tests could not compile without the projection interfaces and the new HTTP reads returned 404. Legacy tests reproduced a missing invalidation, foreign reads and a stale 304 after withdrawal. Further tests caught unbounded finding citations and unsafe coverage and evidence text. The focused API and ledger checks passed after fixes. Tests caught all 15 deliberate mutations across projection (6), HTTP (6) and legacy routes (3).

The last review reproduced double counting of one original source, HTTP resume without a receipt and premature receipts on focused or incomplete pages. The corrected focused runs passed in 3.206 seconds for API and 4.592 seconds for ledger. Formatting passed.

**Final suites.** The API build with `CGO_ENABLED=0` and Linux `go vet ./...` passed. `gofmt` was clean.

| Suite | Passed | Failed | Skipped |
|---|---:|---:|---:|
| Default | 2,513 | 0 | 27 |
| `fartex_fake` | 2,527 | 0 | 27 |
| API with race detector | 206 | 0 | 0 |

**Original portal scope.** The backend pass included only the TypeScript declarations and receipt fields.

#### As built. Task 3 fixture client and stream recovery

The [graph client](../../web/portal/src/graphApi.ts) reads projections, scoped changes and assertion details. It assembles pages at one revision before publishing, deduplicates repeated endpoints and requires a nonblank label on every relationship. A delta replaces coverage and case status. When the revision advances, `recordedAt` becomes empty because changes omit the new revision's timestamp.

`createGraphClient(...).select(caseId)` returns callbacks for the existing case stream. A live connection resumes from the graph revision and receipt independently of the SSE replay ID. Bursts queue one follow-up read. A mismatched base, backwards revision, missing receipt on a delta, dangling endpoint or reset discards the view and starts a full read. Forward jumps are valid. An access change clears the view before reloading. Session end or access denial stops the binding. Switching cases aborts pending reads and ignores late replies.

The [portal fixtures](../../web/portal/src/graphApi.test.ts) drive the stream adapter with simulated fetch responses. The [API fixtures](../../internal/api/graph_resume_db_test.go) exercise oversized changes, pagination across a write, receipt chaining, alias captions, SSE replay and withdrawal during an open stream. Tests caught 12/12 portal and 6/6 server mutations. All 1,070 portal tests, typecheck and production build passed. Initial JavaScript stayed at 189,824 of 190,000 bytes.

With Go 1.26.12 and disposable PostgreSQL 17, all 20 focused graph checks passed including subtests. The default suite passed 3,402 and `fartex_fake` passed 3,417. Each had zero failures and 30 skips, none in M4.

The client stays outside the entry bundle. The workspace does not mount it yet. Browser rendering, visible labels, end-to-end browser reconnect and live lab behavior remain unverified. S6 qualification remains open after the renderer choice.

### Task 4. Render an anchored, labelled live graph

**Serves** DG-17, DG-19 and DG-23. Owner 11, 12. **After 0 and 3 for integration. Needs browser and owner screenshot review.** M3 Task 7 for text projection, no live lab.

**Files and interfaces.** Create `web/portal/src/graph/{stableLayout.ts,stableLayout.test.ts,assertionPresentation.ts,assertionPresentation.test.ts}` and `scripts/test/m4/graph.browser.mjs`. Update `web/portal/src/graph/{GraphView.tsx,model.ts,activityModel.ts,activityLayout.ts,layout.ts,relationshipLayout.ts,RelationshipTools.tsx,HostsMap.tsx,hosts.ts,Legend.tsx,Cards.tsx,geometry.ts}`, `web/portal/src/workspace/{CaseWorkspace.tsx,useCaseData.ts,refreshPlan.ts}` and `web/portal/src/styles/app.css`. For the selected Cytoscape.js adapter, also update `web/portal/scripts/check-size.mjs`, `web/portal/{package.json,package-lock.json}` and already-reviewed `docs/decisions/S4-licence-register.md` during implementation. Consume Task 3 projection/changes, `useRelationshipLabels(): Pick<RelationshipControls, "labelsOn" | "toggleLabels">` and existing `Slot`/`GraphDocNode` contracts. No Go changes.

~~~ts
export type SlotMap = ReadonlyMap<string, Slot>;
export function placeStableNodes(nodes: readonly GraphDocNode[], edges: readonly GraphAssertion[], prior: SlotMap): SlotMap;
export interface RelationshipPresentation { label: string; style: "solid" | "dashed" | "dotted"; certaintyText: "Observed" | "Inferred" | "Possible"; evidence: readonly EvidenceLink[]; reason: GraphAssertion["reason"] }
export function presentAssertion(edge: GraphAssertion): RelationshipPresentation;
~~~

Keep world coordinates for known node IDs by case and view, including through clipping, filters and temporary grouping. Use fixed nonoverlapping bands and deterministic new slots near anchors, or a free overflow slot without shifting any occupied band. Keep the user's camera/focus/pins on live updates, and use explicit fit or relayout commands for intentional changes. Allocate separate slot state for live and historical views, clearing inaccessible state. Coalesce visual invalidations by frame while retaining each committed change. Mark new observations until seen, highlight the active path, and show case status, newest committed change, evidence gaps and stale state in graph context. One key reaches a whole-case overview with grouping, drilldown and paginated traversal.

With labels on, treat a line and its legible anchored caption as one render unit across Trail, Activity, Hosts, compact/card/WebGL layers, grouping and transitions. If a label cannot fit, suppress the line/caption pair or substitute a labelled counted relationship bundle with inspectable members. Never draw a bare substitute line. Apply the same projected relationship and direction in the inspector. With labels off, hide canvas captions and preserve text access and inspectability. The labelled button uses `aria-pressed`, default on, remembered preference and the existing keyboard binding. Draw observed solid, inferred dashed and possible dotted, including text and noncolor badges. Links from the inspector open supporting evidence or versioned reasoning within the case, using authorized IDs. Ordinary hover, focus or zoom does not silently convert a possible edge into an observed edge.

- [ ] **Write first.** `stableLayout.test.ts` test `keeps each existing coordinate across live growth` includes a 5,000-node fixture, pin/filter/fold transitions, reconnect and overflowing a band; no old node moves on append. Assert correct camera and selection in browser.
- [ ] **Write first.** `assertionPresentation.test.ts` test `labels every drawable relationship and encodes certainty without color` covers all predicates, source-target direction, provenance and group labels, missing support, unknown predicate and inaccessible evidence. `graph.browser.mjs` exercises both labels states, collisions and zoom during motion in every graph view, opens reason/evidence, checks state/selection feedback and captures both themes. Pair draw counts with actual screenshot inspection.

**Container commands.** `docker run --rm fxm4-portal:dev npm test -- stableLayout assertionPresentation layout relationships` and `docker run --rm --network "$FXM4_NET" -e FXM4_PORTAL_URL -v "$FXM4_RESULTS:/results" fxm4-browser:dev node /tests/graph.browser.mjs`

#### As built. Task 4 pure layout and relationship presentation

The [layout](../../web/portal/src/graph/stableLayout.ts) retains prior slots, including hidden nodes and fractional pins. New IDs take a free row near a placed neighbour in a fixed column by kind. Rows can overflow downward. The caller must retain reservations through a full reread, separate live and historical views and discard inaccessible state. An empty map cannot recover manual pins or arbitrary prior insertion history.

The [presenter](../../web/portal/src/graph/assertionPresentation.ts) maps 20 source-to-target captions and three certainty styles with text. Unknown predicates use bounded visible text. The [tests](../../web/portal/src/graph/assertionPresentation.test.ts) compare the captions with the Go catalogue when the ledger sources are present. This check ran with both files mounted read-only. The standalone portal image omits Go sources.

**Provisional, awaiting owner.** The wire has no bundle count or access flag. A grouping assertion counts as one relationship unless the canonical label carries an explicit parenthesized count. Evidence quantity never supplies that count. Authorization stays with the projection. Missing or unusable support yields no links and a local explanation with no invented rule identity. Collection, finding and brokered object citations can have no evidence ID.

**Verification.** Both test suites first failed on missing imports. The focused run passed 103 tests. The full portal run passed 1,081 tests and measured 11.06 ms for cold placement of 5,000 synthetic nodes. This is a unit measurement only. Tests caught 8/8 layout and 14/14 presentation mutations. Typecheck and production build passed. Initial JavaScript stayed at 189,824 of 190,000 bytes.

At the end of slice 1 neither module was mounted.

#### As built. Task 4 live workspace and relationship pairs (slice 2)

**Evidence trail and Activity** load [Cytoscape.js 3.35.1](../../web/portal/src/graph/cyRenderer.ts) with GraphView. A preset layout uses screen coordinates from the portal camera and stable world slots. The portal keeps the interactive HTML cards. Cytoscape paints the node shapes and directed lines into the same canvas as the first-party captions. [Admission](../../web/portal/src/graph/liveGraph.ts) tests measured text against the viewport, nodes and accepted labels. Both modes use the same admitted lines. A collision drops the pair. Parallel assertions keep separate IDs for bracket traversal, including the suppressed ones.

**Hosts** keeps its SVG row arcs and circular map. Each suppresses strokes without a caption placement when labels are on. The ring reserves angles independently of severity order. Host links describe shared entities without claiming a direction. They carry the weakest supporting certainty and available evidence. The relationship list, bracket keys, Enter and inspector work with captions hidden. The existing L shortcut and pressed button retain the analyst's preference.

**Live data.** The [workspace](../../web/portal/src/workspace/useCaseData.ts) selects the Task 3 client, forwards the existing stream and discards the projection on denial or reset. The workspace resolves inspector IDs against current data. Trail and Activity keep separate reservations through filtering and folding. The case and actor key and projection loss invalidate reservations. The camera stays under portal control. Observed, inferred and possible use solid, dashed and dotted strokes with text in the inspector. Case membership links are local context. Evidence buttons open case evidence and versioned reasoning is shown inline when supplied.

**Verification.** The new tests first failed on the missing adapter and then passed. All 1,083 portal tests in 86 files, typecheck and build passed. Entry JavaScript measured 189,322 bytes against 190,000. The lazy GraphView file measured 502,571 bytes. The [sealed browser test](../../scripts/test/m4/graph.browser.mjs) exercises both label states and themes in all three views. It observes native straight strokes and text calls or SVG paths and visible labels, zoom draws, a parallel-edge collision, keyboard inspection, synthetic stream appends and access withdrawal. Each of the six labels-on stills had two lines and two captions. Each labels-off still had two lines and zero captions. The test caught 3/3 mutations (missing caption, moving card, missing accessible text) with zero off-origin requests. M3 passed 68 checks across both themes. The S4 inventory test passed with its existing 34-row Go and image count. The MIT entry belongs to the separate web library table.

**Provisional, awaiting owner.** Candidate and runner pins and environment use S6's Cytoscape version, Node 22.16.0 and the sealed Playwright Core 1.66.0 / Debian Chromium 156 harness at two CPUs and 2 GiB. The proposed lazy-file limit is 610,000 raw bytes (573,230 measured by S6 plus 35,965 prior headroom, rounded up). Density and interaction choices include 40-row rightmost lanes, at most 36 canvas pairs, midpoint suppression, retained host angles and bracket navigation. The screenshot matrix uses 1440 × 900, both themes and both label states, plus inspector and 500-node projection stills under `.private/status-page/m4/`. These choices do not settle the remaining Task 0 decisions.

**Open.** Browser evidence covers synthetic fetch and stream fixtures, mounted card positions and host circle coordinates. It does not qualify every physical frame, real reconnect, hardware GPU, live lab, 5,000-node browser timing, screen readers or owner screenshot review. The 500-node case is a still and draw check. Historical slot maps, manual pin controls and whole-case navigation qualification remain open. No exit is claimed.

#### As built. Task 4 live graph review and counted relationships (slice 3)

**Live updates.** [GraphView](../../web/portal/src/graph/GraphView.tsx) schedules camera, card and caption updates together once per animation frame. Pointer hits and bracket focus follow relationship IDs across redraws. The [workspace](../../web/portal/src/workspace/CaseWorkspace.tsx) invalidates reservations, folds, focus and graph selection even when React commits a clear and replacement together. A closed stream's late 401 cannot invalidate its replacement. [Transport fixtures](../../web/portal/src/graphApi.test.ts) cover superseded reads, a late denial after a case switch, session end and access changes.

**Hosts.** A severity reorder keeps the same undirected relationship ID. Parallel process assertions contribute their evidence and weakest certainty. Row captions wrap inside the arc gutter. The ring reserves the larger hover radius before admitting a caption. A collision with labels on suppresses the pair.

**Counted relationships.** [Grouping](../../web/portal/src/graph/bundles.ts) requires more than 12 visible leaves of the same kind in the same view and column with identical incoming sources, predicates and captions. Bridges, existing groups, explicitly opened group members, repeated identical incoming relationships and already counted captions stay separate. Each source keeps its direction and a counted caption with the weakest member certainty. The group borrows a covered member's slot. An append updates the count and marks the group changed without moving existing reservations.

Views with findings or bundles request at least compact card scale on opening. The [member panel](../../web/portal/src/graph/BundleDrawer.tsx) shows severity totals for findings and pages of 20 members. Each original relationship opens its own inspector with its authorized support. Choosing a member expands the group and selects that item. **Expand group** shows the individual cards, and **Collapse group** returns to the summary. During expansion the renderer checks visible endpoints before applying the edge limit. It suppresses both line and caption for connections that cross unrelated cards.

**Verification.** All 1,098 portal tests in 87 files, typecheck and build passed. Initial JavaScript measured 189,322 bytes against 190,000. The lazy GraphView file measured 511,676 bytes against the proposed 610,000. The [sealed browser fixture](../../scripts/test/m4/graph.browser.mjs) passed all 24 states for 8 and 60 nodes across three views, two themes and both label states. It caught 4/4 relationship mutations and 3/3 bundle mutations with zero off-origin requests. The [M3 harness](../../scripts/test/m3/hostile.browser.mjs) now expands the large group and zooms out to reach the shapes layer for its canvas text check. The `hostile.sh real` rerun passed 68/68 checks across both themes.

**Dense Evidence trail cases.** The browser traversed every member page, matched all references to the projection and exercised expansion, collapse, live growth and member selection.

| Synthetic input | Unique members reached | Light, first stable frame | Dark, first stable frame |
|---|---:|---:|---:|
| 500 findings with local `records` links | 500 | 590.2 ms | 538.5 ms |
| 5,000 total nodes with `supports` links | 4,993 | 1,155.2 ms | Unmeasured |

**Provisional, awaiting owner.** The grouping threshold, page size, representative slot and software timing method remain proposals. Timing starts at case navigation from a loaded case list and records the first of three consecutive animation frames with matching card geometry, camera and counted captions. Hardware rendering, live service latency, screen-reader behavior and owner screenshot review remain open.

#### As built. Task 4 relationship routing and caption placement (slice 4)

**Evidence trail and Activity.** Cytoscape's straight edges and automatic clipping could send a branch through another card. A midpoint caption could also fall several rows from its finding. [Cytoscape](../../web/portal/src/graph/cyRenderer.ts) still paints node shapes. The portal now draws directed paths and arrowheads on the caption canvas so that [routing](../../web/portal/src/graph/gutter.ts), caption placement and pointer hits use the same geometry. Each path leaves the facing edge of the source, turns in the gutter when needed and enters the target horizontally at its vertical centre. The final segment carries the measured caption beside the arrow. Right-to-left assertions mirror the attachment points and preserve the assertion direction.

The router tries a direct path and detours between rows. It rejects segments that intersect unrelated cards. [Placement](../../web/portal/src/graph/liveGraph.ts) checks the viewport, reserved space, other captions and crossings between a caption and another path. Both label states use the same placement decisions. A pair that cannot fit stays available through bracket navigation and the inspector. [GraphView](../../web/portal/src/graph/GraphView.tsx) uses compact cards and wider horizontal spacing for tall trails, reserves room for counted captions and shows **More below** when rows continue below the view.

**Activity data.** The 60-node fixture already included account-to-host `logged_on_to`, process-to-address `connected_to` and finding-to-entity `involves` assertions. The Activity model retained them. The old midpoint placement suppressed links when their labels could not fit. The fixture and predicate wording are unchanged.

**Hosts.** [Row arcs](../../web/portal/src/graph/HostRelationship.tsx) meet the right edge of both host rows at their centres. A short horizontal leader connects each arc to a separate column of single-line captions. The row gutter and ring recheck their visible bounds on scroll and resize. A link needs both endpoints inside the viewport and, with labels on, space for a complete caption clear of other captions. The relationship list remains available when a link is hidden.

**Tests first.** The new [routing](../../web/portal/src/graph/gutter.test.ts), [camera](../../web/portal/src/graph/camera.test.ts) and [Hosts](../../web/portal/src/graph/hostsMapLayout.test.ts) tests failed before implementation. They cover the nine-finding fan, expanded records, reverse assertions, blocked routes, zoom and drag anchors, leaders, caption separation and clipping. All 1,107 portal tests in 88 files, typecheck and build then passed. Initial JavaScript measured 189,322 bytes against 190,000. The lazy GraphView file measured 511,967 bytes against the proposed 610,000.

**Browser verification.** The [sealed browser fixture](../../scripts/test/m4/graph.browser.mjs) passed 24/24 states across 8 and 60 nodes, three views, both themes and both label states. It measured canvas strokes, arrowheads, caption backgrounds and DOM card bounds, including the expanded 500-finding trail. It compared SVG endpoints and text boxes with rows and ring nodes at three scroll positions. In both themes the 60-node trail drew 10 lines reaching all nine findings, and Activity drew 48. Hosts opened with four visible row arcs with captions on and five with captions off.

The browser caught 4/4 relationship, 9/9 geometry and 3/3 bundle mutations. It reached all 500 members in both themes and all 4,993 members of the 5,000-node case in light mode. There were zero off-origin requests. The M3 `hostile.sh real` rerun passed 68/68 checks across both themes. The 1440 × 900 stills are under `.private/status-page/m4/`, including `case-60-labels-off-light.png`.

**Limits and owner review.** Competing caption positions still suppress the Activity links for the only finding in the 8-node case and the first finding in the 60-node case. The bracket keys still reach those relationships. The route search is bounded and may miss longer detours. Hosts estimates caption widths for a fixed vocabulary in a 12 px font. The canvas limit of 60 candidate placements and the spacing choices remain provisional. Synthetic Chromium results do not qualify live data, every frame or viewport, hardware rendering, screen-reader behavior or owner screenshot review.

#### As built. Task 4 separate relationship lanes and Activity inspection (slice 5)

**Layout and routing.** In Activity, new file cards use a half-row offset when the model includes a `connected_to` assertion. This leaves a direct passage between process and address cards. [Existing reservations](../../web/portal/src/graph/stableLayout.ts) keep their world coordinates. [Admission](../../web/portal/src/graph/liveGraph.ts) breaks ties by assertion ID and reserves straight routes before longer ones. [Routing](../../web/portal/src/graph/gutter.ts) varies the source port along the facing side of its card and keeps the arrow and caption at the target's centre height. A clear same-row route stays straight. Separate paths can cross but cannot share a run along the same lane. A blocked route may pass between rows. If the bounded search finds no free passage, the line and caption disappear together.

**Certainty and inspection.** [Possible relationships](../../web/portal/src/graph/colors.ts) use the theme foreground with round dots at least 2.4 CSS pixels wide, rising to 3 when active. Observed lines remain solid and inferred lines remain dashed. [GraphView](../../web/portal/src/graph/GraphView.tsx) shows the predicate and certainty in the graph footer on hover or bracket focus, including with **Relationship labels** off. The accessible list preserves source, predicate, target and certainty. Enter opens the inspector, including for assertions omitted from the canvas.

**Browser checks.** The [sealed test](../../scripts/test/m4/graph.browser.mjs) measures the paths, arrowheads, stroke patterns, caption boxes and card bounds for the 8-node and 60-node Activity fixtures in both themes. It composites the recorded stroke colour and opacity over the computed stage background to check at least 3:1 contrast for possible links. This measures the configured stroke, excluding antialiasing. The test toggles captions without moving the camera, compares paths across redraws, hovers each visible line with labels off and traverses the accessible list in both directions. The inspector check samples a possible relationship.

**Revision precision.** The live projection adapter preserves decimal revision strings through the portal graph document. The [regression test](../../web/portal/src/graph/liveGraph.test.ts) distinguishes `9007199254740992` from `9007199254740993` and preserves `9223372036854775807`. An isolated run caught 1/1 mutation restoring the lossy `Number` conversion.

**Verification.** All 1,116 portal tests across 88 files, typecheck and production build passed. Initial JavaScript measured 189,322 bytes against 190,000. The lazy graph chunk measured 512,130 bytes against the proposed 610,000. The sealed browser passed 24/24 states with zero off-origin requests. It caught 4/4 relationship, 6/6 Activity, 9/9 geometry and 3/3 bundle mutations. Both themes reached all 500 members in the dense fixture. The 5,000-node fixture reached all 4,993 members in light mode.

**Screenshot review.** All six Activity stills under `.private/status-page/m4/` show the 1440 × 900 synthetic workspace. Both themes show five lines in the 8-node case with labels on and off, and 48 labelled lines in the 60-node case. Process-to-address lines run straight between staggered file cards. The only finding in the small case and the first in the larger case still have no visible line. Their relationships remain available through bracket navigation.

**Provisional, awaiting owner.** Lane spacing, the bounded search, file offsets, dot weights and the contrast check remain provisional. The synthetic runs do not establish real-service behaviour, hardware performance, screen-reader output or owner approval.

#### As built. Task 4 visible relationships and numbered captions (slice 6)

**Evidence trail and Activity.** After filtering and counted grouping, [GraphView](../../web/portal/src/graph/GraphView.tsx) draws every relationship whose two endpoint centres are inside the canvas below the header and clear of the drawer. The line quota is gone. [Placement](../../web/portal/src/graph/liveGraph.ts) tries the target caption, other positions along the path and [alternate lanes](../../web/portal/src/graph/gutter.ts) in a deterministic order. If the words still cannot fit, a numbered marker stays on the path. The mounted view caches its latest routes. Hover, keyboard focus and the label toggle reuse unchanged geometry.

**Hosts and controls.** [Row arcs and ring links](../../web/portal/src/graph/HostRelationship.tsx) require both endpoints in view and try positions along each curve before using a marker. The status counts visible lines and captions available on hover. Hover or keyboard focus reveals the caption. The bracket keys browse relationships and Enter opens the inspector. **Relationship labels** or L hides captions and markers while preserving lines and accessible names.

**Dense Activity.** Above 60 relationships, the default Activity panel leaves more room for the graph. A saved panel height takes precedence. The [camera](../../web/portal/src/graph/camera.ts) keeps the fitted columns and uses available height for up to 52 px between compact rows. If **Zoom in** reaches the scale limit early, an immediate **Zoom out** restores the previous view.

**Tests first.** Five routing checks initially failed. Expanding a bundle drew only 26 of 64 relationships. The 8-node browser fixture drew five Activity lines and missed the first finding. All 1,130 portal tests across 88 files, typecheck and production build then passed. Initial JavaScript measured 189,322 bytes against 190,000. The lazy GraphView chunk measured 513,693 bytes against the provisional 610,000.

**Browser verification.** The [sealed graph test](../../scripts/test/m4/graph.browser.mjs) passed 24/24 synthetic states with zero off-origin requests. Activity drew eight lines in the small case and 93 in the 60-node case, including both links from the first finding in each. With labels on, 17 of the 93 used numbered markers. The 60-node Evidence trail drew 11 lines and Hosts showed five row arcs. Both long-caption cases passed hover and keyboard checks. The browser caught 4/4 relationship, 9/9 Activity, 10/10 geometry and 3/3 bundle mutations. It reached all 500 members in both themes and all 4,993 members in light mode. Eight screenshots across both themes were reviewed and saved.

**M3 regression.** The `hostile.sh all` run passed 90/90 checks and caught 18/18 mutations. No injected scripts executed and no off-origin requests occurred.

**Limits and owner review.** The search is bounded. In compressed views markers can overlap other paths and cards can obscure parts of a line. Real data, hardware rendering, assistive technology, other viewport combinations and owner screenshot review remain unverified.

#### As built. Task 4 Activity folding and shared Evidence trail branches (slice 7)

**Tests first.** At `29e5ce0` the folding module was missing and four routing tests failed. The browser rejected long Activity links routed inside the rows and the missing shared trunk and branches in Evidence trail.

**Activity.** With at least 60 nodes in the projection, [Activity](../../web/portal/src/graph/relationshipFolding.ts) folds links that span more than one column. Same-column and adjacent links stay eligible for drawing. The count on each source names the relationship, such as **+2 involves**, or says **links** for mixed predicates. Focus or click the count to show that source’s long links. Opening another source closes the first. Click the open count again or press Escape on it to collapse. The footer separates visible lines, folded links and numbered captions. The bracket keys still reach folded relationships and Enter opens the inspector.

[Routing](../../web/portal/src/graph/activityRoutes.ts) reserves lanes above the cards for long links, with longer spans placed first. Shorter links use the gaps between cards. A clear level link can run straight. Toggling labels hides captions and markers without changing which source is open.

**Evidence trail.** A [shared trunk](../../web/portal/src/graph/trailRoutes.ts) connects one source to findings in the same target column when the route is clear. The renderer draws the trunk once and gives each finding its own horizontal branch, arrow and certainty style. The 60-node case has one `holds` line and nine branches. The trunk adds no relationship to that count.

**Counted assertions.** Assertions with the same original source, target and predicate share one line at the weakest member certainty. Reverse directions and different predicates stay separate. The first finding’s dotted `supports (2)` line represents one Observed and one Possible assertion. Under **Individual assertions**, the [inspector](../../web/portal/src/graph/RelationshipTools.tsx) lets the analyst select either member for its own ID, certainty, evidence and any supplied reasoning.

**Synthetic measurements.** The [browser fixture](../../scripts/test/m4/graph.browser.mjs) gave the same counts in light and dark themes at 1440 × 900. Each pair compares the baseline with the new default view.

| View | Visible lines | Folded links | Crossings | Numbered markers |
|---|---:|---:|---:|---:|
| Activity, 8 nodes | 8 → 8 | 0 → 0 | 4 → 0 | 0 → 0 |
| Activity, 60 nodes | 93 → 47 | 0 → 46 | 124 → 0 | 17 → 0 |
| Evidence trail, 60 nodes | 11 → 10 | 0 → 0 | 45 → 0 | 0 → 0 |

Expanding the lower finding’s three long `involves` links in Activity gave **50 visible lines, 43 folded links, 39 crossings and zero numbered markers**. Crossings count intersections strictly inside both segments, excluding branch junctions. Exact collinear overlaps of positive length were zero before and after, including the expanded view.

**Release portal.** All 1,144 tests across 90 files, `tsc` and the production build passed. Entry JavaScript measured 189,322 bytes against the 190,000-byte limit. The lazy GraphView chunk measured 515,636 bytes against the provisional 610,000-byte limit.

**M4 browser.** Across both themes, 24/24 synthetic states passed, along with focus and click checks for fold controls, long captions and inspection of both duplicate members. The browser caught 34/34 mutations (4 relationship, 2 small Activity, 11 Activity, 14 geometry and 3 bundle). It reached all 500 members in both themes and all 4,993 members of the 5,000-node fixture in light mode. There were no off-origin requests.

**M3 regression.** The sealed `hostile.sh all` run passed 90/90 checks and caught 18/18 mutations. No injected scripts ran and no off-origin requests occurred.

**Scope and limits.** The [folding tests](../../web/portal/src/graph/relationshipFolding.test.ts) cover the projection threshold, source switching and member identity. The [routing tests](../../web/portal/src/graph/relationshipRouting.test.ts) distinguish crossings from shared runs. In tight views a source control may show only its count or have no space to fit. A caption can still fall back to a marker. These fixture measurements do not establish behaviour at other viewport sizes, on live cases or with hardware graphics or assistive technology. Task 4 remains open.

### Task 5. Replay incident time and recorded case knowledge

**Serves** DG-8, DG-17, DG-19 and DG-23. Owner 11, 12. **After 3–4. Needs browser and owner screenshot review.** M3 Tasks 1, 6 and 8 plus Task 9 **Show events, clock uncertainty and processing lag in the case**. Recorded defender-side fixtures suffice for development. Live lane in Task 10.

**Files and interfaces.** Create `internal/ledger/{graph_replay,graph_replay_db_test}.go`, `internal/api/{graph_replay,graph_replay_db_test}.go`, `web/portal/src/graph/{ReplayControls.tsx,replay.ts,replay.test.ts}` and `scripts/test/m4/replay.browser.mjs`. Update `internal/api/session.go`, `web/portal/src/{graphApi.ts,workspace/CaseWorkspace.tsx,styles/app.css}`. Consume Task 3 authorized graph types and M3 `analysis.ProvenBefore(a, b analysis.EventTime) bool`. Expose `GET /api/v1/cases/{id}/graph/replay` with one validated mode and bound page parameters.

~~~go
type ReplayQuery struct {
    Mode, Cursor string
    KnownAt GraphRevision
    From, Through *time.Time
    Limit int
}
type ReplayPage struct {
    Projection GraphProjection
    UnknownTime []Assertion
    NextCursor string
}
func (db *DB) ReadGraphReplay(ctx context.Context, caseID, actorID string, query ReplayQuery) (ReplayPage, error)
~~~

~~~ts
export type ReplayQuery =
  | { mode: "revision"; knownAt: Revision; cursor?: string }
  | { mode: "incident"; knownAt: Revision; from: string; through: string; cursor?: string };
export interface ReplayPage { projection: GraphProjection; unknownTime: readonly GraphAssertion[]; nextCursor: string | null }
export function fetchReplay(caseId: string, query: ReplayQuery, signal: AbortSignal): Promise<ReplayPage>;
export function ReplayControls(props: { query: ReplayQuery | null; liveRevision: Revision; onChange: (query: ReplayQuery | null) => void }): JSX.Element;
~~~

Revision mode reads facts and edits as known at a committed cutoff, including old conclusions, reversals and posture. Incident mode selects best known events in the displayed UTC horizon at a pinned knowledge revision. Show overlapping ranges together, unknown time in a separate group and disclosed time precision. Preserve timestamps on replay. Never infer precedence from display tie-breaks or causal links from temporal adjacency. Add pause, step and return-to-live controls. When paused, buffer an authorized live-new indication, keep the old graph and selection fixed, and catch up from a fresh authorized checkpoint on return. Clamp replay to the stated coverage window and record-time checkpoints, and report an unavailable history or revoked source. Replay reads only existing defender records and changes no monitored system.

- [ ] **Write first.** `TestM4GraphReplayKnowledge` inserts an earlier event after the cutoff and corrects an assertion later. Earlier case knowledge is unchanged, incident replay at the later revision includes the event, and retention and revocation fail closed. `TestM4GraphReplayClocks` covers timezones, precision, overlapping bounds and unknown time across pages with no invented sequence.
- [ ] **Write first.** `replay.test.ts` test `switches replay axes without moving live state` verifies stale responses, a pinned cutoff during live updates and monotonic stepping. `replay.browser.mjs` checks keyboard play/pause/step/live, focus, timestamps, changed-count cue and evidence pivots.

**Container commands.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/api ./internal/ledger -count=1 -p 1 -run '^TestM4GraphReplay'`, `docker run --rm fxm4-portal:dev npm test -- replay` and `docker run --rm --network "$FXM4_NET" -e FXM4_PORTAL_URL -v "$FXM4_RESULTS:/results" fxm4-browser:dev node /tests/replay.browser.mjs`

#### As built. Task 5 backend

The [replay route](../../internal/api/graph_replay.go) requires a positive decimal `knownAt` and one mode. `revision` returns the authorized projection at that commit. `incident` also requires inclusive `from` and `through` timestamps with explicit UTC offsets or Z. The [ledger](../../internal/ledger/graph_replay.go) reuses Task 3 history, current access checks and identity overlays. `knownFrom` records the time of revision 1. An unavailable checkpoint returns 404. Withdrawing evidence removes its dependent records from fresh reads and invalidates affected cursors.

The server intersects the requested incident window with `knownFrom` through `recordedAt`, inclusively. A disjoint request returns no dated assertions. Uncertainty intervals touching or overlapping the intersection qualify. A UTC estimate alone counts as a point. Rows without an estimate appear in `unknownTime`. Stable ID order serves pagination only. Visible endpoints and cited evidence nodes remain available alongside case-wide coverage.

The outer `nextCursor` binds the case, actor, visible projection, revision, mode, normalized horizon and page size. A stale cursor returns 409 `graph_reset`. Both groups share the Task 3 page budget of 500 primary rows by default, up to 5,000. Replay issues no live resume receipt.

**Known cost.** Each page rebuilds and authenticates the full visible projection. Evidence restrictions can change independently of membership. Reusing a projection safely would require a reliable way to detect those changes before serving another page.

**Review fixtures.** A wide incident query initially returned out-of-window events. A continuation after loss of the first checkpoint initially returned 404. Both missing-checkpoint paths now reset a continuation. Five replay tests passed. Twelve mutations exercised the time bounds, lost checkpoints, actor and case isolation, live and replay cursor swaps, indistinguishable denial responses and evidence restriction.

**Fixture verification.** The tests first failed on the missing route and ledger methods. The [ledger tests](../../internal/ledger/graph_replay_db_test.go) cover late arrivals, corrections, status, merge reversal, missing checkpoints, evidence withdrawal and clocks across pages. The [HTTP test](../../internal/api/graph_replay_db_test.go) checks access, filters, response fields and cursor binding. Tests caught all five deliberate changes to the cutoff, interval comparison, unknown group, horizon binding and HTTP revision. A further regression reproduced a missing evidence node when an assertion cited a source separate from both endpoints.

After the evidence fix, all seven replay, scope and delta tests passed without skips in Docker with Go 1.26.12 and PostgreSQL 17. `go vet` passed for the API and ledger packages.

#### As built. Task 5 portal

**Replay controls.** [Pause](../../web/portal/src/graph/ReplayControls.tsx) pins the graph, relationship times and inspector to an authorized revision. The surrounding shell remains live. The new-revision count compares the authorized live revision with the cutoff. The portal discards incomplete page chains and rejects a mismatched cutoff. Access resets clear the historical view and show an unavailable notice. Return to live opens a fresh case binding and resets graph selection. Existing uploads keep their progress, cancellation and dismissal controls. Replay hides retries and prevents new uploads.

**Provisional, awaiting owner.** Play waits one second between completed reads. Each step advances one revision or moves the inclusive incident window’s end by one minute while holding the revision fixed. The initial UTC window covers the first checkpoint through the selected commit. An analyst can narrow it. The portal rejects incomplete histories after 100 pages. It groups intersecting ranges and lists unknown times separately. Replay timestamps, labels and coverage source IDs use the portal’s Safe text policy.

**Container verification.** [Replay tests](../../web/portal/src/graph/replay.test.ts) first failed on the missing module. All eight passed after implementation. The full portal suite passed 1,151 tests in 91 files, including the evidence-text checks after switching visible names to the portal’s Safe component. Typecheck and production build passed. Initial JavaScript measured 189,322 bytes and the lazy GraphView chunk measured 515,636 bytes. Tests caught three of three isolated source mutations affecting touching intervals, the live revision ceiling and cutoff validation.

**Synthetic browser.** The [browser test](../../scripts/test/m4/replay.browser.mjs) first failed on the absent Pause control. A later reset check failed on a missing access-change notice. Both themes passed at 1440 × 900 in headless Chromium 156.0.8078.149 with intercepted fixture requests and no network. Checks covered keyboard pause, play, stepping and focus, UTC windows, overlapping and unknown times, label toggling and accessible relationship text, a pinned evidence selection during an update, fresh return, reset and denied history. Five of five altered browser observations were detected across recorded time, incident time, precision, caption visibility and the new-revision cue. Four local stills cover both axes and themes. Live integration, screen-reader output, other viewports and owner screenshot review remain open.

**Playback during live updates.** The browser regression reproduced a stall when the live revision advanced every 350 ms. Each update restarted the one-second timer. The timer now follows the displayed replay page and uses the latest available step when it fires. In both themes, playback advanced from revision 4 to 5 while the live graph advanced from 5 to 9. Pausing then showed four new revisions. All five browser observation checks still passed.

### Task 6. Surface the decision that needs attention

**Serves** DG-6, DG-7, DG-15 and DG-19. Owner 11, 12. **After 0 for ranking and UI fixtures, after 3 for integration. Needs browser and owner screenshot review.** M3 Task 7 **Harden existing text surfaces and CSV primitives** for text. No live lab.

**Files and interfaces.** Create `internal/ledger/{attention,attention_db_test}.go`, `internal/api/{attention,attention_db_test}.go`, `web/portal/src/{attentionApi.ts,attention.ts,attention.test.ts}`, `web/portal/src/shell/NeedsAttention.tsx` and `scripts/test/m4/attention.browser.mjs`. Update `internal/api/{session,events}.go`, `web/portal/src/{App.tsx,events.ts}`, `web/portal/src/shell/{AppFrame,ContextBar}.tsx` and `web/portal/src/styles/app.css`. Consume `(*DB).ReachRequests(ctx context.Context, caseID, actorID string) ([]ReachRequestView, error)`, `(*DB).AgentRunsPage(ctx context.Context, caseID string, after *PageKey, limit int) ([]AgentRun, bool, error)`, and Task 1 assertion review state plus Task 3's scope and invalidation contracts.

~~~go
type AttentionKind string // approval, contradiction, blocked_agent
type AttentionItem struct {
    ID, CaseID, TargetID, Title string
    Kind AttentionKind
    Urgency, Impact int
    Revision GraphRevision
    OpenedAt time.Time
    DueAt *time.Time
    Interrupt bool
}
type AttentionPage struct {
    Items []AttentionItem
    NextCursor string
}
func (db *DB) ReadAttention(ctx context.Context, actorID, caseID, cursor string, limit int) (AttentionPage, error)
~~~

~~~ts
export interface AttentionItem { id: string; caseId: string; targetId: string; title: string; kind: "approval" | "contradiction" | "blocked_agent"; urgency: number; impact: number; revision: Revision; openedAt: string; dueAt: string | null; interrupt: boolean }
export interface AttentionPage { items: readonly AttentionItem[]; nextCursor: string | null }
export function fetchAttention(caseId: string | null, cursor: string | null, signal: AbortSignal): Promise<AttentionPage>;
export function rankAttention(items: readonly AttentionItem[]): AttentionItem[];
export function NeedsAttention(props: { items: readonly AttentionItem[]; onOpen: (item: AttentionItem) => void }): JSX.Element;
~~~

Expose `GET /api/v1/attention` for authorized cases on the case list and `GET /api/v1/cases/{id}/attention` for the current case, with scoped pagination. Project pending reach approvals the analyst can review, disputed assertions with a documented contradiction, and agent blocks with an explicit human decision. Existing queued, running, failed or stopped state alone does not establish human action. Rank urgency descending, then impact descending, oldest opened time and stable ID. Keep rank levels and interrupt classification owner-approved. Deduplicate by decision identity and revision, derive new items from committed source state, and distinguish completed decisions from stale fetches. Show the top pending decision in the persistent shell without scrolling or navigation, including in replay with a Live indicator. Open the existing scoped review surface. The explicit approval still uses its existing authority and target/revision checks. Interrupt only on a confirmed transition into an actionable time-critical state. Hydrating the queue, reconnecting or rereading the same transition is quiet. Passive status, telemetry, duplicate or expired items produce no notification.

- [ ] **Write first.** `TestM4AttentionScopeAndRank` covers all three kinds, ties, stale targets, permission changes, case-list aggregation and no disclosure through counts or ranks. Confirm authoritative review removes an item and invalidates its old action.
- [ ] **Write first.** `attention.test.ts` test `interrupts only a new actionable time-critical decision` verifies duplicate, initial-load, reconnect, passive and completed states. `attention.browser.mjs` verifies the visible top item in every section at the qualification viewport, keyboard access, scoped review and one interrupt per transition. Capture screenshots in both themes.

**Container commands.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/api ./internal/ledger -count=1 -p 1 -run '^TestM4Attention'`, `docker run --rm fxm4-portal:dev npm test -- attention` and `docker run --rm --network "$FXM4_NET" -e FXM4_PORTAL_URL -v "$FXM4_RESULTS:/results" fxm4-browser:dev node /tests/attention.browser.mjs`

#### As built. Task 6 backend

- Both authenticated attention GET routes read open cases from one read-only repeatable-read snapshot. The list query first selects cases visible to the investigator or with a pending request the actor can approve. Only those cases reach fingerprint and roster checks. A bounded per-actor cache holds candidate case IDs for the global first page for a provisional two seconds. Newly eligible cases may take that long to appear. Scoped and continuation reads bypass the cache. Every read checks current grants. After ranking, the ledger rechecks case membership, roles and evidence visibility for every contributing dispute. The API rechecks the session before serving.
- Responses use `no-store`, decimal revision strings and no totals. Pages default to 50 with a maximum of 100. The signed cursor binds actor, case selection, scope, decision identities and revisions, opening and due times, limit and first-page ranking time. The server preserves that order across pages while reporting current urgency and interrupt flags. A threshold crossing alone keeps the cursor valid. A changed decision set returns 409 and requires a fresh first page.
- The ledger reads `reach_read_requests` by request ID to avoid truncating to the latest 100. It excludes self-approvals, expired or completed requests and changed target authority. Ordinary target matching inherits the existing `reach_read_targets` cap of 100 targets per case. The API role lacks direct registry reads and the uncapped `reach_current` takes case and registry locks, so the read-only queue omits targets outside that projection. Staged imports use the current resolved stage.
- The case route also accepts `?preview=<request UUID>&revision=<positive decimal>` without paging parameters. It loads the scoped request and rechecks eligibility against current pending decisions before returning one item, a null cursor and the existing collection review view. Approval remains a separate explicit operation with its existing checks. The preview fixture first failed with HTTP 400 and then verified review of the oldest of 101 requests, rejected expired, completed, unauthorized and stale previews, and confirmed the GET wrote no decisions.
- A dispute needs a visible current assertion with the provisional `contradiction` rule ID, a version, explanation and premises. The actor-scoped roster supplies paused handoffs with `NextAction=review` and `BlockedAt`. Legacy `AgentRunsPage` lacks a human decision field. An immutable handoff uses its recorded block time in Unix microseconds as its decision revision. No new writer, migration, event type or decision action was added.
- **Provisional, awaiting owner.** Urgency is 1 except for a pending approval with at most five minutes until its recorded expiry, which has urgency 2 and is eligible for an interrupt. Approval, contradiction and blocked agent have impact 3, 2 and 1 respectively. Ties use oldest opening time and then stable ID. Only approvals carry a deadline.
- Synthetic Go 1.26.12 and PostgreSQL 17 container checks initially failed for missing routes and ledger methods. A separate regression reproduced a 404 for a collection-only approver. All six `TestM4Attention` tests and API/ledger vet passed after correction. Three isolated mutations failed the intended assertions for reversed urgency, stale target acceptance and a dropped handoff. Logs are under `.private/m4t56/attention-go-*`.

#### As built. Task 6 portal

The [shell](../../web/portal/src/shell/NeedsAttention.tsx) displays the highest-ranked pending decision across authorized cases on the case list and within the open case elsewhere. It stays live during graph replay. On a conflict, repeated cursor or transient failure the [queue](../../web/portal/src/attention.ts) retains available pages or the last good rows, marks them stale and disables review. Access loss clears the affected scope. Initial loads and access resets are quiet. The shell announces each newly urgent decision once per ID and revision, including transitions first confirmed after an outage. A partial read cannot retire unseen items or consume a pending announcement.

**Provisional, awaiting owner.** A read stops after three pages. The “+N more” count is a lower bound when further pages exist. Polling starts at five seconds, backs off to 30 seconds on unchanged reads and runs every 60 seconds in a hidden tab. Returning to the tab requests a refresh. Stream updates received during a read schedule one follow-up, with at least 250 ms between starts. Alerts last up to five seconds.

The review dialog reuses the collection approval, relationship inspector and paused agent details. It checks the selected target against scoped data. Requests missing from the latest 100 use the authorized preview by request ID and revision. Approving still requires explicit confirmation. Opening an approval within the current case preserves paused replay. The roster reader has a 20-page limit. An unavailable target leaves no action. Agent citations open the case’s evidence or findings section without selecting an individual row.

An unrelated update leaves confirmation in place. A matching request change, unreadable request notification or access change invalidates the approval preview. A returning case-list decision or open-case contradiction at a previously removed revision needs a second matching fresh read before it can reappear quietly. This covers evidence visibility changes without a collection access event. Completed open-case approvals remain hidden.

**Container verification.** The [tests](../../web/portal/src/attention.test.ts) first failed on the absent module. Further regressions exposed stale rows, missing older previews, interrupted confirmations and lost visibility after access returned. All 11 passed, and the full suite passed 1,162 tests in 92 files. Typecheck and production build passed with the case list and decision UI loaded lazily. Entry JavaScript measured 179,873 bytes and the GraphView chunk measured 515,715 bytes. Five isolated source mutations were detected across rank, quiet refresh, completed revisions, case scope and expiry. Four further mutations tested the confirmation target, second read, preview revision and preservation of the current section.

**Synthetic browser.** The [browser check](../../scripts/test/m4/attention.browser.mjs) first failed on the missing decision and later on the absent approval control for an older request. Headless Chromium 156.0.8078.149 at 1440 × 900 passed seven views and four keyboard reviews in each theme using intercepted fixtures. Checks covered an older approval from the case list and paused replay, confirmation preserved during graph updates then cancelled, conflicting evidence, paused investigation, one urgent announcement per theme, quiet reconnect and duplicates, quiet case-list restoration and suppression of a stale completed request. There were no writes or off-origin requests. All seven altered browser observations were detected. The replay regression passed both themes and detected five of five mutations. Fourteen local decision screenshots await owner review. Live integration, assistive technology, other viewports and owner qualification remain open.

The open-case restoration regression first timed out waiting for the contradiction to return. Both themes then confirmed the same dispute on two scoped reads after a graph update, with no extra alert. A previously completed approval in both responses stayed hidden.

**Tasks 5–6 review verification.** The new fixtures reproduced unnecessary fingerprint work, a cursor reset at the urgency threshold, a withdrawn premise surviving the final check and a blank queue after a failed refresh. The combined Go run passed 18 API and ledger tests including scope and delta regressions. Vet, 1,184 portal tests, typecheck and production build passed. The attention tests detected 11 backend mutations. The portal tests detected 15 source mutations across the two tasks, including markup, bidi and control characters in replay text. Three additional browser runs caught a dropped simultaneous alert, a lost reconnect transition and a cleared stale queue. The updated attention fixture expects four announcements per theme.

### Task 7. Persist last look and ship a handoff view

**Serves** DG-8, DG-15 and DG-19. Owner 11, 12. **After 3 and 6, with historical navigation from 5. Needs browser and owner screenshot review.** M3 Tasks 1 **Define event identity, coverage and time**, 7 **Harden existing text surfaces and CSV primitives**, and 8 **Expose search, chronology, progress and export through the API** for time, evidence and coverage. No live lab for development.

**Files and interfaces.** Create `internal/ledger/{handoff,handoff_db_test}.go`, `internal/ledger/migrations/0027_m4_handoff.sql`, `internal/api/{handoff,handoff_db_test}.go`, `web/portal/src/workspace/{handoffApi.ts,HandoffPanel.tsx,handoff.test.ts}` and `scripts/test/m4/handoff.browser.mjs`. Update `cmd/fartex-api/migrate.go`, `internal/ledger/roles.go`, `internal/api/session.go`, `web/portal/src/workspace/{CaseWorkspace.tsx,viewSelection.ts}` and `web/portal/src/styles/app.css`. Consume Tasks 3 and 5 graph revision and history, Task 6 decision projection, and existing case authorization.

~~~go
type LastLook struct {
    Revision GraphRevision
    Generation int64
    MarkedAt time.Time
}
type HandoffChange struct {
    Kind, ID, Summary string
    Revision GraphRevision
    RecordedAt time.Time
    Assertion *Assertion
    Evidence []SupportRef
}
type HandoffView struct {
    Revision GraphRevision
    Marker *LastLook
    Status string
    Changes []HandoffChange
    Decisions []AttentionItem
    Gaps []string
    KnownFrom time.Time
    NextCursor string
}
func (db *DB) ReadHandoff(ctx context.Context, caseID, actorID, cursor string, limit int) (HandoffView, error)
func (db *DB) SaveLastLook(ctx context.Context, caseID, actorID string, at GraphRevision, expectedGeneration int64) (LastLook, error)
~~~

~~~ts
export interface LastLook { revision: Revision; generation: string; markedAt: string }
export interface HandoffChange { kind: "assertion" | "case_status" | "coverage" | "collection"; id: string; summary: string; revision: Revision; recordedAt: string; assertion: GraphAssertion | null; evidence: readonly EvidenceLink[] }
export interface HandoffView { revision: Revision; marker: LastLook | null; status: string; changes: readonly HandoffChange[]; decisions: readonly AttentionItem[]; gaps: readonly string[]; knownFrom: string; nextCursor: string | null }
export function fetchHandoff(caseId: string, cursor: string | null, signal: AbortSignal): Promise<HandoffView>;
export function saveLastLook(caseId: string, at: Revision, expectedGeneration: string, signal: AbortSignal): Promise<LastLook>;
export function HandoffPanel(props: { view: HandoffView; onOpenChange: (change: HandoffChange) => void; onOpenDecision: (item: AttentionItem) => void; onMark: () => void }): JSX.Element;
~~~

Expose `GET /api/v1/cases/{id}/handoff` and `PUT /api/v1/cases/{id}/handoff/last-look`. Use zero generation when there is no marker. Store a monotonic marker per authenticated analyst and case through explicit marking. Use compare-and-swap and report a stale tab without replacing a newer marker. Read visible changes to assertions, durable case status, collection state and coverage from the marker through a pinned revision. Include the current verified case status, unresolved decisions and explicit gaps. Link claims to authorized evidence or reasoning and operational changes to their authorized case records. Label the first view as current summary when the analyst has no marker, and disclose when available history starts after their marker. Open “What changed since I last looked” in one action from case context, with status and top decision first. Viewing the panel leaves the marker as recorded. Refresh and a new browser session recover the marker from the ledger. Handle changed access or retention with a visible gap or cleared scope.

- [ ] **Write first.** `TestM4HandoffMarkerAndVisibility` verifies durability across process restart, independence of analyst and case, stale and concurrent writes, fixed-revision pagination, revocation and history boundary. `TestM4HandoffCases` verifies missing marker, late evidence, disputed facts, changes in durable status and coverage, and different times for record and discovery.
- [ ] **Write first.** `handoff.test.ts` test `opens changes in one action and preserves last look until marked` covers missing marker, stale update and evidence pivot. `handoff.browser.mjs` opens the view from each section, verifies recovery after closing and reopening the page and captures status/gaps in both themes.

**Container commands.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/api ./internal/ledger -count=1 -p 1 -run '^TestM4Handoff'`, `docker run --rm fxm4-portal:dev npm test -- handoff` and `docker run --rm --network "$FXM4_NET" -e FXM4_PORTAL_URL -v "$FXM4_RESULTS:/results" fxm4-browser:dev node /tests/handoff.browser.mjs`

### Task 8. Provide the graph as a table and an outline

**Serves** DG-9, DG-15, DG-17, DG-19 and DG-23. Owner 11, 12. **After 0 for fixture development, after 3–5 for integration. Needs browser, a manual screen-reader check and owner screenshot review.** M3 Task 7 **Harden existing text surfaces and CSV primitives** and Task 8 **Expose search, chronology, progress and export through the API** for safe evidence pivots. No live lab.

**Files and interfaces.** Create `web/portal/src/graph/{GraphTable.tsx,GraphOutline.tsx,graphEquivalent.ts,graphEquivalent.test.ts,IdentityReview.tsx,identityReview.test.ts}`, `internal/api/merge_history_db_test.go` and `scripts/test/m4/graph-equivalent.browser.mjs`. Update `internal/ledger/identity.go`, `internal/api/{graph_projection,session}.go`, `web/portal/src/{graphApi.ts,graph/RelationshipTools.tsx,workspace/CaseWorkspace.tsx,workspace/Inspector.tsx,workspace/viewSelection.ts,styles/app.css}`. Consume Task 2 `MergeInput`, `MergeRecord`, `MergeEntities` and `ReverseEntityMerge`, Task 3 `GraphProjection`, `GraphAssertion`, `EvidenceLink`, `Revision` and its existing merge write routes, Task 4 `presentAssertion`, and Task 5 replay selection.

~~~go
func (db *DB) ActiveEntityMerges(ctx context.Context, caseID, actorID, entityID string, at GraphRevision, cursor string, limit int) (rows []MergeRecord, nextCursor string, err error)
~~~

~~~ts
export type GraphSelection = { kind: "node" | "relationship"; id: string };
export interface GraphRow { selection: GraphSelection; name: string; source: string | null; relationship: string | null; target: string | null; certainty: Certainty | null; review: ReviewState | null; time: GraphTime | null; evidence: readonly EvidenceLink[]; reason: GraphAssertion["reason"] }
export interface GraphOutlineRow { row: GraphRow; depth: number; isReference: boolean }
export interface GraphEquivalentProps { projection: GraphProjection; selection: GraphSelection | null; onSelect: (selection: GraphSelection) => void; onOpenEvidence: (link: EvidenceLink) => void; onOpenReason: (assertionId: string) => void; onNextPage: () => void }
export function graphRows(projection: GraphProjection): GraphRow[];
export function outlineRows(projection: GraphProjection, roots: readonly string[]): GraphOutlineRow[];
export function GraphTable(props: GraphEquivalentProps): JSX.Element;
export function GraphOutline(props: GraphEquivalentProps): JSX.Element;
export interface MergeInput { leftId: string; rightId: string; reason: string; idempotencyKey: string; expected: Revision; evidence: readonly EvidenceLink[] }
export interface MergeRecord { id: string; canonicalId: string; input: MergeInput; revision: Revision; reversedAt: Revision | null }
export function fetchActiveMerges(caseId: string, entityId: string, at: Revision, cursor: string | null, signal: AbortSignal): Promise<{ rows: readonly MergeRecord[]; nextCursor: string | null }>;
export function mergeEntities(caseId: string, input: MergeInput, signal: AbortSignal): Promise<MergeRecord>;
export function reverseEntityMerge(caseId: string, id: string, expected: Revision, reason: string, signal: AbortSignal): Promise<MergeRecord>;
~~~

Serve merge history at `GET /api/v1/cases/{id}/graph/merges?entityId=&at=&cursor=` under current reviewer and evidence visibility. Provide a live-only inspector review action for selected candidate identities, evidence and expected graph revision. Require a deliberate confirmation, and use the same UI from graph or table. Give an authorized reviewer a reversible action on an active merge and show original identifiers and grounded reasoning. Resolve stale decisions by reloading the current scoped revision and requiring new confirmation. A historical inspector offers read-only citations. Merge display DTOs omit actor identity unless the existing audit flow explicitly authorizes it.

Build a native table with node and relationship rows, sorting, captions and header associations. Provide an ordered outline of path steps with focusable expanders, relationship direction and a stable labelled reference when a traversal reaches a cycle or a node already shown. Table and outline share the graph's authorized filters, stable selection, revision and evidence/inspector paths. Keep relationship words when graphics labels are off. Allow keyboard access through every authorized page and folded group, including edges omitted from the visible canvas for density. Preserve selection across refresh when still visible, otherwise move focus to a predictable surviving control and announce the change politely. Verify both themes, the owner-approved 13-inch and wall-display profiles, WCAG 2.2 AA contrast, state words, role and name announcements, visible focus, zoom, focus order and escape from all controls. Record manual keyboard and screen-reader observations as well as automated evidence. Use the owner-approved screen-reader and browser pairing.

- [ ] **Write first.** `graphEquivalent.test.ts` test `preserves projected nodes, relationships and evidence in both alternatives` covers parallel edges, cycles, unknown times, all certainty words, unsupported references, clipped labels, grouping, replay and pagination. `identityReview.test.ts` test `requires fresh explicit merge and reversal review` covers both mutations, access denial, stale input, historical read-only state and evidence links.
- [ ] **Write first.** `TestM4MergeHistoryScope` verifies active/historical merge records, cursor binding and cross-case and revoked-source denial. `graph-equivalent.browser.mjs` verifies semantic table and outline, full keyboard path, shared selection, focus restoration after live changes and evidence/reasoning parity when the labels toggle changes. Capture both themes and show the accessibility and visual states to the owner.

**Container commands.** `docker run --rm --network "$FXM4_NET" -e FARTEX_TEST_DB_URL fxm4-db:dev go test ./internal/api -count=1 -p 1 -run '^TestM4MergeHistoryScope$'`, `docker run --rm fxm4-portal:dev npm test -- graphEquivalent identityReview` and `docker run --rm --network "$FXM4_NET" -e FXM4_PORTAL_URL -v "$FXM4_RESULTS:/results" fxm4-browser:dev node /tests/graph-equivalent.browser.mjs`

### Task 9. Integrate the command palette and keyboard map

**Serves** DG-6, DG-8, DG-15, DG-17, DG-19 and DG-23. Owner 11, 12. **After 0 for command fixtures, integrates after 4–8. Needs browser and owner screenshot review.** M3 Task 7 **Harden existing text surfaces and CSV primitives** for safe names in search results. No live lab.

**Files and interfaces.** Create `web/portal/src/{caseCommands.ts,caseCommands.test.ts}` and `scripts/test/m4/palette.browser.mjs`. Update `web/portal/src/{App.tsx,keymap.ts,keymap.test.ts,palette.ts,shellStore.ts,shell/Palette.tsx,workspace/CaseWorkspace.tsx,styles/app.css}`. Consume `createKeymap(chordMs?: number): Keymap`, `filterItems(items: readonly PaletteItem[], query: string, limit?: number): PaletteItem[]`, and `registerCommand(name: string, fn: Handler): () => void` from the existing portal and Tasks 4–8 entry points. No new Go interface.

~~~ts
export type CaseCommand = "wholeGraph" | "graphTable" | "graphOutline" | "replay" | "needsAttention" | "handoff" | "toggleRelationshipLabels";
export interface CaseCommandContext { caseId: string | null; allowed: ReadonlySet<CaseCommand> }
export function casePaletteItems(context: CaseCommandContext, invoke: (command: CaseCommand) => void): PaletteItem[];
export function isCaseCommandAvailable(command: CaseCommand, context: CaseCommandContext): boolean;
~~~

Use one registry for the palette, shortcut legend and keyboard dispatch. Preserve existing case navigation, fit, editing and label commands. Offer the whole case from one keypress, the equivalent, label toggle, decision queue and handoff by shortcut, and expose replay, search, evidence/relationship navigation and available case actions in the palette. Propose `Shift+G` for the whole graph, `Shift+T` for the table, `Shift+O` for the outline, `Shift+R` for replay, `Shift+N` for the next decision and `Shift+H` for handoff. Confirm the final map and the set of frequent actions at Task 0, including retained common shortcuts. Provide shortcuts only where applicable within the signed-in case scope, and recheck the active case on dispatch. Navigation to review leaves mutations behind their deliberate confirmation controls. Honor text input and IME composition, keep browser-native shortcuts working, restore focus on dismiss, and move it to the destination when selecting a command. Announce empty or changed results and surface all scoped commands without relying on color or pointer hover.

- [ ] **Write first.** `caseCommands.test.ts` test `every scoped action is available only in its current case` verifies commands and key hints agree, authorization and replay constraints suppress inapplicable commands, and stale registrations cannot leak case names or invoke actions. `keymap.test.ts` test `preserves input, existing chords and label shortcuts` checks modifiers, composition and delivery once.
- [ ] **Write first.** `palette.browser.mjs` verifies every approved frequent action takes at most two keyboard steps from the case screen and whole graph takes one, with no mouse. Exercise screen-reader result announcements, keyboard trapping limited to the open modal, dismissal and focus return, and visual contrast in both themes. Record the command-to-steps matrix and screenshots for the owner.

**Container commands.** `docker run --rm fxm4-portal:dev npm test -- caseCommands keymap palette` and `docker run --rm --network "$FXM4_NET" -e FXM4_PORTAL_URL -v "$FXM4_RESULTS:/results" fxm4-browser:dev node /tests/palette.browser.mjs`




### Task 10. Qualify the defender workflow and record the M4 exit

**Serves** DG-6 to DG-8, DG-15, DG-17, DG-19 and DG-23. Regression gates DG-9, DG-10 and DG-13. Owner 11, 12, 19. **After 0–9. Needs browser for every lane and owner review for screenshots and scoring.** Live lane needs the isolated lab and private S1 authorization. Consume M3 Task 8 **Expose search, chronology, progress and export through the API**, M3 Task 9 **Show events, clock uncertainty and processing lag in the case**, and M3 Task 11 **Qualify the complete defender path** for source coverage, time uncertainty and the authorized run receipt. Use synthetic or recorded inputs to test the runner before scheduling the live lane.

**Files and interfaces.** Create `scripts/test/m4-exit.sh` and `scripts/test/m4/{exit.mjs,exit.test.mjs,exit-contract.d.ts,exit.schema.json}`. Update `scripts/test/m4/browser.Dockerfile` to copy the exit runner and named browser checks into `/tests`. Consume Task 3's `fetchGraphProjection(caseId: string, query: GraphQuery, signal: AbortSignal): Promise<GraphProjection>`, captured browser results from Tasks 4–9, and the protected receipt, ground truth, analyst observation and owner review defined below. No production Go interface. The TypeScript declaration for the test runner defines the scoring inputs and output.

~~~ts
export type ExitLane = "synthetic" | "recorded" | "live";
export interface TraceStep { id: string; sourceId: string; predicate: string; targetId: string; certainty: Certainty }
export interface TimedAttempt {
  caseId: string;
  revision: Revision;
  observerRole: "facilitator";
  analystUnbriefed: boolean;
  allowedSurfacesOnly: boolean;
  startedAtUtc: string;
  elapsedMs: number;
  path: readonly TraceStep[];
  status: readonly string[];
  caveats: readonly string[];
}
export interface ExitRubric {
  caseId: string;
  revision: Revision;
  requiredPath: readonly TraceStep[];
  requiredOrder: readonly [string, string][];
  requiredStatus: readonly string[];
  requiredCaveats: readonly string[];
}
export interface AttemptScore {
  passed: boolean;
  elapsedMs: number;
  missing: readonly string[];
  incorrect: readonly string[];
}
export function scoreGraphAttempt(rubric: ExitRubric, attempt: TimedAttempt): AttemptScore;
~~~

Import `Certainty` and `Revision` from the Task 3 graph API declaration for this test contract. Trace steps preserve endpoint IDs, predicate, direction and asserted certainty. The facilitator maps the original oral or written response after timing stops and retains it in the protected run directory. Approve permitted aliases and equivalent trace wording in the rubric. Allow ties and uncertainty where the independent record cannot establish precedence.

- [ ] **Write first.** `exit.test.mjs` test `requires a complete graph-only trace and status within two minutes` passes a correct attempt at 120,000 ms and fails at 120,001 ms, for wrong direction, missing status or caveat, unsupported certainty, mismatched revision, prior briefing, or use of another view.
- [ ] **Write first.** `exit.test.mjs` test `keeps modes and signoffs separate` rejects a synthetic or recorded receipt presented as live, missing or mismatched S1 approval/isolation receipt, stale revision, missing case checks, skipped accessibility lane or missing evidence that the owner saw the screenshots. Missing required human or owner evidence leaves the exit open.
- [ ] Run the synthetic lane, then the recorded lane if approved material is available, then the authorized live lane. Attach named browser results, check graph and handoff independently, and review the protected result with the owner.

**Container commands.** `docker run --rm fxm4-browser:dev node --test /tests/exit.test.mjs` and `sh scripts/test/m4-exit.sh synthetic prepare` in the future qualification environment. Use the remaining phases below for each lane attempted.

## What can be verified without the lab

| Inputs | Checks and remaining dependency |
|---|---|
| Deterministic generated cases and a disposable PostgreSQL/portal instance | Verify additive migration and upgrades, assertion lineage and three certainty states, domain collision repair and merge reversal, authorization and evidence access, revision replay and late or unknown event time, reconnect, queue ordering and notification suppression, durable handoff, keyboard actions, and graph/table/outline equivalence. |
| S6 synthetic 5,000-node data and a pinned browser | Verify the chosen Cytoscape.js adapter with the fartex label layer in both label states, verify no unlabelled drawn lines, zero displacement for existing nodes on add-only updates, input timing, bundle bytes, dark and light contrast, keyboard and screen-reader operation. Record S6 results in its decision and show screenshots to the owner for the UI gate. |
| Authorized recorded defender-side data with fixed checksums | Rehearse path and status scoring, evidence pivots, preservation of claimed times and collection gaps, replay at a historical revision and restart-safe handoff. Record fixture coverage and distinguish every result from the live acceptance run. |
| Owner-approved live lab run | Still required for the M4 exit. Independent ground truth must establish what occurred and what the portal case can justify. An analyst who did not watch the run must trace the live case path and state its status from the graph in the timed check. |

## M4 exit test

> An analyst who did not watch the run traces the attack path from the graph alone and states the case status in two minutes.

Use a reviewed installer build and a disposable qualification environment. For live, use only the authorized case and defender-side verification after the private S1 process supplies the approved isolation and run receipts. Record expected model spend as specified in the shared rules. Stop the live lane if scope or isolation is absent, stale or different from the approved case. The runner connects only to the authorized portal and does not operate the test stimulus.

1. **Prepare.** Before the exercise, approve the rubric, permitted graph controls and screenshot matrix. The facilitator records independent ground truth from the authorized exercise and commits the scoring rubric before exposing the case to the analyst. Pin the scored case and graph revision, record source and time gaps, and confirm the reference status uses justified findings. Protect the rubric and receipts from the analyst. For synthetic or recorded lanes supply the corresponding fixture receipt and digest instead of a live receipt.
2. **Check.** Exercise Tasks 4–9 in the case browser. Record the one-key whole-case view, existing-coordinate stability while new nodes arrive, every drawn line's relationship label while enabled, the off button and its accessible name, and evidence and reasoning navigation. Verify the queue remains visible from every view and stays quiet when no action is needed. Check clock uncertainty and replay, production timing through the API and ledger for DG-13 (100 ms local response, 1 second common queries and 2 seconds from commit to visible finding), palette and shortcut access, and table/outline parity. Record keyboard and screen-reader checks and the workspace screenshot matrix in both themes on the representative 13-inch and wall viewports. Show the screenshots to the owner and keep the review receipt with artifact digests.
3. **Time the graph-only check.** Use a fresh analyst who did not watch the run or receive a briefing. Open the case graph at the scored revision with relationship labels on. Keep it concealed until presenting the instruction to trace the path and state the case status. Reveal the graph and start a monotonic stopwatch together. Permit graph navigation, labels, the legend and the graph's own selection inspector. Limit the timed attempt to the graph workspace without separate evidence views, the table, the outline, handoff, external tools or facilitator prompts. Record the verbatim final response or its protected reference. Stop on delivery of both answers, or at the 120-second limit. Score both answers against the sealed rubric, allowing genuinely uncertain transition order and checking that required caveats remain visible in the answer. A partial trace or incomplete status leaves the live exit open.
4. **Check handoff separately.** In a fresh browser session after restart or a shift-change checkpoint, verify that one action opens changes since last look. Use an unbriefed analyst or an unseen case for the independent DG-8 status check. Require the correct status within 120 seconds against the applicable revision and record its result separately from the graph-only attempt.

Set `FXM4_NET` to the disposable test network, `FXM4_PORTAL_URL` to the authorized portal, `FXM4_INPUT` to a protected directory with `run.json` and `rubric.json`, and `FXM4_RESULTS` to a protected writable result directory. Set `FXM4_SESSION_FILE` to the authorized, short-lived test session file for the browser checks. The live `run.json` references the scoped S1 approval and isolation receipts and the independent exercise receipt. Task 10 creates the script represented by this runnable outline. Run `prepare` before exposing the graph and `check` for the automated browser gates. Run `finish` once the facilitator and owner records have been placed in the results directory.

~~~sh
#!/bin/sh
set -eu
lane=${1:?pass synthetic, recorded or live}
phase=${2:?pass prepare, check or finish}
case "$lane" in synthetic|recorded|live) ;; *) exit 2 ;; esac
case "$phase" in prepare|check|finish) ;; *) exit 2 ;; esac
: "${FXM4_NET:?}" "${FXM4_PORTAL_URL:?}" "${FXM4_INPUT:?}"
: "${FXM4_RESULTS:?}" "${FXM4_SESSION_FILE:?}"
docker run --rm --network "$FXM4_NET" \
  -e FXM4_PORTAL_URL \
  -v "$FXM4_INPUT:/input:ro" -v "$FXM4_RESULTS:/results" \
  -v "$FXM4_SESSION_FILE:/session:ro" fxm4-browser:dev \
  node /tests/exit.mjs "$lane" "$phase" /input /results /session
~~~

`prepare` validates lane, case, scope, revision, receipt and rubric and records their digests. `check` runs the integrated checks with the protected session and records their status and artifact references. `finish` verifies linkage to the prepared revision and combines `checks.json`, `graph-attempt.json`, `handoff-attempt.json` and `owner-review.json` in `exit.json`. Record the lane, opaque run and case references, revision, attempt times, elapsed milliseconds, permitted actions, path and status scores, omitted or disputed facts, relevant evidence/artifact references and each gate outcome. Record unavailable checks as open and return nonzero for failed or incomplete gates required by the selected lane. A successful synthetic or recorded lane still reports the live gate open. A passing M4 exit requires the valid live receipt, both correct graph answers within 120,000 ms, the remaining design checks, zero upstream-console visits for required analyst work and the owner's screenshot review.

For the authorized live lane, run these phases in order and complete the timed checks and owner review before `finish`.

~~~sh
sh scripts/test/m4-exit.sh live prepare
sh scripts/test/m4-exit.sh live check
# Save graph-attempt.json, handoff-attempt.json and owner-review.json.
sh scripts/test/m4-exit.sh live finish
~~~
