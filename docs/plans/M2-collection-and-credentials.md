# M2 Collection and Credentials Implementation Plan

**Owner record, 2026-12-16.** The owner selected [Option A](../decisions/custody-service-split-proposal.md) for custody signing in a separate container with its own login and key over a local socket. A newer release must restore and upgrade an older backup in one step. This is not yet implemented. After a database restore, cancel every restored pending or approved request. The analyst must submit a new request and obtain fresh approval against a new preview. Existing separation of duties still applies. Implementation and verification are separate work. Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked.

> **For implementation:** Use superpowers:subagent-driven-development after owner review. Write the listed tests first. Run each task's container command before and after the change. A missing fixture or skipped required test leaves that check unverified.

From one case screen, an analyst can request, approve, stop and review a bounded collection. The investigator can propose a collection from a registered source. A dedicated collection executor performs approved reads with a brokered credential. It sends evidence to the existing store and custody ledger.

The plan uses Go, PostgreSQL, React, Compose and the pinned headless Velociraptor integration. The broker backend and initial cloud or SaaS source need owner decisions.

Apply the [owner requirements](../owner-requirements.md), [design goals](../design-goals.md) and [implementation plan](../implementation-plan.md) in that order. Use the [M1d plan](M1d-model-gateway-and-investigator.md) and [M1e plan](M1e-install-and-deploy.md) for the baseline. Owner numbers below refer to the numbered requirements.

## Exit test

> Evidence is collected from each Windows version in the lab, from the directory, from a Linux test host and from a kind cluster, using brokered credentials that never appear in logs, the portal or model context.

Owner 19 also requires the live ARTEX exercise in the isolated lab. Wait for the S1 isolation decision and owner authorization for the exercise. Verify isolation before each run. State the expected model spend before an exercise using a model. Check the M1 Windows path from observed activity to preserved records, findings and the graph against independently recorded expectations. Synthetic fixtures and timestamp-preserving replay qualify the defender workflow before the exercise. Record native macOS and the chosen cloud or SaaS adapter separately because they are M2 deliverables outside the quoted exit list. Mark missing access and untested versions explicitly.

## Scope and rules

- M2 covers collection only. The catalogue contains fixed defensive reads and bounded import operations. The M6 containment executor, mutation credentials and containment approval tiers stay in M6. Full memory or disk imaging, privileged Kubernetes acquisition, broad mailbox export, packet capture and custom artifact authoring need separate scope and qualification.
- Use the PostgreSQL case ledger and the existing evidence store as the record of authority and custody. Keep originals, manifests and custody receipts beyond the lifetime of workers. Keep upstream tools private. Every required analyst step, including handling a blocked or partial job, happens in the case portal.
- Prefer independent off-host exports and previously enrolled endpoints. Offer a small live triage profile for records at risk of disappearing. Plan for rolling log retention, short-lived process state and disappearing workloads. Record expected collection effects such as source audit entries, temporary files or load, and explain what stopping can still prevent.
- A collection grant authorizes acquisition alone. Case access, local processing, model processing, download and release each require their own permission. Apply source restrictions before any preview, count, event, export or model view. Apply the source owner's retention and holds to originals, copies and the keys needed to read them.
- The investigator proposes work through a typed tool. The policy, broker and executor enforce scope regardless of who requests it or which provider is used. Local collection, evidence inspection and stopping must work with the model unavailable. Owner 5 selects the owner's Claude access and owner 26 requires provider choice. Keep M1d's gateway as the only route.
- M2 ships only dependencies that pass the licence gate for the exact artifact and use. Record version, licence, notices and source obligations in `docs/decisions/S4-licence-register.md` before adoption. Existing source APIs and customer-provided exports may supply evidence. Keep the default usable without paid-only features.
- Use a separate database login for each service that needs one. Runtime logins own no tables and have neither superuser nor predefined `pg_*` roles. Keep `custody_events`, `case_events` and `audit_log` append-only. Apply migrations through `ledger-init`. Keep source secrets off the database connection and out of job payloads.
- Preserve the one-step installer, generated defaults, named preflight remedies and rollback. Measure DG-1 at 15 minutes cold and 2 minutes warm. Keep the first-run wizard at five questions or fewer. Prove installation from the offline bundle. Qualify collection targets and deployment hosts separately.

## M1 baseline

| Area | What M2 can reuse | What remains unverified |
|---|---|---|
| Enrolled collection | The collector drives pinned Velociraptor v0.77.4 headlessly with fixed Windows and Linux profiles and bounded transfers. Its reader and transfer identities have the same effective rights at that pin. Enrollment is inventory input. | The M1b record covers a disposable Linux endpoint. It leaves live Windows artifact results and flow recovery after a Velociraptor restart open. Independently verify an enrolled identity before it becomes eligible for M2. |
| Evidence and cases | The ledger already has jobs, hashed evidence, custody, audit, case events and scoped investigator queries. Chainsaw consumes preserved Windows event logs. Reuse evidence IDs for findings and the graph. | Native sources outside the Windows path need acquisition and lineage in M2. Broader normalization and analysis belong to M3. The live Windows chain is still open. |
| Investigator | M1d has typed tools, a provider-neutral gateway, bounded turns, run identity checks and a fake-provider stack result. Preserve the existing provider interface, run attribution, stop behavior and wrapped data format. | A real provider was outside that result. Existing evidence and collection tools include source-supplied fields. Verify all model projections that can expose M2 data. Gateway redaction knows configured provider secrets and is insufficient for evidence or source secrets. |
| Installer | M1e records local Docker and Podman install, offline bundle, backup and restore, and SSH lanes. Reuse journaled rollback, install ownership, image checks and private secret-file copies. | M1e records a failed full exit run and a later passing Alpine lane rerun with the unsigned release finding still open. Some Podman lanes used test network rules. Clean Windows and macOS installs, arm64 images, release signing and publication remain unverified. |

## Shared contracts

Names are proposed. Task 0 records the owner's decisions on policy and source choices.

- `reach.Scope` binds tenant, case, purpose, target ID and revision, profile ID and revision, policy revision, absolute UTC source window, expiry and limits. Limits cover requests, pages, objects, bytes, deadline and concurrent work. The target revision fixes canonical destination and peer, logical source identity, allowed boundary, credential binding and credential revision. A registered source has an accountable owner, authority record, eligible operations, retention and expected coverage. Treat IDs read from evidence as untrusted hints until checked against the registry.
- `reach.Request` holds the scope, requester, request revision, optional reason and decision state. A preview uses server-owned fields. `reach.Grant` binds the named approver and recorded authority to a digest of the exact scope and preview revision. A grant creates one collection and one job. Scope or authority changes require a new approval. A bounded recovery attempt can continue the same job inside the same grant if there is a safe checkpoint, current authority and remaining budget.
- `reach.Execution` binds collection, job, worker identity and current lease generation. The job carries only a collection ID. `broker.Open(ctx, execution) (broker.Connection, error)` loads authoritative scope and creates an authenticated session for the approved destination. The executor gets a restricted client or session with `Close() error`. It cannot serialize or retrieve a credential. Validate peer identity before authentication and verify logical source before accepting results. Check the grant and live lease before opening, resuming, reading further and committing.
- A connector implements `Collect(ctx, conn broker.Connection, scope reach.Scope, sink reach.Sink) error`. `reach.Sink.Put(ctx, item reach.Item, r io.Reader) error` stages native bytes with stable source identity, object key and version, source time and optional source checksum or signature. `reach.Sink.Checkpoint(ctx, cursor reach.Cursor, coverage reach.Coverage) error` records committed progress under the current lease. Source cursors remain private. Report complete, empty within verified coverage, partial, denied, unsupported, failed and stopped distinctly. Keep an unknown coverage state.
- A restricted custody channel takes suspected secret-bearing evidence. Seal the unchanged original and expose only an authorized safe receipt. Notify the designated owner to assess and rotate the exposed credential. Discovery never creates a broker binding. When classification is uncertain, keep the material restricted. A digest verifies captured bytes. Coverage comes from source checks and recorded gaps.

## Model context boundary

Keep credential values out of every model request and transcript. This includes passwords, API keys, certificates' private keys, session cookies, bearer or refresh tokens, recovery material and sensitive connection details such as broker references, lease tokens and authenticated URLs. Keep discovered secrets and their sealed evidence out too. Never send raw or unredacted evidence, memory or disk images, sample binaries, full exports, raw connector output, headers or errors. Treat filenames, logs, source messages, request reasons and extracted text as potentially hostile and secret-bearing.

Project M2 data locally to a bounded allowlist of case-approved fields, such as opaque evidence IDs, approved aliases, fixed status codes and coverage summaries. Apply source and processing permission before including an ID or count. Use the M1d wrapped data format for any separately approved, minimized excerpt. Drop uncertain content before it can enter context, provider state, history or traces. Review the existing evidence, collection, finding, occurrence, entity, graph and citation projections as well as the new tools. Keep provider credentials at the gateway and source credentials at the broker and its approved connection boundary. M2 adds no hosted browsing, file upload, MCP or executable tool.

## Future container test setup

These commands are for implementation and qualification. Use only disposable project resources and synthetic secrets for automated tests. Stage a reviewed source snapshot for image builds. Omit private material, live state, credentials and other agents' edits from the build context.

Build the Go runner with `docker build -f build/api.Dockerfile --target dbtest -t fartex-m2-dbtest:dev .`. Use the PostgreSQL 17 setup documented in that Dockerfile on a unique network named by `M2_TEST_NETWORK`. Export `FARTEX_TEST_DB_URL` for that disposable database and check that required database tests ran. Commands below use a POSIX shell on the test host. For browser tests, build the existing `portal` target as `fartex-m2-portaltest:dev` from the same snapshot. Task 6 adds the kind driver and Task 8 adds the full-stack runner. Use the matching M1e engine lanes for installer checks. Each task gets a fresh functional review. The tasks marked below also need an independent security review.

## Tasks

### Task 0. Qualify candidates and record the decisions

**Serves** DG-2, DG-3, DG-10, DG-12. Owner 6, 8, 9, 10, 16–19, 24, 27.

**Files and interfaces.** Create `docs/decisions/S5-secret-store.md`, `docs/decisions/M2-collection-scope.md`, `docs/decisions/M2-endpoint-collection.md`, `docs/decisions/M2-directory-and-log-export.md` and `docs/decisions/M2-kubernetes-collection.md`. Update the S4 register for selected components. Create `deploy/collector/qualification/matrix.json` and `deploy/collector/qualification/matrix_test.go`. Each matrix row records source and supported version, catalogue operation, identity proof, minimum privileges, permitted fields, method effects, fixture provenance and status (fixture, disposable real source, authorized live source, blocked or untested). Keep actual source registration and access records in protected deployment state.

- [ ] `TestM2MatrixListsSourcesAndLimits` requires at least one profile or explicit gap for each M2 source and a permissions and coverage record for each profile.
- [ ] `TestM2MatrixRejectsUnsupportedClaims` rejects live status from fixtures, missing fixture provenance, an unknown peer identity, and a candidate that requires broader rights than the profile.
- [ ] Compare OpenBao and embedded storage on bootstrap, unlock, scoped issue, recovery and rollback. Decide whether M2 uses the master plan's proposed OPA evaluator or a small collection-only policy with the same fail-closed contract. Keep grant and job creation transactional in either case. Test candidate endpoint privileges, directory and export entitlements, and Kubernetes audience and scope. Record what was measured and take the matrix and pending decisions to the owner before feature coding.

**Container command.** `docker run --rm fartex-m2-dbtest:dev go test ./deploy/collector/qualification -count=1 -run '^TestM2Matrix'`

**Independent security review required.** Review the proposed authority, policy, secret and execution boundaries before locking the contracts.

### Task 1. Bind each collection to current authority

**Serves** DG-8, DG-10, DG-11, DG-12, DG-14. Owner 4, 6, 8, 9, 11.

**Files and interfaces.** Create `internal/reach/{scope,policy,policy_test}.go` and `internal/ledger/{reach,reach_db_test}.go`. Add the next numbered migration after the current head. Update `internal/ledger/{collections,jobs,roles_db_test,roles_upgrade_db_test}.go`. Reuse job leasing and case event transactions. Add `RequestReach(ctx, scope, actor, reason)`, `ApproveReach(ctx, caseID, requestID, revision, actor)`, `DenyReach` and `RevokeReach` on the ledger. Derive actors from authenticated identity. Issue a grant and queue its job with the audit event in one transaction. Persist policy and target revisions and stamp expiry against the database clock. Authenticate the approval binding for verification by the broker and executor. Fail closed on a tampered binding or unavailable policy or audit store. Restrict the agent role to a pending proposal bound to its active run. Existing enrolled routes retain their contract and cannot access new targets or brokered profiles.

- [ ] `TestM2PolicyRejectsUnboundScope` refuses invented targets, excess bounds, wrong case or tenant, wrong policy, changed peer, profile or credential revision, expired authority and revoked case membership. Missing policy or an invalid approval binding denies execution.
- [ ] `TestM2ApprovalIsAtomicAndSingleUse` races approvals and requires one grant, job and decision event. It forces a transaction failure and verifies all three writes roll back.
- [ ] `TestM2RolesAndUpgrade` proves identical restrictions on fresh and upgraded ledgers. Agent, connector and API roles cannot bypass decisions or edit custody or audit. The enrolled route cannot dispatch a brokered operation.
- [ ] `TestM2StopAndExpiryInvalidateGrant` checks queued and active work, stale lease generations, and the immutable decision record after a stop or expiry.

**Container command.** `docker run --rm --network "$M2_TEST_NETWORK" -e FARTEX_TEST_DB_URL fartex-m2-dbtest:dev go test ./internal/reach ./internal/ledger -count=1 -p 1 -run '^TestM2(Policy|Approval|Roles|Stop)'`

**Independent security review required.** Review policy, case and tenant enforcement, transactions and role grants.

### Task 2. Broker credential use and recovery

**Serves** DG-1 to DG-4, DG-11, DG-12, DG-22. Owner 4, 8, 9, 10, 16, 17, 20, 27.

**Files and interfaces.** Create `cmd/fartex-broker/main.go`, `internal/broker/{broker,backend,broker_test}.go`, the S5 adapter and `build/broker.Dockerfile`. Add `internal/launcher/{credential,credential_test}.go`. Update `internal/launcher/{compose,install,up,backup,restore}.go`, `deploy/compose/{kit,podman}.yaml`, `scripts/release/build.sh` and `cmd/fartex-api/migrate.go` if a login is added. Implement `broker.Open` and `Close`. Add privileged launcher commands to register, rotate and revoke a binding. Read material by hidden prompt, standard input or a protected file. Keep admin, connector and model identities separate. Use protected bootstrap keys and a recovery identity independent of the source identity provider. Use private tmpfs copies where the engine cannot enforce secret mount modes.

Prefer short-lived scoped certificates and federated or audience-bound tokens. Where a static credential is unavoidable, use a dedicated read principal, record an owner and rotation deadline, and reject wider privilege. Bind identity to the peer, resource and audience. Disable ambient credentials, proxies, forwarding and redirects. Use authenticated, encrypted links and enforce approved destinations outside the connector process as well. Give workers no container socket, privileged mounts or route to provider credentials. A sealed or unavailable broker blocks new brokered work with a safe remedy. On case close or revocation, stop new issue, end sessions, revoke upstream leases or grants where supported, and prompt authorized rotation when required. Verify denial at the source. Track the broker lease, provider token and open session independently. Show residual access when upstream denial cannot be verified.

- [ ] `TestM2BrokerBindsPeerAndCaller` opens one approved session. It denies callers from API and investigator, wrong worker or lease, issuer or audience mismatch, an untrusted or changed destination, forwarding, and sealed storage without credential use.
- [ ] `TestM2BrokerStopsAndVerifiesDenial` tests expiry and revocation at each of the three lifetimes. It reports residual access if provider revocation fails and refuses new issuance.
- [ ] `TestM2BrokerKeepsCanariesPrivate` checks secret values and encodings against logs, diagnostic output, process arguments and environment, database, events, API, model frames and ordinary backup.
- [ ] `TestM2CredentialRestoreCannotReopenGrants` restores state from before rotation and revocation. Old grants stay unusable. Test default restore and encrypted recovery if selected. Verify recovery remains available to the designated operator when the source identity provider is down. Recovery requires current bindings and fresh approvals.
- [ ] `TestM2CredentialInstallRollback` injects a bootstrap failure on each supported engine configuration and checks protected files, safe error, install rollback and unchanged case evidence and foreign resources.

**Container command.** `docker run --rm fartex-m2-dbtest:dev go test ./cmd/fartex-broker ./internal/broker ./internal/launcher -count=1 -run '^TestM2(Broker|Credential)'` Repeat the install and restore checks on the real-engine lanes in Task 8.

**Independent security review required.** Review broker, credential code, service identities, egress, upstream access lifetime and restore.

### Task 3. Run collection in the background and preserve custody

**Serves** DG-8 to DG-11, DG-14, DG-18, DG-22. Owner 4, 6, 7, 8, 9, 10.

**Files and interfaces.** Create `cmd/fartex-connectors/main.go`, `build/connectors.Dockerfile`, `internal/collector/brokered/{worker,custody,worker_test}.go`, `internal/evidence/{acquisition_manifest,acquisition_manifest_test}.go` and `internal/ledger/brokered_collections_db_test.go`. Update `internal/ledger/{collections,jobs,evidence}.go`, `internal/evidence/{store,custody}.go`, `deploy/compose/{kit,podman}.yaml` and the launcher image list in `internal/launcher/compose.go` and bundle inputs in `scripts/release/build.sh`. Use `ClaimJob`, `broker.Open`, and the shared `Collect` and `Sink` contracts. Reuse `PutFileExpecting` to check source checksums when provided. Extend the `AddCollectedFile` transaction to validate the lease, write evidence and attribution, append custody and emit case events. Advance the checkpoint only when its evidence is durable. Keep retries idempotent by source identity, object key and version. Verify ambiguous dispatch or transfer before retrying. Fence storage commits and close the old session before opening a replacement session for the same job. Where closure cannot be established, block the takeover until the old source access expires or is verified denied.

For every attempt, including failure or partial completion, record authority, source and tenant, collector identity and version, exact profile revision and parameters, requested and covered windows, source and receipt times, clock uncertainty, original object versions, provider receipts, verification results and gaps. Record the earliest available record, expected classes, access or query failures and source liveness where known. Verify SHA-256 at receipt and each transfer. Preserve source signatures or digests and record whether they verified, failed or were unavailable. Keep failed verification out of verified evidence. Sign manifests and checkpoint audit receipts with a custody identity separate from the executor. Keep signed records outside the executor's write control and export a portable manifest, trusted verification key reference and receipts. Preserve transfer acknowledgments, access history and links from derived records to the original and its transformation. Restrict originals containing suspected secrets. Run any inspection of hostile bytes with read-only input, bounded resources, no source credentials and no network. Enforce backpressure on actual reads and retain committed evidence when work stops.

- [ ] `TestM2CustodyPreservesNativeEvidence` checks matching bytes, source versions and receipts, hashes and valid manifest signature after transfer. A tampered file, manifest or supplied source signature fails verification.
- [ ] `TestM2CustodySealsSuspectedSecrets` verifies the unchanged bytes are recoverable only through restricted custody. It checks for an owner rotation task, no broker import, no ordinary download and no unsafe parser access.
- [ ] `TestM2ExecutorFencesLeaseTakeover` pauses a worker mid-read and expires its lease. It checks source session closure before takeover and rejects late reads, writes or success. An unconfirmed old session blocks replacement.
- [ ] `TestM2ExecutorResumesWithoutLosingAttribution` cuts a transfer between commit and checkpoint. Resume preserves one item per source version and retains both source links when distinct sources return identical bytes.
- [ ] `TestM2ExecutorEnforcesBoundsAndCoverage` rejects unsafe paths, over-budget and cut streams, stale grants and post-stop operations. It distinguishes empty, denied, partial and unknown coverage. It tests that worker rights exclude other job kinds and unrestricted filesystem writes.

**Container command.** `docker run --rm --network "$M2_TEST_NETWORK" -e FARTEX_TEST_DB_URL fartex-m2-dbtest:dev go test ./internal/collector/brokered ./internal/evidence ./internal/ledger -count=1 -p 1 -run '^TestM2(Custody|Executor)'`

**Independent security review required.** Review the collection executor, lease takeover, credential boundary, parser and custody permissions.

### Task 4. Collect from Windows, Linux and macOS

**Serves** DG-5, DG-9 to DG-12, DG-14. Owner 6, 8, 9, 10, 11, 16, 19.

**Files and interfaces.** Create `internal/collector/brokered/winrm` and `internal/collector/brokered/ssh` with `connector.go` and `connector_test.go` in each. Add fixed profiles under `deploy/collector/brokered-profiles/`. Update `internal/collector/{profile,profile_test}.go` and `internal/collector/vr/` only where needed for enrolled-profile compatibility. Use the shared `Collect` contract and the existing `collector.LoadProfiles` and `Velociraptor` interface. Preserve enrolled Windows and Linux paths. Add a native logical macOS profile. Select its enrolled or SSH acquisition details in Task 0.

Target native Windows event logs and light triage, Linux journal and audit records and selected live state, and macOS unified log and supported logical artifacts. Use constrained WinRM/JEA with verified transport and trusted-domain Kerberos only where qualified. Keep credential delegation and arbitrary PowerShell out of the connector. Use a verified SSH host identity and a dedicated restricted account or certificate with fixed reads. Disable interactive shell, forwarding and arbitrary commands. Use fixed paths and filters. Report missing channel, audit configuration, retention or macOS privacy permissions as gaps. Record the native mode and tested OS versions. M2 cannot claim macOS qualification until a real Mac is tested.

- [ ] `TestM2EndpointCapturesNativeArtifacts` proves each fixed profile against synthetic protocol fixtures. Preserved Windows event logs feed the existing detector with evidence links. Other artifacts appear as collected evidence.
- [ ] `TestM2EndpointRefusesUnsafeExecution` rejects wrong identity, swapped endpoint, OS or profile mismatch, injected parameters, shell or forwarding attempts, delegation, and insufficient privileges. It checks permitted reads still succeed on the restricted account.
- [ ] `TestM2EndpointReportsUnavailableArtifacts` distinguishes missing data, denied channels and incomplete results. The matrix must keep fixture-only Windows or macOS versions unverified.

**Container command.** `docker run --rm fartex-m2-dbtest:dev go test ./internal/collector/... -count=1 -run '^TestM2Endpoint'` Run native and disposable target checks through Task 8.

**Independent security review required.** Review WinRM and SSH privilege, target binding, secrets and execution restrictions.

### Task 5. Read directory and cloud or SaaS evidence

**Serves** DG-5, DG-9 to DG-12, DG-14, DG-18. Owner 6, 8, 9, 10, 11, 16, 19.

**Files and interfaces.** Create `internal/collector/brokered/{directory,logexport,importexport}/` with `connector.go` and `connector_test.go` in each. Add these profiles and fixture schemas under `deploy/collector/brokered-profiles/`. Use `Collect`, `Sink.Put` and `Sink.Checkpoint`. The AD profile reads approved directory objects, attributes and group relationships from a named directory and base. Use delegated reads over verified transport with no cross-directory referrals, replication rights, credential attributes or writes. Acquire directory audit events via the approved Windows log profile where available. The API profile reads native logs from a selected stream or off-host export location. Bind credentials and reads to the approved account or tenant, source, region and log classes. Provide a bounded local import of approved native exports using the same custody path, without a provider login. Bind the staged upload and declared source to the approval. Accept neither arbitrary file paths nor remote URLs from the request. Record provenance and fixture rights. A source that cannot enforce an acceptable role is blocked.

Record provider request IDs, source object versions and native digests or signatures when available. Record retention, enabled event classes, entitlement, delayed arrivals and gaps. For CloudTrail, if selected, preserve associated signed digest material when available and report its verification separately. Use bounded overlapping windows for late records. Deduplicate by stable provider record identity within its authority. Reconcile cursors and limit retry, rate, total pages and bytes. Preserve successful pages on a later failure. Keep AWS, Azure, Google Cloud and each SaaS audit source distinct in the matrix. Additional real adapters depend on the owner's selection and access.

- [ ] `TestM2DirectoryBindsLogicalSource` returns the approved base and attributes with delegated rights. It rejects a different directory behind trusted transport, referrals, extra attributes and denied reads.
- [ ] `TestM2LogExportPagesAndResumes` verifies a multi-page export with throttling, overlap and delayed records. A cut or denied tail preserves verified pages and cannot advance an uncommitted checkpoint.
- [ ] `TestM2LogExportRejectsScopeAndIntegrityFailures` rejects wrong account, region or stream, redirects, repeated cursors, malformed or out-of-window records, and invalid supplied digests. It reports unavailable validation or missing entitlements without claiming full coverage.
- [ ] `TestM2ExportImportPreservesProvenance` imports an approved fixture with its source receipt, version and native bytes. Wrong scope, traversal, oversized payloads and secret-bearing artifacts cannot reach ordinary evidence or the model.

**Container command.** `docker run --rm fartex-m2-dbtest:dev go test ./internal/collector/brokered/directory ./internal/collector/brokered/logexport ./internal/collector/brokered/importexport -count=1 -run '^TestM2(Directory|LogExport|ExportImport)'`

**Independent security review required.** Review directory and API rights, credential use, logical source checks and import isolation.

### Task 6. Collect from Kubernetes and prove the permissions in kind

**Serves** DG-5, DG-9 to DG-12, DG-14. Owner 6, 8, 9, 10, 11, 19.

**Files and interfaces.** Create `internal/collector/brokered/kubernetes/{connector,connector_test,kind_test}.go`, a fixed profile under `deploy/collector/brokered-profiles/`, and `scripts/test/m2/kind/{Dockerfile,run.sh,rbac.yaml,fixture.yaml}`. Implement `Collect` using the API server's verified identity and a short-lived token for its audience. Collect namespaced events, selected workload logs and allowed workload metadata. Record cluster and namespace identity, object UID, container or image identity if available, and requested and covered windows. Treat Kubernetes control-plane audit as a separate source. Use Task 5's approved import for available off-cluster audit exports and show the gap when absent. Keep evidence and compute on a trusted installation outside the source cluster.

- [ ] `TestM2KubernetesRejectsUnapprovedAPI` refuses Secrets, neighboring namespaces, cluster-wide reads, exec, port-forward, debug and mutations. It rejects an ambient kubeconfig, fallback token and unverified API peer.
- [ ] `TestM2KindCollectsWithReadOnlyRole` gets expected events and logs with the bound token. It proves prohibited requests are denied with the same role and wrong audience or expiry blocks a new session.
- [ ] `TestM2KindPermissionLossReportsGap` removes permission mid-collection. It requires a partial or denied outcome, preserved verified data and accurate coverage. It checks that ordinary events and workload logs cannot count as control-plane audit.

**Container commands.** `docker run --rm fartex-m2-dbtest:dev go test ./internal/collector/brokered/kubernetes -count=1 -run '^TestM2Kubernetes'`. Build `scripts/test/m2/kind/Dockerfile` as `fartex-m2-kindtest:dev`. Run `docker run --rm --privileged fartex-m2-kindtest:dev sh scripts/test/m2/kind/run.sh` on a disposable test engine. The runner starts a private nested engine and a pinned kind cluster, runs the `TestM2Kind` tests inside the driver and removes its resources. It uses no host engine socket.

**Independent security review required.** Review RBAC, token binding, least privilege and actual reach.

### Task 7. Put the decision, progress and evidence in the case

**Serves** DG-5 to DG-12, DG-14, DG-15, DG-18, DG-22, DG-23, DG-24. Owner 3–6, 8, 9, 11, 12, 21, 26.

**Files and interfaces.** Create `internal/api/{reach,reach_test}.go`, `internal/agents/{reach,reach_test}.go`, `internal/ledger/agent_projection_db_test.go` and `web/portal/src/workspace/{GuidedCollection,ReachApproval}.tsx` with matching test files. Update `internal/api/{session,events,evidence}.go`, `internal/agents/{tools,store,loop}.go`, `internal/ledger/agents_read.go`, `web/portal/src/{api,collections}.ts` and `web/portal/src/workspace/{CaseWorkspace.tsx,refreshPlan.ts}`. Use the existing session, request header and case event stream. Add `GET /api/v1/cases/{id}/collection-targets` and `GET|POST /api/v1/cases/{id}/reach-requests`, with `POST .../{request}/approve`, `/deny` and `/revoke`. Render the server's scope and require its revision on approval. Emit `reach.updated` with safe IDs and state. Authorize each case, target, resource and decision on the server, including stream replay and continued access. Bind the stream to current access and clear withdrawn items. Kit operator sign-in alone does not grant use of every source.

Add `list_collection_targets` for case-approved opaque target and profile choices and `request_collection_scope` for a target, profile and bounded window. Accept an optional reason on the human form. Show the investigator's proposal with server-derived run attribution. Derive case, actor and run on the server. Return only the request ID and pending state to the model. Approval, revocation and broker use are absent from the agent tool schema. Keep `gateway.Provider.GenerateTurn` unchanged. Apply the model context boundary to every existing tool and turn path that could surface M2 data, including stored results and replay. Use fixed error codes and approved safe labels.

Show the next pending decision in the case header and provide a keyboard route to the panel and back to the evidence. The panel shows the exact approved target and operation, window, expiry, limits, impact, stop behavior, requester and reason. Approval takes one deliberate action. A revision change invalidates the open preview. Show source health, progress, verified items, retained evidence after stop, and gaps with the next safe step. Show the source window and all displayed times with a timezone. Keep browsing and human decisions available during collection and model outages. Render source and actor text inertly. Preserve the existing distinction between rule observations and the model's reading.

- [ ] `TestM2ReachAPIEnforcesAuthority` requests a collection as an authorized human and denies missing session or header, spoofed actor, cross-case and cross-tenant requests, revoked stream access, and stale preview. Verify the old cursor exposes no withdrawn records.
- [ ] `TestM2ReachToolCanOnlyPropose` uses the fake provider to propose an allowed request. Unknown IDs, extra fields, forged targets and approval attempts fail. Assert no connector contact, grant or job before approval, including with hostile input.
- [ ] `TestM2AgentProjectionKeepsRestrictedDataOut` seeds synthetic secrets and hostile text into source credentials, labels, evidence, derived findings and connector errors. Check serialized fake-provider frames, follow-up turns, replay, traces and legacy tool results. Restricted items are absent from counts, lookups and citations. Allowed summaries stay bounded and linked.
- [ ] `M2 guided collection works without a model` uses the keyboard to request and approve a fixture collection, leave and return to the case, inspect progress and evidence, and stop remaining work. No upstream console opens.
- [ ] `M2 stale preview requires a new decision` changes target binding in a second session while the first reconnects. A click or key press on the old panel creates no job. A fresh preview requires a new action.
- [ ] `M2 renders source text safely and clears revoked access` checks hostile labels and reasons, blocks active content or remote loads, and clears withdrawn data on reconnect. It distinguishes empty, partial and denied results.

**Container commands.**

```sh
docker run --rm --network "$M2_TEST_NETWORK" -e FARTEX_TEST_DB_URL fartex-m2-dbtest:dev go test -tags fartex_fake ./internal/api ./internal/agents ./internal/ledger -count=1 -p 1 -run '^TestM2(Reach|AgentProjection)'
docker run --rm fartex-m2-portaltest:dev npm test -- src/workspace/GuidedCollection.test.tsx src/workspace/ReachApproval.test.tsx
```

**Independent security review required.** Review policy enforcement, browser and stream authorization, agent privileges and the model boundary. Review any gateway change independently.

### Task 8. Qualify the stack and record the exit result

**Serves** DG-1 to DG-5, DG-8 to DG-12, DG-14, DG-15, DG-18, DG-22. Owner 6–11, 19–24, 27.

**Files and interfaces.** Create `scripts/test/m2-exit.sh` and `scripts/test/m2/{Dockerfile,compose.yaml,browser.mjs,canaries.sh}`. Extend `docs/drafts/quick-start.md` for qualified collection workflows. Add `site/src/content/docs/collect-evidence.mdx` when release status allows. Append results to this plan. The runner uses the installer, M1 APIs, M2 request and evidence APIs, real disposable sources and fixture services, and the M1d fake model. It reports the source, version and test environment, requested and covered windows, custody checks and leakage result. Use approved synthetic identifiers in published output. Keep target and credential details in protected records.

- [ ] `m2-install-and-upgrade` proves cold and warm portal readiness, offline install, protected state, clear preflight failures and rollback. Upgrade an M1 ledger and verify enrolled collection, findings and custody. Test each claimed engine and label the network test conditions.
- [ ] `m2-source-matrix` requires a positive collection and a denial or outage for each source. Run real disposable Linux and kind. Record Windows, AD, macOS and the chosen API as fixture-only until their named real checks run. Check retention gaps and source access logs for unauthorized calls and mutations.
- [ ] `m2-secret-canaries-and-outages` scans synthetic output, traces, diagnostics, backups and gateway traffic for canaries and expected encodings. Withdraw access mid-session and exhaust a budget. Check broker outage blocks brokered work and model outage leaves human collection usable. Include audit failure and verify that work requiring an audit receipt stops safely.
- [ ] `m2-custody-restore` ends disposable workers and restores a case independently from its preserved originals, signed manifest and receipts. Verify digests and reproduce a linked Windows finding. An altered artifact or missing key is a failure. Verify restored grants remain invalid and hold-protected evidence remains readable.
- [ ] `m2-analyst-walkthrough` records upstream console visits, decision accuracy, time to first verified artifact, collection-to-visible time, approval time and handoff quality. Exercise cancel, partial reads and a stale preview. The walkthrough must require zero upstream-console visits.
  2026-12-16: fixture part passed (see As-built); still open: human decision accuracy, handoff quality and live qualification. The [SSH walkthrough](#as-built--ssh-browser-walkthrough-15-december-2026) rerun passed 10/10 steps with zero upstream visits. Both 3/3 scores were scripted.
- [ ] `m2-authorized-live-exit` verifies each Windows version and AD with brokered credentials during the gated exercise. Confirm scope and isolation before proceeding. Compare evidence, findings and graph links to the recorded observations. Carry over the brokered Linux and kind results only for the same candidate build and profiles. Keep separate real-source results for macOS and cloud or SaaS.

**Container command.** Build `scripts/test/m2/Dockerfile` as `fartex-m2-exit:dev`. Run `docker run --rm --privileged fartex-m2-exit:dev sh scripts/test/m2-exit.sh --lane disposable` on a disposable engine. The driver owns its nested engine, starts the browser, database and source fixtures there, and cleans up its own resources. It uses no host engine socket. The same runner accepts `--lane authorized-live` only inside a separately approved test environment with a protected scenario record and verified isolation. It uses authorized connector checks and records defender results. Native macOS and the selected real API need their own authorized source lanes. Record passed, failed and unverified checks with counts. A fixture pass cannot close a live gate.

**Security review gate.** Close the independent review findings from Tasks 0–7 before live qualification. Require zero unauthorized mutations or disclosures across the tested cases. Report what was exercised and the limits of that result.

## Order

Complete Task 0 and obtain the owner's decisions before coding. Tasks 1 and 2 establish policy and credential use. Task 3 fixes the execution and custody contract. Tasks 4–6 can then run in parallel. Task 7 can start against the ledger contract and fixtures and integrate after Task 3. Task 8 qualifies the candidate across the named sources. A disconnected install, fixture tests and model-free collection can be verified without any live source approval.

## Owner decisions needed

Each row is open. Recommendations are for review. Record decisions and qualification limits before relying on them.

| Decision | Recommendation and reason | Unknown or costly to reverse |
|---|---|---|
| Secret store, unlock and recovery | Prefer OpenBao if S5 proves one-step setup, constrained leases and safe offline recovery. Re-enter source credentials after normal restore. Compare an embedded backend if OpenBao cannot meet the installer goals. Start with independent operator-held recovery material. | Unlock and engine behavior are unverified. Changing backends after rollout requires rotating or re-entering secrets, invalidating grants and requalifying recovery. |
| First cloud or SaaS source | Start with a scoped CloudTrail export from a dedicated log location if it matches the owner's priority. It tests native object custody, delayed delivery and signed digest handling without requiring write access to a workload. Choose a scoped SaaS audit export first if that is the higher-priority source. Confirm whether both families need a qualified connector in M2. | Real access, event classes, retention, digest availability, cost and permissions are unknown. Switching affects scopes, fixtures and cursor semantics. Evidence and custody must survive the change. |
| Approval model | Use one named human's approval per bounded collection, with a short expiry and no reusable standing grant for brokered work. Require a new preview after scope changes. Confirm approver roles, self-approval, off-hours cover, and when sensitive acquisition needs a second person. This gives clear authority and an auditable stop point. | Role ownership, the policy evaluator and acceptable expiry are open. Standing authority would change policy, ledger transitions, credential lifetime and the portal. Confirm how already enrolled M1 workflows are governed. |
| Access to real sources | Approve the isolated Windows and AD exercise after the disposable checks. Provide a real Mac and a separately authorized cloud or SaaS test source. Use disposable Linux and kind for their qualification. This establishes native privileges and coverage without using unrelated systems. | Exact supported Windows versions, AD delegated reads, available Mac and privacy settings, and provider entitlements are unknown. Missing access leaves those lanes unverified. |
| Case and tenant isolation, recovery identity | Start Kit with a single tenant and explicit case permissions. Require a separate deployment where sources cannot enforce the approved isolation. Design inputs with stable tenant and case IDs from the start. Keep local recovery identity independent of normal production sign-in. | Confirm identity and after-hours ownership, trust boundary and deployment profiles. Changing isolation after data accumulates can require moving evidence, reissuing identity and requalifying all views. |
| Evidence custody, signing and retention | Name a custodian. Keep signed manifests, originals and key recovery outside temporary workers. Set handling and retention by evidence class and preserve holds and their keys. Decide which exports may include sealed evidence. This keeps a restored case independently verifiable. | Storage, signing key, hold ownership and retention are open. Changes after acquisition can require recopying evidence, migrating keys and verifying the full archive. |
| Model data route and allowed fields | Keep model processing off for M2 evidence until an approved field list and provider route exist. Continue to support human collection. Approve an exact workspace, data classes, retention, geography and access before sending any minimized excerpts. | The provider route and permitted data are unknown. Data already sent cannot be recalled by changing a setting. |
| Native collector distribution and qualification | Reuse the pinned endpoint path where the minimal profile works. Qualify a reviewed native macOS logical path. Decide whether signed native packaging or one-shot field distribution is required for M2, using existing installer work and actual platform requirements. | Signed packages and Mac privacy permissions are unverified. Native packages and their trust roots have ongoing signing and update costs. Full stack native service hosting is a separate deployment choice. |
| Limits and pass thresholds | Set per-source windows and budgets, test load and recovery targets, plus required coverage and accepted gaps before the exit exercise. Review decision and handoff measures alongside time. This keeps qualification tied to analyst work. | Real source volume, burst rate, retention and case concurrency are unknown. Limits that become part of approval and custody need requalification when they change. |

## As built (Task 1)

Migration `0015_collection_authority.sql` adds owner-managed case and tenant authority, registered target and profile bounds, and operator delegation for an exact operation. Scope includes source identity, credential binding revision, UTC time bounds, and limits. A protected snapshot ties new investigator runs to the initiating operator's stable ID. A current run and its job lease are required for an investigator proposal. Runs created before the upgrade can finish their M1 work.

A pending request stores an immutable preview, including its revision, requester, registered authority fingerprint, and expiry. An approval decision is also the grant and identifies one brokered collection and one job. PostgreSQL commits that decision, its job, its case event, and its audit receipt together. Denial and revocation are recorded separately. Revocation ends queued or active work and retains the approval record. The database clock governs expiry. Expired jobs are ineligible for claim and verification. The queue issues only the first lease until Task 3 supplies a durable recovery checkpoint.

| Schema object | Record or invariant |
|---|---|
| `reach_cases` | Case tenant and required deployed policy revision |
| `reach_targets` | Target and profile registration, source authority and bounds, and optional enrolled endpoint fence |
| `reach_memberships` | Operator delegation and revision for a case, target, profile, and exact operation |
| `agent_runs.reach_requester_id` | Initiating operator captured on new run creation |
| `reach_requests` | Immutable preview, requester and run attribution, policy and target revisions, authority fingerprint, and database expiry |
| `reach_decisions` | One approval or denial per request, at most one revocation, and unique collection and job IDs on approval |

The collection-only Go policy sits behind `reach.Evaluator` because the owner has yet to choose between Go and OPA. A replacement evaluator can use the same typed snapshot and fail-closed contract. Task 1 requires a different operator with delegation for the exact source and operation to approve. A currently delegated approver or the current requesting member can stop an approved collection. The owner decisions on sensitive sources, approval tiers, and expiry ceilings remain open.

The service supplies the HMAC key in memory. The versioned binding covers the request and preview revision, tenant, case, scope digest, authority fingerprint, both principals and their delegation revisions, collection ID, and job ID. The queue payload contains only the collection ID. `VerifyReach` checks the binding, current authority, lease owner and generation, and the committed audit and case receipts. A SQL caller may submit an authentication tag through the decision function. Credential use requires successful verification with the caller-held key.

| Database identity | Task 1 rights |
|---|---|
| Ledger owner | Manages case and target registration and delegation. Applies the migration and owns its guarded SQL functions. |
| `fartex_api` | Reads reach requests and decisions. Proposes and records decisions through the guarded functions. Direct reach writes and brokered job mutations are refused. |
| `fartex_agents` | Checks authority for its authenticated active run and proposes a pending request against that run's current lease. Approval, denial, revocation, and brokered job writes are denied. |
| `fartex_collector` and `fartex_detect` | Have zero new reach table or decision-function permissions. The existing collector uses the enrolled catalogue. The ledger reserves the `brokered:` profile namespace and fences legacy access to any endpoint mapped to a brokered target. |
| Future broker and executor | Service logins and execution privileges are deferred to their integration tasks. Task 1 lease and verification tests use the disposable ledger owner. |

Runtime roles can append permitted events using their existing privileges. Task 1 receipts are produced only through the decision path. Custody events, case events, audit records, reach previews, and decision records are append-only.

### Mutation checks

Each change was applied as a temporary container overlay. The matching assertion failed, and the four Task 1 tests passed on the original files in both regular and race runs.

| Removed rule | Observed failure |
|---|---|
| Agent exclusion from the decision function | The real agent role acquired forbidden decision-function access. |
| Unique initial decision for a request | All eight concurrent approvals succeeded for one request. |
| Approval HMAC verification before execution | The verifier accepted a different authentication key. |
| Database-clock expiry at first claim | The queue issued a lease for an expired grant. |
| Revocation transition | The queue issued a lease for stopped work. |
| Case equality in the typed policy | The policy allowed a mismatched case. |

### Verification

The four tests were added before implementation. The initial dbtest run failed to compile because the reach types and ledger entry points were missing. All four Task 1 tests and their subtests passed in the final PostgreSQL 17 runs. Both vet runs passed and `gofmt -l .` returned no paths.

| PostgreSQL 17 dbtest run | Packages | Top-level passes | Passes including subtests | Skipped | Failed |
|---|---:|---:|---:|---:|---:|
| `go test ./...` | 37 | 1,064 | 1,629 | 11 | 0 |
| `go test -tags fartex_fake ./...` | 37 | 1,078 | 1,643 | 11 | 0 |
| `go test -race ./internal/reach ./internal/ledger` | 2 | 142 | 235 | 0 | 0 |

The older upgrade tests now use the current head version when they migrate to latest, and their shared comparison normalizes temporary schema names while comparing the full function settings, bodies, and definer flags. The explicit 14 → 15 test verified that all nine functions from migration 0015 pin their search path to `pg_catalog`, the ledger schema, and `pg_temp` on both fresh and upgraded schemas. The compatibility fixes are test-only.

Go's JSON output counts each named test and subtest once for the inclusive totals and excludes package-level results. The prior 1,062 and 1,076 were top-level pass counts with two failed upgrade tests. The older 1,561 and 1,575 match inclusive totals before the 13 passing results from `deploy/collector/qualification`. The pre–Task 1 snapshot, including qualification, measured 1,574 and 1,588 inclusive passes across 36 packages, with 11 skips per run and zero failures. Both final runs retained every baseline package and named test, added `internal/reach` and 55 passing results from four Task 1 tests and their subtests, and retained the same 11 real-engine and fixture skips.

Independent security review and live acquisition remain unverified. Later tasks also cover service login provisioning for credential users, upstream identity and revocation, atomic budget and custody admission, safe recovery, and case and model integration.

## As built (Task 2, credential broker)

The embedded store is the default used until the owner decides between it and OpenBao. The broker's private `credentialStore` interface owns credential writes, binding leases, and synchronous credential use by trusted dialers. A second backend can implement the interface while workers continue to call `broker.Open` and receive an operation-specific `Connection`. The connectors command hosts the broker and worker and uses separate connector and custody ledger identities. Its credential commands accept input on standard input, report the new binding revision after a successful write, and support revocation and deletion. A successful write replaces the previous credential and creates a new absolute-expiry binding lease. Deletion retains the revision fence without retaining the encrypted credential.

Point `FARTEX_CONNECTORS_CONFIG_FILE` at the protected service configuration. `fartex-connectors put BINDING EXPIRES_AT` reads credential material from standard input and accepts an absolute RFC3339 expiry. `fartex-connectors revoke BINDING` and `fartex-connectors delete BINDING` use the same ledger and store configuration. `fartex-connectors serve` uses the approval key shared with the ledger verifier and a custody signing seed. Register the SSH username or Kubernetes server and workload metadata against the approved target ID, and record the revision returned by `put` in the target registration before approval.

The embedded backend uses standard-library AES-256-GCM with a 32-byte file key outside the credential state directory. It authenticates the manifest format and ledger incarnation. Individual records authenticate their version, store generation, binding and revision. The store refuses access when the key is missing or wrong or the manifest fails authentication. Writers serialize changes, sync a mode-0600 staging file, replace the current file and sync its parent directory on Linux and Darwin. The Windows implementation requests a write-through replacement. A writer interrupted before replacement leaves the last committed state readable. The broker clears its plaintext credential buffer after the dialer finishes with it and redacts the credential type's formatting and serialization. Cryptographic and protocol code can retain runtime-managed copies during use.

The broker verifies the immutable approval and current target, profile, operation, binding and revision through the guarded ledger path. It checks the exact worker lease and session intent before authentication. The broker watches current authorization and binding leases throughout the session and closes the connection when approval, lease, or binding ceases to be valid. Replacing, revoking, or deleting a binding blocks the next source request. When a separate credential command changes a binding, the serving broker closes any in-flight session on its next authorization check. Close is idempotent. Unconfirmed closure preserves the worker's takeover fence. SSH verifies the pinned Ed25519 host key before client authentication and rechecks authority before each fixed dispatcher command. Kubernetes Open establishes verified TLS and checks the audience and lifetime claims. The API server authenticates the bearer on each bounded request. The adapter checks authority and uses the credential only to authenticate over the verified connection. Both capabilities keep secrets and raw transports under broker ownership.

### Schema and normal restore

Migration `0020_broker_open_authority.sql` adds `credential_broker_incarnation()` and `credential_broker_open_authority(uuid, uuid, text, integer, text)`. Both functions use `SECURITY DEFINER` with a pinned search path. The migration revokes `PUBLIC` execution and grants execution to `fartex_connectors`. The open function derives the case from the approved job and calls the existing `brokered_live` checks, then requires a matching open session intent. The Go wrapper verifies the approval signature. The restore validator allowlists the two new signatures and tests that other signatures remain rejected. The migration owner must be able to read `pg_control_system()` for the cluster identity. If that identity cannot be read, the broker fails closed.

Normal backups cover the ledger and evidence. Credential ciphertext and the separate key file stay outside that backup. A logical restore recreates the ledger database objects and changes the broker's ledger incarnation. The old broker loses authority against that ledger, and a restarted broker selects an empty credential namespace for the new incarnation. The store authenticates that incarnation so copied prior state cannot unlock in the new namespace. Re-enter credentials and record current binding revisions before obtaining fresh approvals. The previous ciphertext namespace can remain on the credential volume and requires separate operator lifecycle management.

### Mutation checks

Each change was tested in an isolated temporary source copy. The matching test failed and the restored store tests passed.

| Changed guard | Observed failure |
| --- | --- |
| Credential binding in record authentication | The test accepted ciphertext from a different binding. |
| Credential revision in record authentication | The test accepted ciphertext from a different revision. |
| Store generation in record authentication | The test accepted ciphertext from a different generation. |
| Ledger incarnation in manifest authentication | The test opened existing state under a different incarnation. |
| Current revision required during credential use | The test used a superseded credential revision. |
| Revocation enforced during credential use | The test used a revoked credential. |
| Staging-file replacement after the simulated interruption | The staging file was already gone at the interruption point. |
| Diagnostic formatting redaction | The synthetic credential canary appeared in formatted output. |

Ten further isolated mutations failed their matching tests. They removed grant expiry, the broker's revision and revocation checks, the active grant watcher, provider-error sanitization, restore namespace selection, the duplicate-open fence, sealed-state reporting, approval HMAC verification, and the ledger incarnation check. The unmodified broker and ledger tests passed after the mutations. Separate tests reproduced and then closed the runtime key-path escape into a sibling credential directory and the connector's acceptance of a caller-supplied Kubernetes stream.

### Task 2 verification

The final Go 1.26.12 module sweeps ran all 45 packages reported by `go list ./...` for each build configuration. Each package ran sequentially with `go test -p 2 -count=1`. Earlier combined runs lost PostgreSQL backends while timeout tests ran concurrently with database tests. The reruns used one active test container at a time with a 4 GiB memory limit and PostgreSQL 17.12. Six packages had no test files. The table counts named Go results and includes subtests in the second pass column. All skips were top-level tests.

| Check | Top-level passes | Passes including subtests | Failed | Skipped |
| --- | ---: | ---: | ---: | ---: |
| Whole module | 1,158 | 2,086 | 0 | 15 |
| Whole module with `fartex_fake` | 1,172 | 2,100 | 0 | 15 |
| Broker, brokered packages and connectors command | 58 | 302 | 0 | 3 |
| Broker authority, role upgrades and restore allowlist | 3 | 23 | 0 | 0 |
| Race tests on broker and brokered packages | 56 | 300 | 0 | 3 |

Linux, Windows and Darwin vet passed with and without `fartex_fake`. `gofmt -l .` returned no paths. The module sweeps skipped seven Chainsaw tests, four EVTX tests, the executable Git index mode check and the three opt-in source tests. Only the source tests skipped in the focused and race runs.

The real OpenSSH runner passed all 28 checks, including the Go fixture's separate-handle revocation and immediate denial of a valid audit read. The source runners use synthetic credentials, the embedded broker and fixture authority. Separate PostgreSQL tests exercised the guarded authority path. A worker test captured logs, returned errors, checkpoints and signed custody records after a TLS fixture echoed a bearer in an error response. It found no credential canary.

The kind runner passed both top-level tests and four results including subtests, with zero failures or skips on Kubernetes 1.37.0. The restricted reader collected workload evidence, lost permission mid-collection, and preserved the partial result. The API server and broker each rejected a wrong audience and an expired token. The genuine expiry check took 660.81 seconds.

An isolated PostgreSQL logical dump contained no synthetic credential canary. After dropping, recreating and restoring the fixture database, the connectors command could no longer find the old binding on the retained store volume. Re-entry returned a different revision. Tests separately rejected the previous grant before and after re-entry. The complete Kit backup and restore workflow remains unverified.

### Remaining work

Snapshot recovery and the OpenBao backend are not built. Rolling back the credential volume within the same ledger incarnation can replay previously valid ciphertext. The normal restore fence depends on logical database reconstruction. Kit wiring, process and egress isolation, operator unlock and recovery procedures, installer rollback, at-rest key rotation, and upstream credential issuance, rotation, and revocation remain pending. Closing a broker connection ends that connection. A static SSH credential or separately issued Kubernetes token retains its upstream validity until the source denies it or it expires. The broker does not verify upstream denial of those credentials. The separate credential and key mount layout and native Windows and Darwin persistence still require qualification.

## As built (Task 3)

The brokered worker polls the dedicated collection queue and selects a fixed profile by its approved revision. The job payload contains only the collection ID. Before opening or resuming a session, admitting requests or pages, reading bytes, and committing progress, the worker and ledger check current Task 1 authority and the live lease generation. The ledger persists cumulative budgets, the first execution deadline, and a session open intent. A replacement lease requires a signed durable checkpoint, remaining authority and budget, and confirmed closure or the recorded end of source access. A stale worker can confirm closure of its own session generation. It cannot commit evidence or finalize that lease.

Custody stages originals on a private volume, verifies SHA-256 and any configured source signature, and transfers verified bytes to the appropriate custody volume. The ledger commits a source link, signed receipt, and custody audit together. Source identity, object key, and version make replay idempotent within the collection. Content deduplication preserves distinct source links and keeps ordinary and sealed dispositions separate. A separate custody interface holds the Ed25519 signer and verifies signed envelopes against a pinned public key and key reference. The executor receives a custody client with capture, checkpoint, and finish methods. The fixtures use synthetic bytes and keys, and the fake broker is confined to a Go test source file.

Suspected or uncertain originals are sealed without changing their bytes. A custodian must authorize the exact restricted receipt before opening it. The ledger records an owner rotation task without importing a broker binding. Both brokered volumes and the private source records stay outside legacy evidence and model views. The worker distinguishes complete, empty within verified coverage, partial, denied, unsupported, failed, stopped, and unknown coverage. An authority revocation leaves the Task 1 immutable revocation and its case and audit receipts. A stale attempt cannot sign its way past the finalization fence.

### Schema and roles

Migration `0016_brokered_custody.sql` adds `brokered_execution`, `brokered_sessions`, `brokered_artifacts`, `brokered_objects`, `brokered_rotation`, `brokered_checkpoints`, `brokered_outcomes`, and `brokered_audit`. The private audit records a digest of each signed custody receipt. The existing case and audit streams receive only the safe terminal status. The migration leaves `0015_collection_authority.sql` intact. The existing parity test compares a fresh schema at 16 with upgrades from each version 9 through 15.

| Identity | Task 3 rights |
| --- | --- |
| Ledger owner | Applies the migration and manages authority, protected schema objects, and service login provisioning. |
| `fartex_connectors` | Reads the schema version. Uses guarded functions to claim and verify only brokered jobs, reserve approved work, and manage the matching session generation. No direct custody or job table writes, authority decisions, or case and audit writes. |
| `fartex_custody` | Reads the schema version and uses the guarded verifier and custody transaction. The trusted custody component checks signatures before calling the transaction. The transaction appends custody and permitted safe events and finalizes the matching brokered job. No general table writes or approval rights. |
| `fartex_api`, `fartex_agents`, `fartex_collector`, `fartex_detect` | Retain their existing duties. They cannot use the Task 3 execution or custody functions or read the private brokered tables. |

### Integration limits

The dedicated `ClaimBrokered` path uses the existing jobs and approval records. It keeps brokered lease and recovery rules out of the enrolled worker paths. Custody uses a private brokered transaction and reuses the existing evidence store for verified transfers. Existing ledger-init accepts optional `FARTEX_ROLE_PASSWORD_FILE_CONNECTORS` and `FARTEX_ROLE_PASSWORD_FILE_CUSTODY` files through the same SCRAM provisioning path. Current startup needs neither file.

The connectors command and image build without a credential backend. The command fails closed until the broker and custody components are configured. **Kit wiring waits for Task 2.** The secret-store decision is open. Real source adapters, upstream credential and session revocation, production custody key provisioning and rotation, custody export delivery, owner notification delivery, and case and model integrations remain unverified. Restricted custody uses separate filesystem capabilities and has no parser in the Task 3 path. Production mount isolation, parser sandboxing, backup and restore, and retention and holds still need qualification.

At the exact byte ceiling, the source must return EOF with its final authorized bytes. The worker rejects an additional probe when there is no byte budget left. A failed ledger commit can leave unreferenced bytes on a private custody volume. Crash reconciliation and cleanup of those bytes remain unverified.

The independent security review of Tasks 1 and 3 has not run.

### Verification

The tests-first run failed at build time on the missing broker contract, custody APIs, and ledger adapter. Verification used the `dbtest` target of `build/api.Dockerfile` with PostgreSQL 17.12 on a disposable private network. The module sweeps run every package in the `./...` package list separately. Go JSON results count named tests and subtests and exclude package-level results from test totals.

| Check | Packages | Top-level passes | Passes including subtests | Skipped | Failed |
| --- | ---: | ---: | ---: | ---: | ---: |
| Five named Task 3 tests | 1 | 5 | 23 | 0 | 0 |
| Task 3 tests, supporting custody and ledger tests, and upgrade parity | 3 | 13 | 42 | 0 | 0 |
| `go test ./...` | 40 | 1,076 | 1,668 | 11 | 0 |
| `go test -tags fartex_fake ./...` | 40 | 1,090 | 1,682 | 11 | 0 |
| `go test -race` on `internal/collector/...`, `internal/evidence`, `internal/reach`, `internal/ledger`, and `internal/broker` | 7 | 260 | 388 | 0 | 0 |

Both module sweeps skipped the same 11 existing Chainsaw and EVTX tests because the real engine or native event-log samples were unavailable. No Task 3 test skipped. Both `go vet` runs passed. `gofmt -l .` reported no files. The final source snapshot built `build/connectors.Dockerfile` successfully.

### Mutation checks

Each mutation changed one rule in a disposable copy of the source and exited with a test assertion failure. After each run, the overlay was restored and compared with the original. The checkout and the unmodified test snapshot retained the original rules.

| Rule removed | Matching failure |
| --- | --- |
| Live lease expiry fence | `TestM2ExecutorLedgerFencesTakeoverAndKeepsSourceLinks` admitted an expired lease's read and commit. |
| Approval binding recheck before commit | `TestM2CustodyLedgerGuardsAdmission` committed with the wrong approval key and wrote evidence. |
| Cumulative byte budget | `TestM2ExecutorLedgerEnforcesPerGrantBudgetAndStop` admitted bytes beyond the remaining budget, including a byte after exhaustion. |
| Checkpoint after durable evidence | `TestM2ExecutorLedgerFencesTakeoverAndKeepsSourceLinks` advanced a cursor before evidence was durable. |
| Manifest signature verification | `TestM2CustodyManifestAndTransfer` accepted a tampered manifest. |
| Authorization before opening a sealed original | `TestM2CustodyRestrictedStoreIsolation` opened the sealed bytes without approval. |
| Object key in the source-version idempotency lookup | `TestM2ExecutorLedgerFencesTakeoverAndKeepsSourceLinks` collapsed two source links into one. |
| Immutable revocation check | `TestM2ExecutorLedgerEnforcesPerGrantBudgetAndStop` admitted a read after stop when the fixture restored a stale lease row. |
| Confirmed session closure before takeover | `TestM2ExecutorFencesLeaseTakeover/unconfirmed` opened a replacement after the old session failed to confirm closure. |

The unmodified Task 3 custody and executor tests passed again after restoration. Filtered Docker checks returned zero `fxm2c` containers, volumes, networks, and images after cleanup.

## As built (Task 4, SSH)

The `brokered:linux-ssh` profile uses revision 1 through a `broker.Connection` capability defined in the SSH package. Broker-side `OpenLinux` receives the signer, verifies the pinned Ed25519 host key fingerprint (SHA-256) before authentication, checks the registered source identity, and binds the session to the exact approved scope. The fixed operations are identify, journal, audit, and state. The connector sends typed parameters on standard input. Both ends validate the half-open UTC window at microsecond precision and cap it at 24 hours. The journal is limited to `sshd.service` and `systemd-logind.service`, the audit read to `USER_AUTH` and `USER_LOGIN`, and state to process IDs and names plus service state.

The fixture reads synthetic native-format text files. The connector passes native bytes to the Task 3 sink and maps remote failures to safe errors. Replay is idempotent, and verified empty coverage uses a blank cursor. The integration fix records source gaps at the existing cursor even when the attempt captures no evidence. The signed checkpoint and terminal outcome carry the affected window and fixed reason codes, and the connector still returns its safe denied or failed error.

| Fixture condition | Gap code |
| --- | --- |
| Missing journal | `GapUnavailable` |
| Missing audit configuration | `GapVerificationFailed` |
| Short retention | `GapRetention` |
| Insufficient permissions | `GapAccessDenied` |

The original SSH implementation reused the shared worker, ledger, and enrolled profile loader. The S4 licence register and `NOTICE` record the direct dependency `golang.org/x/crypto` v0.56.0 and its required indirect dependency `golang.org/x/sys` v0.47.0, both BSD-3-Clause.

### Qualification limits

The `brokered:macos-logical` fixture covers `com.apple.loginwindow` login records and login-item metadata. The matrix records fixture-only coverage and marks native macOS untested. No real Mac or Linux host was tested. Native journald and auditd reads, live process and service state, and production broker and worker integration remain unverified. WinRM, JEA, Kerberos, PowerShell, and Windows EVTX detector assertions fall outside the SSH verification. The independent security review has yet to run.

### Verification

The tests-first run failed to compile on the undefined SSH types. After implementation, all eight top-level tests and 78 results including subtests passed with zero skips. The race run had the same pass counts and skipped the opt-in OpenSSH fixture.

The `scripts/test/m2/ssh/run.sh` run with the `dbtest` image passed all 28 checks against a real OpenSSH daemon, including the Go connector and refusal cases. The disposable Linux fixture used Alpine 3.25.0 (`linux/amd64`), image digest `sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc`, OpenSSH 10.6p2 (`10.6_p2-r0`), and OpenSSL 3.5.10.

The whole-module runs used the Go 1.26.12 `dbtest` image and separate disposable PostgreSQL 17.12 instances on tmpfs. Initial concurrent `-p 4` attempts hit database cleanup timeouts in `cmd/fartex-api` and a test-role login conflict in `internal/api`. Both final runs passed with the `dbtest` serial package setting and required no changes to either package.

| Check | Packages | Top-level passes | Passes including subtests | Skipped | Failed |
| --- | ---: | ---: | ---: | ---: | ---: |
| `go test -count=1 -p 1 -timeout 20m ./...` | 42 | 1,089 | 1,775 | 14 | 0 |
| `go test -tags fartex_fake -count=1 -p 1 -timeout 20m ./...` | 42 | 1,103 | 1,789 | 14 | 0 |

Each module run skipped seven Chainsaw, four EVTX, two kind, and one OpenSSH fixture checks. The OpenSSH fixture passed separately. `go vet` passed for the default and `fartex_fake` builds on Linux, Windows, and Darwin. `gofmt -l .` reported no paths, and ShellCheck 0.11.0 passed. `govulncheck` v1.11.0 found no vulnerabilities in code or imported packages. Its only module-level finding, GO-2026-5932, affects the unused `golang.org/x/crypto/openpgp` package.

### Mutation checks

Each of six isolated mutations failed its intended subtest. After restoration, the file hashes matched the originals and all eight top-level tests and 78 results including subtests passed again.

| Rule removed | Failing subtest |
| --- | --- |
| Host key pin match | `host_pin/changed` |
| Forwarding rejection | `no_forwarding` |
| Operation allowlist | `arbitrary_exec` |
| Journal unit validation | `injected_journal_unit` |
| 24-hour window bound | `greater_than_24_hours` |
| Missing audit configuration mapping | `missing_audit_configuration` |

## As built (Task 6)

### Connector and coverage

`brokered:kubernetes-workloads` revision 1 uses the Kubernetes REST API and the Task 3 sink. The approved target binds the HTTPS endpoint, CA bundle digest, server name, cluster, namespace UID, pod UID, container, service-account UID, issuer and audience. The connector validates the server certificate before invoking a Kubernetes-specific broker capability on the verified stream. The capability keeps the authenticated request inside the broker. The connector uses direct TLS, accepts only fixed GET operations and applies the grant's request, page, object, byte and time limits. Each raw HTTP response is capped at the smaller of 4 MiB and the grant byte limit divided by the grant request limit. The sink separately admits the evidence bytes.

The role lists `events.k8s.io/v1` events in one namespace and gets the named pod and its log subresource. Event requests select the registered pod UID and validate returned identity. The approved upstream response surface includes the bounded Pod GET for container identity and status. Custody receives the allowlisted metadata projection. The connector checks pod and current container identity around log acquisition. It requests timestamps, a lower bound and a byte cap. Registration explicitly approves any overlap after the requested window for the upstream log response, up to five minutes. The evidence window is UTC, start inclusive and end exclusive. A subsecond log lower bound rounds up to the next whole second and records the precision gap.

Event JSON and timestamped log bytes are preserved in attributed evidence records, including the registered cluster and namespace, object UID, available container and image identity, and requested and observed windows. The metadata record uses the observation time and preserves the pod creation time separately. The sink stores the records under restricted custody by default. The adapter reports retention, truncation, unavailable data, verification and access gaps with fixed status values. Per-record observed windows do not establish continuous coverage. Workload events and logs carry an unavailable control-plane audit status. Audit requires a separately registered off-cluster export.

### Pinned disposable lane

| Input | Pin |
| --- | --- |
| Go dbtest and kind test build | Go 1.26.12, `golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff` |
| Nested Docker | Engine 29.10.2, `docker:29.10.2-dind@sha256:4dda1d83098d4c558ba4699e172b396c85b8c1f93e2f7bd8ad58ab266d902b34` |
| kind | v0.33.0 Linux amd64 binary, SHA-256 `aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d` |
| kind node and bundled kubectl | Kubernetes v1.37.0 Linux amd64, OCI index `sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5`, platform manifest `sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6` |
| Workload fixture | BusyBox 1.38.0-glibc, OCI index `sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4`, Linux amd64 manifest `sha256:f97baa533a26513c453a362be331a43eb60214302f449c16571b23cea141dce4` |
| Module database | PostgreSQL 17.12, `postgres:17.12@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9` |
| Runner lint | ShellCheck 0.12.0, `koalaman/shellcheck:stable@sha256:c9a9cafadb136460fb5a362f6d111427486be1762adb3493d80a56a53c1cc00f` |

The kind run used read-only archives from the pinned amd64 image cache, a private cgroup v2 namespace, an outer network mode of `none` and a Unix socket owned by the nested engine. The driver published the API to loopback inside the runner. Compared with the spike, the test Role requires only `list` on events and the accepted TokenRequest uses the fixture API's standard service audience. The API was probed with the same bound reader for allowed GETs, forbidden GETs and authorization reviews of prohibited writes and stream subresources. The tests exercised upstream rejection of a wrong audience, genuine expiry of a ten-minute token and local refusal to start with the expired credential. The expiry subtest took 660.85 seconds. Fixture log and Secret canaries were absent from the runner output.

The permission-loss test used the Task 3 worker, signer and restricted store with a fixture ledger. It removed the real RoleBinding after the first signed custody commit and checked that the preserved records remained readable through an authorized restricted reader. The attempt finished partial with an access-denied gap and no claimed continuous window. The module sweeps exercised the PostgreSQL ledger separately. Build contexts used the recorded baseline plus Task 6 files and excluded parallel work.

### Verification

The tests-first run failed to compile on missing `SessionInfo`, `Registration` and the profile constants. The final Go counts count named results and exclude package-level results. Inclusive counts include subtests.

| Check | Packages | Top-level passes | Inclusive passes | Top-level skips | Inclusive skips | Failed |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Go dbtest Kubernetes unit tests | 1 | 5 | 29 | 0 | 0 | 0 |
| Nested kind reader and permission-loss tests | 1 | 2 | 4 | 0 | 0 | 0 |
| `go test ./...` against PostgreSQL 17 | 41 | 1,081 | 1,697 | 13 | 13 | 0 |
| `go test -tags fartex_fake ./...` against PostgreSQL 17 | 41 | 1,095 | 1,711 | 13 | 13 | 0 |
| `go test -race` on the Kubernetes package | 1 | 5 | 29 | 2 | 2 | 0 |

The module and race runs skip both kind tests outside the dedicated runner. The kind lane reports those results separately. The other 11 skips are the existing Chainsaw and EVTX checks that require the native engine or event-log samples. Both `go vet` runs and ShellCheck passed. `gofmt -l .` reported no paths. The connector adds no Go dependency. The pinned kind artifacts are already recorded in the S4 register.

### Mutation checks

Each mutation used a temporary Go overlay. Each corresponding assertion failed and the unmodified unit suite passed again. The connector source hash matched before and after all overlays.

| Rule removed | Test assertion |
| --- | --- |
| Verify the API peer before authenticating | `TestM2KubernetesRejectsUnapprovedAPI/wrong_name` detected a broker exchange with the wrong server name. |
| Match the approved namespace | `TestM2KubernetesRejectsUnapprovedAPI/other_namespace` detected an unapproved dispatch. |
| Refuse Secrets | `TestM2KubernetesRejectsUnapprovedAPI/secrets` detected dispatch to the synthetic test peer. |
| Refuse exec | `TestM2KubernetesRejectsUnapprovedAPI/exec` detected dispatch to the synthetic test peer. |
| Keep workload events distinct from audit coverage | `TestM2KubernetesReportsPermissionLossAndAuditGap/audit_distinction` detected a false audit claim. |
| Record the gap after permission loss | `TestM2KubernetesReportsPermissionLossAndAuditGap/gap` detected the missing access-denied gap. |

### Remaining qualification

Production broker issuance and revocation belong to Task 2. Managed clusters, other Kubernetes versions, other engines and architectures, native off-cluster control-plane audit, retention guarantees and historical log completeness remain unverified. The independent security review has not run. Filtered Docker checks after cleanup returned zero `fxm2k` containers, volumes, networks and images.

## As built (integration and gap record)

The integration baseline was committed HEAD `c5ece49`, with Tasks 1, 3, 4 (SSH) and 6 together. Go packages ran serially against throwaway PostgreSQL 17.12. The Dockerfile builds and real-target runs used a committed source snapshot inside disposable Docker engines.

### Go verification

Pass counts are named tests. The inclusive column also counts subtests. All skips were top-level tests.

| Phase | Check | Top-level passes | Passes including subtests | Skipped | Failed |
| --- | --- | ---: | ---: | ---: | ---: |
| HEAD | `go test ./...` | 1,089 | 1,775 | 14 | 0 |
| HEAD | `go test -tags fartex_fake ./...` | 1,103 | 1,789 | 14 | 0 |
| HEAD | Targeted `go test -race` | 273 | 495 | 3 | 0 |
| After fix | `go test ./...` | 1,091 | 1,798 | 14 | 0 |
| After fix | `go test -tags fartex_fake ./...` | 1,105 | 1,812 | 14 | 0 |
| After fix | Targeted `go test -race` | 275 | 518 | 3 | 0 |

Both phases passed `go vet` with the default and `fartex_fake` tags on Linux, Windows and Darwin. Both `gofmt -l .` runs reported no files. The race run covered `internal/collector/...`, `internal/evidence`, `internal/reach`, `internal/ledger` and `internal/broker`. Its three skips were the opt-in OpenSSH and kind tests listed below.

`govulncheck` v1.11.0 reported zero advisories affecting application code and zero in imported packages in both phases. The sole module-level advisory was GO-2026-5932 in `golang.org/x/crypto` v0.56.0 for the unused `golang.org/x/crypto/openpgp` package.

### Gap custody

The custody ledger verifies the signature and the match between the receipt, cursor and coverage before writing under the live lease and grant. Migration 0016 permits a coverage-only checkpoint to keep the current cursor, including the initial blank cursor. Changing the cursor requires a newly committed evidence object since the last checkpoint. Gap reports carry a half-open window within the approved scope and use the six existing reason codes. The window bounds the gap report. Verified coverage requires the entire approved window and zero gaps.

SSH saves the gap before returning a safe denial or failure when it captures zero objects. Kubernetes attaches the approved window to its gap reports and distinguishes access denial, unavailable data and the independent retention gap. The worker carries the accepted coverage into the signed terminal manifest. Partial, denied, verified empty and unknown-coverage outcomes remain distinct.

The tests-first run reproduced the unbounded worker gap, the PostgreSQL rejection of a valid same-cursor gap, the missing SSH gap checkpoint and the missing Kubernetes window. The focused regression suite passed five top-level tests and 41 results including subtests with zero skips or failures. The PostgreSQL checks verified signed checkpoints and outcomes on a fresh schema and an upgrade from 15 to 16. They rejected cursor changes without fresh evidence, invalid windows and reason codes, verified coverage with gaps and writes after stop or completion.

Ten isolated mutations failed their intended assertions. They covered worker window and reason validation, terminal custody validation, the SQL cursor fence and gap validation, the SQL verified-window check, SSH checkpoint submission and Kubernetes window attribution. Each scratch copy was restored byte for byte after its test.

### Integrated builds and real targets

All eight Dockerfiles built successfully from HEAD. The build set was `agents`, `api`, `collector`, `connectors`, `detect`, `gateway`, `launcher` and `site`. The qualification matrix needed no merge edit. The kind Dockerfile, fixture YAML and RBAC YAML had mixed line endings in the checkout. They were normalized to LF and now match their HEAD blobs.

The initial OpenSSH run stopped because the daemon rejected the fixture's generated `authorized_keys` file mode. The runner now creates the file with an explicit mask. The rerun passed all 28 checks, including `TestOpenSSHFixture` using the Go connector from HEAD. The initial kind container's extra Docker nesting blocked node startup. The rerun used a dedicated driver with a private cgroup namespace, no outer network and read-only archives of the pinned node and fixture images. Both kind tests passed, with four passes including subtests and zero skips or failures. The real token-expiry subtest took 660.76 seconds.

Cleanup verified zero `fxm2i` containers, networks, volumes and images on the host engine.

### Integration limits

The module sweeps skipped these opt-in tests.

- OpenSSH and kind — `TestOpenSSHFixture`, `TestM2KindCollectsWithReadOnlyRole` and `TestM2KindPermissionLossReportsGap`.
- Chainsaw — `TestRealEngineVersion`, `TestRealEngineOnProcessCreationLog`, `TestRealEngineOnServiceInstallLogGivesManyMatchesOnFewEvents`, `TestRealEngineOnLogsWithNoMatchGivesNoMatchAndNoError`, `TestRealEngineOnSysmonFileCreation`, `TestRealEngineBadInputs` and `TestRealEngineSkipsADamagedPartAndSaysSo`.
- EVTX — `TestEveryChunkOfEveryRealSamplePasses`, `TestRecordsSeenCoversWhatTheEngineReports`, `TestBuildMakesAValidLog` and `TestBuildRefusesSizesThatAreNotValid`.

Post-fix gap verification used the connector fixtures and PostgreSQL. Native host sources, managed Kubernetes clusters and production broker issuance remain unverified. The independent security review of Tasks 1, 3, 4 and 6 has not run.

## As built (Task 7, API and agent tools)

### Authority and configuration

The Kit session supplies the operator UUID. `X-Fartex-Request: 1` applies to all POST routes. A collection admin registers the case, target profile and operator delegation using the [Kit collection setup routes below](#as-built-kit-operators-and-collection-registration). The authority record sets the source alias and boundary, source owner, identity proof, credential binding and revision, retention, coverage, expiry and collection limits. Changes to scope or delegation require a fresh decision. Use stable opaque registration IDs and display-safe source aliases.

The requesting operator needs `can_request`. A different operator with `can_approve` must approve the same case, target, profile and operation. The ledger refuses self-approval. A delegated approver can deny a pending request. A delegated approver or the still-delegated requester can revoke an approved request.

The launcher creates `secrets/reach_approval_key` on install or when an update first finds it missing. It writes 32 cryptographically random bytes as 64 lowercase hexadecimal characters. On Unix the file has mode `0440` inside the `0700` secrets directory and the API gets the supplemental group needed to read it. Windows uses the launcher's private ACL. Both Docker and Podman mount the file read-only in the API alone, with `FARTEX_REACH_APPROVAL_KEY_FILE=/run/secrets/reach_approval_key`.

The API loads the file at backend setup, trims surrounding whitespace and keeps the resulting text as the key in process memory if at least 32 bytes remain. A grant verifier configured outside the Kit needs the same key bytes through its protected configuration. An unset, empty, unreadable or short key file leaves creation, listing, denial and revocation available and returns `503 reach_approval_unavailable` on eligible approvals. The key value stays out of the ledger, API responses, launcher output, logs and journals.

Updates and rollbacks preserve an existing key. Include it in an encrypted backup with `fartex backup --with-secrets` and recover it into a new directory with `fartex restore FILE --secrets-to DIR`. An ordinary data restore keeps the installation's current key. If the original key is lost, previously signed grants fail HMAC verification with a replacement key. Restore the original bytes to verify those grants, subject to their existing scope and expiry. Preserved evidence remains available.

Migration `0017_reach_projections.sql` was required because the API and investigator roles lacked the scoped registry, active-run lease and custody reads that Task 7 needs. It added guarded reads, model-safe projections, citation checks and a transactional pending event while keeping protected tables private.

Fresh-versus-upgraded parity now compares each starting version from 9 through 16 against a fresh version 17 ledger for rights, triggers, function definitions and settings, projection grants, and constraints.

### HTTP contract

All paths below are under `/api/v1/cases/{id}`. Requests and responses use snake_case. Timestamps in responses are UTC RFC 3339 with fractional seconds when needed. `window_start` is inclusive and `window_end` is exclusive. Send the creation window as RFC 3339 strings with a zero UTC offset and microsecond precision. The server sets the scope revisions, expiry and limits from current registration. `deadline_ns` and `retention_ns` are integer nanoseconds. Strings in the human view are display text escaped with `showText`. The API withholds destination, peer and credential binding fields.

**GET `/collection-targets`** takes no request body. Its `200` response contains up to 100 currently delegated choices in target/profile order. A case without registered reach targets can return `{"items":[]}`.

```json
{
  "items": [
    {
      "target_id": "fixture-target",
      "target_revision": 1,
      "profile_id": "brokered:fixture-logs",
      "profile_revision": 1,
      "policy_revision": 1,
      "operation": "read",
      "purpose": "investigate",
      "source": "Fixture logs",
      "boundary": "Fixture log stream",
      "window_start": "2026-12-13T12:00:00Z",
      "window_end": "2026-12-13T13:00:00Z",
      "expires_at": "2026-12-13T14:00:00Z",
      "limits": {
        "requests": 3,
        "pages": 3,
        "objects": 3,
        "bytes": 4096,
        "deadline_ns": 1000000000,
        "concurrent": 1
      },
      "source_owner": "Fixture owner",
      "expected_coverage": "Fixture records",
      "retention_ns": 86400000000000,
      "can_request": true,
      "can_approve": false
    }
  ]
}
```

**POST `/reach-requests`** accepts the four required fields below and an optional `reason` for a registered live target. Staged imports use the [staged ID request form](#as-built-m2-import-staging-and-brokered-download). Omission gives an empty reason. The ledger stores at most 1,000 UTF-8 bytes of reason text. Reach request bodies are capped at 16 KiB. Case, tenant, requester and investigator run are server-derived. The response is `201` with a single request view in state `pending`.

```json
{
  "target_id": "fixture-target",
  "profile_id": "brokered:fixture-logs",
  "window_start": "2026-12-13T12:30:00Z",
  "window_end": "2026-12-13T13:00:00Z",
  "reason": "Inspect fixture records"
}
```

**GET `/reach-requests`** takes no request body. Its `200` response is an object with the single key `items`, an array of the request views shown below, newest first, capped at 100. The list is unpaginated. Its empty response is `{"items":[]}`.

**POST `/reach-requests/{request}/approve`** requires `{"revision":1}`, where the positive integer comes from the displayed request view. A stale or no-longer-pending preview returns `409 stale_preview`. A changed binding or authority can require a new request because the earlier scope is immutable. A successful approval returns `200` with the single request view in state `approved`.

**POST `/reach-requests/{request}/deny`** accepts an empty body or `{}`. A successful denial returns `200` with the single request view in state `denied`.

**POST `/reach-requests/{request}/revoke`** accepts an empty body or `{}`. A successful revocation returns `200` with the single request view in state `revoked`. The view retains the approved collection ID and any visible receipts.

Every single-view response and every element in the request list has this shape. The action flags reflect delegation and decision state. Approval still validates the key and preview. This example shows an investigator proposal after human approval and partial collection. A human proposal has `run_id: null`. An undecided or denied request has `collection_id: null`. A request with no available job, outcome or coverage has `null` for each unavailable field. `evidence` and `gaps` use arrays even when empty.

```json
{
  "id": "00000000-0000-4000-8000-000000000001",
  "revision": 1,
  "case_id": "00000000-0000-4000-8000-000000000002",
  "requester_id": "00000000-0000-4000-8000-000000000003",
  "run_id": "00000000-0000-4000-8000-000000000004",
  "collection_id": "00000000-0000-4000-8000-000000000005",
  "state": "approved",
  "at": "2026-12-13T13:05:00Z",
  "scope": {
    "target_id": "fixture-target",
    "target_revision": 1,
    "profile_id": "brokered:fixture-logs",
    "profile_revision": 1,
    "policy_revision": 1,
    "operation": "read",
    "purpose": "investigate",
    "source": "Fixture logs",
    "boundary": "Fixture log stream",
    "window_start": "2026-12-13T12:30:00Z",
    "window_end": "2026-12-13T13:00:00Z",
    "expires_at": "2026-12-13T14:00:00Z",
    "limits": {
      "requests": 3,
      "pages": 3,
      "objects": 3,
      "bytes": 4096,
      "deadline_ns": 1000000000,
      "concurrent": 1
    }
  },
  "source_owner": "Fixture owner",
  "reason": "",
  "can_approve": false,
  "can_deny": false,
  "can_revoke": true,
  "impact": "Collection can add source audit entries or load.",
  "stop_behavior": "Stopping blocks further reads. An admitted read can still have effects. Preserved evidence remains.",
  "job_status": "done",
  "outcome": "partial",
  "coverage": {
    "state": "partial",
    "window_start": "2026-12-13T12:30:00Z",
    "window_end": "2026-12-13T13:00:00Z",
    "gaps": [
      {
        "window_start": "2026-12-13T12:30:00Z",
        "window_end": "2026-12-13T13:00:00Z",
        "reason": "retention"
      }
    ]
  },
  "evidence": [
    {"id":"00000000-0000-4000-8000-000000000006","size_bytes":7}
  ]
}
```

Decision `state` is `pending`, `approved`, `denied` or `revoked`. Non-null `job_status` is `queued`, `running`, `done` or `failed`. Non-null `outcome` is `complete`, `empty`, `partial`, `denied`, `unsupported`, `failed`, `stopped` or `unknown_coverage`. Coverage `state` is `unknown`, `partial` or `verified`. Coverage timestamps are `null` when there is no valid covered or gap window. The response lists at most 12 gaps with one of `access-denied`, `query-failed`, `truncated`, `unavailable`, `retention` or `verification-failed`. Evidence contains up to 100 ordinary receipt IDs and sizes. These are brokered object IDs. They have no legacy evidence URL. Sealed receipt existence and counts, original bytes, source cursors and diagnostic output remain in custody.

Error responses have exactly `{"error":"<code>","message":"<plain message>"}`. Clients should branch on the code. Reach routes use `400 bad_request`, `401 unauthorized`, `403 request_header`, `403 reach_denied`, `404 not_found`, `409 stale_preview`, `503 reach_approval_unavailable`, `503 unavailable` and `500 internal`. Shared host and method checks can also return `403 host_not_allowed` or `405 method_not_allowed`.

### Case event stream

The existing `GET /api/v1/cases/{id}/events` uses its existing numeric event IDs and resume cursor. The event name is `reach.updated` and it uses this JSON payload.

```json
{"request_id":"00000000-0000-4000-8000-000000000001","collection_id":"00000000-0000-4000-8000-000000000005","state":"partial"}
```

`state` is the decision on a decision event or the fixed outcome on a terminal collection event. `collection_id` is `null` for pending and denied decisions. The stream checks current sessions and case and source delegation during replay and continued access. A fully withdrawn case returns `404 not_found` on reconnect. An authorized reconnect with a positive cursor receives the unnumbered `reach.access_changed` event with data `{}` before replay. The same event signals a live change to access, followed by stream closure. The portal can discard withdrawn views and re-fetch current lists on these signals. Checkpoint progress is available by polling the request list. The stream emits decision and terminal updates.

### Investigator tool contract

The two tools are advertised in registered reach cases. The description of `list_collection_targets` is "List up to 50 target and profile ID pairs that this investigation can propose for collection." Its schema follows.

```json
{"additionalProperties":false,"properties":{},"required":[],"type":"object"}
```

Its success result is `{"ok":true,"data":[{"target_id":"<opaque handle>","profile_id":"<opaque handle>"}]}` with up to 50 choices. An empty list uses `{"ok":true,"data":[]}`.

The description of `request_collection_scope` is "Propose collection from one listed target and profile for a bounded UTC window. A pending proposal requires a separate operator decision." Its schema follows.

```json
{
  "additionalProperties": false,
  "properties": {
    "target_id": {
      "description": "The opaque target ID from list_collection_targets.",
      "pattern": "^[0-9a-f]{64}$",
      "type": "string"
    },
    "profile_id": {
      "description": "The matching opaque profile ID from list_collection_targets.",
      "pattern": "^[0-9a-f]{64}$",
      "type": "string"
    },
    "window_start": {
      "description": "Inclusive UTC RFC 3339 start (Z, at most six fractional digits).",
      "format": "date-time",
      "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]{1,6})?Z$",
      "type": "string"
    },
    "window_end": {
      "description": "Exclusive UTC RFC 3339 end (Z, at most six fractional digits).",
      "format": "date-time",
      "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]{1,6})?Z$",
      "type": "string"
    }
  },
  "required": ["target_id","profile_id","window_start","window_end"],
  "type": "object"
}
```

A proposal returns `{"ok":true,"data":{"request_id":"00000000-0000-4000-8000-000000000001","state":"pending"}}`. The reach tool errors have shape `{"ok":false,"code":"<code>","error":"<plain message>"}` with codes `invalid_arguments`, `reach_denied` and `reach_unavailable`. Unknown or duplicate fields are refused. Handle pairs bind to current target/profile revisions and the run's in-memory key. The ledger derives case and initiating operator from the first active investigation job lease and rechecks the lease and source delegation. A retried or taken-over lease cannot propose. The tools create pending requests only. Approval is the first operation that can create a grant and collection job.

### Model context boundary

The model view leaves out brokered originals and same-case legacy copies of matching content. The agent queries filter counts, evidence, findings, occurrences, linked entities, graph edges, analyses, collections and new citations by eligible lineage. In registered reach cases, remaining legacy results keep bounded links, fixed states and summary metadata. Free-form source text, raw or extracted evidence, hashes, labels, connector errors and connection details are excluded. The existing M1 wrapped format remains for the legacy M1 view. The runner retains safe result data and server-generated call links in M2 follow-up frames. It discards free-form assistant prose, tool arguments and provider state from M2 replay. The replay fence rechecks eligibility and stops the run when the projection or an earlier choice has changed. M2 traces keep call names, linked IDs and result metadata. Stored historical M1 traces remain in the human investigation API and are never loaded into provider replay.

### Verification

The tests-first PostgreSQL runs reproduced missing routes, missing proposal tools and restricted data in agent counts and lookups. The previous focused Task 7 tests passed again after all eight mutations were restored. The follow-up verified the corrected upgrade fixtures and repeated the serial checks using the repository-pinned Go 1.26.12 image and throwaway PostgreSQL 17.12.

Both upgrade fixtures migrate to the requested starting version and calculate the expected upgrade count from `ledger.LatestSchemaVersion`. The durable-gap test verifies migration 15 → 17 and retains its custody assertions.

| Check | Packages | Passes top-level / inclusive | Skips top-level / inclusive | Fails top-level / inclusive |
| --- | ---: | ---: | ---: | ---: |
| Original focused Task 7 and post-mutation rerun, each with `fartex_fake` | 3 | 3 / 18 | 0 / 0 | 0 / 0 |
| Focused upgrade and projection tests with `fartex_fake` | 1 | 3 / 29 | 0 / 0 | 0 / 0 |
| `go test ./...` | 43 | 1,108 / 1,911 | 14 / 14 | 0 / 0 |
| `go test -tags fartex_fake ./...` | 43 | 1,122 / 1,925 | 14 / 14 | 0 / 0 |
| `go test -race -tags fartex_fake` on API, agents, ledger, reach and collector packages | 10 | 423 / 792 | 3 / 3 | 0 / 0 |

Both whole-module runs and the race run passed. The parallel import package passed in each run.
Both `go vet` runs passed.
`gofmt -l .` returned no paths.

The default and tagged module sweeps skipped these opt-in checks.

- OpenSSH and kind — `TestM2KindPermissionLossReportsGap`, `TestM2KindCollectsWithReadOnlyRole`, `TestOpenSSHFixture`.
- Chainsaw — `TestRealEngineSkipsADamagedPartAndSaysSo`, `TestRealEngineVersion`, `TestRealEngineOnProcessCreationLog`, `TestRealEngineOnServiceInstallLogGivesManyMatchesOnFewEvents`, `TestRealEngineOnLogsWithNoMatchGivesNoMatchAndNoError`, `TestRealEngineOnSysmonFileCreation`, `TestRealEngineBadInputs`.
- EVTX — `TestEveryChunkOfEveryRealSamplePasses`, `TestRecordsSeenCoversWhatTheEngineReports`, `TestBuildMakesAValidLog`, `TestBuildRefusesSizesThatAreNotValid`.

The race sweep skipped `TestM2KindPermissionLossReportsGap`, `TestM2KindCollectsWithReadOnlyRole`, `TestOpenSSHFixture`.

### Mutation checks

All eight temporary Go overlays failed their intended assertions. The isolated copies were restored byte for byte and the working files retained their pre-mutation SHA-256 hashes.

| Rule removed | Observed failure |
| --- | --- |
| Require the session actor | The forged body actor reached the delegation check and returned 403 instead of the expected 400 rejection at the input boundary. |
| Bind decisions to the case in the path | A deny in another case returned 200 instead of 404 and changed the fixture request. |
| Require the submitted preview revision | A stale approval returned 200 instead of 409. |
| Re-check stream access during delivery | The live stream failed to send the withdrawal signal. |
| Exclude approval from the investigator schema | The fake approval definition was detected in the advertised tools. |
| Refuse extra tool fields | A call containing an extra field returned a pending proposal. |
| Exclude restricted evidence from counts | The evidence total was two instead of one. |
| Escape hostile source text | The target response exposed the raw direction-control character in the source label. |

### Open items and verification limits

The React portal, keyboard workflow and browser handling of withdrawn views remain for the portal task. The API reports checkpoint progress through polling, terminal changes through SSE and retained evidence through ordinary receipt metadata. Per-source health, per-source impact details and release authorization remain open. [Brokered original downloads](#as-built-m2-import-staging-and-brokered-download) have a separate permission and route. Existing legacy uploads and historical human investigation traces and citation links retain their own paths. The model does not read those historical traces. The test fixtures used synthetic sources and a fake provider. Live broker issuance, native-source qualification and real-provider replay remain unverified. The independent security review has not run.

Follow-up cleanup confirmed zero `fxm2t` containers, networks, volumes and images. All seven existing `fartex-*` containers were still running and healthy.

## As built (Kit operators and collection registration)

On the Kit host, `fartex operator add --approver` creates a separate identity and prints its one-time sign-in link. Pass `--investigator` to allow request membership, `--approver` to allow approve membership, or both. `--admin` also grants the right to manage the collection registry. An optional operator name may follow the flags. `fartex operator list` shows operator UUIDs, roles, and disable times. `fartex operator link ID` issues a fresh link for an active operator. The launcher displays each sign-in link once and opens only the plain portal URL during bootstrap. Links expire after ten minutes. The bootstrap operator retains both roles and the collection admin right.

`fartex operator disable ID` disables the identity, invalidates outstanding links, revokes its sessions, and removes its collection memberships. The ledger audits the disable and writes a case event and audit entry for each removed membership. The Kit owner can provision another admin locally with `fartex operator add --investigator --admin` if needed.

Each route below requires an active collection admin's session and `X-Fartex-Request: 1`. Success returns `204`.

| Route | Request body and effect |
|---|---|
| `POST /api/v1/cases/{id}/collection-registration` | Send `{}` or an empty body to register an existing case under the Kit tenant with policy revision 1. |
| `POST /api/v1/cases/{id}/collection-targets` | Send `authority` with `scope`, `owner`, `record`, `identity_verified: true`, `retention_ns`, and `expected_coverage`. The scope contains `target`, `window_start`, `window_end`, `expires_at`, and `limits`. The target includes the operation, source identity and credential binding. Provide `enrolled_endpoint_id` when the source maps to an enrolled endpoint. The route derives case, tenant, and policy from the registration and requires any supplied values to match. |
| `POST /api/v1/cases/{id}/collection-memberships` | Send `operator_id`, `target_id`, `profile_id`, and `right` set to `request` or `approve`. The ledger uses the target's registered operation and checks the operator's role. An identical existing grant is a no-op. |

The three writes use guarded ledger functions and audit each change alongside its case event. The new target route registers live sources. An admin may grant one right to themselves. The complementary right for the same target, including across profiles and in either order, requires a grant from another admin. A Kit with one admin can grant request to the investigator and approve to a separate operator. The requester still cannot approve their own request even when another admin has granted both rights.

Migration `0019_collection_operators.sql` preserves existing operator and session IDs, binds outstanding links to the bootstrap operator, and restricts registry writes to the API database role through guarded functions. The investigator and model gateway have no registry write path. The PostgreSQL HTTP test uses two sign-in links, registers a case and target, grants memberships, refuses self-approval, queues `reach.collect` after separate approval, and revokes it. It covers missing membership, disabled operators, another case's target, and expired authority. The parity test compares a fresh ledger with upgrades from 0018 through both 0019 and 0020, and from 0019 through 0020. The restore validator lists the 0019 functions separately from the 0020 broker functions.

## As built (Task 5, bounded import)

`brokered:import-native-export` revision 1 reads one approved staged object through the Task 3 worker and custody sink. The local capability pins a private staging root with `os.Root`. It resolves only a 64-character lowercase hexadecimal staged ID and reads a regular file under that root. The approved target commits to the versioned SHA-256 of the protected receipt, including the tenant, case, immutable object version, registered source and owner, classes, format, declared UTC window, export time, independent source receipt reference, stager, size and staging SHA-256. The connector checks the live execution before each read chunk, validates the data against the approved size and staging digest, and transfers the validated bytes unchanged. It admits one request, one page and one native object for a successful import, subject to the remaining grant bytes and execution deadline. An attempt that already admitted a source read can finish from a committed checkpoint. A cut before that checkpoint requires fresh approval for another read.

The signed custody receipt keeps the staging SHA-256 separate from the source SHA-256 and source signature results. Custody checks a supplied native SHA-256 and, when configured for the registered source, a normalized detached Ed25519 signature over the native digest. Failed checks cannot publish verified evidence. Other signature schemes or keys without configured trust remain unavailable. An independent provenance reference is required. Provider origin remains unverified by the import.

The revision accepts UTF-8 JSON, single-disk non-ZIP64 ZIP with store or deflate, canonical USTAR, and single-member gzip wrapping JSON. The limits are 8 MiB of staged bytes, 64 archive entries including directories, 16 MiB total expanded bytes, a 64:1 expansion ratio, 192 archive-name bytes, eight path components and zero nested archives. The ZIP ratio also applies per member. Physical staging reads use chunks of up to 32 KiB. Archive path components and opaque receipt fields have a 96-byte limit. The receipt allows up to 12 classes, 256 bytes of signature data and 4,096 bytes of encoded custody provenance. Archive inspection keeps member data in memory and rejects ambiguous paths, special files, malformed containers and truncated data. Archives, suspected credentials and uncertain content use restricted custody. Only the fixed JSON login-event shape of up to 512 bytes can reach the ordinary custody store, subject to the filename and content checks. Staging records a fixed filename suspicion flag without retaining the supplied filename in custody metadata. Custody records and restricted bytes stay behind the existing brokered permissions.

Every successful import reports unknown source coverage. A recognized single Kubernetes audit v1 JSON Event of up to 256 KiB can supply observed timestamps within the approved window. Other accepted formats retain the declared window and export time. The custody record distinguishes an observed source time from the approved-window anchor required for transfers with no observed time.

### Qualification and staging contract

Production provider exports, provider-origin authentication, managed staging and the production broker and custody composition remain unverified. Direct EVTX and NDJSON are outside this revision's supported formats. The qualification row is fixture-only. The independent security review has not run.

The [HTTP staging route](#as-built-m2-import-staging-and-brokered-download) implements the protected staging receipt and opaque ID handoff. Give the staging service exclusive write access to its private root. Give the broker read access and limit each worker to its approved object through the local capability. Keep any raw source receipts and signatures that need other verification in protected storage, and use registered source keys for verified assertions.

### Verification

The tests-first container run failed on the missing import APIs before implementation. The import tests use generated fixtures, an injected ledger for the active grant, and the real worker, custody stores and signed receipts. The full-module sweeps used Go 1.26.12 and disposable PostgreSQL 17.12 with serial packages. The initial full-checkout runs hit the upgrade fixture's 0016-only migration count after parallel work added migration 0017. Both reruns passed after a separate fixture update. The refreshed sweeps also passed `TestM2AgentProjectionKeepsRestrictedDataOut`.

| Check | Packages | Passes top-level / inclusive | Skips top-level / inclusive | Fails top-level / inclusive |
| --- | ---: | ---: | ---: | ---: |
| `go test` on `importexport` | 1 | 14 / 94 | 0 / 0 | 0 / 0 |
| `go test ./...` | 43 | 1,108 / 1,911 | 14 / 14 | 0 / 0 |
| `go test -tags fartex_fake ./...` | 43 | 1,122 / 1,925 | 14 / 14 | 0 / 0 |
| `go test -race` on `importexport` | 1 | 14 / 94 | 0 / 0 | 0 / 0 |

Vet passed with default tags and `fartex_fake` on Linux, Windows and Darwin. `gofmt -l .` returned no paths. `FuzzExportArchiveLayouts` and `FuzzExportStagedID` each passed a 60-second run.

Both whole-module sweeps skipped the same opt-in fixtures.

- OpenSSH and kind — `TestOpenSSHFixture`, `TestM2KindCollectsWithReadOnlyRole` and `TestM2KindPermissionLossReportsGap`.
- Chainsaw — `TestRealEngineVersion`, `TestRealEngineOnProcessCreationLog`, `TestRealEngineOnServiceInstallLogGivesManyMatchesOnFewEvents`, `TestRealEngineOnLogsWithNoMatchGivesNoMatchAndNoError`, `TestRealEngineOnSysmonFileCreation`, `TestRealEngineBadInputs` and `TestRealEngineSkipsADamagedPartAndSaysSo`.
- EVTX — `TestEveryChunkOfEveryRealSamplePasses`, `TestRecordsSeenCoversWhatTheEngineReports`, `TestBuildMakesAValidLog` and `TestBuildRefusesSizesThatAreNotValid`.

### Mutation checks

Each mutation changed one rule in a temporary Go overlay. Every targeted assertion failed. Removing the overlays left the checkout and verification snapshot with their original SHA-256 hashes, and the unmodified import suite passed again.

| Rule removed | Observed failure |
| --- | --- |
| Pinned root file open | `TestM2ExportImportPinnedStagingRoot` lost access to the approved original after its staging directory was renamed. |
| Staging SHA-256 equality | `TestM2ExportImportRejectsChangedStage` accepted modified bytes of the same size. |
| ZIP archive member-count limit | `TestM2ExportImportBoundsAndArchiveIntegrity/archive-count` admitted 65 members. |
| Archive expansion-ratio limit | `TestM2ExportImportBoundsAndArchiveIntegrity/expansion-ratio` admitted an over-ratio archive. |
| Restricted routing for a suspected filename | `TestM2ExportImportClassifiesStagedFilename` lost the restricted receipt. |
| Native-byte budget before reading | `TestM2ExportImportPreservesProvenance/oversized` admitted a staged read above the grant limit. |
| Approved receipt digest binding | `TestM2ExportImportBindsProtectedReceipt/version` accepted a substituted receipt version. |

Docker cleanup verified zero `fxm2e` containers, networks, volumes and images.

## As built (M2 import staging and brokered download)

**POST `/api/v1/cases/{id}/staged-imports`** requires an operator session, the existing `X-Fartex-Request: 1` header, and current staging delegation for the case and registered source. Send `multipart/form-data` with a JSON `metadata` part followed by one `file` part. Metadata supplies `source`, `classes`, `window_start`, `window_end`, `exported_at`, `source_receipt`, `size_bytes`, `sha256` and the declared `format` (`json`, `zip`, `tar` or `gzip-json`). The optional `source_sha256` records an independent source digest. The service streams an original subject to the 8 MiB cap, verifies exact length and SHA-256, and identifies the content format. The supplied filename contributes a protected suspicion flag. The service generates the opaque storage name. A successful response is `201` with `staged_id` and `expires_at`.

The uploader uses `{"staged_id":"<staged_id>"}` with `POST /api/v1/cases/{id}/reach-requests`. The server derives the target and scope from the protected receipt and uses the existing second-operator approval flow. The import loader rechecks the active lease and signed approval and supplies the original receipt, cumulative budget and deadline to the import broker. Staged bytes and receipt contents stay in the custody path. A stage expires within one hour, subject to a shorter source authority or retention deadline. The API sweeps its private spool every minute and keeps the protected receipt for custody and request history.

**GET `/api/v1/cases/{id}/brokered-evidence/{evidence}/content`** requires an operator session, current case and source access, and an explicit download permission. It checks the case and object against the protected custody records and serves verified ordinary originals with an attachment filename, `application/octet-stream`, `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`. The ledger commits a `brokered.download` audit record before the response sends any bytes. The route withholds restricted originals and matching artifacts in the same case. Restricted originals remain accessible through the existing restricted custody capability. Investigators and the model gateway have no download authorization.

Migration `0018_import_and_download.sql` adds protected source class registration, staged receipts and per-operator download permissions. Its guarded database functions pin `search_path`, revoke public execution and grant only the entry points required by the API and connector roles. The restore validator accepts the new function signatures.

Set `FARTEX_IMPORT_STAGING_DIR` to the API-owned private spool and `FARTEX_BROKERED_EVIDENCE_DIR` to the ordinary brokered originals store mounted read-only for the API. Both locations use directory trees separate from the legacy evidence store. The owner registers eligible import source classes and download permissions. Source and owner IDs in import receipts use the connector's opaque identifier format. The deployed broker and custody service composition remains to be qualified.

The tests-first container run against the original routes failed with `404` on both new endpoints. Nine isolated Go overlays then removed individual protections from the implemented routes and SQL. Each mutation produced the assertion failure below. The cross-case check removed both the ledger and HTTP case guards after confirming that the HTTP check blocked the request on its own. Source digests matched after the overlays.

| Protection removed | Failing test |
| --- | --- |
| Streamed size cap | `TestM2ImportRoutes/cap_hash_format_size` |
| Declared SHA-256 comparison | `TestM2ImportRoutes/cap_hash_format_size` |
| Content-format validation | `TestM2ImportRoutes/cap_hash_format_size` |
| Path-like filename suspicion | `TestM2ImportRoutes/path_like_name_is_inert` |
| Staged-ID case binding | `TestM2ImportRoutes/another_case_and_direct_source` |
| Expiry check during staged-ID lookup | `TestM2ImportRoutes/expired_id` |
| Restricted-artifact filter | `TestM2BrokeredDownloadRoute/case_operator_and_restricted` |
| Agent role exclusion from download | `TestM2BrokeredDownloadRoute/case_operator_and_restricted` |
| Mandatory download admission audit | `TestM2BrokeredDownloadRoute/audit_failure_prevents_download` and `TestM2BrokeredDownloadRoute/audited_attachment` |

Verification used the repository-pinned Go 1.26.12 image and disposable PostgreSQL 17.12 fixtures. Focused tests exercised the HTTP guards and format checks, second-operator approval and live lease receipt, custody integrity and audit failure, role isolation, and fresh versus upgraded schema privileges through migration 0018.

| Check | Result |
| --- | --- |
| Focused tests with `fartex_fake` | Passed in all six touched Go packages. |
| `go test ./...` | 43 packages, 1,948 tests and subtests passed, 14 opt-in tests skipped. |
| `go test -tags fartex_fake ./...` | 43 packages, 1,962 tests and subtests passed, 14 opt-in tests skipped. |
| Race tests with `fartex_fake` | Passed in all six touched Go packages, with the ledger rerun after the test privilege matrix update. |
| `go vet` with default tags and `fartex_fake` | Both passed. |
| `gofmt -l` | No paths reported. |
| Unmodified route, format, migration and restore tests after mutation runs | Passed. |

Docker cleanup verified zero `fxm2r` containers, networks, volumes and images.

## As built (Task 7, portal)

The case header shows the pending count and oldest unexpired request in the API's visible list. Press `r`, choose **Open guided collection** from the command palette, or use the header button to open the panel. `Esc` dismisses a confirmation first, then closes the panel and returns focus. The panel uses the workspace's existing dialog, investigator list, inspector and status styles.

An operator can request collection without a model. The form uses the delegated targets and profiles returned by the API. It shows the registered limits and checks the UTC window, expiry, retention and reason length before submission. The preview displays the server's scope, impact, stop behavior and requester, including the run ID for an investigator proposal. Approve, Deny and Revoke each require confirmation. Approve sends the displayed request revision. The panel explains the separate-operator rule and the kit owner's approval-key configuration when applicable.

`reach.updated` refreshes the request list and invalidates an affected preview. Disconnects block open previews and reconnects trigger a fresh read. `reach.access_changed`, authorization failures on refetch and revocations clear the affected data. The SSE parser delivers unnumbered access notices while retaining the numbered replay cursor. Checkpoint progress is polled. Coverage and each outcome gap have separate wording and a safe next step. The evidence inspector opens verified receipts by ID and shows the evidence still visible after a stop.

### API contract notes

The route examples match the Go response shapes. The nullable-window wording applies to aggregate coverage. Go emits a gap entry only with valid, non-null bounds and uses the aggregate coverage window for that entry. The API provides job, outcome and coverage fields for source health. Expiry is derived from the scope timestamp. Brokered receipt IDs refer to the custody store, so the inspector shows receipt metadata with no legacy content URL.

### Development fixtures

With `FARTEX_DEV_MOCK=session`, open `#/cases/mock-reach` on the development or preview server. `/__mock/reach?name=` selects `none`, `pending-human`, `pending-investigator`, `stale-preview`, `self-approval`, `approval-unavailable`, `running`, `done`, `revoked` or `access-withdrawn`. `/__mock/reach?revise=1` publishes a revision change. `/__mock/reach?operator=approver` switches the mock session to a separate approver on reload.

### Verification

The tests-first container run found all six initial tests failing on the missing production modules, including all three named Task 7 tests. Final checks used the existing Docker `portal` target. `tsc --noEmit` passed, Vitest passed all 988 tests across 71 files with zero failures, and `npm audit` found zero vulnerabilities. `npm run build` passed its size check. The production assets omitted the mock scenarios even with the development mock flag set.

| JavaScript | Bytes | Limit |
| --- | ---: | ---: |
| Entry and static imports | 189,318 | 190,000 |
| Graph view | 224,261 | 260,000 |
| GuidedCollection lazy chunk | 12,635 | |
| ReachApproval lazy chunk | 8,714 | |
| ReachWorkspace lazy chunk | 6,888 | |

The checks used fixtures and component rendering in Vitest. Browser appearance and keyboard focus in a browser remain unverified. Docker cleanup verified zero `fxm2p` containers, images, volumes and networks.

## As built (Task 8, installed kit and qualification)

### Deployment gap before changes

The API already mounts the reach approval key. The ledger defines connector and custody roles and the migrator accepts optional password files for both. Restore already recognizes selected broker and custody functions. The kit supplies neither password file and has no connectors service, connector configuration, embedded state, custody seed, restricted store, import spool or ordinary brokered evidence mount. The launcher and release service lists omit the connector image. Existing backup coverage of the ledger and legacy evidence does not establish recovery of separate custody files.

The existing connectors command hosts the embedded broker, executor and custody writer in one process with two database identities. It registers Linux SSH and Kubernetes, opens restricted storage and passes nil for ordinary storage. Fixture adapters do not establish installed live support. A stopped process cannot open new sessions. Outage behavior, file permissions, restore and deployed acquisition still require tests.

### Installed behavior

The default release adds one image, `fartex-connectors`, containing the existing broker, executor and custody writer. They share a process and filesystem permissions. Connector and custody operations use separate existing database logins. The one-shot owner migrator sets passwords from files. No migration was needed. The restore allow-list already contained the deployed signatures. `TestM2BackupDumpObjects` now checks additional exact signatures and rejects a wrong owner and argument type.

The service runs as 65532 with a read-only root, all capabilities dropped, no new privileges, 512 MiB of RAM, one CPU and 128 PIDs. It has no published port or engine socket. Only the ledger shares its internal network. Readiness indicates startup completed. No source route or registration is supplied by default. The launcher writes a protected configuration, preserves SSH and Kubernetes registrations on update and rebuilds fixed paths. It provisions a separate broker key and signing seed and refuses to silently replace lost keys on an installed kit. The API gets read-only ordinary originals and a separate temporary upload spool. The installed executor still has only the Linux and Kubernetes profiles. Staging an import does not qualify end-to-end import dispatch.

The launcher labels the new resources and includes the connector in image selection, readiness, upgrades, rollback and removal. Backup adds separate ordinary and restricted archives, checks digest-based paths and bytes, and excludes staging, the credential volume, broker key and private signing seed. Retain key recovery material separately. A restore changes the broker incarnation. Re-enter bindings and require fresh approvals. The signed recovery helper uses a disposable signer and an independent public anchor. Its signed records are sealed fixture objects. Production ledger signature recovery, old grants across a deployed restore and hold enforcement still require qualification.

### Disposable verification

**M2 milestone exit remains false.** No lab access, owner attestation, independent security review, real model, browser, signing or publication. The site release page remains deferred. The draft quick start describes the operator workflow. See [controller setup](../../scripts/test/m2/README.md). The initial three installed-kit tests failed on the original snapshot for service inclusion, configuration and preflight. The recovery tests initially failed to compile without the key reader and custody archive validator.

The Linux amd64 Debian Docker lane ran with private cgroups, independent storage, no host socket, no published host port and no outer network. Only its inner launcher used the standard project and loopback portal. The staged core kits reused local test image files and portal assets with freshly built fake-provider Go services. All 133 checksums per kit verified for 0.1.0, 0.2.0 and the intentionally unhealthy 0.3.0. These are unsigned local test versions. The optional M3 fleet was off because a matching YARA build was not verified. The retained Task 11 query OCI SHA-256 matched `bdf6f8c46a99f86eda8eb91208615850f8fd599cebaa2586cfb7b8552c9dd8cf`. Worker inputs last changed at a328e9a before the archive build. The verified archive was imported with the cached Skopeo tool. No DuckDB rebuild or query execution. No new production dependency or third-party image. Test helpers use the existing Debian M1e tools, Python standard library, Go, OpenSSH, kind and pinned node and BusyBox fixture images.

| Lane | Observed checks | Qualification still open |
| --- | --- | --- |
| m2-install-and-upgrade | Cold 37,145 ms and warm 1,225 ms on the first offline run. Protected state and wrong checksum refusal passed. M1e Debian offline install 12/0/0, backup_restore 16/0/0, update 17/0/0 including automatic rollback, uninstall 16/0/0. Total 61/0/0. | The test versions used the current schema. An actual M1 installation with enrolled collection, findings and custody was not upgraded. No Podman or other host qualification. |
| m2-source-matrix | Linux OpenSSH 28 checks, kind Kubernetes 1.37.0 two required tests including permission loss and real expiry, four endpoint fixture tests and four import fixture tests passed. Windows, AD and API staged JSON fixtures preserved three originals and denied six substitutions. macOS used synthetic logical records. | Native Windows, AD, macOS and provider APIs unverified. Linux and kind exercised real disposable transports with test fixtures outside the installed worker. No comprehensive source access-log reconciliation. |
| m2-secret-canaries-and-outages | Four fake-model and nine broker-related tests passed. Stopping the gateway allowed human upload. With connectors stopped, a synthetic request stayed queued for three reads and was revoked. The seeded marker was absent from the journal, archive and expanded database dump. | Empty service logs provided no leakage evidence. Deployed audit outage, gateway traffic and complete trace capture remain unverified. |
| m2-custody-restore | Damaged backup refused. Legacy bytes and custody verified. Separate synthetic ordinary and sealed objects and signed records were withdrawn after backup, restored, and checked with the held public key. Missing trust was rejected. | A hold-protected case and reproduction of a linked Windows finding remain open, along with deployed grant replay and signing-key recovery. |
| m2-analyst-walkthrough | [Disposable SSH fixture passed](#as-built--ssh-browser-walkthrough-15-december-2026) on 15 December 2026. All 10 steps passed with zero upstream visits. | Human decision accuracy, handoff quality and authorized live qualification remain open. |
| m2-authorized-live-exit | Skipped. The controller checks a protected signed receipt and refuses execution in this environment even with an attestation. | An authorized runner, independent review, S1 isolation and owner approval are required. No live evidence was gathered. |

The first combined controller recorded 19 passed, 0 failed and 19 unverified checks. The signed recovery rerun recorded 15/0/28. The expanded dump scan initially failed because Python's buffered file position differed from the inherited descriptor position. Unbuffered handoff and an offset regression test corrected it. The final installed canary rerun recorded 17/0/27. These snapshots include aggregate and unselected checks and must not be summed. All three reported incomplete. The operator decisions in the earlier table remain open, including embedded storage versus OpenBao, key recovery, the provider and authority model, approval policy, retention, access, isolation, model routing and qualification thresholds.

### Final tests and cleanup

The sequential whole-module runs used the digest-pinned Go 1.26.12 Bookworm image, two CPUs, 2 GiB, GOMAXPROCS=2, GOGC=50 and go test -p 1 -count=1 -json ./... with the optional fartex_fake tag. The test database was a separate disk-backed PostgreSQL 17.12 instance with UTF-8 and SCRAM. All changed Go sources matched the tested snapshot.

| Configuration | Named passes including subtests | Failed | Skipped | Package pass/fail/skip |
| --- | ---: | ---: | ---: | --- |
| Default | 2,478 | 0 | 27 | 47/0/9 |
| fartex_fake | 2,492 | 0 | 27 | 47/0/9 |

Both added 24 passes over baseline. The skipped OpenSSH and kind tests ran separately. Other skips covered external detection samples, native analysis, deployed engine tests and Git index mode in the snapshot. The upgrade checks included schema 14, preservation of earlier ledger rows, a simulated pre-connector launcher and real updates between the current test builds. The API database test refused download on audit failure. The broker test rejected restored state without bindings. Controller tests passed 20/20 after adding the named walkthrough skip and live alias. Neither restricted lane was invoked. The full disposable run preceded the last reporting and helper changes. Installed checks were rerun separately. Host cleanup found zero fxm2k containers, networks, volumes or images and seven running healthy development containers.

### Task 8 file inventory

- `build/api.Dockerfile`
- `build/connectors.Dockerfile`
- `cmd/fartex-connectors/main_test.go`
- `cmd/fartex-connectors/main.go`
- `deploy/compose/kit.yaml`
- `deploy/compose/podman.yaml`
- `docs/drafts/quick-start.md`
- `docs/plans/M2-collection-and-credentials.md`
- `internal/collector/brokered/importexport/source_matrix_test.go`
- `internal/launcher/backup.go`
- `internal/launcher/compose.go`
- `internal/launcher/custody_recovery_test.go`
- `internal/launcher/custody_recovery.go`
- `internal/launcher/fakeengine_test.go`
- `internal/launcher/fakeevidence_test.go`
- `internal/launcher/install_rollback.go`
- `internal/launcher/install_test.go`
- `internal/launcher/install.go`
- `internal/launcher/installer_security_test.go`
- `internal/launcher/kit_m1d_test.go`
- `internal/launcher/kit_secfix_test.go`
- `internal/launcher/kit_test.go`
- `internal/launcher/m2_connectors_test.go`
- `internal/launcher/ownership.go`
- `internal/launcher/platform_unix.go`
- `internal/launcher/podman_test.go`
- `internal/launcher/reach_approval_key_test.go`
- `internal/launcher/restore_dump_test.go`
- `internal/launcher/restore.go`
- `internal/launcher/secrets_secfix_test.go`
- `internal/launcher/secrets.go`
- `internal/launcher/state.go`
- `internal/launcher/uninstall.go`
- `internal/launcher/up_test.go`
- `internal/launcher/up.go`
- `internal/launcher/update.go`
- `internal/release/release_test.go`
- `internal/release/release.go`
- `scripts/release/build.sh`
- `scripts/test/m1e/lane-cases.sh`
- `scripts/test/m1e/lane-lib.sh`
- `scripts/test/m2-exit.sh`
- `scripts/test/m2/browser.mjs`
- `scripts/test/m2/canaries.sh`
- `scripts/test/m2/compose.yaml`
- `scripts/test/m2/custody/main_test.go`
- `scripts/test/m2/custody/main.go`
- `scripts/test/m2/Dockerfile`
- `scripts/test/m2/driver.py`
- `scripts/test/m2/qualify.py`
- `scripts/test/m2/README.md`
- `scripts/test/m2/ssh/run.sh`
- `scripts/test/m2/test_qualify.py`

### Task 8 follow-up, 14 December 2026

**M2 remains open.** These are synthetic, offline Linux amd64 results. Neither the analyst walkthrough nor the authorized live lane ran. There was no lab contact. The private Debian 12 controller used a nested Docker 29.1.3 engine and Compose 5.0.0, private storage, no host socket, no published host ports and no external interface. The unsigned local candidate was based on 1676fa7. The 0.2.0 bundle SHA-256 was `60ee20cd1402b6dc4d618394ea8ffc4e67ac98231088976b3166b0f324132bfd`.

**Historical upgrade.** The retained M1e 0.1.0 launcher and bundle installed schema 14. Bundle SHA-256 was `9143368711be7f95bc7e713cda0efd993d4e672fc77bd6250d57cc986afb56e6`. The controller uploaded and read a real synthetic original, then seeded an enrolled endpoint, completed collection, matching file link, detection run, finding and occurrence in the old database. No enrolled client was contacted. The candidate updated that deployment to schema 24 with analysis off. The same IDs, join path, bytes, valid chain and first receipt survived. A separate Go regression creates a collected file and detection using ledger writers at schema 14 and checks the links and receipt after migration. The installed rerun recorded 21 passed, 0 failed and 25 unverified checks.

**Canaries and outages.** The installed test blocks approval audit writes, requires a failed approval with zero committed decisions, receipts, events and collection jobs, then verifies that the same approval works after recovery. With connectors stopped the request stays queued until revoked. Gateway outage permits human upload. Denying read access to a disposable mounted secret at each service startup produced real API, connector and gateway failure logs. Each service had to fail, recover with the original permissions, become healthy and show the expected diagnostic. The controller scanned those logs, the journal, backup and expanded dump. The scanner now handles partially escaped percent and JSON byte sequences across buffer boundaries. A separate offline loopback test scanned both HTTP directions and required the fake gateway to redact its provider canary. Full installed traffic and trace coverage remain open. Nine targeted Go checks including subtests passed with no failures or skips. These covered denied download on audit failure, external revocation cancelling an open session, and rejection of one byte beyond the exact remaining grant budget.

**Restore.** The fleet-enabled custody controller recorded 22 passed, 0 failed and 24 unverified checks. It validated signed original recovery and missing-key refusal. The controller explicitly inserted owner fixture grants for each synthetic EVTX upload. Chainsaw normalization and search produced a linked Sigma receipt before backup. After restore a new case ingested the bytes read from restored custody. Fresh evidence and finding IDs, the same SHA-256, event locator and rule digest, and a scoped receipt linking the new event were required. No durable hold operation was identified in the current ledger or API. Hold-protected reads, restored grant replay and signing-key recovery remain unverified.

**Combined lifecycle.** The retained query archive matched `bdf6f8c46a99f86eda8eb91208615850f8fd599cebaa2586cfb7b8552c9dd8cf`. Its Dockerfile, module files and worker source inputs were unchanged from a328e9a. YARA-X 1.25.0 built offline from the pinned source and lockfile after checksum and license checks, with two jobs and 6 GiB in 8 minutes 22 seconds. The rule compiled and no OOM kill occurred. The test images combined locally built programs and cached runtime layers with the staged portal. The first staging attempt lacked the API import directory. Matching the current Dockerfile corrected the fixture. Install passed 12/0/0, backup_restore 16/0/0, update including automatic rollback 17/0/0 and uninstall 16/0/0 with connectors and analysis enabled. Total 61/0/0. The initial backup_restore attempt was 14/2/0 because the old fixed mutation offset 2000 landed in tar padding. The lane now flips and verifies a byte inside the ledger dump. The initial historical controller was 12/4/30 including aggregate failures. The API flushes the download before appending the read receipt. The controller now waits for exactly one completed read and requires an unchanged prior chain. Controller counts include unselected and aggregate checks. They must not be added together.

**Owner decision needed for brokered originals.** M2 preserves separate ordinary brokered and restricted stores. M3 requires an eligible ordinary source, an explicit processing grant and live authorization checks. Migration 0024 `analysis_reconcile_brokered` joins an existing ordinary evidence identity by case, digest and size. It neither creates that identity nor supplies the normalizer with a reader for the separate brokered store. A grant alone cannot bridge this gap. Should analysis use a dedicated authorized reader keyed by brokered identity or an explicitly approved linked ordinary record? No bridge or automatic grant policy was added. The installed OpenSSH-to-search pass remains unverified. The EVTX replay exercised ordinary uploads only.

**Final verification.** The named canary rerun recorded 22 passed, 0 failed and 24 unverified after the receipt fix. It repeated the EVTX replay successfully. Each installed controller returned 3 on its final run, indicating incomplete qualification. The Python controller tests passed 25/25. Both whole-module suites used Go 1.26.12, `go test -p 1 -count=1 -json ./...`, two CPUs, 2 GiB, GOMAXPROCS=2, GOGC=50 and private disk-backed PostgreSQL 17.12 with UTF-8 and SCRAM. Default named tests passed/failed/skipped 2,479/0/27 and `-tags fartex_fake` 2,493/0/27. Packages were 47/0/9 in each mode. Skips include external samples, OpenSSH, kind, native and installed integration fixtures and Git index mode. The new upgrade regression added one pass per mode. No OOM kills occurred. All four host Docker inventories for the run prefix were empty after cleanup. The seven development containers remained running and healthy.

### Task 8 follow-up — brokered analysis bridge

The owner has NOT decided either question. The orchestrator is taking the recommended option for each as a **provisional default**, because the software is unreleased and both are cheap to reverse.

The [provisional decision](../decisions/M2-M3-brokered-analysis-bridge.md) keeps one custody record. The dedicated reader binds the brokered object ID to the lease, case, manifest and original digest. Analysis and scanning mount only the ordinary collected store read-only alongside ordinary evidence. Restricted bytes remain unavailable to analysis, ordinary downloads and the model.

The Linux SSH profile accepts a reviewed SHA-256 under the source name and object key in `ssh_ordinary_sha256` in protected `connectors.json`. Only `journal` with `journal.export` and `audit` with `audit.log` qualify. Missing or mismatched pins keep the object sealed. An analysis policy alone cannot release a sealed object. The [installed fixture](../../scripts/test/m2/ssh_search.py) compares HTTP search locators and custody hashes and keeps the state object restricted.

**Disposable Debian amd64 verification, 15 December 2026.** The installed OpenSSH fixture committed two ordinary originals and one sealed state object. Search and detail returned exactly four events with the original custody UUIDs and independently computed SHA-256 values. The 201-byte journal had offsets 0 and 95. The 113-byte audit log had offsets 0 and 56. No sealed event appeared.

The M1 update preserved the old evidence and finding. The first controller attempt mistook activation of the analysis overlay for a warm install. The corrected run verified all three workers after activation, then repeated the warm install and required the original no-op response. The final M2 controller results all returned 3 for incomplete qualification. Unverified counts include checks outside each selected lane.

| Lane | Passed | Failed | Unverified |
|---|---:|---:|---:|
| Disposable | 30 | 0 | 16 |
| Source matrix including OpenSSH and kind | 9 | 0 | 37 |
| Install and upgrade | 23 | 0 | 24 |
| Custody restore | 22 | 0 | 24 |
| Secret canaries and outages | 22 | 0 | 24 |
| Analyst walkthrough, isolation only | 1 | 0 | 45 |

The separate offline lifecycle cases passed 12 install, 16 backup and restore, 17 update and 16 uninstall checks with no failures, skips or findings. The runs used a private disconnected engine with its own storage. No live source or lab was contacted. This is not an M2 or M3 milestone exit.

### As built — synthetic browser walkthrough, 15 December 2026

**Gate a failed. M2 remains incomplete.** A separate [headless run](../../scripts/test/browser/run.mjs) used a synthetic case and three collection requests in the private disposable kit. Engine egress was blocked. Chromium `156.0.8078.149` launched with `--disable-component-update` and `--disable-background-networking` verified on the running process.

| Walkthrough step | Observation |
|---|---|
| Open | Passed. The reviewer opened guided collection. |
| Stale | Passed. The server returned HTTP 409 after a concurrent decision. The changed-preview message appeared and Approve was disabled. |
| Cancel | Failed. The reviewer chose Revoke, Back (Esc), then Revoke again and confirmed. The server returned HTTP 200 and the capture shows a Revoked badge. [browser.mjs line 91](../../scripts/test/m2/browser.mjs#L91) timed out waiting for “was revoked” or “reads were stopped”. See `failure-m2-walkthrough.png`. |
| Approve, partial read, receipt and final walkthrough isolation assertion | Did not run after the timeout. |

The walkthrough recorded one correct scripted decision and zero upstream visits. The separate harness origin check passed with zero external requests. Approval, first verified artifact and collection-to-visible timings were unavailable. Analyst decision accuracy and handoff quality remain unmeasured. The timeout establishes no confirmed portal defect.

### As built — synthetic walkthrough rerun, 15 December 2026

**Gate A failed at the partial read. M2 remains open.** The `fxbw-browser3` report records passes for open, stale, cancel, approve and isolation. All three scripted decisions were correct. Approval took 118 ms (fixture observation, provisional, awaiting owner). The walkthrough recorded zero upstream visits and one page. The separate origin check recorded zero external requests.

The previous cancel test expected a source-health sentence to describe the decision. The rerun returned `revoked` with source outcome `unsupported`. In `web/portal/src/workspace/ReachApproval.tsx:72–82` that outcome takes precedence over the fallback revocation sentence. The revised `scripts/test/m2/browser.mjs:91–98` checks the HTTP 200 decision, selected Revoked badge, stopping explanation and retained-evidence heading separately.

For `fixture-partial`, the ledger confirmed approval, job status `failed`, outcome `unsupported` and zero evidence items. The serving connector registers Linux SSH and Kubernetes only (`cmd/fartex-connectors/main.go:142–146`). The synthetic `brokered:fixture-logs` profile has no registered driver. The poll failed at `scripts/test/browser/m2.mjs:71` before partial coverage or a verified receipt could be shown. See `failure-m2-walkthrough.png`. The receipt check did not run. Isolation ran independently in `scripts/test/m2/browser.mjs:109–131`. Time to first verified artifact, collection-to-visible time, analyst accuracy and handoff quality remain unmeasured.

### As built — SSH browser walkthrough, 15 December 2026

**The disposable fixture passed. M2 remains open.** The [browser walkthrough](../../scripts/test/browser/walkthrough.mjs) passed all 10 steps in Chromium 156.0.8078.149. The operator requested collection by keyboard. A separate reviewer encountered a stale preview, cancelled confirmation with Escape, revoked a running collection, approved another request and returned to the case to inspect progress. The real broker collected a 201-byte journal over SSH. The missing audit log produced partial coverage. The reviewer opened the matching custody receipt.

The final report at `%TEMP%\fxbw-m2walk\final\report.json` recorded zero upstream visits, external requests or extra pages. Scripted decisions scored 3/3 and scripted handoff checks scored 3/3 for scope, coverage and receipt. Human decision accuracy and handoff quality remain unmeasured. The authorized live gate remains open.

**Timing label — fixture observation, provisional, awaiting owner.** The fixture injected 3 seconds per read. The harness polled the API every 500 ms and the portal polled progress every 5 seconds.

| Measurement | Time | Interval |
| --- | ---: | --- |
| Approval | 56 ms | First Approve action through the confirmed approval response |
| First verified artifact | 21,741 ms | Operator walkthrough start through the painted verified receipt, including the stale and revoke scenarios |
| Collection to visible | 87 ms | First API poll observing completion through the painted receipt. This excludes the delay before the poll observed completion. |

The receipt screenshot exposed a misleading “This case does not exist” alert. The final run recorded four graph HTTP 404 responses and zero case-detail 404s. [The graph error handler](../../web/portal/src/workspace/useCaseData.ts#L19-L21) and [its call site](../../web/portal/src/workspace/useCaseData.ts#L180) now display “The graph is unavailable for this case.” The graph alert remained visible at the receipt. The regression test failed before the fix, passed afterward and caught all three mutations. Type checking passed, 1,025 tests passed and the entry bundle measured 189,413 bytes.

The before image is `%TEMP%\fxbw-m2walk\results\m2-collection-finished-dark.png`. The eight 1440×900 light and dark captures under `.private/status-page/shots/` show the running collection, finished collection with receipt, source health and revocation after the fix.

### As built — guided results in the case workspace, 15 December 2026

**The fixture passed. M2 remains open.** These observations are provisional, awaiting owner. The [reviewer](../../scripts/test/browser/run.sh#L84) has approval rights only. [Graph visibility](../../internal/ledger/migrations/0025_m4_assertions.sql#L18-L24) requires an investigator with case access. [The ledger](../../internal/ledger/graph_projection.go#L75-L85) conceals denied graph reads with a not-found response. The portal now explains this requirement without requesting the graph for an approver-only session. Investigators refresh on `graph.changed`. The final walkthrough recorded zero graph 404s and no graph alert at the receipt.

The [graph snapshot](../../internal/ledger/migrations/0025_m4_assertions.sql#L331-L347) records brokered collections and eligible object links independently of analysis. The [bridge](../decisions/M2-M3-brokered-analysis-bridge.md) still requires classification and a case policy for processing. Existing originals require explicit backfill. No permissions, policy defaults or storage changed.

The [workspace](../../web/portal/src/workspace/CaseWorkspace.tsx#L121-L123) now shares the guided dialog’s case-scoped results. Three requests produced two collections, one revoked and one done with partial coverage. Activity shows the current state at request time because the list provides no completion timestamp. Evidence shows one verified 201-byte receipt linked to coverage. The original stays in custody. The SSH source is not an enrolled endpoint. The missing audit log prevents verification of coverage even though the journal receipt verifies.

The light and dark `m2-collection-finished` captures show the access notice, three Activity rows, and an inset keyboard focus outline. The notice no longer overlaps controls behind `m2-collection-running` or `m2-source-health`. The compact header keeps the case title and palette shortcut visible across all eight captures, including the pending decision in `m2-revocation`. The request dialog scrolls. The case age updates every 15 seconds and the UTC clock every second.

The unchanged browser harness passed 10/10 steps, 3/3 scripted decisions and 3/3 handoff checks with zero upstream visits or external requests. Approval took 77 ms. The first painted receipt took 21,694 ms from walkthrough start and 86 ms from the first observation of completion. All six M3 functional checks passed. Worst input, request and finding times were 26.8, 122 and 1,138 ms respectively. All 24 light and dark PNGs were refreshed at 1440×900 and verified by SHA-256. Report at `%TEMP%\fxbw-collws\final\results\report.json`. Human scoring and live sources remain unverified.

Portal typecheck, 1,036 tests and the build passed with 189,454 initial JS bytes. The regression tests caught 16 mutations across the graph, guided rows, Activity and layout. The PostgreSQL test `other_case_operator_cannot_see_receipts` verified denial to a different case’s operator. The default and `fartex_fake` Go suites passed 2,939 and 2,954 tests respectively with zero failures and 30 skips each. Linux vet and gofmt passed.

### As built — agent projection and credential restore fixtures, 2026-12-16

**Provisional, awaiting owner.** The focused run on Go 1.26.12 and PostgreSQL 17.12 with SCRAM authentication recorded 8 passes, 0 failures and 0 skips, including subtests. The tests first caught all six independent mutations in disposable copies. The unmodified run then passed. No production M2 code changed.

[TestM2ProjectionCanaryEncodings and TestM2AgentProjectionKeepsRestrictedDataOut](../../internal/ledger/agent_projection_db_test.go) checked synthetic markers across three local gateway exchanges, the scripted provider’s initial, follow-up and replay frames, and stored tool results and trace. Four separate injections triggered failures — a percent-escaped marker in a request, shifted base64 in a response, a raw marker in a provider frame and hex in the stored trace. The fixture covers the sampled encodings and local traffic. Live provider traffic remains unverified.

[TestM2CredentialRestoreCannotReopenGrants](../../internal/ledger/broker_restore_db_test.go) archived an isolated ledger schema with `pg_dump` before rotating or revoking a working binding in separate runs. Each run dropped and restored the schema with `pg_restore` while retaining the separate broker volume. The session intent remained unexpired. The ledger rejected the previous broker incarnation, and the restarted broker opened an empty credential namespace. Replaying the old grant caused no additional fake transport calls, including after credential re-entry. The two restore mutations bypassed the SQL incarnation check and replaced the namespace hash with a constant.

The earlier restore fixture did not check restored queue claims or approval validity under the new incarnation. Deployed Kit recovery, encrypted recovery, operator access during an identity provider outage, fresh approval after recovery and upstream credential revocation remain unverified by those tests.

Both full Go suites ran with `-p 1 -count=1`, 2 CPUs, 2 GiB of memory, `GOMAXPROCS=2` and `GOGC=50` against PostgreSQL 17.12 with SCRAM and a fresh named volume. Including subtests, the default suite recorded 3,594 passes, 0 failures and 29 skips. The `fartex_fake` suite recorded 3,609 passes, 0 failures and 29 skips. The migration fixture initially required a generated disposable password in the test URL. The staged copy then needed the missing S4 register. Both setup corrections left the repository unchanged.

### As built — restore cancellation, 2026-12-16

**Provisional, awaiting owner.** **owner decision 2026-12-16: cancel approvals after restore**

[Migration 0041](../../internal/ledger/migrations/0041_restore_approvals.sql) binds collection requests to the ledger incarnation. A logical restore changes that identity. The ledger blocks stale decisions, claims and reads before cleanup. Recovery cancels restored pending and approved requests, stops queued and running jobs and records a case event and audit entry. The portal shows “Cancelled after restore — request again”. A new request, fresh preview and separate approver are required.

**One-time upgrade impact.** Pre-0041 requests lack provenance. The first upgrade also cancels those pending and approved requests, even without a restore. Physical snapshots can preserve the incarnation and escape detection. Open session records remain for reconciliation because cancellation cannot establish which external effects occurred. The real Kit launcher recovery path remains unverified.

**Focused verification.** Go tests passed against PostgreSQL 17.12 using `pg_dump` and `pg_restore`, covering pending and approved requests, live sessions, credential rotation and revocation, fresh approval and a fake read. Simulated launcher order and failure checks passed. Tests caught 8/8 mutations across decision, broker claim, live access, legacy claim and verification, pending cancellation, audit and startup cleanup. Portal tests passed 1,071/1,071, typecheck and build passed, and entry JavaScript measured 189,824 bytes.

### As built 2026-12-16 — claim and lease checks (provisional, awaiting owner)

Migration 0043 and `ClaimBrokered` commit a failed job and one `reach.claim_failed` audit record when SQL denies the live approval or Go cannot verify the binding or checkpoint. The failure path requires the claiming transaction and matching generation with no session for that generation. The next poll can reach another case. A database error still rolls the transaction back. Migration 0044 checks the investigator lease before waiting for the case row and repeats the check under lock.

PostgreSQL fixtures covered a changed approver revision, a changed approval key, rejection after commit and lock contention. No live collection or deployment was exercised.

### As built 2026-12-16 — restore from table rows

The [owner decision](../decisions/2026-12-16-owner-decisions.md) requires cancellation of restored pending and approved requests. The launcher now initializes the replacement ledger from shipped migrations before loading data. The owner loads rows in one transaction with application triggers disabled and foreign keys deferred. Row security remains configured throughout. The privileged ledger owner uses transaction-local `row_security = off` so a session subject to filtering fails the load. The loader checks deferred references, restores constraint and trigger settings, and restarts sequences before calling the shipped migration 0041 function. Failure prevents commit and service startup. The earlier database replacement is separate from that transaction. Retain the pre-restore safety backup for recovery.

Cancellation adds a cancellation record, case event and audit receipt for each affected request. A fresh preview and approval are still required. A real Kit restore with running services remains unverified.
