# M1b Collection Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** From the case screen an analyst picks an endpoint, starts a triage collection, watches it progress, and sees the collected files arrive as evidence with hashes and custody records, without ever opening the Velociraptor console.

**Architecture:** A pinned Velociraptor server runs as a private compose service. A new `fartex-collector` service holds the only credentials for it, takes collection jobs from the ledger queue, drives Velociraptor through its own command-line client, verifies every transferred file, and writes evidence and progress into the ledger. The API and the portal talk only to the ledger.

**Tech Stack:** as M1a, plus the official Velociraptor server image (v0.77.4, pinned by digest) and the MIT triage artifact pack. No new Go dependency.

**Spec:** `docs/implementation-plan.md` (M1, M2), `docs/design-goals.md` (DG-5, DG-9, DG-10, DG-11, DG-14, DG-22), `docs/decisions/M1-decisions.md`, `docs/decisions/S2-velociraptor-headless-and-evtx-parsers.md`, `docs/plans/M1a-ledger-signin-evidence.md` (its Global Constraints and Amendments still apply).

## Global Constraints

- The Velociraptor GUI port is never published. Its API port is reachable only on the private compose network.
- fartex code does not import Velociraptor's Go module or generated bindings. The collector runs the `velociraptor` binary as a subprocess with an argument list, never through a shell.
- Values that come from a user, an endpoint or the ledger are never written into VQL text. They are passed as VQL environment parameters. Artifact names and parameters come only from collection profiles that ship with fartex.
- Everything an endpoint reports (host name, paths, file names, file content) is data. It is stored and shown as text. It never forms a file path, a command line or VQL.
- Three Velociraptor API identities with separate key files: `reader` (list clients, read results), `collector` (schedule collections), `transfer` (read uploaded bytes). Each is used only for its purpose. Key files live on a volume that only the `fartex-collector` service mounts.
- Every transferred file is hashed by fartex as it is written to the evidence store. The hash is compared with the hash Velociraptor reports. A mismatch stores nothing and fails that file loudly.
- Every collection has limits: timeout, maximum bytes, CPU limit. Defaults: 900 seconds, 1 GiB, 25 percent.
- The endpoint-facing port (Velociraptor frontend) is not published unless the operator sets an address for endpoints to reach. It is the only fartex port that may bind to a non-loopback address.
- The collector must be honest when Velociraptor is down or an endpoint is offline: states are shown in words, nothing is reported as done that is not done (DG-10, DG-22).
- All generated secrets and configuration are created by the stack itself on first start (DG-2).

## Review Focus

1. **Endpoint offline.** A collection is requested for an endpoint that is not connected. It shows "Waiting for the endpoint", can be cancelled, and expires after its timeout with a plain message. (Tasks 3, 5)
2. **Hostile endpoint data.** A host name or uploaded file path contains `../`, quotes, VQL, HTML or control characters. It is stored as data, the file lands under its hash, and no query or path is built from it. (Tasks 2, 3)
3. **Transfer cut or corrupted.** The byte stream stops early or a hash does not match. No evidence row is created for that file; the collection ends as "Partly collected" with a count and the reason. (Task 3)
4. **Collector restarts mid-collection.** After a restart it resumes from the stored flow id. It does not start a second collection or store files twice. (Task 3)
5. **Velociraptor is down.** Jobs wait and retry with backoff. The portal shows "Collection service is not reachable since ...". Cases, evidence and search stay usable. (Tasks 3, 5)
6. **Oversized collection.** The byte limit is reached. The collection stops, keeps what was verified, and says the limit was reached. (Task 3)
7. **The same collection is requested twice.** A second request for the same endpoint and profile while one is active returns the active one. (Task 4)

---

### Task 1: Velociraptor service and first-start configuration

**Files:** Create `build/collector.Dockerfile`, `deploy/collector/entrypoint` logic inside the Go binary (`cmd/fartex-collector/main.go`, `internal/collector/bootstrap.go`, `internal/collector/bootstrap_test.go`), `deploy/collector/profiles/*.json`, `deploy/collector/artifacts/` (pinned triage pack, with its licence file); modify `deploy/compose/kit.yaml`, `internal/launcher/` (new volumes in the ownership check, optional `--endpoint-address`), `internal/launcher/*_test.go`.

**Interfaces:**
- Compose service `velociraptor`: official image pinned by digest, volumes `fartex-vr-config` and `fartex-vr-data`, no published GUI or API port, hardened like the other services. Frontend port published as `${FARTEX_ENDPOINT_BIND}:8000` only when `fartex up --endpoint-address <ip>` was given; the value is saved in `state.json` and becomes `Client.server_urls`.
- Compose service `collector`: image `fartex-collector:${FARTEX_VERSION}`, built by `build/collector.Dockerfile` (the fartex binary plus the unmodified `velociraptor` binary copied from the pinned official image, with Velociraptor's licence and a source notice under `/licenses`). Mounts `fartex-vr-config` (read-write, for first-start generation), `fartex-evidence` and reads `FARTEX_DB_URL`.
- First start (`bootstrap.Ensure(ctx)`), idempotent: generate the server configuration non-interactively, write the three API identity files (mode 0600) with the narrowest roles that work, import the pinned artifact pack, record the Velociraptor version in `ledger_meta`. Later starts verify and reuse.
- `fartex-collector healthcheck` for the compose health check.
- A development-only compose overlay `deploy/compose/dev-endpoint.yaml` adds a Linux Velociraptor client container enrolled to the server, for tests. It is never part of the Kit profile.

- [ ] **Tests first:** bootstrap is idempotent (second run changes no file); identity files are owner-only; no secret is logged; the launcher refuses a volume owned by another project; `--endpoint-address` validation (a literal IP address only, see the amendments).
- [ ] Implement. Verify every Velociraptor command-line flag against the real pinned binary in a container before relying on it, and record the exact commands that worked in `docs/decisions/M1b-velociraptor-commands.md`.
- [ ] Verify: stack starts; `velociraptor` and `collector` report healthy; with the dev overlay the Linux client appears in `clients()`.

### Task 2: Velociraptor client wrapper

**Files:** Create `internal/collector/vr/client.go`, `internal/collector/vr/client_test.go`, `internal/collector/vr/queries.go`, `internal/collector/vr/integration_test.go`.

**Interfaces:**
- `vr.Client` with a `Runner` interface for the subprocess (fake in unit tests).
- `ListClients(ctx) ([]Endpoint, error)`; `StartCollection(ctx, clientID string, p Profile, limits Limits) (flowID string, err error)`; `FlowStatus(ctx, clientID, flowID string) (FlowState, error)`; `CancelFlow(ctx, clientID, flowID string) error`; `ListUploads(ctx, clientID, flowID string) ([]Upload, error)` (path, size, reported SHA-256); `ReadUpload(ctx, clientID, flowID string, u Upload, w io.Writer) (n int64, err error)` in bounded chunks; `Results(ctx, clientID, flowID, artifact string, fn func(row json.RawMessage) error) error` streamed.
- Each method uses the identity for its purpose. Query text is constant; values travel as environment parameters.

- [ ] **Tests first:** every query is sent with constant text and values only in parameters (`TestNoValueReachesQueryText`, using hostile values); JSON lines parsing with malformed lines; chunked read stops at the limit; subprocess failure and timeout produce typed errors without leaking key material; integration test (tagged, needs the dev overlay) that lists the Linux client, runs a small collection and reads its results and uploads.
- [ ] Implement.

### Task 3: Collection worker

**Files:** Create `internal/ledger/migrations/0004_endpoints_collections.sql`, `internal/ledger/collections.go`, `internal/ledger/collections_db_test.go`, `internal/ledger/jobs.go`, `internal/ledger/jobs_db_test.go`, `internal/collector/worker.go`, `internal/collector/worker_test.go`, `internal/collector/profile.go`, `internal/collector/profile_test.go`.

**Interfaces:**
- Tables: `endpoints(id, collector_client_id text unique, hostname text, os text, first_seen_at, last_seen_at, raw jsonb)`; `collections(id, case_id → cases, endpoint_id → endpoints, profile text, status text check in ('queued','waiting_endpoint','running','transferring','done','partial','failed','cancelled','expired'), flow_id text null, limits jsonb, stats jsonb, message text, requested_by, requested_at, started_at null, finished_at null)`; partial unique index: one active collection per `(endpoint_id, profile)`.
- `ledger.ClaimJob(ctx, kinds []string, worker string) (*Job, error)` with `FOR UPDATE SKIP LOCKED`, visibility timeout and attempt count; `CompleteJob`, `FailJob(retryAfter)`.
- Job kinds: `collector.sync_endpoints` (periodic, every 30 seconds), `collector.collect` (payload: collection id).
- Profiles are JSON files: `triage-windows` (triage targets for event logs, plus process list, network connections, scheduled tasks) and `triage-linux`. A profile lists artifacts, fixed parameters and limits. Profiles are validated against the server's artifact list at start.
- Each stored file becomes evidence through `ledger.AddEvidence` with `kind = "collected_file"` and `source = {collector, endpoint, flow_id, original_path, reported_sha256}`. Result rows of each artifact are stored as one JSON-lines evidence item of kind `collected_table`.
- Each status change writes a `case_events` row of type `collection.updated`.

- [ ] **Tests first (fake `vr.Client`):** Review Focus 1 to 6, one test each; evidence rows carry the right source; duplicate execution after a simulated crash stores nothing twice; job claim is exclusive under concurrency (database test).
- [ ] Implement.

### Task 4: Collection API

**Files:** Create `internal/api/collections.go`, `internal/api/collections_test.go`.

**Interfaces:**
- `GET /api/v1/endpoints` → items with `hostname`, `os`, `last_seen_at`, `connected: bool`, and `collector: {"reachable": bool, "since": time}`.
- `GET /api/v1/collection-profiles` → id, title, plain-words description, limits.
- `POST /api/v1/cases/{id}/collections {"endpoint_id","profile"}` → `201`, or `200` with the active one (Review Focus 7).
- `GET /api/v1/cases/{id}/collections`; `POST /api/v1/collections/{id}/cancel`.

- [ ] **Tests first:** each route with and without a session; unknown profile or endpoint → 400 with a plain message; Review Focus 7.
- [ ] Implement.

### Task 5: Portal collection panel

**Files:** under `web/portal/src/`: create `Collections.tsx`, `EndpointPicker.tsx`, `collections.ts`, `collections.test.ts`; modify `CaseScreen.tsx`, `api.ts`, `app.css`.

**Rules:**
- On the case screen: a "Collect" action (`c` key) opens an endpoint picker with type-to-filter, last-seen time and a connected indicator in words. Choosing an endpoint and a profile starts the collection in two key presses.
- A Collections table shows endpoint, profile, state in words, progress ("14 of 32 files, 210 MB"), started time and the message. States map one to one from the API; no state is invented in the browser.
- Collected evidence appears in the Evidence table live; each row links back to its collection.
- When the collection service is not reachable, a single line says so with the time since; the rest of the screen works (DG-22).
- Every endpoint-derived string passes through `showText`.

- [ ] **Tests first (Vitest):** state-to-words mapping covers every status; progress formatting; filter logic; the unreachable banner logic.
- [ ] Implement.

### Task 6: Part exit check

- [ ] With the dev overlay: start a `triage-linux` collection on the Linux test client from the portal; files arrive as evidence; each download hash matches; custody shows `received`.
- [ ] Stop the test client, request a collection: "Waiting for the endpoint"; cancel works. Stop the `velociraptor` service: the banner appears and cases still work; start it: collection resumes.
- [ ] Kill the `collector` container mid-transfer and start it again: no duplicate evidence, collection completes.
- [ ] Record what is not verified here: Windows endpoints and the Windows triage profile, which need a lab host.

## Amendments after the security review (2026-12-12)

These changes follow an independent security review of this part. Where they differ from the tasks above, they win.

1. **Overall deadline and worker slots.** Every active collection has a deadline: the time it was requested, plus a wait allowance (15 minutes), plus the profile timeout (at most 12 hours), plus a grace for the copy (20 minutes). When it passes, the flow is cancelled and the collection ends: `expired` if it never started, `failed` ("The collection did not finish in the time allowed ...") if it started, `partial` ("The time allowed for this collection ran out. N of M files were stored and kept.") if files were already stored. A collection that waits holds no worker slot: its job goes back to the queue between two looks at the flow (no attempt is counted). Collect jobs and the short jobs (`collector.sync_endpoints`, flow cancel) run in separate lanes, so a busy copy never stops the endpoint sync or a cancel. Constants: `DefaultWaitAllowance`, `DefaultDeadlineGrace`, `DefaultTimeoutCap` in `internal/collector/worker.go`. A test-only override is described in `docs/decisions/M1b-velociraptor-commands.md`.
2. **A timeout is not "away".** Only "cannot reach Velociraptor" is a free retry that marks the service as not reachable. A timeout counts as an attempt and does not change `collector.reachable`. Listing uploads and reading results have their own longer, bounded timeout (10 minutes).
3. **Limits that fartex enforces itself.** Before and while copying, fartex checks the collection's byte limit and a file limit (`max_files` in the profile limits, default 10,000), on the bytes it actually reads, not on the size the server reports. At the limit it stops, keeps what was stored and ends `partial` with "The collection reached its size limit. N of M files were stored." The upload list is cut at the file limit plus one row. Files of at most 64 KiB are read in batches of 32 with one call; larger files are read one by one (about 1.7 MB/s).
4. **Identity separation.** A one-shot service `collector-init` (same image, `bootstrap` subcommand) prepares Velociraptor and exits. It is the only fartex service that mounts the Velociraptor configuration and data volumes writable. The long-running `collector` mounts only the API keys (read-only) and the evidence volume, and starts after `collector-init` has finished with success. The launcher waits for the init step and says in plain words when it failed. The reader and transfer identities remain separate files, but in Velociraptor 0.77.4 their rights are identical, so this is key hygiene, not a boundary.
5. **Dev overlay.** The test client mounts only the volume `fartex-vr-client`, which holds `client.config.yaml` and nothing else. The overlay is not embedded in the launcher.
6. **Flow id window.** The collector records its intent to start a flow, and on a retry looks for a flow that an earlier attempt started (creator, artifact list, time, not held by another collection) before it starts another. One match is adopted; several are cancelled and the collection fails. A failed flow cancel is kept as a retrying `collector.cancel_pending` job that holds the flow id.
7. **Expiry and poison jobs.** An expiry, a failure and an analyst's cancel each queue a flow-cancel job in the same transaction when the collection has a flow id. A job that ran out of attempts ends its collection as `failed` ("The collection could not be completed because the collection service failed again and again ...") in one transaction, with the event and audit rows.
8. **One bad upload.** A negative size, an empty or very long path fails that file only (recorded with the reason); the collection ends `partial`.
9. **Evidence store across processes.** Each process cleans only its own temporary folder (`tmp/api`, `tmp/collector`). Discarding a stored blob is decided inside a database transaction under a lock on the hash, so a file that another process just referenced is not removed. Adding evidence checks that the file is still there.
10. **Honesty.** A collection that listed no file and no table ends `failed` ("Nothing was collected."), never `done`. The phase of a flow comes only from exact server strings plus counters. A cancel interrupts a file copy in progress within about a second.
11. **Launcher.** `--endpoint-address` takes only a literal IP address that is not unspecified, loopback or multicast (also in the IPv4-mapped form); the endpoint port is bound to exactly that address and a warning line says which port is reachable from the network and that any machine holding the client configuration can enrol. A saved host name is dropped with a message. `postgres` and the Go build image are pinned by digest as well as by tag.
12. **Messages.** Text from the endpoint or from Velociraptor is not put in the collection message; the detail stays in the scrubbed collector log. The "already active" message does not name another case.

## Open items after the security review

Not part of the review fixes. Each needs its own decision.

- Separate transfer process: the copy of endpoint files runs in the same process as the job loop.
- Network segmentation of the compose project: every service is on one network.
- ~~Restricted database role for the collector and the API: both use the owner role.~~ Closed on 2026-12-13 (see "Amendments after the security review (2026-12-13)" in `M1c-detection-graph.md`): the api, the collector and the detect service each have their own login role (`fartex_api`, `fartex_collector`, `fartex_detect`) with only the rights they need; none is a superuser or owns a table; the schema is changed only by the one-shot `ledger-init` step as the owner. Test: `TestRolesHaveExactlyTheDecidedPrivileges` and the refusal tests in `internal/ledger/roles_db_test.go`.
- ~~Memory and process limits on the services.~~ Partly closed on 2026-12-13: every service has a process limit (`pids_limit`), a restart policy (`unless-stopped`), an init process and size-limited `noexec,nosuid,nodev` tmpfs; the detect service also has a memory limit (3.5 GiB) and a CPU limit (4, setting `FARTEX_DETECT_CPUS`). Still open: a memory limit for the `api`, `collector`, `ledger` and `velociraptor` services (the right sizes need measurements under load; a wrong limit would turn a busy evidence copy into a kill).
- Enrolment control for exposed frontends: any machine that holds the client configuration can enrol when the endpoint port is published.
- Throughput for very many tiny files: batches of 32 files per call give about 30 files per second; a different read path would be needed above that.

**As-built, 2026-12-16 — provisional, awaiting owner.** The [transfer restart test](../../internal/collector/transfer_restart_db_test.go) killed a collector subprocess after it staged one byte of the second upload. The fixture backdated the abandoned job lease in PostgreSQL. A fresh worker reclaimed the job, cleared the partial file and copied only the interrupted upload from the original flow. Both files had one custody receipt each. The test caught 1/1 staging cleanup mutation. It used a fake Velociraptor service. Live client recovery remains open.
