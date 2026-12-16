# M7 Communication Implementation Plan

**Owner record, 2026-12-16.** The owner adopted the full [threshold table](../decisions/thresholds-proposal.md) as starting values. Record each change with its reason and keep the original results. The owner reviewed the briefs, reports and agent roster screenshots on the private status page and found them acceptable. This covers only those screenshots and grants no milestone exit. Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked.

> **For implementation.** Use superpowers:subagent-driven-development after owner review. Write the named tests first and run each task's container command before and after implementation. Record the failing assertion and passing result. Give each task a fresh review. A skipped required test leaves its check open. The commands and file changes below are for future implementation and qualification.

**Goal.** Produce an executive briefing, scheduled update briefs and three consistent outbriefs from one reviewed case record, with claim-level review, controlled release, safe exports and an evidence-linked deadline tracker.

**Architecture.** PostgreSQL owns the reviewed communication record and immutable release history. All products select from the same versioned claims and qualifiers. The M5 gateway can suggest draft wording and ordering within an allowlisted projection. Deterministic templates work offline. The portal reviews claims, presents exact release previews and tracks notification clocks from recorded events.

**Tech stack.** Existing Go 1.26.12, PostgreSQL 17, React, TypeScript and the model gateway. Go text export, Typst for PDF and the registered Pandoc candidate for optional DOCX. [Licence register](../decisions/S4-licence-register.md)

**Spec.** [Owner requirements](../owner-requirements.md) 13–15, [design goals](../design-goals.md) DG-20 and DG-21, the [master plan](../implementation-plan.md) M7, Components, Review Focus, S9 and the open decision on brief release, and the [S9 decision](../decisions/S9-brief-accuracy.md).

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
| 1. Hostile text in briefs | Source text and draft suggestions remain data in provider input, review, previews, PDF, text and any optional DOCX. Test access revocation, restricted sentinels, active content and links, invisible controls and artifact metadata. Tasks 1, 3, 7–10. |
| 3 and 7. Provider unavailable or output invalid | A refusal, truncated or malformed result, timeout or unqualified route yields a plainly labeled deterministic draft with the same review and release gates. Tasks 2, 3 and 10. |
| 5. Clocks disagree | Preserve uncertain event intervals and timezone provenance. Show earlier corrected triggers, date-only due values and pending applicability without inventing exact times or sequence. Tasks 1, 4, 6, 9 and 10. |
| DG-20. Human review and exact release | The reviewer can inspect support from each claim and accept, edit or reject it. A named approver can approve the exact rendered version and audience in one deliberate step. Changed wording, support, artifact bytes, authority or recipients invalidate the preview. Tasks 1, 5 and 7–10. |
| DG-21. One set of facts | Pairwise comparison of the three outbriefs checks shared claims, certainty and required qualifiers. More detail may add facts with their own support. It may not change a shared assertion. Tasks 1, 2, 6 and 10. |

## Baseline and authority

| Area | Starting point and planned reuse |
|---|---|
| Findings, occurrences and evidence | `internal/ledger/cases.go` and `detection_read.go` read findings, occurrence/evidence links and timeline rows. `evidence.go` tracks artifact digests and custody. `reach.go` exposes scoped evidence visibility. Use pinned refs and locator/revision through a release-safe resolver. Treat raw originals and restricted custody as separate entitlements. |
| Notes and model boundary | `internal/agents/cite.go` checks citation shape. `internal/ledger/agents.go` records notes and checks citation count and case membership by kind, and `agents_api.go` resolves citation targets. These checks establish reference integrity. M7 adds semantic review of exact wording, audience-safe support and a ledger promotion gate. `internal/agents/client.go` and `internal/gateway/types.go` already define the gateway turn boundary. |
| Decisions, audit and concurrency | `internal/reach/scope.go` has versioned `Binding.Sign` and `Verify` using HMAC. `internal/ledger/reach.go` checks current authority in the guarded M2 decision transaction. `internal/ledger/tx.go` supplies `lockCase`, `writeAudit` and `writeCaseEvent`. Reuse the pattern with a release-only decision domain, permissions and key. |
| API and portal | `internal/api/session.go` registers case routes. `internal/api/{findings,evidence,investigations,reach}.go` supply authorized lookups, safe downloads and guarded decisions. `web/portal/src/workspace/CaseWorkspace.tsx`, `ReachApproval.tsx`, `text.ts` and `ui.tsx` provide the workspace, stale-preview affordances and safe rendering. `internal/safetext/projection.go` supplies typed display projection. Use IDs for internal links. |
| Integration status | No M7 brief, release or legal-clock implementation was identified in the inspected packages. Components and milestone documents specify future work. Confirm effective M3–M6 contracts against the integrated checkout before coding and record gaps. The observed migration head is 0020 and earlier plans propose overlapping later prefixes. |

### Conflicts and resolution

Apply [owner requirements](../owner-requirements.md), [design goals](../design-goals.md), the [master plan](../implementation-plan.md), the two research reports, the M6/M5 format models and decision records, then the source code in the requested order. Source establishes the current implementation. Where milestone plans and decision records describe interfaces, verify those contracts against the integrated source before use.

| Tension | Governing resolution |
|---|---|
| The first report recommends replay-only testing and describes Claude as optional subject to grant eligibility. The follow-up requires the live lab and expects Claude through owner access. | Requirements 19, 5 and 26 govern. Replay is supplemental. Use the M6 live case for the M7 exit; retain provider neutrality. S3's data-route, terms and qualification gates govern any actual call. The owner's accepted route and account-level settings are open. [S3](../decisions/S3-model-access.md) |
| The follow-up proposes human approval every time. The master brief-release default names a person for each release and leaves routine internal auto-release configurable. DG-20 says people sign. | Start with named approval on every issue. Record the auto-release option and keep it disabled pending the owner decision below. Any approved routine lane would require a named policy owner and per-version guard. |
| The follow-up proposes restricted forensic appendices and multiple outputs and suggests an open-source case-management baseline evolved from the first report. | The task's export boundary excludes restricted material at every depth. Link from a claim to an authorized, release-safe citation view. Restricted originals stay in the custody workflow. The master Components table governs ownership: use the project ledger and existing document tooling. Audience, permitted formats and formal distribution channels remain owner choices. |
| Research proposes notification regimes, reporting intervals and independent external channels. Requirements 13–15 specify the products and the master adds a deadline tracker. | Make profiles and cadence configurable. A named disclosure owner sets applicability, trigger and destination. Tracked milestones and released reports carry their evidence and show uncertainty. A formal submission is separately recorded when a receipt is available. |
| The master Components table lists Pandoc and Typst. S4 lists candidate pins, and source does not establish a qualified M7 renderer or font set. | Start with TXT and a qualified Typst PDF path. Reserve registered Pandoc for owner-selected DOCX. Confirm artifact and notice obligations before either renderer ships. [S4](../decisions/S4-licence-register.md) |
| Earlier plans propose conflicting migration prefixes. The checked-in loader requires a contiguous, unique sequence. | Allocate final names together after the integrated head is known. Use the task suffixes below and keep their relative order. Prove a clean migration and upgrade from the integrated pre-M7 head. [Migration loader](../../internal/ledger/migrate.go) |

## Owner decisions

The entries are recommendations. Confirm them before enabling the corresponding release, schedule or rule profile.

| Decision | Recommended default | Reversal cost |
|---|---|---|
| Who approves a release | A current named case communications approver for internal recipients and a designated disclosure approver for external recipients. Require a distinct named approver from the release proposer, exact preview, current delegation and recorded handling restrictions. An authorized alternate uses the same gate. Technical or impact reviewers record their claim decisions before release. | Low for prospective delegation. Revoke old previews and issue fresh recipient bindings. |
| Routine internal auto-release | Off for all products. If the owner explicitly enables it, limit it to preset internal recipients and scheduled updates whose exact record and rendered version were already signed by a named approver for that slot. Any change, correction, qualifier change, new recipient or exception returns to manual approval. Confirm whether the owner intends any broader standing authorization under the master's open decision before implementation. | Low to disable future jobs. Cancel queued authorizations and regenerate affected previews. Prior disclosures require correction or recall through the authorized channel. |
| Notification profiles | Ship the configurable starter data below, disabled pending case-specific applicability and policy review. Legal and disclosure owners control which profiles apply, source updates, exceptions, calendars and formal submission. The tracker is a tracking aid and not legal advice. | Low for versioned prospective additions. Recompute open clocks with a visible correction and preserve prior values and receipts. Requalify each new rule branch. |
| Export formats | Accessible portal view, UTF-8 TXT and PDF from Typst. Make DOCX via Pandoc an opt-in only after qualification. Plain text must be available when the renderer is offline. | Low to hide an unneeded format prospectively. Medium to add one, due to renderer, document safety and licence checks. Retain historical version and digest. |
| Cadence and audience | Configure one named stream per authorized audience. Propose first assessed critical update within 15 minutes of declaration and every 30 minutes during active disruption. Use the follow-up report's 60-minute first and two-hour recurring high-severity defaults only if accepted. Review cadence at handoff, stabilization or material change. No active schedule until its recipients and cadence are recorded. | Low for future slots. Existing issued history and correction obligations remain auditable. |
| S9 qualification and model routes | Apply the required released-claim and agreement invariants. Apply the adopted M7 starting values, including reviewer agreement. Default to deterministic drafting until exact provider route, retention, region, costs and draft quality are approved. | Low to return to deterministic drafting. Route or threshold changes require a new qualification record using frozen fixtures. |

### Configurable starter notification profiles

| Profile | Recorded trigger and clock data | Exceptions and scope |
|---|---|---|
| EU GDPR, Article 33(1) | Recorded controller awareness of a personal data breach. Track the competent supervisory authority notice without undue delay and where feasible within 72 elapsed hours. | Record the unlikely-risk exception and reasons for a late notice. Processor notice and Article 34 notification to individuals require separately confirmed obligations. [GDPR Articles 33–34](https://eur-lex.europa.eu/legal-content/EN/TXT/?uri=CELEX:32016R0679) |
| EU NIS2, Article 23(4) | Record awareness of a significant incident for 24-hour early warning and 72-hour notification. Start the ordinary one-calendar-month final-report clock from recorded incident-notification submission. | Confirm national transposition and sector scope. Represent the ongoing-incident progress/final branch and specified trust-service 24-hour notification branch as explicit applicability choices. An authority-requested intermediate report uses its recorded request and any confirmed due time. [NIS2 Article 23](https://eur-lex.europa.eu/eli/dir/2022/2555/oj/eng) |
| US SEC, Form 8-K Item 1.05 | Record a covered registrant's determination of materiality. Track generally four SEC business days using the Commission business calendar and the Form's nonbusiness-day counting rule. Discovery is recorded separately. | Track the requirement for determination without unreasonable delay after discovery. Record an applicable documented delay or amendment obligation separately. Missing authority, filing calendar or cutoff leaves the corresponding due value unresolved or date-only. [Form 8-K, General Instruction B.1 and Item 1.05](https://www.sec.gov/files/form8-k.pdf) |

Ship further regimes only when the owner selects them and can confirm current primary sources, applicability, calendars and exceptions. Keep rule revisions, effective dates, source identifiers and calendar data in configuration reviewed by authorized operators. The tracker's calculated times do not open a channel or submit a notice.

## Shared execution rules

- **Work order.** Task 0 is the owner gate for implementation choices. Tasks 1 and 4 can then develop in parallel with isolated fixtures. After Task 1, Task 2 can run alongside the isolated deadline engine. After Task 2, Tasks 3, 5 and 6 can run in parallel against frozen contracts. Task 7 follows the release contract, Task 8 integrates the ledger and worker lanes, Task 9 follows Task 8's wire contract, and Task 10 integrates all five products. Task 10's synthetic scorer can start after S9 and the Task 1/2 fixture contracts. Backend-only tasks have no new TypeScript entry point. TypeScript wire and component signatures are in Tasks 8 and 9.
- **Single source.** A case has one immutable reviewed record per revision. Candidate source facts, analyst entries and model suggestions are pending until reviewed. Release artifacts pin the reviewed record, its cutoff and the exact product revision. Concurrent review, promotion and issue use compare-and-set plus current case/policy checks. Normal evidence arriving after cutoff appears as new work. A material correction, changed active reviewed record or support withdrawal invalidates pending previews. Prior releases remain immutable and name the superseding release when issued.
- **Claim and disclosure gate.** A released assertion must be copied from an accepted canonical claim revision with its qualifiers and at least one review-verified support reference, or from a reviewed, explicitly marked judgement with a release-safe judgement reference and rationale. Material conflicts remain qualified. Structured sections and deltas use the same rule. The ledger checks support entitlement and all identifiers, digests and references in the release transaction. Raw support, restricted locators, source diagnostics, operational credentials and unsafe metadata stay outside the release and model DTOs.
- **Types and dates.** Go signatures below are proposed, with UTC microsecond precision for recorded instants. JSON uses snake_case and RFC 3339 strings, including numeric offset where applicable. Revisions and cursors on the wire use canonical decimal strings to avoid browser rounding. Sort unordered lists and use explicit schema and template revisions before hashing. Bind reviewed cutoff, text, qualifiers, references and recipient policy in versioned digests. Use opaque IDs and validate them server-side.
- **Container proof lanes.** Build the future backend fixture image with `docker build -f build/api.Dockerfile --target dbtest -t fxm7-db:dev .`. Use the isolated PostgreSQL 17 test setup from that Dockerfile with an M7-specific disposable network `FXM7_NET`, and inject `FARTEX_TEST_DB_URL` from the test controller. Build the future portal test stage with `docker build -f build/api.Dockerfile --target portal-testsrc -t fxm7-portal:dev .`; Task 0 splits the existing builder before its test/build steps. A skipped database or renderer check is open. Fixture providers and in-portal recipients use synthetic data and no real delivery channel. Reuse the pinned dependencies and record the exact test image versions.
- **Allocation.** SQL suffixes below identify the exact planned files, with 0027–0030 provisional until Task 0 reconciles earlier milestone migrations. Review parallel SQL changes in standalone fixture branches of the test schema, then run all four migrations in order on the integrated fixture. Signoffs and fixtures, including sample scores, are stored under the approved qualification path without private identifiers.

## Tasks

### Task 0. Record owner decisions and freeze qualification contracts

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Owner required. Runs before merging implementation tasks. No lab or model.

**Files and interfaces.** Create `deploy/briefs/qualification.json`, `deploy/briefs/qualification_test.go`. Modify `build/api.Dockerfile` to split out the `portal-testsrc` stage with the existing pinned Node image and installed test dependencies. In package `briefconfig`, define `func DecodeQualification(r io.Reader) (Qualification, error)` in `deploy/briefs/qualification.go`. `Qualification` has `SchemaVersion, ReviewDecisionID string`, `RequiredProducts []string`, `ReleasedUnsupportedMax, OutbriefDisagreementsMax int`, `SampleSize int`, `MinimumKappa float64` and `OwnerRateLimits map[string]float64`. No TypeScript surface.

- [ ] Write `TestM7QualificationManifest` first. Assert the exact five unique product IDs, the two zero release limits, valid owner-supplied sample and limits, and strict rejection of unknown fields, a missing decision, duplicate product or an unset threshold.
- [ ] Record the owner's signed choices with opaque decision IDs, verify citations and existing S4 entries, reconcile migration prefixes and duplicate plans, and freeze the synthetic fixture, rule and render revisions for integration. Keep proposed routes disabled pending qualification. Confirm test images are available offline for the fixture proof.

**Container command.** `docker run --rm --network none fxm7-db:dev go test ./deploy/briefs -count=1 -run '^TestM7QualificationManifest$'`

### Task 1. Build the immutable reviewed record and ledger gate

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on M3 Task 6 **Evaluate Sigma and YARA and preserve detection provenance**, M4 Task 1 **Version assertions and retain evidence lineage**, M6 Task 6 **Verify effects and preserve independent evidence** and M6 Task 10 **Project the audit trail and approval API** for live adapters. Use typed fixture sources first. No lab/model/owner needed for task proof.

**Files.** Create `internal/briefs/record.go`, `internal/ledger/brief_record.go`, `internal/ledger/brief_record_db_test.go` and `internal/ledger/migrations/0027_brief_record.sql`. Modify `internal/ledger/roles.go` and `cmd/fartex-api/migrate.go` for restricted roles and migration floor.

**Interfaces.** Keep shared types in `internal/briefs`. Reuse `lockCase(ctx context.Context, tx pgx.Tx, caseID string) error`, `(*ledger.DB).ReachEvidenceVisible(ctx context.Context, caseID string, evidenceIDs []string) (map[string]bool, error)` and the same-case reference check pattern from `checkCitations`. Verify release visibility in the locking transaction against the current policy. No TypeScript change.

```go
type Product string // executive_briefing, scheduled_update, executive_outbrief, medium_outbrief, extreme_outbrief
type RecordKey struct {
    CaseID string
    Revision int64
    Digest string
}
type EvidenceRef struct {
    Kind, ID, Digest string
    Revision int64
    Locator string // release-safe excerpt/record ID, resolved on the server
}
type TimeRange struct {
    Earliest, Latest *time.Time
    Zone, OriginalOffset, Precision string
}
type Claim struct {
    ID, TopicKey, Text, Certainty, JudgementID string
    Revision int64
    Qualifiers []string
    Support, Contrary []EvidenceRef
    When *TimeRange
    Products []Product
}
type Record struct {
    Key RecordKey
    Cutoff time.Time
    Claims []Claim
    SupportPolicyRevision int64
}
type JudgementInput struct {
    CaseID, ClaimID, Rationale, Certainty string
    ExpectedWorkRevision, ClaimRevision int64
    Support []EvidenceRef
}
type SourceWindow struct {
    CaseID string
    BaseRevision int64
    Cutoff time.Time
}
type CandidateSet struct {
    CaseID string
    BaseRevision int64
    Cutoff time.Time
    Claims []Claim
}
type ReviewCommand struct {
    CaseID, ClaimID, Action, ReasonCode string
    ExpectedWorkRevision, ExpectedClaimRevision int64
    CheckedSupport []EvidenceRef
    Replacement *Claim
}
type PromoteCommand struct {
    CaseID string
    ExpectedWorkRevision, ExpectedRecordRevision int64
}
func (db *DB) StageBriefCandidates(ctx context.Context, actorID string, in briefs.CandidateSet) (int64, error)
func (db *DB) ProjectBriefCandidates(ctx context.Context, actorID string, window briefs.SourceWindow) (briefs.CandidateSet, error)
func (db *DB) RecordBriefJudgement(ctx context.Context, actorID string, in briefs.JudgementInput) (briefs.EvidenceRef, error)
func (db *DB) ReviewBriefClaim(ctx context.Context, actorID string, in briefs.ReviewCommand) (int64, error)
func (db *DB) PromoteBriefRecord(ctx context.Context, actorID string, in briefs.PromoteCommand) (briefs.Record, error)
func (db *DB) GetBriefRecord(ctx context.Context, actorID string, key briefs.RecordKey) (briefs.Record, error)
```

- [ ] Write `TestM7RecordRejectsUnverifiedSupport` first. Assert direct ledger denial for absent, invalid, cross-case, restricted and stale references, unmarked judgements and candidate-only records. Assert that a valid but unrelated link added outside the exact attested wording/reference tuple still fails. A human verifies whether the cited record actually supports natural-language wording. The ledger enforces that verification and the exact supporting tuple. Assert runtime roles cannot insert accepted rows through raw SQL.
- [ ] Write `TestM7RecordReviewAndPromotion`. Assert accept pins wording/support, edit creates a pending replacement with prior acceptance invalidated, reject is logged and excluded, and promotion refuses a pending claim until a reviewer resolves it. Concurrent edits with the same expected version produce one winner. A marked judgement resolves to its immutable named review and rationale. Incompatible values for one scoped topic are only publishable as explicitly linked alternatives under one qualified claim.
- [ ] Store a bounded work revision, decisions, frozen record/claims and support bindings. Server assigns stable claim and topic identity. Hash the immutable support, source digest, qualifier, decision and text under the versioned record digest. Preserve contrary evidence and uncertainty. Use M6's independently verified observations for effect claims. Dispatch success alone is insufficient. Deny access to sources outside the selected readable projection, with errors that avoid revealing their existence.

**As-built (provisional, awaiting owner).** Migration `0032_brief_record.sql` stores typed fixture sources, pending work, review decisions, judgements and frozen records. Only `fartex_api` can execute `brief_command` among runtime roles. Runtime roles have no direct table grants. The functions pin the search path and revoke public execution. The existing startup check uses the latest embedded migration. Promotion checks every visible competing source at cutoff and requires explicit, qualified links to the primary alternatives. Claim instants use UTC microseconds and retain zone and offset provenance. Task 0, live source adapters including M6 Tasks 6 and 10, and release integration remain open.

The final task run passed 2 named tests and 2 subtests, with 0 failures and 0 skips. Both named tests initially failed because `brief_sources` was missing (42P01). Review tests then exposed an omitted visible alternative, a secondary reference substituted for the primary alternative and unnormalized timestamps. The tests caught all six implementation mutations, which were restored. `TestM7RecordRejectsUnverifiedSupport` caught a missing digest check, bypassed support attestation and ignored withdrawal. `TestM7RecordReviewAndPromotion` caught an unchanged edit revision, lost judgement rationale and promotion of two conflicting claims.

**Claim certainty as built (provisional, awaiting owner).** Migration `0046_brief_certainty.sql` uses the four existing M7 gateway labels. The owner-only `brief_certainty` function grades supporting citations for the same case and topic. Each source must match the exact kind, ID, revision, digest and locator. The existing checks still require a readable current source at cutoff. Contrary citations cannot raise certainty. Effect sources always require independent verification.

| Level | Minimum support |
| --- | --- |
| `uncertain` | One valid source. This is the weakest level and the limit for an unrecognized source kind. |
| `reported` | A third-party statement (`third_party_statement`), observation, finding, evidence item, verified effect, deadline, awareness event (`event_awareness`) or submission event (`event_submission`). |
| `confirmed` | A finding marked reviewed or an independently verified evidence item, observation or effect. The owner provisions these flags on the exact source revision. New and existing findings default to unreviewed. |
| `judgement` | A recorded judgement with the analyst's rationale, the matching judgement reference and its underlying sources bound to the same claim and wording. The separate judgement command creates this classification. |

The ledger checks each claim during staging, edits, acceptance, promotion and retrieval. For staging and edits Go also compares each request against the ledger's resolved limits before committing. Unsupported edits receive a plain explanation. Stale or inaccessible work stays unavailable. The brief portal checks the assignment, locks the case and rechecks access before proceeding.

The upgrade maps `possible` to `uncertain` and `observed` to at most `reported`. A known level can only stay the same or fall to its support limit. Unmapped wording becomes `uncertain`. Every changed claim gets a new revision, loses its prior approval and returns to pending review. Its work revision advances too. Frozen decisions, records and issued bytes keep their original digests. Retrieval refuses historical claims that fail the current checks.

See [Task 4](#task-4-track-notification-clocks-from-recorded-events) for the integrated proof covering both tasks.

**Container command.** `docker run --rm --network "$FXM7_NET" -e FARTEX_TEST_DB_URL fxm7-db:dev go test ./internal/ledger -count=1 -p 1 -run '^TestM7Record'`

### Task 2. Project the five products and render deterministic drafts

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Task 1. No lab/model/owner needed for task proof.

**Files and interfaces.** Create `internal/briefs/project.go`, `internal/briefs/templates.go` and `internal/briefs/project_test.go`. No TypeScript change.

```go
type Audience struct {
    ID, Handling, Channel string
    Revision int64
    RecipientIDs []string
}
type ClaimKey struct {
    ID string
    Revision int64
}
type DeltaEntry struct {
    Kind string // added, changed, withdrawn, corrected
    Before, After *ClaimKey
    Reason *ClaimKey // required for a withdrawal or correction
}
type Delta struct {
    PreviousReleaseID string
    Entries []DeltaEntry
    NextDue time.Time
}
type IssueSlot struct {
    ScheduleID, PreviousReleaseID string
    ScheduleRevision int64
    DueAt time.Time
}
type Section struct {
    Code string
    Claims []Claim
}
type ProductView struct {
    Record RecordKey
    Kind Product
    Audience Audience
    Cutoff time.Time
    TemplateRevision, DraftMode, Digest string
    Sections []Section
    Update *Delta
}
type IssuedBaseline struct {
    ID string
    View ProductView
}
func Project(rec Record, kind Product, audience Audience, allowed []ClaimKey, update *Delta) (ProductView, error)
func DraftPlain(view ProductView) ([]byte, error)
func CompareOutbriefs(executive, medium, extreme ProductView) error
```

- [ ] Write `TestM7ProjectionFiveProducts` first. Assert all five reference the same reviewed revision and cutoff, retain claim/support identity, reject unsupported selectors or blank material qualifiers, and respect the supplied audience allowlist. Verify stable bytes under reordered input and at wall-clock changes.
- [ ] Write `TestM7ProjectionOutbriefParity`. Assert all three pairings agree for shared topics, deeper products can add supported sections, a lost coverage qualifier or rephrased certainty fails validation, and an empty required projected product reports a visible gap and cannot satisfy qualification.
- [ ] Create fixed section selectors and text templates. Executive briefing opens with impact, current posture, decision and next update. Scheduled update opens with changes, then current status, blockers and next due. Executive outbrief covers impact, milestones, residual risk and decisions. Medium adds scope, chronology, decisions and improvement owners. Extreme adds release-safe provenance, chronology, alternatives and gaps. Every depth uses the same approved text and qualifiers for the same claim. Restrict release staging to the exact server-rendered canonical product, including sourced unknowns where applicable. The no-model path can assemble pending candidates from typed source values and produces a plain, structured draft from the record without network access.

**Container command.** `docker run --rm --network none fxm7-db:dev go test ./internal/briefs -count=1 -run '^TestM7Projection'`

**As-built (provisional, awaiting owner).** The five products share a reviewed record and cutoff. `Project` selects fixed topic codes by product and audience allowlist, removes locators and renders inert display text with `internal/safetext`. The portal DTO and UTF-8 draft retain claim and support identities, qualifiers, bounded times and visible gaps. `DraftPlain` requires an unchanged in-memory projection. Reproject stored data before rendering. Scheduled drafts use a supplied delta and next due time. `DraftCandidates` preserves private stage inputs from typed fixtures. No schema or grant changes.

All five projection tests failed against stubs and then passed with 0 failures and 0 skips. Seven isolated mutations were caught. `TestM7ProjectionFiveProducts` caught a wall-clock cutoff, unsorted recipients and blank qualifiers. `TestM7ProjectionOutbriefParity` caught skipped impact comparison, missing medium-to-extreme comparison, a renamed gap label and a suppressed gap message. The unchanged sources passed again.

Linux Go 1.26.12 with PostgreSQL 17.12 recorded 2,735 passed, 0 failed and 27 skipped by default and 2,750 passed, 0 failed and 27 skipped with `fartex_fake`, including subtests. All 12 M7 tests and subtests passed in each. The 27th skip, `TestRunnableScriptsHaveExecutableIndexMode`, lacked a Git index in the source export and passed separately in both configurations with a read-only index. The other 26 fixture and infrastructure skips remain open. Linux vet and gofmt on the three Go files passed.

Task 0, live M6 adapters and topic mapping, model drafting, release staging and entitlement rechecks, issued-baseline verification, portal integration, PDF, DOCX and live qualification remain open. No new dependencies. Auto-release is off, with no active schedule or delivery channel.

### Task 3. Offer a bounded draft-only gateway path

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Tasks 1–2, M5 Tasks 1 **Enforce durable case and run budgets**, 2 **Project typed case facts and fence read tools**, 7A **Route attempts and hand off provider failures**, 7B **Replay recorded investigations without provider calls** and 8 **Gate each role on recorded provider qualification**. Fixture proof requires no lab/model/owner. Live enablement requires an owner-approved route and separately qualified live model.

**Files and interfaces.** Create `internal/agents/brief_draft.go`, `internal/agents/brief_draft_test.go`, `internal/gateway/brief_context.go`, `internal/gateway/brief_context_test.go` and `internal/ledger/brief_draft_db_test.go`. Modify `internal/gateway/context_projection.go`, `internal/agents/worker.go` and `cmd/fartex-agents/main.go` for the bounded job and redacted turn. Use the existing `agents.Gateway.Turn(ctx context.Context, req gateway.TurnRequest, timeout time.Duration) (gateway.TurnResult, error)` via the M5 qualified routing and replay contract. No TypeScript change.

```go
// Package gateway. All strings here are opaque handles, controlled enums or
// exact version/digest fields. Counts and time buckets come from safe typed facts.
type BriefFact struct {
    Handle, TopicCode, CertaintyCode string
    CoverageCodes []string
    Count *int64
}
type BriefContext struct {
    SchemaVersion, RequestDigest string
    Facts []BriefFact
}
type BriefHint struct {
    Handle, Wording string
}
func ValidateBriefContext(in BriefContext) error

// Package agents.
type BriefDraft struct {
    Mode, ReasonCode string
    Suggestions []gateway.BriefHint
}
func DraftBrief(ctx context.Context, g Gateway, in gateway.BriefContext, timeout time.Duration) BriefDraft
```

- [ ] Write `TestM7DraftProviderPayloadAllowlist` first. Assert only bounded enums, snapshot-local handles and eligible typed values reach the wire, with raw evidence/custody bytes, locators, free-text notes, identifiers, restricted sentinels and credentials absent from context, logs and cache keys. Assert no tools or release authority, and direct database access to protected views is denied for the drafting identity.
- [ ] Write `TestM7DraftRefusalAndMalformedFallback`. Assert refusal, truncated/invalid shape, unknown handle, duplicate handle, unauthorized route, timeout and outage yield a deterministic draft and a visible reason. A well-formed but unsupported wording remains a candidate. Assert the same strict path with the fake provider and recorded replay.
- [ ] Build eligible facts from server-allowlisted/redacted fields only. Deny free-form prompt concatenation. Use a closed response shape with known handles and bounded wording. Treat every returned string as data. Show proposed wording alongside the canonical claim for explicit review. Making a suggestion canonical creates a new reviewed revision through Task 1. Never run a separate wording pass per outbrief depth. Recheck access and route class at dispatch. Keep S3 route restrictions, provider state, caching and retention controls.

**Container commands.** `docker run --rm --network none fxm7-db:dev go test ./internal/agents ./internal/gateway -count=1 -run '^TestM7Draft'` and `docker run --rm --network "$FXM7_NET" -e FARTEX_TEST_DB_URL fxm7-db:dev go test ./internal/ledger -count=1 -p 1 -run '^TestM7Draft'`

**As-built (provisional, awaiting owner).** A single typed snapshot produces bounded topic, certainty and coverage codes with local handles. A single-use in-memory fake or recorded response must match the exact request and pass the same M5 wire and structured-output validators. Suggestions remain pending review. The default is deterministic. No provider, model mapping, production worker path, cache, credential or deployment switch was added. Live M6 adapters, M5 provider qualification, durable routing and replay integration, side-by-side review UI and live verification remain open.

Both named tests failed against stubs with an invalid scoped projection. The existing drafting identity already denied protected reads. Final targeted runs passed 3 package tests across 2 test names, with 0 failures and 0 skips. All 9 mutations were caught and restored. The allowlist test caught a foreign handle, negative count and stale digest. The fallback test caught an unknown response handle, oversized wording and replay request drift. The database regression test caught grants to read each of `brief_sources`, `brief_releases` and `agent_model_cases`. The fixture pairs each pending suggestion with display-safe canonical wording and its exact private claim revision, including when suggestions arrive out of order.

### Task 4. Track notification clocks from recorded events

**Goals and requirements.** DG-20, DG-21, requirements 13–15 and the M7 tracker scope. Deadline calculations can start alongside Task 1. Final adapter consumes Task 1, M3 Task 1 **Define event identity, coverage and time**, M3 Task 9 **Show events, clock uncertainty and processing lag in the case** and M4 Task 5 **Replay incident time and recorded case knowledge**. No lab or live model for proof. Owner and disclosure delegate required to activate a rule profile.

**Files and interfaces.** Create `internal/briefs/deadline.go`, `internal/briefs/deadline_test.go`, `internal/ledger/brief_deadline.go`, `internal/ledger/brief_deadline_db_test.go`, `internal/ledger/migrations/0028_brief_deadlines.sql`, `deploy/briefs/notification-profiles.json` and `deploy/briefs/notification-calendars.json`. No TypeScript change.

```go
type RuleRef struct { ID string; Revision int64 }
type Rule struct {
    Ref RuleRef
    Regime, RecipientKind, TriggerKind, WindowKind, SourceURL string
    Zone, TZRevision, CalendarRevision, CutoffLocal, CountConvention string
    Amount int
    Exceptions []string
    EffectiveFrom time.Time
    EffectiveUntil *time.Time
}
type Calendar struct {
    Revision, Zone string
    FirstDate, LastDate string
    ClosedDates []string
    Weekend []time.Weekday
}
type Trigger struct {
    ID, Kind, SupersedesID string
    At TimeRange
    RecordedAt time.Time
    Basis EvidenceRef
}
type DeadlineInput struct {
    CaseID, DecisionID, Applicability, ExceptionCode string
    Rule RuleRef
    TriggerID, SupersedesID string
}
type Deadline struct {
    ID, CaseID, TriggerID, DecisionID, State, ReasonCode, SupersedesID string
    Rule RuleRef
    Due TimeRange
    DueDate, LatestDueDate, CalendarRevision, TZRevision string
}
func ComputeDeadline(rule Rule, trigger *Trigger, cal Calendar, in DeadlineInput, asOf time.Time) (Deadline, error)
func (db *DB) RecordBriefTrigger(ctx context.Context, caseID, actorID string, trigger briefs.Trigger) (briefs.Trigger, error)
func (db *DB) SetBriefDeadline(ctx context.Context, actorID string, in briefs.DeadlineInput) (briefs.Deadline, error)
func (db *DB) ListBriefDeadlines(ctx context.Context, caseID, actorID string) ([]briefs.Deadline, error)
```

- [ ] Write `TestM7DeadlineBranchesAndCalendar` first. Assert elapsed-hour arithmetic across DST, explicit offset/fold with distinct UTC bounds, a date-only SEC result across a holiday and nonbusiness trigger, no exact time without a confirmed cutoff, visible calendar exhaustion, and a calendar-month branch from recorded NIS2 submission rather than from draft or awareness. Require a pending result for absent applicability or trigger, and flag an exception with authority and basis.
- [ ] Write `TestM7DeadlineCorrectionsAndAccess`. Assert an earlier corrected awareness yields a superseding estimate with the old value still auditable, unrelated or cross-case events are refused, and claimed filing with no recorded submission never marks a clock fulfilled. Deny rules outside their validated effective versions. Require explicit choice for ambiguous trigger evidence and branch precedence.
- [ ] Implement versioned trigger and profile rows for discovery, awareness, classification/determination, submission and other approved event kinds. Persist the trigger's observed interval and recorded timestamp independently. Compute locally with versioned time-zone data, evaluated applicability and explicit calendars. Use bounds when a range crosses offsets or business days. Show confidence and source; use a date-only status if only the day is defensible. Retain earlier calculations and authorized, support-linked receipt evidence. To include a deadline in a brief, project its exact revision as a Task 1 candidate and review it like any other claim. Clock correction invalidates a still-pending issue that cites the replaced deadline.

**As-built (provisional, awaiting owner).** Migration `0033_brief_deadlines.sql` records fixture triggers, choices, superseding estimates and receipt evidence. Only `fartex_api` can execute `brief_clock` among runtime roles. The functions pin the search path and revoke public execution. The ledger compares the precomputed fixture choice with the estimate recomputed at runtime using the selected trigger, effective profile, explicit calendar and fixed UTC or SHA-256-pinned TZif data. Corrections withdraw the prior Task 1 source while retaining history. Starter profiles remain disabled. Task 0, authoritative calendars, applicability and disclosure authority, live adapters, release integration and any submission channel remain open.

The final task runs passed 2 named tests and `TestM7DeadlineStarterData`, with 0 failures and 0 skips. Initial failures showed lost elapsed-time bounds across a DST fold, missing recorded awareness and a missing profiles file. The tests caught all six implementation mutations, which were restored. `TestM7DeadlineBranchesAndCalendar` caught a wrong elapsed unit, an ignored holiday and an unclamped calendar-month rollover. `TestM7DeadlineCorrectionsAndAccess` caught a missing same-case basis check, failure to withdraw a corrected clock and omitted receipt evidence.

**Integrated proof for Tasks 1 and 4.** On Linux with Go 1.26.12 and PostgreSQL 17.12, the default suite recorded 2,730 passes, 0 failures and 27 skips including subtests. The `fartex_fake` suite recorded 2,745 passes, 0 failures and 27 skips on the same basis. The Git index test passed separately in both configurations. The remaining 26 skips in each suite required external fixtures or infrastructure outside M7. All M7 tests passed. `go vet`, `gofmt` checks on 10 files, 48 role and backup checks, a seeded 0031 to 0033 upgrade and idempotent rerun, and archive validation passed. A real `pg_dump` and `pg_restore` round trip passed after the comparison normalized implicit default ACLs and sorted catalog entries in byte order.

**Container commands.** `docker run --rm --network none fxm7-db:dev go test ./internal/briefs -count=1 -run '^TestM7Deadline'` and `docker run --rm --network "$FXM7_NET" -e FARTEX_TEST_DB_URL fxm7-db:dev go test ./internal/ledger -count=1 -p 1 -run '^TestM7Deadline'`

### Task 5. Bind a named release decision to exact products and recipients

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Tasks 1–2 and M2 Task 1 **Bind each collection to current authority**. Can run in parallel with Tasks 3 and 6. No lab/model/owner needed for fixture proof. Owner chooses live delegation and any internal schedule policy.

**Files and interfaces.** Create `internal/briefs/release.go`, `internal/briefs/release_test.go`, `internal/ledger/brief_release.go`, `internal/ledger/brief_release_db_test.go` and `internal/ledger/migrations/0029_brief_release.sql`. Modify `internal/ledger/roles.go` and `cmd/fartex-api/migrate.go` for role and migration setup. Reuse the versioned binding pattern of `(reach.Binding).Sign(key []byte) ([]byte, error)` and `Verify(key, tag []byte) error`. No TypeScript change.

```go
type ArtifactRef struct {
    Format, ContentDigest, ByteDigest, RendererRevision string
    Size int64
}
type Artifact struct {
    Ref ArtifactRef
    MediaType, Filename string
    Bytes []byte
}
type Preview struct {
    ID, ProposerID, ProductDigest, BindingDigest, Incarnation string
    Version, PolicyRevision int64
    View ProductView
    Artifacts []ArtifactRef
    Slot *IssueSlot
    ExpiresAt time.Time
}
type ApproveCommand struct {
    CaseID, PreviewID, ExpectedBindingDigest string
    ExpectedVersion int64
}
type ReleaseBinding struct {
    Preview Preview
    ApproverID, DecisionID, ReleaseID, KeyID string
}
type StagePreviewCommand struct {
    View ProductView
    Artifacts []Artifact
    SupersedesID string
    Slot *IssueSlot
}
type Release struct {
    ID, DecisionID, ApproverID, ReleasedBy, BindingDigest, SupersedesID string
    Version int64
    View ProductView
    Artifacts []ArtifactRef
    Slot *IssueSlot
    IssuedAt time.Time
}
type DeliveryReceipt struct {
    ReleaseID, RecipientID, Channel, Status, IdempotencyKey string
    At time.Time
    Basis *EvidenceRef
}
func (b ReleaseBinding) Sign(key []byte) ([]byte, error)
func (b ReleaseBinding) Verify(key, tag []byte) error
func (db *DB) StageBriefPreview(ctx context.Context, actorID string, in briefs.StagePreviewCommand) (briefs.Preview, error)
func (db *DB) ApproveBriefRelease(ctx context.Context, actorID string, cmd briefs.ApproveCommand, key []byte) (briefs.Release, error)
func (db *DB) LastIssuedBrief(ctx context.Context, caseID, audienceID string, kind briefs.Product) (*briefs.IssuedBaseline, error)
func (db *DB) RecordBriefDelivery(ctx context.Context, actorID string, receipt briefs.DeliveryReceipt) error
func (db *DB) ReadIssuedBriefFile(ctx context.Context, caseID, releaseID, actorID, format string) (briefs.Artifact, error)
```

- [ ] Write `TestM7ReleaseBinding` first. Assert any change in canonical text, citations, artifact hash, audience, resolved recipients, channel, expiry, signer, policy or deployment incarnation invalidates the signature. Exercise key rotation and domain separation from collection decisions.
- [ ] Write `TestM7ReleaseLedgerFence` and `TestM7ReleaseAuditIdempotency`. Assert concurrent review/approval, missing or withdrawn support, fabricated claim keys, changed recipient permissions, expired/stale preview and self-approval fail closed on direct ledger calls. Assert raw writes through runtime roles cannot bypass the guard. On retry, one exact valid issue creates one release, one audit entry and one recipient authorization per recipient. A changed payload with the same issue identity fails. An unavailable/ambiguous delivery has its own status.
- [ ] Stage only server-produced exact bytes and projection manifests. Under the case lock and one database-time decision, re-read every selected claim and support row, reconstruct the expected projection and artifact manifest, compare digests, resolve current recipients and audience membership, and check the approver's delegation. Bind one approval and release in the transaction with the audit row, recipient visibility and safe case event. Use a dedicated decision key and constant-time verification. Audit who proposed, approved and issued which version/digest, to which resolved audience/recipients and channel, with time, policy and outcome. Keep recipient and issue history access scoped. Treat portal availability, authenticated download and manually recorded external delivery receipt as distinct events. Unknown delivery stays visible. A correction requires a new review and release with a supersession link and intended affected recipients.

**Container commands.** `docker run --rm --network none fxm7-db:dev go test ./internal/briefs -count=1 -run '^TestM7ReleaseBinding$'` and `docker run --rm --network "$FXM7_NET" -e FARTEX_TEST_DB_URL fxm7-db:dev go test ./internal/ledger -count=1 -p 1 -run '^TestM7Release'`

**As-built (provisional, awaiting owner).** Migration `0034_brief_release.sql` adds synthetic internal portal audiences, immutable previews, named HMAC decisions, releases, recipient grants and separate availability, download and ambiguous status records. The dedicated `fartex_briefs` NOLOGIN role has no service membership or password provisioning. The existing migration command discovers the head automatically. One case-locked decision rechecks current authority, record, support, version, projection and exact artifact bytes. The shared audit records the audience digest and channel. The exact recipient snapshot stays in private history. Reach-managed cases are excluded. `LastIssuedBrief` also requires actor and product to scope history. No delivery channel, auto-release or live delegation. Task 0, live adapters, Task 8 wiring, external receipts and qualification remain open.

All 3 named tests passed with 0 failures and 0 skips after failing on a stub signature and two missing-table checks (42P01). All 9 mutations were caught and restored. Binding tests caught a collection domain, ignored MAC and omitted decision fields after correcting the domain test delimiter. Fence tests caught expired preview acceptance, injected bytes and a wrong key. Retry tests caught changed binding acceptance, missing issue audit and changed receipt status.

### Task 6. Schedule and diff updates against the last issued version

**Goals and requirements.** DG-20, DG-21 and requirement 14. Depends on Task 2 and M3 Task 2 **Fence the queue and bound admission**. Use the Task 5 issued-history interface with a fixture during parallel development and connect the real ledger for integration. No lab/model/owner for fixture proof. Owner chooses cadence, streams and any automated issue setting.

**Files and interfaces.** Create `internal/briefs/schedule.go`, `internal/briefs/schedule_test.go`, `internal/ledger/brief_schedule.go`, `internal/ledger/brief_schedule_db_test.go` and `internal/ledger/migrations/0030_brief_schedule.sql`. No TypeScript change.

```go
type Schedule struct {
    ID, CaseID, AudienceID string
    Revision, AudienceRevision int64
    StartsAt time.Time
    FirstAfter, Every time.Duration
    Enabled bool
}
type Slot struct {
    ScheduleID, CaseID, AudienceID, PreviousReleaseID string
    ScheduleRevision, Generation int64
    DueAt, NextDueAt time.Time
    Record RecordKey
}
func DiffUpdate(previous *IssuedBaseline, current Record, visible []ClaimKey, reasons map[string]ClaimKey, nextDue time.Time) (Delta, error)
func (db *DB) ConfigureBriefSchedule(ctx context.Context, actorID string, in briefs.Schedule) (briefs.Schedule, error)
func (db *DB) ClaimBriefUpdate(ctx context.Context, workerID string) (*briefs.Slot, error)
func (db *DB) CompleteBriefUpdate(ctx context.Context, workerID string, slot briefs.Slot, view briefs.ProductView) error
```

- [ ] Write `TestM7ScheduleDeltaAndBaseline` first. Assert first update reports no prior issue, later update uses the last issue for the same audience stream and policy-safe visibility, and an unissued prior draft is ignored. Assert added, changed, withdrawn and corrected IDs and an explicit no-material-change state. A withdrawal describes the approved reason without disclosing newly restricted details or revoked citations.
- [ ] Write `TestM7ScheduleRetriesAndGaps`. Assert a crash or duplicate job produces one draft per schedule revision and slot, an old generation cannot publish after reconfiguration, a newly issued predecessor invalidates a stale delta preview, and a missed slot is visible with its next due time. Assert the default schedule alone cannot issue or grant recipients access.
- [ ] Calculate slots with the database clock and retry under a leased generation, pinning the reviewed record and authorized predecessor. Reconcile atomic completion with retry by schedule revision and due time. Render provenance and predecessor IDs with the delta. Revalidate a scheduled issue's audience, predecessor and slot in the release gate. Default to queued review. If the owner chooses the signed-slot option, invoke only the existing exact named-approval path with the recorded slot and active policy.

**Container commands.** `docker run --rm --network none fxm7-db:dev go test ./internal/briefs -count=1 -run '^TestM7Schedule'` and `docker run --rm --network "$FXM7_NET" -e FARTEX_TEST_DB_URL fxm7-db:dev go test ./internal/ledger -count=1 -p 1 -run '^TestM7Schedule'`

**As-built (provisional, awaiting owner).** Migration `0035_brief_schedule.sql` starts empty. A named fixture operator must record the exact recipients and cadence. Database-time leases pin generation, reviewed record, missed interval, next due and same-stream issued predecessor. Completion queues one draft for review. Scheduled previews recheck the current revision, completed slot and predecessor. Reviewed correction reasons apply to one predecessor, and corrected issues link to the superseded release. No automatic issue or access grant. The fixture uses reviewed status and blocker claims. Task 0, live stream policy, worker integration and portal gap display remain open.

Both named tests passed with 0 failures and 0 skips after stub failures on the first delta and empty queue. All 6 mutations were caught and restored. Delta tests caught mislabelled corrections, unsupported withdrawal and missing predecessor. Lease tests caught a frozen generation, omitted missed interval and bypassed worker check.

### Task 7. Export safe text and document files

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Tasks 2 and 5 and M3 Task 7 **Harden existing text surfaces and CSV primitives**. No lab or model. Owner selects optional DOCX and approves render pins and notices.

**Files and interfaces.** Create `internal/briefs/export.go`, `internal/briefs/export_test.go`, `internal/briefs/exportdata/brief.typ`, `build/brief-render.Dockerfile`, `deploy/compose/brief-render.yaml` and `scripts/test/m7/exports.browser.mjs`. If the owner chooses DOCX, also create `internal/briefs/export_docx.go` and `internal/briefs/export_docx_test.go`. Consume `safetext.Project(s string, maxRunes, maxBytes int) (safetext.Text, error)` and `(safetext.Text).String() string`. No TypeScript change.

```go
type ExportInput struct {
    Version int64
    View ProductView
}
type Renderer interface {
    Render(ctx context.Context, in ExportInput, format string) (Artifact, error)
}
func Export(ctx context.Context, in ExportInput, format string, renderer Renderer) (Artifact, error)
```

- [ ] Write `TestM7ExportHostileAndRestricted` first. Assert source-controlled markup, external URL strings, template syntax, invisible text and filename controls show as literal text, with no fetching, launch action, source-controlled link, attachment, script, hidden content or unauthorized field in the artifact. Prove that each generated citation link resolves to an authorized evidence or judgement view. Use restricted sentinels to test text, metadata, annotations, payload and error path. Assert an oversized or timed-out render yields no staged artifact.
- [ ] Write `TestM7ExportVersionAndDigest`. Assert visible version and canonical product digest, exact artifact SHA-256 in the release manifest, byte-preserving download, and a failed integrity check when any byte changes. Check frozen texts and template inputs. Require artifact reuse on retry instead of trusting any later re-render to reproduce the approved bytes. If selected, `TestM7ExportDOCXInert` inspects zipped XML for absence of external relationships, fields, macros, embedded files or attacker-controlled metadata.
- [ ] For TXT, apply the bounded Go text projector and use only server delimiters. Feed Typst a closed JSON DTO of projected strings, IDs and fixed labels through the fixed template. Render strings as text and apply field-level direction isolation. Use an offline sandbox with read-only templates, bounded scratch, no provider credentials and no access to case storage. For optional DOCX, pass only server-built text nodes via Pandoc's JSON AST and use a fixed reference document. Use no custom filters or data-supplied paths. Carry the stable, release-safe citation ID beside every claim and print the server-generated citation reference as text in file exports. The portal makes the same reference a clickable authorized link and rechecks access per object. Use the configured portal origin in printed references only when permitted by the audience policy. Visual and browser checks cover the exact qualified document artifact. [Typst JSON data](https://typst.app/docs/reference/data-loading/json/) · [Pandoc JSON format](https://pandoc.org/MANUAL.html#general-options)

**Container commands.** `docker run --rm --network none fxm7-db:dev go test ./internal/briefs -count=1 -run '^TestM7Export'`. Build the renderer lane with `docker build -f build/brief-render.Dockerfile --target test -t fxm7-render:dev .`, then run `docker run --rm --network none --read-only --tmpfs /tmp fxm7-render:dev go test ./internal/briefs -count=1 -run '^TestM7Export'`. Use Task 10's browser image for `docker run --rm --network "$FXM7_NET" -e FXM7_PORTAL_URL fxm7-browser:dev node /tests/exports.browser.mjs`. The renderer lane must fail if any selected renderer is missing.

**As-built (provisional, awaiting owner).** UTF-8 TXT only. The bounded projector neutralizes terminal controls, markup, links and formula starts. The server fixes the delimiters and filename. The file shows its issue version, product SHA-256, cutoff and citation identities. Staging freezes the exact bytes and their SHA-256. Approval reconstructs the manifest, then downloads reuse the stored artifact after entitlement and integrity checks. No new dependency or migration. Typst/PDF and Pandoc/DOCX, their format-specific tests, dependency and licence decisions, authorized portal citation links, browser checks and live qualification remain open.

Both named tests passed with 0 failures and 0 skips after stub failures on metadata and integrity. All 6 mutations were caught and restored. Hostile input tests caught disabled formula neutralization, ignored cancellation and a raised size cap. Version tests caught a changed version label, ignored byte corruption and an incorrect renderer revision.

**Integrated proof for Tasks 5–7 (provisional, awaiting owner).** Linux Go 1.26.12 and PostgreSQL 17.12 (UTF-8, SCRAM, disk-backed). The default suite recorded 2,744 passes, 0 failures and 27 skips. The `fartex_fake` suite recorded 2,759 passes, 0 failures and 27 skips. Both include all 19 M7 tests and subtests, the exact role matrix, two additional upgrade cases and the backup allowlist check. The source export lacked a Git index. Its skipped script-mode test passed separately with the read-only index in both configurations. The other 26 fixture and infrastructure skips remain open in each. Linux vet and gofmt checks on all 14 changed Go files passed.

A seeded 0033 to 0035 upgrade applied two migrations then zero on repeat and retained the original rows. A same-cluster custom `pg_dump`, `pg_restore --list` and restore matched 96 tables and sequences, 145 routines, 84 triggers and 1,207 grant entries. The comparison excluded the physical sequence WAL counter and normalized equivalent AND parentheses on an existing reach constraint. No live stack or delivery service was involved.

### Task 8. Wire the case API and background work

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Tasks 1–7. Align with M4 Task 3 **Serve authorized revisioned graph snapshots and changes** for revisioned case invalidation, and M5 Task 9 **Show the agent roster and analyst controls** for visible degraded state. No lab/model/owner for fixture proof.

**Files.** Create `internal/api/briefs.go`, `internal/api/briefs_db_test.go`, `internal/api/briefs_http_test.go`, `internal/briefs/jobs.go`, `internal/briefs/jobs_test.go`, `web/portal/src/workspace/briefApi.ts` and `web/portal/src/workspace/briefApi.test.ts`. Modify `internal/api/session.go`, `internal/api/events.go`, `internal/api/server.go`, `cmd/fartex-api/main.go` and `deploy/compose/kit.yaml`. Default TXT needs no extra service. Enable the isolated renderer using the Task 7 profile and reviewed local assets.

**Go interfaces.** In `internal/api/briefs.go` use `func (s *Server) registerBriefRoutes()` and handlers with exact parameter list `(w http.ResponseWriter, r *http.Request)` and no return, named in the table below. In `internal/briefs/jobs.go`, define `func RunUpdateWorker(ctx context.Context, jobs UpdateJobs, project func(context.Context, Slot) (ProductView, error), workerID string) error`. `UpdateJobs` exposes the exact `ClaimBriefUpdate` and `CompleteBriefUpdate` signatures from Task 6. Start the leased worker inside the API composition root with narrow queue privileges. Stage rendered previews after server-side resolution of recipients, bytes and manifest. If rendering fails, the failure is visible and the operator may stage a new TXT-only preview.

| Method and path relative to the versioned API | Go handler | Request or result |
|---|---|---|
| GET `/cases/{id}/briefs` | `listBriefs` | Scoped work revision, authorized claims, products, release history and deadlines |
| POST `/cases/{id}/briefs/reviews` | `reviewBriefClaim` | Expected work/claim revisions and accept, edit or reject |
| POST `/cases/{id}/briefs/judgements` | `recordBriefJudgement` | Named analyst rationale bound to exact candidate and work revisions |
| POST `/cases/{id}/briefs/records` | `promoteBriefRecord` | Expected work and reviewed-record revisions |
| POST `/cases/{id}/briefs/previews` | `stageBriefPreview` | Reviewed record, product, audience ID, format enum list |
| POST `/cases/{id}/briefs/releases` | `approveBriefRelease` | Expected preview version and binding digest |
| GET `/cases/{id}/briefs/releases/{release}/files/{format}` | `downloadBrief` | Exact issued file, with release version, content and byte digest headers |
| PUT `/cases/{id}/briefs/schedules/{schedule}` | `configureBriefSchedule` | Stream revision, audience revision, cadence and enabled flag |
| POST `/cases/{id}/briefs/triggers` | `recordBriefTrigger` | Event kind, timing, safe support and prior event ID |
| POST `/cases/{id}/briefs/deadlines` | `setBriefDeadline` | Rule revision, trigger, applicability and exception decision |
| POST `/cases/{id}/briefs/releases/{release}/receipts` | `recordBriefDelivery` | Approved recipient, channel, outcome, time and scoped receipt basis |

**TypeScript interface.** In `briefApi.ts` declare the wire shapes and export the factory below. Response DTOs carry display-safe fields and permission flags only. `ClaimView` carries claim ID/revision, safe text/qualifiers, certainty, authorized support targets and allowed review actions. `BriefsView` carries the current work/record versions, claims, product states, visible schedules, authorized releases and deadline views. Export the corresponding wire types with Go fields mapped under the shared JSON rules. Exclude actor IDs from command bodies, and distinguish opaque recipient IDs from display strings.

```typescript
export type Revision = string;
export type ProductKind = "executive_briefing" | "scheduled_update" |
  "executive_outbrief" | "medium_outbrief" | "extreme_outbrief";
export type ExportFormat = "txt" | "pdf" | "docx";
export type ClaimIdentity = { id: string; revision: Revision };
export type RecordKey = { case_id: string; revision: Revision; digest: string };
export type Ref = { kind: string; id: string; revision: Revision; digest: string; locator: string };
export type ReviewCommand = {
  claim_id: string; expected_work_revision: Revision; expected_claim_revision: Revision;
  action: "accept" | "edit" | "reject"; reason_code: string;
  checked_support: Ref[]; replacement?: DraftClaimInput;
};
export type DraftClaimInput = {
  text: string; qualifiers: string[]; certainty: string; support: Ref[];
  contrary: Ref[]; judgement_id?: string;
};
export type PromoteCommand = { expected_work_revision: Revision; expected_record_revision: Revision };
export type PreviewRequest = { record: RecordKey; kind: ProductKind; audience_id: string; formats: ExportFormat[] };
export type ApproveCommand = { preview_id: string; expected_version: Revision; expected_binding_digest: string };
export type JudgementCommand = {
  claim_id: string; expected_work_revision: Revision; claim_revision: Revision;
  rationale: string; certainty: string; support: Ref[];
};
export type TimeRange = { earliest: string | null; latest: string | null; zone: string; original_offset: string; precision: string };
export type RuleRef = { id: string; revision: Revision };
export type TriggerCommand = { kind: string; at: TimeRange; basis: Ref; supersedes_id?: string };
export type TriggerView = TriggerCommand & { id: string; recorded_at: string };
export type DeadlineCommand = {
  decision_id: string; applicability: "pending" | "applies" | "does_not_apply";
  exception_code?: string; rule: RuleRef; trigger_id?: string; supersedes_id?: string;
};
export type DeadlineView = {
  id: string; rule: RuleRef; trigger_id?: string; decision_id: string; state: string;
  reason_code: string; supersedes_id?: string; due: TimeRange; due_date?: string;
  latest_due_date?: string; calendar_revision: string; tz_revision: string;
};
export type ScheduleCommand = {
  expected_revision: Revision; audience_id: string; audience_revision: Revision;
  starts_at: string; first_after_seconds: number; every_seconds: number; enabled: boolean;
};
export type ScheduleView = Omit<ScheduleCommand, "expected_revision"> & {
  id: string; revision: Revision; next_due_at?: string; missed_slots: number;
};
export type ReceiptCommand = {
  recipient_id: string; channel: string; status: "confirmed" | "failed" | "unknown";
  idempotency_key: string; at: string; basis?: Ref;
};
export type ClaimView = ClaimIdentity & DraftClaimInput & {
  state: "pending" | "accepted" | "rejected"; allowed_actions: ReviewCommand["action"][];
};
export type ArtifactRef = {
  format: ExportFormat; content_digest: string; byte_digest: string; renderer_revision: string; size: number;
};
export type ProductView = {
  record: RecordKey; kind: ProductKind; cutoff: string; digest: string;
  template_revision: string; draft_mode: "plain" | "model_assisted";
  sections: { code: string; claims: ClaimView[] }[];
  update?: { previous_release_id?: string; next_due: string; entries: {
    kind: "added" | "changed" | "withdrawn" | "corrected";
    before?: ClaimIdentity; after?: ClaimIdentity; reason?: ClaimIdentity;
  }[] };
};
export type AudienceView = {
  id: string; revision: Revision; handling: string; channel: string;
  recipients: { id: string; display: string }[];
};
export type ReleasePreview = {
  id: string; version: Revision; binding_digest: string; expires_at: string;
  view: ProductView; audience: AudienceView; artifacts: ArtifactRef[]; can_approve: boolean;
};
export type ReleaseView = {
  id: string; version: Revision; view: ProductView; artifacts: ArtifactRef[]; issued_at: string;
  decision_id: string; approver_id: string; released_by: string; binding_digest: string;
  audience: AudienceView; supersedes_id?: string; delivery: { recipient_id: string; state: string }[];
};
export type BriefsView = {
  work_revision: Revision; record?: RecordKey; claims: ClaimView[]; products: ProductView[];
  audiences: AudienceView[]; releases: ReleaseView[]; schedules: ScheduleView[]; deadlines: DeadlineView[];
};
export function createBriefApi(request: ReturnType<typeof transport>): BriefApi;
export interface BriefApi {
  list(caseId: string): Promise<BriefsView>;
  review(caseId: string, input: ReviewCommand): Promise<{ work_revision: Revision }>;
  judgement(caseId: string, input: JudgementCommand): Promise<Ref>;
  promote(caseId: string, input: PromoteCommand): Promise<{ key: RecordKey }>;
  preview(caseId: string, input: PreviewRequest): Promise<ReleasePreview>;
  approve(caseId: string, input: ApproveCommand): Promise<ReleaseView>;
  fileUrl(caseId: string, releaseId: string, format: ExportFormat): string;
  schedule(caseId: string, scheduleId: string, input: ScheduleCommand): Promise<ScheduleView>;
  trigger(caseId: string, input: TriggerCommand): Promise<TriggerView>;
  deadline(caseId: string, input: DeadlineCommand): Promise<DeadlineView>;
  receipt(caseId: string, releaseId: string, input: ReceiptCommand): Promise<void>;
}
```

- [ ] Write `TestM7HTTPCaseAndRecipientScope` and `TestM7HTTPStaleAndSafeResponse` first. Assert case membership and explicit role on reads/writes, nonrecipient download denied, revocation hides content and invalidates stale previews, unsupported direct release returns an error, mismatched path/payload rejected, strict body and paging limits, attachment/nosniff headers, and no IDs or free text leaking to another case via SSE or errors.
- [ ] Write `TestM7HTTPWorkerAdmission`. Assert a worker cannot approve, staff cannot bypass the immutable release table by posting raw bytes, draft failures keep the case visible, and a crash after committing is retried without issuing twice.
- [ ] Write `"M7 preserves exact wire revisions and scoped file URLs"` in `briefApi.test.ts`. Assert decimal revision strings survive transport unchanged, request bodies omit actors, and generated file URLs encode the case, release and fixed format without borrowing a source-supplied path.
- [ ] Hook the versioned handlers and safe invalidate-only SSE events into the existing case lifecycle. Build typed DTOs from scoped reviewed projections. Citation links resolve by authorized object identity, and expose a sanitized supporting record or reviewed judgement. Use the Task 7 download headers and record authenticated retrieval with the artifact digest. Serve exact bytes only after current case, release and recipient checks. Use existing request authentication, not caller-supplied actor information.

**Container commands.** `docker run --rm --network "$FXM7_NET" -e FARTEX_TEST_DB_URL fxm7-db:dev go test ./internal/api ./internal/briefs -count=1 -p 1 -run '^TestM7HTTP'` and `docker run --rm --network none fxm7-portal:dev npm test -- src/workspace/briefApi.test.ts`

**As-built (provisional, awaiting owner).** The API registers all eleven routes and a scoped citation lookup. Each requires a session, an active investigator and a current fixture assignment on an open case outside Reach. Under `/api/v1/cases/{id}/briefs` the permissions are as follows.

| Permission | Routes |
|---|---|
| Read as assigned proposer, approver or recipient | GET root and GET `/citations/{kind}/{ref}` with revision and digest. Only visible claim, preview or release references resolve. |
| Review as proposer | POST `/reviews`, `/judgements`, `/records`, `/previews`, `/triggers`, `/deadlines` and PUT `/schedules/{schedule}`. Preview and schedule target the assigned audience. |
| Approve as the named audience approver | POST `/releases` and `/releases/{release}/receipts`. The approver is distinct from the proposer. Manual portal receipts record unknown or failed status only. |
| Download as a currently entitled issued recipient | GET `/releases/{release}/files/txt` with authenticated retrieval audit and byte digest. |

Case events invalidate with an empty payload. Migration `0036_brief_portal.sql` adds six triggers and five functions with pinned search paths and no PUBLIC execution. The API and briefs roles can execute `brief_access`. Only the briefs role can execute `brief_snapshot` and `brief_support` among service roles. The briefs and queue roles can execute `brief_queue`. Only triggers invoke `brief_invalidate`. The new NOLOGIN `fartex_brief_worker` role can read schedules, update due and retry times, read and insert slots and update lease, generation, worker, slot and draft columns. It cannot issue. The API composition root accepts separate fixture pools and a release key. The default kit supplies none. No kit change, automatic release, outbound delivery or renderer. TXT only.

The three named HTTP tests failed on missing routes (404) and passed after wiring. All nine mutations were caught and restored. Scope caught leaked SSE payload, inline disposition and incorrect byte digest. Stale and safe response caught excessive body size, noncanonical revisions and a mismatched case. Admission caught PDF acceptance, wrong approver and wrong binding. The worker loop also caught a wrong claimant, lost lease and wrong completion identity. The named TypeScript test failed under `tsc` against stub types and then passed. It caught numeric revisions, an actor field and a missing case URL segment. Vitest's existing transport assertions passed even with stub types. Only wire types ship. The runtime client, screens and browser checks remain open for Task 9.

The integrated checks passed 62/0/0 including 30 M7 tests and subtests, role matrix, upgrade and backup checks. Portal tests passed 1,020/0/0 with a 189,421-byte entry chunk. The seeded 0035 to 0036 upgrade applied one migration and zero on repeat. The same-cluster custom dump and restore matched 96 tables and sequences, 150 routines, 90 triggers and 1,221 grants after the Task 5–7 comparison normalizations. Task 0, live M6 adapters, authority and credential provisioning, deployment, confirmed delivery, other formats and live qualification remain open.

**Integrated proof for Tasks 3 and 8 (provisional, awaiting owner).** Linux Go 1.26.12 with PostgreSQL 17.12 recorded 2,756 passed, 0 failed and 27 skipped by default and 2,771 passed, 0 failed and 27 skipped with `fartex_fake`. Both include all 30 M7 checks and subtests. The Git index check passed separately in both configurations with a read-only index. The other 26 fixture and infrastructure checks remain open. API race tests passed 225/0/0. Linux vet, gofmt on 28 Go files, TypeScript and portal size checks passed. No live model or deployed worker was exercised.

#### As-built review fixes

Both regressions failed on 0037 and passed after the fixes. The tests caught 6/6 mutations.

- `TestM7DeadlineSnapshotAfter257Revisions` returned 257 revisions for one lane, exceeding the reviewer snapshot limit. Migration `0038_brief_review_fixes.sql` keeps history, selects the latest revision per lane before checking access and returns at most 256 eligible deadlines. A failed clock read leaves deadlines empty and other sections available.
- `TestM7AudienceHistoryAfter129ScheduledUpdates` missed the first executive briefing because product versions determined the audience order. History now sorts by stored issue time descending, then release ID, before taking 128 rows. Per-product lookups still use version.

Linux Go 1.26.12 and PostgreSQL 17.12 recorded 2,804/0/26 passed/failed/skipped by default and 2,819/0/26 with `fartex_fake`. Both runs included 32 M7 checks with the two regressions, the automatic upgrade from 0037 and a passing Git index check previously skipped in-suite. API race tests passed 225/0/0. Linux vet and gofmt were clean. The role matrix and backup dump allowlist passed. The seeded 0037 to 0038 upgrade applied one migration and zero on repeat. Dump and restore matched 97 tables and sequences, 150 routines, 90 triggers and 1,229 grants.

### Task 9. Review claims, approve releases and show clocks in the portal

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Task 8, M3 Task 7 **Harden existing text surfaces and CSV primitives**, and M4 Task 6 **Surface the decision that needs attention**. Develop against Task 8's frozen DTOs if those integrations are still merging. No lab/model/owner for fixture proof.

**Files and interfaces.** Create `web/portal/src/workspace/BriefsPanel.tsx`, `BriefReview.tsx`, `BriefRelease.tsx`, `NotificationDeadlines.tsx` and `briefs.test.tsx` under that same workspace directory. Modify `web/portal/src/workspace/CaseWorkspace.tsx`, `viewSelection.ts`, `web/portal/src/styles/app.css` and `web/portal/src/events.ts`. Reuse `Safe`, `showParts(s: string, max?: number): TextPart[]` and revision-check affordances in `ReachApproval.tsx`. The server handlers in Task 8 are unchanged.

```typescript
export function BriefsPanel(props: {
  caseId: string; api: BriefApi; live: LiveState; accessEpoch: string;
}): React.JSX.Element;
export function BriefReview(props: {
  view: BriefsView; decide: (input: ReviewCommand) => Promise<void>;
  openSupport: (ref: Ref) => void;
}): React.JSX.Element;
export function BriefRelease(props: {
  preview: ReleasePreview; accessEpoch: string; current: boolean;
  approve: (input: ApproveCommand) => Promise<ReleaseView>;
}): React.JSX.Element;
export function NotificationDeadlines(props: {
  deadlines: readonly DeadlineView[];
}): React.JSX.Element;
```

- [ ] Write `"M7 reviews each claim with scoped support and invalidates an edited approval"` first. Assert evidence and judgement open in one action, display accepted/edited/rejected/pending states and uncertainty, stale or revoked preview closes on access epoch or revision change, and approve submits the displayed version and digest once.
- [ ] Write `"M7 shows all product depths, issued delta baseline and uncertain deadlines"` and `"M7 renders hostile brief fields as inert text"`. Assert shared claim identity/qualifiers at all depths, pending/inexact clocks show zone, bounds and the tracking-aid language, scheduled updates identify the prior issue and next time, and hostile values cause zero DOM execution, requests or unauthorized navigation.
- [ ] Put Briefs in the case navigation. Show evidence cutoff, draft mode, pending review, relevant due change, supersession and recipient delivery status. Keep claim review and exact release preview within the same workspace. Show resolved audience and channel, artifact formats/digests and expiry before one deliberate approval action. Use permission-aware controls and retain the release history projection for authorized viewers.

**Container command.** `docker run --rm --network none fxm7-portal:dev npm test -- src/workspace/briefs.test.tsx src/workspace/ReachApproval.test.tsx src/hostileText.test.tsx`

**As-built (provisional defaults, awaiting owner review).** The case rail and command palette open a lazy-loaded Briefs workspace with five keyboard-accessible routes under `/briefs/{claims,reports,previews,deadlines,history}`. Each view has its own loading, empty and error states. A `DataTable` and inspector pair status badges and actor labels with raw details and copyable identifier chips. The Claims inspector explains why Accept is disabled until a supporting reference exists and the reviewer has opened all supporting and contrary evidence.

Reviewers can promote reviewed work and stage TXT. Reports show citations for all five products, the prior issued baseline and the next update. Previews show the projected product, recipients, channel, expiry and digests. One submission by the named approver pins the displayed version and binding. Access, connection or snapshot changes close the review. Deadlines show the most urgent estimates first, retaining uncertainty, time zones and date-only bounds. History shows supersession, recipient status and scoped TXT links. Automatic release stays off.

**Portal checks.** Two suites failed before the changes. All 1,048 portal tests across 81 files now pass. TypeScript (`tsc`) and the production build passed with an initial entry of 189,824 bytes against the 190,000-byte limit. The earlier implementation caught all 18 isolated mutations, which were restored. That mutation run predates these changes.

**Browser checks.** In a sealed Chromium kit, `scripts/test/m7/briefs.browser.mjs` passed 31/31 checks across light and dark themes with zero off-origin requests. The harness used synthetic case-scoped brief responses. All 18 masked 1440×900 screenshots at `.private/status-page/shots/m7-<view>-<theme>.png` were inspected. Owner review was pending at capture. On 2026-12-16 the owner found the briefs and reports screenshots shown on the private status page acceptable. This visual review leaves qualification open.

**Go checks.** The two time provenance fixtures now use `Pacific/Auckland`. All 32 M7 tests and subtests passed in both full Go suites against PostgreSQL 17.12. The default suite recorded 2,939 passes, 1 failure and 29 skips. The `fartex_fake` suite recorded 2,858 passes, 1 failure and 29 skips, plus two package build failures. Both runs failed `TestRunnableScriptsHaveExecutableIndexMode` because eight existing scripts had Git mode `100644`. Concurrently added M5 tests in `internal/agents/m5exit` and `internal/gateway/qualify` referenced undefined exercise types during the tagged run. Both skip lists contained the prior 26 skips and three private M9 fixtures.

**Open work.** The API is unchanged. It exposes projected claims and artifact digests but omits original TXT bytes from previews. The default kit lacks brief service provisioning. Live qualification, the signed threshold record, live profiles and PDF/DOCX dependencies remain open.

### Task 10. Score S9 replay and qualify the M7 exit

**Goals and requirements.** DG-20, DG-21 and requirements 13–15. Depends on Tasks 0–9, M5 Task 7B **Replay recorded investigations without provider calls**, and M6 Tasks 6 **Verify effects and preserve independent evidence**, 10 **Project the audit trail and approval API**, and 13 **Qualify the defender workflow and record exit**. Synthetic validation needs no lab or live model. Reviewer calibration and thresholds need the owner and independent reviewers. The exit needs the authorized M6 lab case. A separate optional live drafting lane needs the owner and an approved, qualified gateway model.

**Files and interfaces.** Create `internal/briefs/eval/score.go`, `score_test.go`, `replay_test.go` and `testdata/s9-v1.json` under `internal/briefs/eval/`. Create `scripts/test/m7/Dockerfile`, `fixture.compose.yaml`, `exit.browser.mjs`, `run.sh`, `verify-release.mjs` and `verify-release.d.mts` under `scripts/test/m7/`. The browser runner reuses the S4-registered browser candidates only after exact-artifact review. Use S9's frozen synthetic inputs and annotations.

```go
// Package eval.
func RunReplay(ctx context.Context, bundle Bundle, adapter ReplayAdapter) (Evaluation, error)
func Score(bundle Bundle, emitted []EmittedArtifact, labels []Annotation) (Scorecard, error)
func Agreement(first, second []Annotation) (AgreementReport, error)
```

```typescript
// Browser runner contract, consumed by native JavaScript test entry points.
export function verifyRelease(release: ReleaseView, files: readonly FileReceipt[]): Promise<ExitChecks>;
```

`Bundle` is the frozen S9 case record plus the expected artifact and request manifest. `ReplayAdapter` exposes `Replay(ctx context.Context, requestDigest string) (RecordedTurn, error)` with the M5 replay adapter and terminal state recorded. `EmittedArtifact` binds product, version, bytes digest and claim map. `Annotation` contains the stable span or unit key, score family, label, and referenced evidence revision. `Scorecard` and `AgreementReport` carry named numerators/denominators, diagnostics and computed values or N/A. `FileReceipt` holds format, digest and exact received bytes. `ExitChecks` carries each named boolean check, mismatch details and product versions. The score fixture and test runner never contain the live case record.

- [ ] Write `TestM7EvalMeasuresAndAgreement` first. In intentionally flawed variants assert the expected unsupported, contradicted, qualifier-loss, omission, time and deadline counts and denominators. Exercise all three depth pairs, no-denominator behavior and independent reviewer label agreement, including undefined kappa. Freeze sample selection before the scored run.
- [ ] Write `TestM7EvalRecordedAndFallback`. Assert replay refuses missing or mismatched turns and makes zero live provider calls. Assert deterministic operation in both lanes when seeded with the same facts, and require exact artifact digest for pinned labeled output. Verify draft-stage unsupported content stays separate from eligible or released claims.
- [ ] Write browser scenarios `"M7 five products share one reviewed record"`, `"M7 refuses stale or unsupported release"` and `"M7 release recipients and exports are scoped"`. Assert all product versions, three pair checks, the authority boundary and retrieval receipts. Use hostile, restricted and timing probes in the synthetic lane. Capture an independent manual review of the final file contents, material qualifiers and true scope in the M6 lane.
- [ ] Implement the fixture controller and report, compare qualification scores to signed thresholds, record rates and artifacts by lane and preserve audit evidence. Keep any provider timeout/fallback result in its own lane with route and spend described before model calls, per M5/S3. Record missing or skipped checks as open.

**Container commands.** `docker run --rm --network none fxm7-db:dev go test ./internal/briefs/eval -count=1 -run '^TestM7Eval'`. Build the browser image with `docker build -f scripts/test/m7/Dockerfile -t fxm7-browser:dev .`. Use `docker run --rm --network "$FXM7_NET" -e FXM7_PORTAL_URL fxm7-browser:dev node /tests/exit.browser.mjs` for the authorized fixture or live-case lane configured by the controller below.

**As-built (provisional, awaiting owner).** Qualification is **blocked: thresholds unset** pending an owner-signed record. Automatic release stays off. The Go scorer uses frozen synthetic annotations for support, omission, pair disagreement, timing, deadline and reviewer agreement measures. Recorded replay uses a fake gateway and deterministic fallback with pinned TXT artifacts. Draft observations stay separate from reviewed and released results.

The offline browser controller checks five synthetic releases, all three depth pairs and scoped TXT receipts against a separate fixture oracle. Chromium uses a synthetic document with intercepted retrievals. The Node-only lane skips Chromium. Neither lane exercises the deployed portal, approval service or live M6 case. Independent reviewer calibration and adjudication, PDF/DOCX dependencies and qualification, live M6 evidence and manual file review remain open.

For the offline lane, preload the reviewed final image from `build/browser.Dockerfile` as `fxm7-browser-base:dev`, then build with `docker build --pull=false --network none -f scripts/test/m7/Dockerfile -t fxm7-browser:dev .` and run `docker compose -f scripts/test/m7/fixture.compose.yaml run --rm fixture`. The controller emits JSON on stdout and refuses live inputs. The planned networked commands above and M6 outline below remain unavailable.

## What can be verified without the lab or a live model

- Run the fixture container lanes to verify records and citation guards, all five deterministic templates and outbrief comparisons, draft-only gateway payload, recorded model output and fallback.
- Exercise concurrent review and release, recipient and case isolation, signed-version invalidation, audit/delivery retries, live case invalidation, hostile text projection and offline artifact safety.
- Use a frozen clock and controlled expected results to prove scheduling, delta baselines, timezone and calendar branches, revised triggers, omission/unsupported scoring and reviewer agreement.
- These proofs apply to the tested fixtures and artifacts. The master M7 exit still requires the actual M6 case. An optional live-model qualification supplies separate evidence about a specific provider route.

## M7 exit test

**Entry conditions.** Use the authorized M6 run's persisted case and independent truth record, with verified M6 containment evidence and actual collection coverage. Use the private runbook and S1/owner authorization if the M6 run has to be obtained. Keep model egress off in the deterministic exit lane. Resolve applicable notification profiles and pre-register permitted fixture recipients inside the case. The controller uses the authenticated lab portal and a private case reference supplied at run time. It must fail on missing M6 evidence and cannot substitute replay for the live case.

**Runnable outline.** Task 10 implements `scripts/test/m7/run.sh` as the container entry point for the following two lanes. The test controller supplies approved settings and current sessions out of band. Test artifacts are stored at an authorized output location, and the lab lane uses the existing authorized instance.

```sh
# On the disposable fixture network using fixed synthetic inputs.
docker run --rm --network "$FXM7_NET" -e FXM7_PORTAL_URL fxm7-browser:dev /tests/run.sh fixture

# Against the approved portal and M6 case, with live-model access disabled.
docker run --rm --network "$FXM7_NET" -e FXM7_PORTAL_URL -e FXM7_CASE_REF fxm7-browser:dev /tests/run.sh m6-case
```

- [ ] Seed two sequential reviewed cutoffs from the M6 record's history. Stage and issue the first scheduled update to the authorized stream. Review the later record with the named analyst, including incident scope, verified effect, unresolved coverage and deadline decisions. At the final cutoff produce the scheduled update and the other four products from that same reviewed revision, verifying the delta uses the first issued update.
- [ ] For each final product open its claim review, follow an authorized support or marked-judgement link for every assertion, and exercise one accepted, edited and rejected candidate across the workflow. Freeze the exact review and product/format digests. Try approving a stale preview and an unsupported claim, and require no new release or recipient access.
- [ ] Capture five named approvals and issue the five products. Confirm authorized recipients can read their exact version, downloaded bytes match the recorded artifact SHA-256, restricted data is absent, and audit shows who released what to whom and when. Confirm an unauthorized identity cannot retrieve the artifacts.
- [ ] Compare every shared topic in all three outbrief pairings for wording meaning, certainty, timing, limits and support. Cross-check the release output against the reviewed source and separate M6 evidence. Log the coverage, counts, errors and omissions with fixture/lab origin and checkpoint.
- [ ] Pass the master exit only when all five communication products are produced from the M6 run, there is no unsupported claim, and the three outbriefs agree. Attach adjudicated S9 results and separate model qualification only for the lanes actually executed.


