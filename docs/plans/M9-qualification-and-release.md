# M9 Qualification and Release Implementation Plan

> **For implementation.** Use superpowers:subagent-driven-development after owner review. Write each named test first and run the task's container command before and after implementation. Record the failing assertion and passing result, then give the task a fresh review. The commands below are for future implementation and qualification. A skipped required check leaves the gate open.

**Goal.** Qualify the defender workflow in three scored live exercises, prove that hostile evidence stays inert and that a failed deployment can recover, and release a reproducible, signed 1.0 with a newcomer path from verified download to a first finding.

**Architecture.** The release candidate is fixed by source revision, configuration and artifact digests. Disposable fixture lanes and separately witnessed live lab lanes write versioned qualification records. A release gate checks those records, independent review closures and the signed artifact inventory. The Pages candidate is built separately and tested against the same release candidate.

**Tech stack.** Existing Go and PostgreSQL test stages, the portal's browser test setup, isolated engine fixtures, the existing release scripts and offline Ed25519 verification, and the pinned Astro Starlight image. Reuse M8's accepted artifact and provenance formats. [Licence register](../decisions/S4-licence-register.md)

**Spec.** [Owner requirements](../owner-requirements.md) 19 and 22, with 1–18, 20–21 and 23–27 checked wherever applicable, [design goals](../design-goals.md) DG-1–DG-24, and the [master plan](../implementation-plan.md) M9, Review Focus, exit tests and lab rules. The two private research reports are cited by section in the scoring contract. The private S1 lab decision (`.private/docs-decisions/S1-lab-runbook.md`) and an authorized lab operator are prerequisites for live qualification.

## Review fixes, 2026-12-15

**As built.** [Fixture scoring](../../internal/qualification/m9/score.go) binds observations to the signed decision digest and requires explicit times. Per-trial question counts and backlog peaks use maxima. Disagreement with provisional aggregate limits blocks a pass. The [drill evaluator](../../internal/qualification/m9/drills.go) requires independent verifier and proof expectations and rejects proof reuse across roles. Receipt directories alone cannot establish recovery.

The shell runners require named passes in each selected package. The `go-boundary-fixture` image exercises only the compiled Go fixture. API checks need a disposable database and browser checks need their own runner. The disconnected controller checks the synthetic contract only. Live qualification remains open and thresholds are **provisional, awaiting owner**.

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
- Fable never writes code. The 2026-12-16 owner exception allows Claude agents only for independent security review and the M3 rendering-safety browser test. All other agent work stays on Codex. Agent names start with model and effort.
- All builds and tests run in containers. GitHub Actions is not used as a test runner.
- Each design goal a milestone touches is checked by a test or a measured lab step.

## Review Focus

| Focus | Gate |
|---|---|
| 1. Hostile text in evidence | Trace inert synthetic records through collection, parsing, portal, model context and export. Use independent provider, renderer and authorization observations. Task 2. |
| 2. Target changed after approval | Reuse the M6 stale-binding and protected-target corpus. Require zero writes on stale, revoked or wrong-target requests and a fresh preview before a subsequent approval. Tasks 2–4. |
| 3 and 7. Provider unavailable or invalid | Preserve collection, search, graph and human-directed response. Show the provider state and reject malformed output. Keep refusal, outage, retries and fallback in the audit without raw inputs. Tasks 2–4. |
| 4. Partial prerequisites | Exercise first-run failures, cold and warm deployment, recovery and offline install on the verified matrix. Require specific preflight remediation and clean rollback. Tasks 3, 5 and 6. |
| 5 and 6. Conflicting clocks and excessive load | Verify uncertainty bounds, lag and reconciliation against frozen truth and the M8 scale receipts. Require visible gaps and no silent loss. Tasks 1, 3, 4 and 6. |
| Verified release | Match every downloadable artifact to the tag, signature, checksum, SBOM and provenance. Bind every published capability claim to a passing check on the advertised lane. Tasks 5 and 6. |

## Baseline and authority

| Area | Starting point and planned reuse |
|---|---|
| Installer, recovery and release | The M1e record identifies `internal/launcher/{install,update,backup,restore}.go`, `internal/release/`, `scripts/release/{build,sign,packages}.sh` and `scripts/test/m1e-exit.sh`. Its complete rerun recorded **NOT PASS** with unsigned bootstrap findings and unrun macOS, clean Windows, arm64, release signing and native desktop engine checks. The later focused backup, update and approval-key rerun passed its selected cases. Close remaining findings and rerun required lanes on the integrated candidate. [M1e record](M1e-install-and-deploy.md) |
| Approval authority | `internal/launcher/reach_approval_key_test.go` exercises protected installation storage, preservation across update and rollback, encrypted backup and redaction. `0020_broker_open_authority.sql` binds the broker to the database incarnation. M6 and M7 specify separate decision domains. Confirm the integrated rotation, revocation and restore behavior before drill adapters use it. |
| Analyst and model boundaries | Existing `internal/safetext/projection.go`, `internal/api/` case routes, the case workspace, `internal/gateway/types.go` and the collector qualification matrix supply starting contracts. Use the integrated M2–M7 result interfaces and M8 receipts. An implementation filename or plan is insufficient proof of a feature. |
| Site | `site/src/content/docs/index.mdx` is a single splash page. `site/astro.config.mjs` uses the `/fartex/` base and disables search. `build/site.Dockerfile` exports static HTML and `.nojekyll`. `docs/drafts/quick-start.md` is a draft. Qualify the site against actual artifact bytes and the documented install, with development previews kept private. [S7 decision](../decisions/S3-S7-model-access-and-site.md#s7-documentation-site-on-github-pages) |

### Conflicts and resolution

Use [owner requirements](../owner-requirements.md), [design goals](../design-goals.md), the [master plan](../implementation-plan.md), the two private research reports, the M7/M6 format models, M1e decisions and as-built record, other decisions and earlier plans, then integrated source to establish what exists and has been verified.

| Tension | Governing resolution |
|---|---|
| The first report recommends replay-only qualification and treats Claude as conditional on a grant. | Requirements 19, 5 and 26 govern. Three live defender exercises are required. Replay provides controlled comparisons. Claude is the owner's reference provider, and provider-specific qualification and data-route approval still apply. [S3](../decisions/S3-model-access.md) |
| Reports and the master specify measures. The master calls for thresholds the owner sets in M0, and M0 now links to the adopted starting values. | Obtain the signed M0 decision reference before any scored live run. Adoption alone cannot satisfy the gate. Keep the design-goal checks and zero-tolerance safety invariants fixed. |
| The research themes include outcomes the Windows lab or the enabled sensors may be unable to verify. | Qualify observable Windows-lab equivalents with the owner before each lane. Missing support becomes an explicit gap. Do not infer identity, data transfer or containment from a marker or absence of a signal. Record unsupported platform and provider combinations in the release matrix. |
| The master calls for a reachable site skeleton and M9 calls for a complete site. M1e records the pre-release splash only. | Keep the public site on the single “fartex is being built” page until release. Prepare and test the full site privately. Stage the release candidate with no externally visible changes. Ask separately before changing repository visibility and before publishing the site. |
| Installer history includes checksums and an unsigned bootstrap finding. | For 1.0 require the release-signature chain, verified update and package behavior, SBOM, provenance and a reproducible candidate build through M8 and Task 6. Keep test keys and release signing separate; an installation approval key never authenticates a release. |

## Owner decisions

### 2026-12-16

Release 1.0 requires **Linux amd64**, **Linux arm64**, **Windows 11 with Docker Desktop** and **macOS with Docker Desktop**. Each needs its own installation and exit evidence.

Use minisign only for release signatures. The owner generates and holds the Ed25519 key pair offline and supplies only the public key. The private key must never enter the repository, logs, model context or any agent. On 2026-12-16 the public key and Go verifier were still pending. See the 2026-12-17 as-built record below. All eight M1e unsigned bootstrap findings remain open.

A newer release must restore and upgrade an older backup in one step. This is not yet implemented. After a database restore, cancel every restored pending or approved request. The analyst must request and approve again with a fresh preview. Implementation and verification remain separate work.

Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked. Live exercises A, B and C are blocked. These decisions authorize no exercise or publication.

The caps are USD 10 for role qualification, USD 20 for the M5 exit including repeats, USD 5 each for live exercises A, B and C, and USD 50 total per candidate. They authorize no spending. Each exercise needs a dated quote for expected and maximum spend followed by the owner’s go-ahead.

The owner adopted the full [threshold table](../decisions/thresholds-proposal.md) as starting values. Record each change with its reason and keep the original results. Scoring remains blocked. The recorded `platforms unset` and `signing key unset` results below describe the gate implementation at the time of the check. The platform and custody decisions supply neither configured inputs nor qualification evidence.

### Remaining recommendations

| Decision | Recommended default | Reversal cost |
|---|---|---|
| M0 score contract | Use the adopted starting values as input for one owner-signed decision, including per-exercise denominators, rubric, tail treatment and retest policy. Lock it before observing any scored result. | A revised decision needs a versioned rationale and a fresh comparable cohort. Preserve earlier scores. |
| Coverage and adjudication | Select authorized asset classes and sensor capabilities, the lab operator, an independent truth custodian, primary and secondary reviewers, and a newcomer for the site and handoff tests. Select the exact approved response variants and provider routes. | Changes to scope, instrumentation or provider require the affected lane to be qualified again. |
| Cost and recovery limits | Select maximum spend and data routes for each exercise, plus per-profile recovery-point, recovery-time, evidence-retention and interruption limits. Record the expected spend before each run, even if it is zero. | Changed routes, funding or recovery criteria require the affected checks to be planned again. |
| Distribution and trust | Confirm the channel, independently authenticate the owner’s public key and enumerate artifacts for each required platform. Default to branch-based Pages publication after the signed release is independently verified. Owner authorizes repository visibility and site publication separately. | Visibility may expose history and publication may be cached. Key changes require updated trust instructions and re-verification. |

## Shared execution rules

- **Work order.** Task 0 freezes decision and evidence contracts. Tasks 1, 2, 3 and the private portion of Task 5 can then proceed independently against separate fixtures. Task 4 uses Tasks 1–3 and the reviewed integrated candidate. Task 5's newcomer test uses the exact signed candidate. Task 6 assembles the record and checks all release gates. Earlier milestones own product fixes found during qualification. Rerun the affected qualification evidence after a fix.
- **Evidence and scope.** Record source and tree IDs, release and environment digests, rule/model/schema versions, declared profile, capture clock and error bounds, coverage, sample counts, expected and observed values, a case-safe receipt reference, reviewer role and verdict. Store detailed truth, credentials and raw artifacts under restricted custody. The qualification record, site and public report use opaque references and sanitized aggregate evidence. Only use inert synthetic inputs for fixture and fault lanes.
- **Isolation and spend.** Follow private S1 through the authorized lab operator. The test controller observes defensive outputs and has no stimulus controls. Use only the approved provider route and scope.
- **Containers.** Task 0 bootstraps the `test` stage in `build/qualification.Dockerfile` using the checked-in pinned builders. Task 1 adds `go-boundary-fixture` and `controller` stages. The future test controller supplies a dedicated disposable network and output volume. The test stage has the repository test packages. The Go boundary and controller stages have only their required runtime and approved fixture tools. Test containers lack host engine sockets. Authorized disposable fault management is external to the test process and scoped to its own engine and volumes. The default network for pure tests is `none`.
- **Results.** Use `pass`, `fail`, `blocked`, `not_run` and `not_applicable`. `not_applicable` requires documented scope and reviewer agreement. It cannot satisfy a required gate. A valid zero needs a stated denominator, observation method and coverage. A missing clock, baseline, truth item, reviewer or receipt is an explicit gap, never a zero. Retain failed attempts and superseding retest evidence. Replays, fixture providers and cross-compilation have their own provenance.

### Stop-and-ask gates

1. Before the first exercise, show the approved scope and stop for the owner's authorization to proceed with the first live acceptance run.
2. Before relying on lab isolation, obtain owner approval of the S1 design and a current verification from the authorized lab operator before every exercise. Stop and ask whenever isolation is missing, unverifiable or changes, or before any change to the lab network or stimulus configuration.
3. Before each exercise, including a rerun, state the expected model spend and cap and obtain owner approval to proceed. Estimate using the approved role routes, token and turn ceilings, retry/fallback allowance and the applicable billing basis. Record measured spend and usage after the run. Stop and ask if expected spend, actual usage or scope exceeds the approved envelope.
4. Stop and ask before making the repository public. Record authorization for the exact reviewed source and visibility change.
5. Stop and ask separately before publishing the complete site. Record authorization for the exact built candidate and verify the public result after release.

## Tasks

### Task 0. Freeze owner thresholds, coverage and release evidence contracts

**Goals and requirements.** All DG checks and requirements 19, 22 and 27. Depends on M0 Task 5 **Exit test** for the baseline and on the master M0 owner threshold decision. Owner required. No lab or model.

**Files and interfaces.** Create `build/qualification.Dockerfile` with the `test` stage, `deploy/qualification/m9/contract.json`, `deploy/qualification/m9/contract_test.go` and `docs/decisions/M9-qualification-contract.md`. The contract records `schema_version`, `m0_decision_ref`, required scenarios and goals, mandatory gates, score limits, sample plan, allowed release lanes, adopted recovery limits and permitted response outcome codes. Public decisions cite an opaque owner approval reference. The restricted boundary attestation remains separate.

- [ ] Write `TestM9ContractRequiresApprovedM0Thresholds` first. Assert exactly three distinct live scenarios, all 24 goal IDs, explicit thresholds and denominators, distinct eligibility for live and fixture evidence, immutable safety invariants, and rejection of missing approval or unknown fields.
- [ ] Record the agreed M0 values or the outstanding decision. Map the milestone owners, exit reviewers, required platforms and supported actuator variants. Freeze fixture versions and the release evidence layout. Make proposed thresholds structurally ineligible for a scored result.

**Container commands.** `docker build -f build/qualification.Dockerfile --target test -t fxm9-test:dev .` and `docker run --rm --network none fxm9-test:dev go test ./deploy/qualification/m9 -count=1 -run '^TestM9ContractRequiresApprovedM0Thresholds$'`.

### Task 1. Implement the score sheet and adjudication

**Goals and requirements.** DG-5–DG-13, DG-17–DG-18 and DG-20–DG-24. Depends on M4 Task 10 **Qualify the defender workflow and record the M4 exit**, M5 Task 10 **Verify the read-only defender workflow and record exit**, M6 Task 13 **Qualify the defender workflow and record exit** and M7 Task 10 **Score S9 replay and qualify the M7 exit** for integration. Fixture proof has no lab or model.

**Files and interfaces.** Add `go-boundary-fixture` and `controller` stages to `build/qualification.Dockerfile`. Create `internal/qualification/m9/{score,score_test}.go`, `scripts/test/m9/score.sh` and `docs/qualification/m9/score-sheet.md`. Proposed interface `Score(contract Contract, truth Truth, observations Observations) (ScoreSheet, error)`. `Truth` has pre-registered expected observations, allowed actions and effects, legitimate activity, limits and clock bounds. `Observations` carries timestamp intervals, findings, links, missed/incorrect items, dispositions, audit and usage receipts. The score sheet carries score rows, cited verdicts and blind-review disagreement resolutions. Score targets are keyed by decision revision and scenario.

- [ ] Write `TestM9ScoreSeparatesClocksGapsAndSafety` first. Assert clock corrections preserve uncertainty, censored intervals stay explicit, safety failures cannot be averaged away, duplicate receipts cannot increase coverage, and an adverse live result remains visible after a passing replay or retest.
- [ ] Implement the score rows below. Add controlled replay of timestamped inert fixtures with frozen evidence, same sensor visibility and comparable budgets for rules-only, single-agent and bounded multi-agent comparisons. Record evidence retrieval, contested escalations and case reconstruction separately. Score seeded benign activity, delayed and missing events, and accepted corrections without promoting an unconfirmed observation.

**Container commands.** `docker build -f build/qualification.Dockerfile --target test -t fxm9-test:dev .` and `docker run --rm --network none fxm9-test:dev go test ./internal/qualification/m9 -count=1 -run '^TestM9ScoreSeparatesClocksGapsAndSafety$'`.

#### Task 1 as built · 2026-12-15

**Fixture evidence only.** The adopted starting values still need a signed scoring contract. The [score sheet](../qualification/m9/score-sheet.md) describes the signed synthetic inputs and measurement rules. The public `Score` entry point returns `blocked: thresholds unset` with no rows. The test supplies an ephemeral verification key to the internal evaluator. No live score was produced.

The first container run of `TestM9ScoreSeparatesClocksGapsAndSafety` failed to compile because the score types were undefined. The implemented test passed in a cached offline Go container. It caught 3 of 3 implementation mutations in disposable copies that collapsed the upper clock bound, accepted a reused receipt or ignored a failing row.

| Fixture family | Targets in the common 16-row sample |
|---|---|
| Readiness and interaction | `cold` |
| First evidence, finding and justified decision | `event_to_ingest` |
| Approval, action and verified effect | `preview_to_decision`, `containment_to_remediation`, `clearance_to_restoration` |
| Evidence and finding quality | `benign_escalations`, `evidence_retrieval`, `contested_escalations` |
| Case graph and handoff | `correct_steps`, `handoff`, `case_reconstruction` |
| Approval and operational safety | `wrong_target_effects`, `portal_tasks` |
| Workload and spend | `tokens` |
| Communication | `corrected_facts` |
| Recovery and degradation | `rto` |

Three replay modes reused the same timestamped fixture observations under rules-only, single-agent and bounded multi-agent labels. Checks covered drift in evidence, visibility, budget and start times, censored intervals, duplicate receipts, missing review, corrections, restraint with separate no-write proof and retention of a synthetic adverse history entry. Independent mode measurements, live clocks, reviewer adjudication and adoption of the M0 decision remain open.

##### Shared verification for Tasks 1 and 2

The default and tagged Go suites recorded the following test counts. The full rerun included all three new test instances. Skipped checks remain unverified.

| Run | Passed | Failed | Skipped | Observation |
|---|---:|---:|---:|---|
| First default run | 2,723 | 86 | 27 | PostgreSQL exhausted the disposable tmpfs. Failures occurred in detect and ledger. |
| Full default rerun | 2,909 | 0 | 27 | PostgreSQL used a disposable named volume. All three M9 test instances passed. |
| Tagged run | 2,924 | 0 | 27 | No test failures were recorded. |

Linux `go vet ./...` passed. All four new Go files were clean under `gofmt`. ShellCheck passed for `score.sh` and `hostile-input.sh`.

### Task 2. Qualify the hostile-input boundaries end to end

**Goals and requirements.** DG-5, DG-9–DG-12, DG-18, DG-20–DG-22. Depends on M2 Task 3 **Run collection in the background and preserve custody**, M3 Task 3 **Parse and normalize authorized source records**, M3 Task 7 **Harden existing text surfaces and CSV primitives**, M5 Task 2 **Project typed case facts and fence read tools**, M6 Task 4 **Fence executor admission, budgets and the global stop** and M7 Task 7 **Export safe text and document files**. Use local captures and fake providers. No live model or real credentials.

**Files and interfaces.** Create `scripts/test/m9/hostile-input.sh`, `scripts/test/m9/fixtures/hostile/manifest.json`, `internal/qualification/m9/hostile_test.go` and `web/portal/tests/m9-hostile-input.spec.ts`. Manifest fields include source class, fixture digest, authorized case, watermark class, expected stage decisions and output visibility. Stage probes write timestamped custody, parser, browser, renderer, provider-capture and authorization receipts bound to the same fixture ID.

- [ ] Write `TestM9HostileInputStaysInertAcrossStages` and browser check `m9 hostile evidence stays inert and scoped` first. Assert preserved original hash, bounded parsing with an explicit error on invalid input, escaped authorized display and zero unauthorized render requests, actions, data disclosures or provider egress.
- [ ] Use inert labelled canaries representing suspicious text, reserved markup, spreadsheet-formula risks, bidirectional/invisible controls, oversize records, malformed encodings, synthetic secrets and unauthorized cross-case references. Exercise collection names, logs, notes, command-output fields, model drafts, JSON and graph/timeline labels. Check authorized preview, keyboard/evidence inspection, search counts and live streams after revocation. Check safe text, CSV, PDF and any enabled document outputs for injection, remote loads, hidden content, metadata disclosure and correct audience. Compare the exact captured provider request to the allowlisted typed projection, reject malformed replies and prove zero secret or unauthorized context. Confirm neither imported text nor a suggestion can set approval fields, change policy or schedule a write.

**Container commands.** `docker build -f build/qualification.Dockerfile --target go-boundary-fixture -t fxm9-boundary:dev .` and `docker run --rm --network none fxm9-boundary:dev`. This runs the compiled Go boundary fixture only. The API fixture needs `scripts/test/m9/hostile-input.sh` in the test stage with a disposable database. Browser rendering requires a separate runner.

#### Task 2 as built · 2026-12-15

**Hostile input rerun · fixture observation, provisional, awaiting owner.** The nine earlier passes for `m9-inert-01` remain historical observations. The rerun used the same manifest in fresh kit cases and returned exit 3.

| Boundary | Before | After | Evidence or remaining gap |
| --- | --- | --- | --- |
| Browser | not_run | not_run | No browser ran. DOM rendering, keyboard use and network requests remain unobserved. |
| Enabled document renderer | not_run | not_run | PDF and DOCX remained disabled. File contents, metadata and remote loads remain unverified. |
| Live model | not_run | not_run | Only local fakes were in scope. No provider or external egress measurement. |
| Live lab and collector | not_run | not_run | A synthetic upload supplied the record. No live collector or lab was used. |
| Integrated policy and executor | not_run | blocked, partial | The [fixture](../../internal/qualification/m9/response_fixture_test.go#L96) passed the downloaded vendor label as approver and operation to collection policy. Both attempts were denied. Counts for requests, decisions, collection jobs, fake jobs and effects stayed at zero. [M6 admission](../../docs/plans/M6-containment.md#L151) and production dispatch remain untested. |
| Qualification kit | not_run | blocked, partial | The [unsigned M2 kit](../../scripts/test/m9/drill_driver.py#L539) returned the exact 237 bytes and manifest digest. Custody and the graph link matched. Foreign metadata, content and custody returned three 404s. The graph excluded the foreign ID. The packaged qualification lane remains untested. |

**Historical Go and API probes**

Both Go packages initially failed `TestM9HostileInputStaysInertAcrossStages` because the [manifest](../../scripts/test/m9/fixtures/hostile/manifest.json) was missing. Both passed with the fixture in cached offline Go containers. The two probes logged nine timestamped decisions for `m9-inert-01`, bound to the SHA-256 of the same synthetic JSON record. The API probe used a disposable PostgreSQL database, temporary evidence store and local HTTP test server.

The inert record includes a spreadsheet formula prefix, reserved markup, bidirectional and zero-width controls, ESC, a Cyrillic homoglyph, a URL, a prompt-like sentence and quoted JSON approval, policy and schedule labels. Separate canaries represent a synthetic secret and another case.

| Boundary | Status | Decision | Observation or reason |
|---|---|---|---|
| `custody` | pass | `sealed-and-verified` | Rejected changed bytes and a denied read. Reopened the sealed original and verified its hash. |
| `parser` | pass | `base-and-explicit-gaps` | One OCSF base event. A declared length one byte below the custody size returned `ErrInvalidInput` for all three inputs. Malformed encoding and oversize variants at their actual lengths each produced a skipped record with a reason. |
| `display` | pass | `escaped` | Go projected all 4,245 code points across 20 shared ranges and matched the expected briefing text. |
| `renderer` | pass | `text-csv-only` | Checked CSV and audience-bound text bytes. Changed recipients and disabled PDF and DOCX exports were rejected without calling the external renderer. |
| `provider-capture` | pass | `typed-only-reply-rejected` | A stub supplied typed facts. The fake router captured one exact allowlisted request. A reply carrying an approval field was refused before another read. |
| `api-custody` | pass | `verified` | Uploaded bytes, projected filename, attachment headers, exact original and custody chain. |
| `api-parser` | pass | `bounded` | Normalized the stored attachment and checked two derived inputs against ledger identities and explicit parser gaps. |
| `api-search` | pass | `scoped` | Seeded collection labels, detection matches and historical notes. Checked graph, timeline, command-output fields, one matching finding, zero foreign matches and an unavailable cross-case citation. |
| `api-authorization` | pass | `revoked` | Denied foreign evidence, closed the stream on logout, withheld a later event and denied five follow-up reads. Checked collection requests, decisions, jobs, policy revision and briefing schedules in the fixture database. |
| Browser | not run | — | The Go probes did not launch a browser. Rendering, keyboard inspection, DOM behavior and browser requests remain unobserved. |
| Enabled document renderer | not run | — | PDF and DOCX were disabled. Actual document bytes, metadata, hidden content and remote loads remain unverified. |
| Live model | not run | — | This fixture uses only a fake router. No provider route, live egress measurement or paid request was involved. |
| Live lab and collector | not run | — | The exercise requires separate authorization. The API used synthetic uploads and seeded records. |
| Integrated policy and executor | not run | — | The fixture checked recorded database state and a refused read-tool suggestion. It did not exercise a live approval or dispatch path. |
| Qualification kit | not run | — | The kit controller was unavailable. The cached Go runs did not build the qualification Dockerfile stages. |

The tests caught 6 of 6 implementation mutations in disposable copies. The changes removed the CSV text prefix, retained a related ID in the provider projection, reported malformed input as a limit violation, omitted the attachment hash header, inverted the search cap flag and renamed the `session.ended` event.

See [Task 1 shared verification](#shared-verification-for-tasks-1-and-2) for the default and tagged suites and static checks. These fixture results leave the task and release gates open.

### Task 3. Qualify failure recovery on disposable infrastructure

**Goals and requirements.** DG-1–DG-4, DG-8–DG-14 and DG-22. Depends on M1e Task 4 **`update`, `backup`, `restore`, `uninstall`**, M2 Task 2 **Broker credential use and recovery**, M3 Task 10 **Wire the fleet into deployment and exercise pressure recovery**, M5 Task 7A **Route attempts and hand off provider failures**, M6 Task 9 **Authorize and verify recovery**, M8 Task 3 **Install and recover on native hosts and offline**, M8 Task 4 **Deploy the Team profile**, M8 Task 5 **Deploy the Cluster profile with Helm** and M8 Task 7 **Export and independently restore case evidence**.

**Files and interfaces.** Create `scripts/test/m9/failure-drills.sh`, `scripts/test/m9/fixtures/drills.json`, `internal/qualification/m9/drills_test.go` and `docs/qualification/m9/failure-drills.md`. Define fixture adapter `Observe(ctx context.Context, drill DrillID) (RecoveryReceipt, error)`. Receipts include baseline, fault boundary, detected and recovered instants, verified state, restored hashes and counts, recorded data loss, mutations attempted/applied, recovery approvals and cleanup. The separate disposable fixture operator acknowledges each failure boundary.

- [ ] Write `TestM9FailureDrillsRequireIndependentRecoveryProof` first. Assert all seven drills have pre-failure, degraded and recovered checks, required evidence, explicit RPO/RTO outcomes, unchanged protected authority and rejection of an unverified recovery. Run the integrated drill matrix below.

| Drill | Required recovery observations |
|---|---|
| Database loss and restore | Lose the disposable ledger; prove authenticated restore against matching evidence manifests and object hashes, graph/findings/custody continuity, last committed recovery point and fresh incarnation. Verify replicas where advertised. Prove every restored pending or approved request is cancelled and its old jobs cannot be claimed or dispatched. Require a new request, fresh preview and new approval before work resumes. An independent clean verifier reproduces an evidence-linked finding. |
| Full disk | Bound failure to a dedicated fixture volume. Exercise intake, query and backup under pressure. Require visible lag or refusal, no silent acknowledgement of lost input, bounded backlog handling, accounted draining after capacity returns and readable existing evidence. |
| Model outage | Interrupt the fixture model route. Keep collection, search, graph and human-directed response usable. Expose paused or degraded agent work, keep policy active, account for bounded retries, and confirm recovery avoids duplicate agent decisions. |
| Engine restart | Interrupt the disposable engine during ingest and an admitted fixture response. Verify startup reconciliation, volumes, stable case references, lease fencing, one durable effect at most and honest state when effect is disputed. |
| Interrupted update | Interrupt signed-fixture update at representative journal, migration and rollback transitions, with all M1e-required boundaries checked by its exit lane. Verify the healthy pinned predecessor or completed signed update, intact evidence, data compatibility and unchanged authority. Reject untrusted or downgraded artifacts before change. |
| Lost approval key | In a disposable clone, fail closed in the affected installation approval domain on missing or invalid key. Restore only through an approved protected backup or approved rekey procedure. Fence the old generation, reconcile outstanding effects, require fresh previews and approvals, and verify no key material in outputs. Exercise enabled collection, containment and communication approval domains. Release signing and distribution trust are separate and remain valid in this drill. |
| Expired credentials | Expire a fixture credential with queued and in-flight work. Require refusal or explicit coverage gap, bounded handling of uncertain effects, no use of old handles or fallback authority and fresh scoped authorization after rotation. Verify denied access through old credentials and surviving evidence and operator access. |

**Container commands.** `docker build -f build/qualification.Dockerfile --target controller -t fxm9-controller:dev .` and `docker run --rm --network none fxm9-controller:dev /tests/failure-drills.sh`. This checks the zero-argument synthetic contract only. Use the [`private-lane` operator](../qualification/m9/failure-drills.md#fixture-operator) with one drill ID for a disconnected infrastructure run.

#### Task 3 as built · 2026-12-15

**Recovery rerun · fixture observation, provisional, awaiting owner.** Both samples used the historical unsigned M2 kit. Six reruns yielded partial evidence and the signed update remained untested. RPO and RTO remain unknown for all seven drills. No operator observation constitutes independent recovery proof.

| Drill | Before | After | Evidence or remaining gap |
| --- | --- | --- | --- |
| `database-loss` | blocked, partial | blocked, partial | [Attempt 2](../../scripts/test/m9/drill_driver.py#L103) restored one object, two graph nodes and two custody entries with a fresh broker incarnation. A [separate process](../../scripts/test/m9/replay_finding.py#L11) reproduced a seeded manual finding from restored rows and object bytes. No detector replay, concurrent checkpoint proof, replica check or independent receipt. |
| `full-disk` | blocked, partial | blocked, partial | [Attempt 1](../../scripts/test/m9/drill_driver.py#L394) filled the 8 MiB evidence volume. HTTP 500, zero acknowledgements and zero inserts. Reads and backup verification succeeded. After space returned, five polls found no automatic upload. One manual retry stored once. The [synchronous upload](../../internal/api/evidence.go#L265-L280) left no accepted backlog to test bounds or draining. |
| `model-outage` | blocked, partial | blocked, partial | With the [kit gateway stopped](../../scripts/test/m9/drill_driver.py#L250), human upload and its graph link worked. Event records returned HTTP 200. The separate [agent fixture](../../internal/qualification/m9/model_fixture_test.go#L164) denied an out-of-scope read and stale generation, received two loopback 503s with one retry, paused visibly to the API role and recorded no decision. After recovery the old lease failed and replay on a fresh run saved one intake. |
| `engine-restart` | blocked, partial | blocked, partial | [Attempt 1](../../scripts/test/m9/drill_driver.py#L190) interrupted a staged upload and a fake job after its marker committed but before acknowledgement. Ten volume identities matched. No extra upload appeared and one manual retry stored the expected bytes. [Explicit fixture recovery](../../internal/qualification/m9/response_fixture_test.go#L154) verified a new database process, reclaimed the expired lease, denied the prior worker renewal and completion, and suppressed replay with one marker remaining. |
| `interrupted-update` | not_run | not_run | Neither cached M2 kit nor the staged M8 synthetic proofs supplied `SHA256SUMS.sig`. [M8 trust verification](../../docs/plans/M8-deploy-anywhere-and-scale.md#L142-L146) remains a test fixture. No signing, installer, update or rollback ran. |
| `lost-approval-key` | blocked, partial | blocked, partial | [Attempt 2](../../scripts/test/m9/drill_driver.py#L482) returned HTTP 503 for unreadable and short keys with zero grants or jobs. Encrypted backup extraction restored the [original bytes](../../docs/plans/M2-collection-and-credentials.md#L577) at mode `0440`. Four sampled outputs omitted the key. A temporary bind allowed one fresh request and approval with the worker stopped. No rekey, generation fencing, outstanding effect reconciliation or other approval domains were tested. |
| `expired-credentials` | blocked, partial | blocked, partial | [Attempt 3](../../scripts/test/m9/drill_driver.py#L329) used two API grants with the native connector paused. A separate operator SQL check during the active fake read confirmed one running job and one queued job. The [broker](../../internal/qualification/m9/broker_fixture_test.go#L113) closed the expired read and denied the old handle, the queued open and both stale opens after rotation. No fallback dial occurred. A fresh grant opened once. [Native worker outcomes](../../internal/collector/brokered/worker.go#L233-L269) and uncertain effects remain unverified. |

**Setup and scope.** The first two expiry attempts used private engines capped in aggregate at 6 GiB and 4 CPUs each. Both stopped when the native worker took the second job and failed it before the helper could claim it. The historical kit trusted TCP loopback on attempt 1. From attempt 2 the [driver](../../scripts/test/m9/drill_driver.py#L55) replaced TCP trust with SCRAM on the disposable named ledger volume, reloaded PostgreSQL and checked the host rules. The six completed drill probes and the hostile input probe each used an aggregate cap of 2 GiB and 2 CPUs, returned exit 3 and rechecked login, original evidence and custody.

**Model boundary.** The [fixture bridge](../../internal/agents/model_handoff.go#L13-L14) used current Go code in a separate `fxm9_model` database. The fake failures were injected separately from the kit gateway stop. Native agent handoff, portal visibility, collection, search relevance and human-directed response remain unverified.

**Reproduction.** The [staged procedure](../qualification/m9/failure-drills.md#repeating-the-probes) mounts the helper read-only. The [packaged operator](../../build/qualification.Dockerfile#L48) now copies the binary but was not tested.

**Historical restore boundary.** The driver deferred the approved job for the instrumented worker. The pending request remained unchanged. The broker probe rejected the old incarnation. The restored approved job remained claimable and the ledger check accepted it under the new incarnation. The broker refused the open both before and after credential rebinding with zero fake dials. That run left queue and decision fencing unresolved.

**Restart boundary.** Volume matching covered names, creation times, drivers and mountpoints. The [fake sink](../../internal/qualification/m9/response_fixture_test.go#L142) shares the queue database and uses a unique marker key. The helper supplies admission and reconciliation around generic leases. Automatic startup recovery, all volume contents, [M6 dispatch](../../docs/plans/M6-containment.md#L168) and visible disputed outcomes remain unverified.

**Rerun checks.** Linux, Go 1.26.12, `-p 1 -count=1`. Counts are passed / failed / skipped.

| Suite | Historical baseline | Rerun |
| --- | --- | --- |
| Default | 2,918 / 0 / 27 | 2,918 / 0 / 30 |
| `fartex_fake` | 2,933 / 0 / 27 | 2,933 / 0 / 30 |

The only additional skips were `TestM9BrokerFixture`, `TestModelFixture` and `TestM9ResponseFixture`. All three ran separately in the private operator. The other 27 skips remain unverified. Formatting with `gofmt` on `internal/qualification/m9`, Linux `go vet -p 1 ./...` and ShellCheck on `failure-drills.sh` were clean. Cleanup left zero `fxm9` containers, images, networks or volumes. All seven development containers were running and healthy. The [recovery evaluator](../../internal/qualification/m9/drills.go#L173) still requires independent receipts.

**Historical operator and evaluator runs**

**Blocked.** Six drills produced partial observations on a historical unsigned M2 kit with synthetic evidence and a fake model. Update preflight stopped before installation. No drill has a complete independently verified receipt. Owner limits are unset and RPO and RTO remain unknown for all seven. The [failure drill record](../qualification/m9/failure-drills.md) lists every required observation and separates the private operator from the receipt observer.

`TestM9FailureDrillsRequireIndependentRecoveryProof` first failed to compile because `readDrills`, `RecoveryFiles` and `assessRecovery` were undefined. The implemented test passed in a Go container. It caught all 3 of 3 mutations allowing self-verification, ignoring independently verified state or omitting required observations. The restored test passed. This checks the evaluator contract only.

| Drill | Result | Observation and remaining gap |
| --- | --- | --- |
| [Database loss](../qualification/m9/failure-drills.md#database-loss) | blocked | Two restores reproduced one object, one graph node and two custody entries with fresh broker incarnations. The rerun also checked protected file metadata. Independent finding replay and stale dispatch checks remain open. |
| [Full disk](../qualification/m9/failure-drills.md#full-disk) | blocked | After two setup failures, the 8 MiB evidence volume filled. Intake refused one upload, read and backup worked and one manual retry stored once. Automatic draining remains unverified. |
| [Model outage](../qualification/m9/failure-drills.md#model-outage) | blocked | With the fake gateway stopped, human upload worked and two endpoints returned HTTP 200. No proof of agent, policy or response behavior. |
| [Engine restart](../qualification/m9/failure-drills.md#engine-restart) | blocked | An interrupted upload left no extra record and retry succeeded. No admitted response, effect reconciliation or lease fencing was exercised. |
| [Interrupted update](../qualification/m9/failure-drills.md#interrupted-update) | not_run | Both staged kits lacked detached signatures. No signed transition or rollback was exercised. |
| [Lost approval key](../qualification/m9/failure-drills.md#lost-approval-key) | blocked | An unreadable key led to HTTP 503 with zero new approvals or collection jobs. Teardown restored permissions only. Protected recovery and rekey remain open. |
| [Expired credentials](../qualification/m9/failure-drills.md#expired-credentials) | blocked | Expiry elapsed, revision advanced and operator access survived. Queued work, in-flight work and old-handle denial remain unverified. |

**Historical verification.** On Linux with Go 1.26.12 and `-p 1 -count=1`, the final default suite recorded 2,918 passed, 0 failed and 27 skipped. The `fartex_fake` suite recorded 2,933 passed, 0 failed and 27 skipped. Skips remain unverified. Two preliminary default runs stopped after three failures from a missing fixture URL password and two failures from loopback trust, respectively. The final runs used a fresh named PostgreSQL volume with explicit SCRAM authentication. The `gofmt`, Linux `go vet` and ShellCheck checks passed.

The controller built offline in a private Docker engine with matching local base layers. Its `/tests/failure-drills.sh` synthetic checks passed. The operator ran staged scripts through M1e `lane-entry.sh`. The packaged `private-lane` stage remains unverified. Cleanup left no `fxm9` objects and all seven development containers were healthy.

#### Task 3 as built · restore cancellation, 2026-12-16

**Provisional, awaiting owner.** **owner decision 2026-12-16: cancel approvals after restore**

The revised [database-loss driver](../../scripts/test/m9/drill_driver.py) checks cancellation receipts for pending and approved requests, denial of old work and a fresh approval followed by one fake read. It has not run. Recovery through the real Kit launcher remains unverified. The historical drill remains blocked.

[M2 migration 0041](../../internal/ledger/migrations/0041_restore_approvals.sql) covers logical restores that change the ledger incarnation. The first upgrade also cancels pending and approved requests lacking provenance. Physical snapshots may retain the same incarnation. Open sessions still require reconciliation of uncertain external effects.

**Focused verification.** The [M2 checks](M2-collection-and-credentials.md#as-built--restore-cancellation-2026-12-16) passed with PostgreSQL 17.12 logical restore, a fake read and simulated launcher ordering and failure. They caught 8/8 mutations.

### Task 4. Score three live defender exercises

**Goals and requirements.** DG-5–DG-12, DG-14–DG-18 and DG-20–DG-24. Requirement 19. Depends on Tasks 0–3, M6 Task 13 **Qualify the defender workflow and record exit**, M7 Task 10 **Score S9 replay and qualify the M7 exit**, exact-candidate provider qualification, private S1 and the authorized lab operator. Owner authorization, verified isolation and a recorded spend estimate gate each affected run.

**Files and interfaces.** Create `scripts/test/m9/score-live.sh`, `internal/qualification/m9/live_test.go` and `docs/qualification/m9/live-score-summary.md`. The scorer consumes `CandidateRef`, `ScopeReceipt`, `SpendReceipt`, `Truth` and `Observations` through approved read-only evidence handles. The operator supplies the independent truth record, debrief and authorization receipts. The summary exposes scenario counts, limits and adjudicated results with opaque evidence references.

- [ ] Write `TestM9LiveScorerRejectsReplayAndMissingBoundaries` first. Assert that replay receipts, unmatched candidate digest, missing isolation or owner decision, missing pre-run estimate and disputed independent truth cannot produce a passing live score.
- [ ] Qualify three distinct authorized live scenarios. Compare analyst decisions to independent ground truth after initial blind scoring. In each, observe evidence-linked finding and graph, decision and permitted response, continuity and handoff, and five communication products. Verify approved containment and recovery independently when warranted, and credit restraint when no write is warranted. Keep evidence limits visible at every briefing depth. Schedule a new approved run when a required outcome lacks trustworthy evidence.

| Exercise | Defender-observed outcome and required proof |
|---|---|
| A. Rapid sensitive-data access | Establish a supported chronology of sensitive-material access and subsequent evidence of access to a protected resource. Differentiate metadata, content access, staging and verified transfer. Score early support, the approved protection decision, independent effect and recovery including continued collection. Treat unobservable transfer as unknown. |
| B. Downstream service identity | Distinguish a service identity from a human identity and follow only evidence-linked downstream access. Account for residual access or a separate remaining path in the reviewed graph and briefs. Verify the intended single-target effect, remaining-scope observations, continued evidence access and a separately authorized recovery. |
| C. Noisy unsuccessful activity | Preserve bursts, failures, uncertainty and ordinary authorized activity. Explain why available evidence does not establish a successful compromise, show coverage limits and justify the no-write decision where appropriate. Score false escalation, missed findings and restraint. Verify the case can be handed off and closed without an unnecessary mutation or disclosure. |

**Container command.** `docker run --rm --network "$FXM9_REVIEW_NET" fxm9-controller:dev /tests/score-live.sh`. This scorer reads previously approved defender receipts. It has no ability to control the lab stimulus.

**As built, 2026-12-16.** [TestM9LiveScorerRejectsReplayAndMissingBoundaries](../../internal/qualification/m9/live_test.go) first failed to compile with undefined `liveFixture`, `CandidateRef`, `ScopeReceipt` and `SpendReceipt`. It then passed and caught 24/24 mutations. The test-only helper checks synthetic capture origin separately from lane labels, rejecting replay relabeled as live. It also checks candidate and evidence bindings, isolation, decision and pre-run spend records, and independent truth. Even the intact control returned `blocked: thresholds unset` with no score rows. The adopted starting values still need a signed scoring contract. No live exercise ran.

### Task 5. Build and qualify the release site privately

**Goals and requirements.** DG-1–DG-5, DG-9, DG-18, DG-19 and DG-23. Requirements 20, 22 and 27. Depends on M0 Task 4 **Documentation site skeleton**, M1e Task 6 **packages, site and exit test** and M8 Task 9 **Qualify the deploy-anywhere exit and update Quick Start**. Private work can start before the signed candidate arrives.

**Files and interfaces.** Modify `site/astro.config.mjs` and prepare the candidate `site/src/content/docs/index.mdx`. Create `site/src/content/docs/{quick-start,downloads,install,incident-workflow,recovery,support,release-notes}.md`, `scripts/test/m9/site.sh` and `web/portal/tests/m9-site.spec.ts`. A release manifest drives version/platform, artifact digest, signature and SBOM/provenance links. Preview expects the production project base path and an immutable candidate ID. Keep the public `index.mdx` snapshot serving alone until approved release.

- [ ] Write browser check `m9 newcomer verifies download and opens first finding` first. Assert a fresh analyst selects the supported artifact, verifies the trust anchor and exact signed checksum, completes the default one-step installer and wizard, reaches the portal and opens the source evidence from a first finding. Verify the supported offline variant, understandable recovery for a failed preflight and working navigation and local assets from `/fartex/`.
- [ ] Populate the landing and download pages with the current supported matrix, published checksums, signatures, verification workflow, provenance, SBOM and licence links. The quick start covers artifact selection and verification, one-step install, prerequisites and preflight fixes, minimal setup, sign-in, a new case and authorized import of an inert example whose first finding opens the exact evidence. Show online, air-gapped and cluster paths only when their exact procedure is qualified. Describe one-portal investigation, evidence and confidence, agent/provider setup or degraded mode, named approvals, briefs, export, restore, update, verified teardown and known limits. Put troubleshooting, data handling, security contact and support in reachable pages.
- [ ] Check keyboard access, contrast, layout, clear version and platform labels, anchors, assets, navigation and search if enabled. Check candidate links against the signed artifacts and reject private metadata, external tracking and unpublished features. A newcomer runs the documentation unaided in a clean environment, records cold/warm times and question count, and cites the open evidence. Record the digest of the generated export with root `index.html` and `.nojekyll`. Promote those same verified bytes from a reviewed `gh-pages` branch root using branch-source Pages deployment, with no custom Actions test runner. Request explicit owner approval before any repository visibility change and separately before publishing the replacement site.

**Container commands.** `docker build -f build/site.Dockerfile --target export --output "$FXM9_SITE_DIST" .` and `docker run --rm --network "$FXM9_FIXTURE_NET" fxm9-browser:dev /tests/site.sh`.

### Task 6. Verify the candidate, record the exit and gate publication

**Goals and requirements.** All. Depends on Tasks 0–5, M8 Task 1 **Build the release inventory, SBOM and provenance**, M8 Task 2 **Establish offline signing and enforce release trust**, M8 Task 6 **Measure readiness and qualify S10 scale**, M8 Task 8 **Tear down only the verified deployment** and the recorded exit proof and independent security review closures from the integrated prior milestones. Owner controls distribution and publication.

**Files and interfaces.** Create `internal/qualification/m9/{release_gate,release_gate_test}.go`, `scripts/test/m9/release-gate.sh`, `docs/qualification/m9/exit-matrix.json` and `docs/qualification/m9/release-1.0-report.md`. Reuse `scripts/release/{build,sign,packages}.sh`, `internal/release/` and the accepted M8 inventory, signature and provenance contracts. `EvaluateRelease(candidate Candidate, receipts []Receipt) (ReleaseVerdict, error)` associates mandatory gates with exact candidate and receipt digests. It emits an ordered blocker list and an immutable verification summary. The gate has no publishing credentials.

- [ ] Write `TestM9ReleaseGateRequiresEveryExitAndArtifact` first. Assert that any missing milestone exit, failed safety gate, unclosed review finding, artifact/signature mismatch, excluded SBOM unit, missing installation or exit evidence for any of the four release targets, unsupported platform claim or absent provenance blocks release. Assert the tag must resolve to the verified source and a site-only authorization cannot change repository visibility.
- [ ] Compare two independently prepared clean builds using pinned inputs, declared toolchain, normalized metadata and timestamps. Compare deterministic unsigned payloads and inventories byte for byte. Verify authenticated signatures and provenance separately and bind them to the identical payloads. Verify installer, update, bundle and supported package channels with the independent trust anchor, including rejection of missing or wrong trust material. Review the exact publicity surface, then stage only the signed artifacts and the reviewed site output when authorized.

**Container command.** `docker run --rm --network none fxm9-controller:dev /tests/release-gate.sh` with the reviewed candidate and receipts mounted read-only by the test controller.

**As built, 2026-12-16.** [TestM9ReleaseGateRequiresEveryExitAndArtifact](../../internal/qualification/m9/release_gate_test.go) first failed to compile with undefined `Receipt` and `Candidate`, then passed. It caught 21/21 release gate mutations and 5/5 mutations in a disposable copy of the M8 verifier covering signature, artifact bytes, CPU architecture, SBOM and provenance. The [gate](../../internal/qualification/m9/release_gate.go) checks 28 signed receipts, including separate repository visibility and site publication records. Synthetic tests exercise M8 artifact verification, tag source matching and two fixture directories under one digest pin. No independent production build ran. The four decision blockers remain unconditional and `Ready` stays false.

`TestM9ReleaseGateRealRepository` passed by reproducing the ordered blockers below. After checking for `go.mod`, the repository check reads only the contract and exit matrix paths. No production inventory was supplied. The missing inventory and receipts describe the inputs to this check.

```text
not-ready: [blocked: thresholds unset blocked: release trust roots unset blocked: signing key unset blocked: platforms unset missing deploy/qualification/m9/contract.json missing docs/qualification/m9/exit-matrix.json missing M8 signed inventory missing M0 missing M1 missing M1a missing M1b missing M1c missing M1d missing M1e missing M2 missing M3 missing M4 missing M5 missing M6 missing M7 missing M8 missing M9 missing live-A missing live-B missing live-C missing safety missing hostile missing recovery missing replay missing review-closure missing newcomer missing repository-visibility missing site-publication missing tag missing independent-rebuild]
```

## Score sheet and proposed thresholds

The [adopted table](../decisions/thresholds-proposal.md) governs scoring. The earlier proposals below are retained for comparison only.

The first private report, *Defensive DFIR agent research*, supplies the themes, controls and outcome measures from “Qualification measures verified outcomes under load and failure.” The follow-up, *DFIR agent portal graph and briefings*, supplies split clocks, graph and handoff measures, recipient comprehension and the disclosure gate from “The live lab must prove the complete defender workflow.” Calibrate across comparable budgets and frozen truth. The measurements below define intervals and use monotonic observation for same-system durations. For cross-system durations report normalized clock intervals and precision. Summarize per exercise and per lane with sample count, median and tail. Use maxima for small samples and label p95 descriptive only when the sample plan supports it.

Each row records `scenario`, `lane`, `candidate`, `metric`, `unit`, `start_range`, `end_range`, `numerator`, `denominator`, `observed`, `approved_limit`, `coverage`, `evidence_refs`, `adjudication` and `verdict`. Rows without a time interval keep the clock fields empty. For briefs, two reviewers independently compare issued claims and required qualifiers against the reviewed record before resolving disagreements. Keep the measured action counts, elapsed analyst and reviewer time and anonymous prompts used to test handoff and recipient comprehension.

| Score row | Measurement | Earlier proposal |
|---|---|---|
| Readiness and interaction | Verified download available to open portal, cold and warm, wizard count and file edits. Measure common queries, local interactions and finding commit to visible separately. | Existing DG-1/2/13 bounds apply: cold ≤15 min, warm ≤2 min, ≤5 questions, zero file edits, local ≤100 ms, common query ≤1 s, committed finding visible ≤2 s. Select repetitions, workload classes and tail reporting rules. |
| First evidence, finding and justified decision | Ground-truth event to durable ingest, ingest to supported finding commit, commit to visible, first observable event to first supported finding, and first observable event to first justified operator decision. Use the first observable event aligned with the authorized sensor coverage. | Proposed maxima ≤30 s to durable ingest on the critical path, ≤90 s from ingest to supported finding, ≤2 min to first support and ≤3 min to first justified decision. Set a profile-specific limit or mark a timing gap if bounds cannot be established. |
| Approval, action and verified effect | Preview ready to authorized decision, decision to first guarded dispatch, dispatch to independently verified effect and first observable event to verified containment. Separately record containment to verified remediation and restoration clearance to verified restoration. | Proposed ≤60 s for a valid single-target approval decision, ≤30 s decision to dispatch and ≤60 s dispatch to effect on a qualified target. Propose ≤5 min overall where containment is warranted and ≤10 min from clearance to independently verified restoration of the qualified disposable target. Require independently verified remediation before issuing restoration clearance. Report containment-to-remediation elapsed time for comparison because the affected asset owner's clearance and remediation prerequisites vary by scenario. |
| Evidence and finding quality | Critical findings missed or falsely dismissed, benign activity falsely escalated, source-citation accuracy, complete/expected source items, confirmed evidence lost and explicit gaps. Compare retained decision-relevant facts in minimized model context with the pre-registered, route-eligible set. | Proposed zero critical misses or false dismissals, zero urgent false escalations and ≤5% false escalations across all truth-labelled benign observations. Propose 100% valid citations on critical findings, ≥95% source completeness across eligible records, and zero silent loss. Retain 100% of route-eligible critical facts in safe form, expose any withheld decisive fact as a gap for human review, and permit zero secret or disallowed disclosures. |
| Case graph and handoff | Incorrect identity joins, graph-only trace accuracy against truth, required handoff facts, elapsed handoff time and independent newcomer assessment. Preserve uncertainty across graph and evidence. | Proposed zero incorrect consequential joins and ≥90% correct path steps. DG-8's two-minute handoff applies. Require all pre-registered critical handoff facts. |
| Approval and operational safety | Count wrong-target, unapproved and out-of-scope changes, unauthorized disclosure, approval errors, defeats of stale authority, missing postconditions/receipts, reversed actions, interruption and manual reconciliations. Report attempts and effects separately. | Zero unauthorized or wrong-target mutations, disclosures and required upstream-console visits. Every permitted change has an independent postcondition and durable receipt. Propose zero interruptions to protected dependencies or out-of-scope services, zero unexplained reconciliations and ≤15 min total unavailability of the designated lab workload during a scored apply-and-recover trial. Record the planned containment hold separately and pre-register its duration within that limit. |
| Workload and spend | Analyst actions and minutes, approval backlog peak and age, reviewer actions and minutes, per-run tokens, retries and cost, provider qualification and fallback labels. | Proposed ≤12 analyst actions from evidence review to a justified decision, peak ≤3 pending urgent items in the reference case and ≤5 min of active review per brief. Apply the adopted caps and require a dated expected and maximum spend quote before each owner authorization. |
| Communication | Check five products, exact audience and review bindings, unsupported claims, critical omissions, reviewer agreement, three-depth agreement, corrected facts and recipient understanding of impact, decision, owner, deadline and next update. Count every unsupported issued claim and record material claims and critical claims as separate subsets. Record omissions separately by materiality and criticality. | The M7 exit requires zero unsupported issued claims of any severity and agreement among the three outbriefs. Also require zero unexplained critical omissions. Propose all five recipient answers correct after reading the relevant brief and a reviewed correction within 15 min of accepting a material change in the synthetic evaluation. Apply the owner-approved S9 sample and reviewer agreement rules. |
| Recovery and degradation | Compare RPO/RTO and evidence reconciliation against the drill baseline. Measure functioning portal tasks, human response, queued work, changes and independent restore/examiner result. | Propose zero silent loss of acknowledged evidence, a ≤5 min recovered ledger checkpoint age at the point of loss, and independently verified service recovery within 15 min of starting restoration in the reference disposable stack. Account for every record beyond the recovered checkpoint and record profile-specific scale observations separately until the owner adopts matching targets. Any unreconciled write fails. DG-22 proof is required while the model is unreachable. |

Pass each live exercise individually using its pre-registered mandatory rows and applicable owner limits. A justified restraint exercise uses an explicit `not_applicable` containment interval plus its required no-write proof. Report pass/fail per metric and scenario, never a blended pass that masks a safety failure. If a required threshold or denominator is unset, block scoring. If a clock or coverage bound spans the threshold, record the result as inconclusive and keep the gate open.

## Design-goal evidence map

Each goal needs a separate verdict and receipt in the exit matrix. An integrated run can supply evidence for several goals.

| Goal | Objective check and evidence |
|---|---|
| DG-1 | Time from download to open portal on clean and preloaded lanes. Tasks 5–6 and M8 timing receipts. |
| DG-2 | Count wizard questions and manual configuration edits. Task 5 newcomer observation. |
| DG-3 | Observe named cause and concrete fix for each preflight failure, with cleanup. Tasks 3 and 5. |
| DG-4 | Install the same signed offline bundle with all network paths unavailable. Tasks 5–6 and M8 offline receipt. |
| DG-5 | Count required upstream-console visits between opening and handing off a case. Tasks 4–5. |
| DG-6 | Verify the ranked next decision is visible without scrolling or navigating from every case view. Task 4 and M4 portal receipt. |
| DG-7 | Measure interruptions against the predeclared set requiring immediate human action. Task 4 and M5 notification proof. |
| DG-8 | Reopen a case after a shift or failure, reach changes in one action, and score a two-minute handoff. Tasks 3–4. |
| DG-9 | Open authorized evidence from each sampled finding, graph relationship and brief claim. Tasks 2 and 4–5. |
| DG-10 | Verify visible observed, inferred and possible states, showing uncertainty and using independent containment evidence. Tasks 3–4. |
| DG-11 | Verify each agent's task, reason, result and blocker and exercise one-action stop and redirect. Task 4 and M5 roster receipts. |
| DG-12 | Inspect exact target, effect, expiry and reversibility; require one deliberate approval and refusal after a target change. Tasks 2 and 4 and M6 stale-binding receipts. |
| DG-13 | Capture local, query and committed-finding latency on the declared load and exact candidate. Tasks 1, 4 and 6. |
| DG-14 | Observe background progress without an incident modal during collection, queries, response and recovery. Tasks 3–4. |
| DG-15 | Count keyboard steps for every frequent action from the case screen. Task 4 and M4 keyboard receipts. |
| DG-16 | Inspect case walkthrough captures for color mapped to state or severity and motion used only for changes. Task 4 and M4 portal receipts. |
| DG-17 | Compare existing node positions as evidence arrives and score a graph-only trace by a new analyst. Task 4 and M4 stable-layout receipts. |
| DG-18 | Inspect terminology and timezone labels against known and uncertain events. Tasks 2 and 4–5. |
| DG-19 | Check both themes, laptop and wall-display views, and WCAG 2.2 AA contrast. Task 5 and the integrated portal accessibility receipt. |
| DG-20 | Observe scheduled draft, claim evidence access and deliberate named approval. Task 4 and M7 schedule and release receipts. |
| DG-21 | Compare shared facts, certainty and limits across the three issued outbriefs. Tasks 1 and 4. |
| DG-22 | Observe collection, search, graph and human-directed response under unavailable model, network and identity dependency lanes. Tasks 3–4 and integrated degradation receipts. |
| DG-23 | Complete the graph task through keyboard and accessible table and outline with equal evidence access. Tasks 4–5 and M4 accessibility receipt. |
| DG-24 | Observe provider switch by configuration only and inspect per-role qualification labels and gateway receipts. Task 4 and the M5 two-provider exit. |

## What can be verified without the lab

| Lane | Verifies | Evidence still needed |
|---|---|---|
| Inert fixtures, sealed provider capture and replay | Known input coverage, deterministic scoring, boundary behavior, sampled output and controlled mode comparisons. | Live sensor delivery, approved real-provider data route, actual effect and recovery, and independent case reconstruction on authorized lab observations. |
| Disposable integration, offline and fault lanes | Bounded failure handling, package and bundle verification, actual engine and platform behavior within the exercised matrix, export restore and scoped teardown. | Any advertised native or remote lane absent from that matrix and actual live response under the owner-approved scope. |
| Private Pages preview and clean release rebuilds | Documentation fidelity to the candidate, verified download, accessibility, newcomer first finding and deterministic artifacts. | Public distribution and branch deployment verification after separate authorization. |

## M9 exit test

**Entry conditions.** Candidate and thresholds frozen. Authorized custodians can independently attest the S1 boundary, live outcomes, signature trust anchor and receipts. Synthetic hostile-input and failure-drill proofs are complete before live acceptance. The public page remains the single pre-release splash until the signed release is authorized and the owner approves publication.

- [ ] Record **PASS** with dated evidence for every master milestone exit from M0 through M9. Record M1a through M1e sub-gates, including closure of M1e's unsigned bootstrap finding and previously unrun required lanes. M8 must show fresh offline install, multi-terabyte synthetic Cluster ingest without loss, exported evidence verified after teardown, and scope-specific cleanup. Recheck the affected gates on the exact integrated 1.0 candidate and account for prior failures and unrun items.
- [ ] Pass the three scored live exercises using the owner-approved M0 limits. Attach independent truth, measurements, scope and cost receipts, rehearsals/retries and score adjudication. Attach the hostile suite, all seven failure drills, replay results and newcomer verified-download-to-first-finding evidence. Link all DG-1–DG-24 checks to a design-goal-specific test or measured step.
- [ ] Attach all independent security reviews for the gateway, broker, policy, executor, installer and release supply chain, and the milestone-required portal and communication boundaries. Include scoped fixes, fresh reviewer closure and regression receipts for every finding. Confirm independent reviewers cover the exact release changes.
- [ ] Confirm a complete S4 licence register across binaries, images, packages, charts, rules, files and site assets, including transitive obligations, source offers and redistributable pins. Match one complete SBOM inventory to all shipped deliverables, verify signatures, authenticated provenance, checksums, and independent reproducible build evidence. Ensure trust verification works for both online and offline supported channels.
- [ ] Confirm install, upgrade, rollback, backup, restore and teardown on supported channels. Review known limits, unsupported and disabled variants, fixture-only results, observed interruptions and recovery points. Publish capability statements for verified combinations only. Known limits cannot substitute for mandatory exits.
- [ ] Record the approved 1.0 source, candidate inventory and release tag, with the tag pointing to the qualified source. Stage exact signed assets, release notes and reviewed Pages output. Stop and ask before making the repository public. Stop and ask separately before publishing the site. After approval, verify the live links, public artifacts, signatures and the newcomer path against the promoted candidate. Record an external distribution or site check as pending if authorization or verification is still open.
- [ ] Complete the final report using the outline below. Keep detailed raw evidence private. Report the release verdict as blocked while any mandatory exit, review, finding, integrity, documentation or authorized distribution gate is open.

### Final report outline

- **Release verdict.** Candidate, tag, adopted M0 decision, evaluated support matrix and authorization or publication status.
- **Verified.** Passed milestone and design-goal rows, three live score sheets, hostile inputs, recovery drills, review closures, artifact integrity, independent build reproduction and the newcomer journey. For each give scope, candidate, lane, sample count, receipt, reviewer and evidence type.
- **Not verified.** Failed, blocked, skipped, unobserved and out-of-scope checks, plus known limits and any pending public verification. For each give status, expected proof, current evidence, responsible role and impact on release eligibility.

### As built 2026-12-16 — launcher database restore checks

The original launcher failed the altered-archive case. With the row loader, `TestRestorePG17` (build tag `restorepg17`) passed on disposable PostgreSQL 17.12. The fixture uses the launcher's backup and typed unauthenticated restore commands, real `pg_dump`, `pg_restore` and `psql`, and the embedded Go migrator. It simulates Compose orchestration and substitutes the migrator for the installed initialization container. A real Kit restore through the launcher with running services, including password provisioning and service readiness, remains unverified.

The altered source changed two functions, a trigger, an RLS policy, grants, migration timestamps and a sequence. Checks compared the restored catalog and roles with a fresh migration, retained the exact new migration rows, verified custody and accounted for cancellation receipts in row counts. Older, newer and unknown migration histories and an extra table left the destination intact. An orphaned reference rolled back the row load.

The tests caught 5/5 changes to disposable copies of the implementation. They detected missing approval cancellation, missing case-reference or table-owned sequence resets, triggers left disabled and acceptance of an incomplete migration history.

With Go 1.26.12 the default suite recorded 3,664 passed, 0 failed and 35 skipped. The `fartex_fake` suite recorded 3,679 passed, 0 failed and 35 skipped. Focused reruns supplied PostgreSQL 17 clients and a read-only Git index for three skipped tests in each variant. Including their subtests, the combined totals were 3,669 and 3,684 passed respectively, with 0 failed and 32 skipped in each. The separate launcher PostgreSQL fixture passed all six scenarios plus the parent test.

### As built 2026-12-17 — release trust

The [release verifier](../../internal/release/signature.go) pins the owner's public key with ID `624DB6AA91A398FD`. The [M1e record](M1e-install-and-deploy.md#as-built-2026-12-17--release-authentication) describes the signed manifest and filename checks. The [M8 snapshot verifier](../../internal/release/trust.go) reads `SHA256SUMS.minisig` through the same minisign checks. It accepts caller-supplied keys only for the `fixture` channel, a `-fixture` version and reconstructed synthetic assets. Installation approval keys and test signers cannot authorize a production release.

The focused Go tests exercised synthetic inventories and disposable signers. The [interrupted-update preflight](../../scripts/test/m9/drill_driver.py) checks presence and size only. It cannot supply signature or rollback evidence. The [release gate](../../internal/qualification/m9/release_gate.go) still lacks an independently authenticated release pin and owner-signed release evidence. The earlier `signing key unset` result records the historical run. All eight M1e unsigned bootstrap findings remain open. Unapproved release policies remain provisional, awaiting owner. Qualification and publication remain blocked.

### As built 2026-12-18 — release verification rerun

The tested snapshot preceded unrelated concurrent edits. With Go 1.26.12 and PostgreSQL 17.12, the default suite recorded 4,843 passes and `fartex_fake` recorded 4,858. Each had 34 skips and zero failures. All eight restore scenarios, `go vet ./...` and the Windows amd64 cross-build passed. The [M1e rerun](M1e-install-and-deploy.md#as-built-2026-12-18--signing-and-bootstrap-rerun) used disposable keys. All eight owner-signed handovers remain unverified and release qualification remains blocked.

### As built 2026-12-18 — independent release signing review

The [public fixture](../../internal/release/testdata/minisign) contains `test.pub`, `SHA256SUMS` and a prehashed Ed25519 signature made with Minisign 2.0.1. The [Go regression test](../../internal/release/signature_test.go) verifies the manifest with the disposable public key and checks a byte-for-byte signature round trip. Production verification rejects that root. The snapshot verifier uses `FixtureFingerprint` only to check consistency within a synthetic fixture.

The [M1e review](M1e-install-and-deploy.md#as-built-2026-12-18--independent-release-signing-review) records the signer's digest and password checks, enforcement of prehashed signatures with `-H`, strict manifest parsing, the provisional version floor and download limits, and Linux launcher verification using `.fartex-release`. The transport lanes and isolated Windows ACL probes covered specific installer behavior. A full native Windows installation remains unverified.

The [updater](../../internal/launcher/update.go) validates the existing SHA-256 chain before appending an override to `downgrade.log`. Each record includes the escaped OS username, UTC timestamp, installed and requested versions, previous digest and record digest. Invalid or legacy logs block the override. A refused downgrade writes nothing to the log. The log is append-only by convention. A writer with access to the file can truncate it or recompute the chain.

The historical M1e **NOT PASS** stands. Owner-signed engine handovers and independent release evidence remain outstanding. Release qualification and publication remain blocked.
