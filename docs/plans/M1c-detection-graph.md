# M1c: detection, findings and the case graph

**Goal:** Windows event logs that enter a case are analysed automatically. Matches become findings that link back to the exact evidence and event. The hosts, accounts, processes, files and network peers named in those events become a graph the analyst can read on the case screen.

**Architecture:** A new `detect` service takes jobs from the ledger's job queue. For each event-log file it runs an unmodified Chainsaw binary as a subprocess with a pinned Sigma rule snapshot, reads the JSON Lines output, and writes findings, occurrences, entities and edges to the ledger in transactions with events. The API serves findings, a timeline and one graph document per case. The portal draws it in the existing workspace.

**Tech stack:** Go (stdlib, pgx), PostgreSQL 17, Chainsaw v2.18.1 (GPL-3.0-only, unmodified, separate process), SigmaHQ rules (DRL 1.1, pinned commit), the existing portal (React, Sigma.js).

**Spec:** `docs/implementation-plan.md` (M1), `docs/decisions/M1-decisions.md` (1, 7, 8), `docs/decisions/S2-velociraptor-headless-and-evtx-parsers.md` (Part B), `docs/design/portal-workspace.md`, `docs/design-goals.md`.

## Global Constraints

- All Global Constraints and Amendments of M1a and M1b still apply.
- Evidence is hostile input. Every event field, file name and host name is data. It never reaches a command line except as a file path fartex chose, never reaches query text, and reaches the portal only through `showText`.
- Chainsaw is shipped unmodified, invoked with an argument list (no shell), never linked. The image carries its licence text, the Sigma licence (DRL 1.1), the exact versions, and a source offer file with the upstream source URL and SHA-256 for the pinned release.
- Rule author credits are stored with each finding and shown in the inspector (DRL 1.1 attribution).
- The detect container: read-only root filesystem, no capabilities, no published ports, non-root user, evidence volume mounted read-only, a size-limited tmpfs for scratch, a memory limit, reachable network limited to the ledger.
- A finding states what a rule matched. It never states that an attack happened. Wording: "Rule matched", not "Attack detected". Certainty for rule matches is `observed` (the event exists); anything inferred later is marked `inferred`.
- Every finding links to its evidence item and to the event's record id, channel and time, so an analyst can verify it in the original file.
- Detection is idempotent: analysing the same evidence with the same engine and ruleset version twice creates nothing new.
- Times are stored and shown in UTC.
- Limits (named constants): 15 minutes and 2 GiB memory per file; at most 50,000 matched events read per file, then stop and mark the run `partial` with a plain message; at most 4 KiB kept per event field, 64 KiB per event.

## Review Focus

1. A malformed, truncated or enormous event-log file: the run ends `failed` or `partial` with a plain message; the worker survives; other jobs continue.
2. Hostile field values (control characters, right-to-left overrides, markup, megabyte strings, invalid UTF-8) in host, account, command line and file fields: stored bounded, shown inert, never executed, never a path.
3. A rule that matches 100,000 times on one host: one finding with a count and a bounded sample, not 100,000 findings; the portal stays responsive.
4. The same account or host written in different forms (`CORP\alice`, `alice@corp.example`, `ALICE`; `HOST1`, `host1.corp.example`): one entity where the forms are provably the same, separate where not; the rule for this is written down and tested.
5. Re-analysis after a ruleset update: old findings stay, marked with their ruleset version; new ones are added; nothing is silently deleted.
6. The detect worker killed mid-run: the job is retried; no duplicate findings, entities or edges.
7. Evidence that is not an event log (wrong magic, renamed file): never passed to Chainsaw; no failure noise.

## Data model (migration `0006_detection.sql`)

- `detection_runs`: id, case_id, evidence_id, engine, engine_version, ruleset_version, status (`queued`, `running`, `done`, `partial`, `failed`), message, matched_events, started_at, finished_at. Unique (evidence_id, engine, engine_version, ruleset_version).
- `findings`: id, case_id, ref (`F-0001`, per case), kind (`rule_match`), title (rule title), severity (`info`, `low`, `medium`, `high`, `critical` from the rule level), certainty, rule_id, rule_authors (text array), rule_refs (text array, bounded), tactics and techniques (text arrays from rule tags `attack.*`), host_entity_id, first_seen, last_seen, occurrence_count, run_id, created_at. Unique (case_id, rule_id, host_entity_id, evidence_id of the run) so repeats aggregate.
- `finding_occurrences`: finding_id, evidence_id, channel, event_id, record_id, happened_at, fields (jsonb, allow-listed and bounded). Unique (finding_id, evidence_id, channel, record_id). At most 200 kept per finding; the count keeps counting.
- `entities`: id, case_id, kind (`host`, `account`, `process`, `file`, `address`), key (normalised, unique per case and kind), display, attrs (jsonb, bounded), first_seen, last_seen.
- `edges`: id, case_id, src_entity_id, dst_entity_id, kind (`logged_on_to`, `ran_on`, `started`, `ran_as`, `wrote`, `connected_to`, `connected_from`), certainty, first_seen, last_seen, count. Unique (case_id, src, dst, kind).
- `edge_sources` and `finding_entities`: link edges and findings to occurrences and entities (bounded per edge).
- Append-only where it is a record (occurrences); findings may only change count, last_seen and analyst state later (not in M1c).

## Task 1: detect service packaging (DG-1, DG-12, DG-20)

**Files:** `build/detect.Dockerfile`, `cmd/fartex-detect/main.go`, `deploy/compose/kit.yaml`, `deploy/detect/` (licences, source offer, ruleset manifest), `internal/launcher/` (image check), `NOTICE`.

- The Dockerfile downloads the Chainsaw v2.18.1 Linux release tarball and the SigmaHQ snapshot at a pinned commit, each verified by SHA-256 written in the Dockerfile. Only `rules/windows/` and the licence from SigmaHQ are kept. Chainsaw's own `mappings/sigma-event-logs-all.yml` is used unmodified.
- `ruleset_version` = `sigma-<short commit>`; `engine_version` = the version Chainsaw prints; both recorded in `ledger_meta` at start and in each run.
- Tests: a kit.yaml test asserts the detect service's mounts (evidence read-only), limits, user and absence of ports; an image test runs `chainsaw --version` and checks the licence and source-offer files exist.
- Spike inside this task: run Chainsaw on two public sample logs and record the exact JSON Lines field contract and the command line in `docs/decisions/M1c-chainsaw-contract.md`. Sample logs are fetched at test time by pinned URL and SHA-256 into the test stage; they are committed only if their licence allows redistribution, and the decision file says which.

## Task 2: engine wrapper and normalisation (DG-9, DG-12, DG-18)

**Files:** `internal/detect/engine.go` (interface), `internal/detect/chainsaw/` (runner, parser), `internal/detect/normalize/` (fields, entities), tests and fixtures.

- `type Engine interface { Name() string; Version(ctx) (string, error); Analyse(ctx, path string, emit func(Match) error) (Stats, error) }`. A second engine can be added without touching callers.
- The runner: argument list, timeout, kill on cancel, bounded line length, stderr scrubbed and capped, minimal environment, scratch in tmpfs. The evidence file is opened by fartex through the store and given to Chainsaw as a path inside a private scratch directory under a name fartex chose (`input.evtx`), never the original name.
- `Match`: rule id, title, level, authors, references, tags, channel, event id, record id, time, computer, and an allow-listed field map. The allow-list is a named table in code (for example `SubjectUserName`, `TargetUserName`, `TargetDomainName`, `LogonType`, `IpAddress`, `WorkstationName`, `Image`, `ParentImage`, `CommandLine`, `ParentCommandLine`, `User`, `TargetFilename`, `DestinationIp`, `DestinationPort`, `SourceIp`, `ServiceName`, `ImagePath`, `TaskName`, `ScriptBlockText`).
- Normalisation rules, written in `docs/decisions/M1c-entity-rules.md` and tested: host key = lower-case first label unless the name is an IP address; account key = lower-case `domain\name` when a domain is present, `name` alone is a separate entity marked `domain unknown` (never merged by guess); well-known system accounts are entities with attr `builtin`; process key = host key + lower-case image path; file key = host key + lower-case path; address key = canonical IP text. Empty, `-` and placeholder values create nothing.
- Tests for every Review Focus item 2 and 4 input.

## Task 3: worker and ledger (DG-9, DG-10, DG-13)

**Files:** `internal/detect/worker.go`, `internal/ledger/detection.go`, `findings.go`, `graph.go`, migration, tests against real PostgreSQL.

- When evidence is added (upload or collection) and its first bytes are the event-log magic, a `detect.evtx` job is queued in the same transaction. The evidence `kind` shown to the analyst becomes `Windows event log`.
- The worker claims jobs as M1b's worker does (exclusive claim, heartbeat, attempts, overall deadline, poison job ends the run as `failed`). It writes matches in batches of 500 inside transactions that also write `finding.recorded`, `finding.updated`, `graph.updated` and `detection.updated` events (events are coalesced: at most one `graph.updated` per batch).
- Aggregation: one finding per (rule, host, evidence); occurrences bounded at 200; count exact.
- Entities and edges from each match by a table of per-event-family extractors (logon events, process creation from Security 4688 and Sysmon 1, network from Sysmon 3, file creation from Sysmon 11, service install 7045, scheduled task 4698, PowerShell 4104). Unknown event families still produce the host entity and the finding.
- Tests: idempotent re-run; kill between batches then retry gives the same rows; 100,000 matches of one rule; a non-event-log file queues nothing; limits produce `partial` with the exact message "Analysis stopped at the limit of 50,000 matched events. Earlier matches were kept." (Superseded: see amendment 8 below; the matches kept are now the most severe.)

## Task 4: API (DG-10, DG-13, DG-17)

**Files:** `internal/api/findings.go`, `graph.go`, `detection.go`, routing, tests.

- `GET /api/v1/cases/{id}/findings?severity=&q=&cursor=`: list, newest first, bounded page.
- `GET /api/v1/findings/{id}`: finding with rule credits, techniques, hosts, and the first 50 occurrences; `GET /api/v1/findings/{id}/occurrences?cursor=`.
- `GET /api/v1/cases/{id}/timeline?from=&to=&cursor=`: occurrences across findings in time order.
- `GET /api/v1/cases/{id}/graph`: one document: `nodes` (endpoints, collections, evidence, findings, entities) and `edges` (provenance and activity), each with kind, label fields, tone inputs, first and last seen, plus `version` (a counter that rises with each change) and `truncated` when over 5,000 nodes (then entities with the fewest links are dropped first and the count of dropped nodes is given). `ETag` on `version`.
- `GET /api/v1/cases/{id}/detection`: runs and their states. `POST /api/v1/evidence/{id}/analyse`: queue a run again (same versions: no-op with a plain message).
- Session and request-header rules as before. No raw event dump: only allow-listed fields leave the API.

## Task 5: portal (DG-5, DG-15, DG-16, DG-17, DG-23)

**Files:** `web/portal/src/` (graph model, workspace, inspector, tables), tests.

- The graph uses `/graph` and re-fetches on `graph.updated` (debounced to one request per second, ETag aware). Two views with a switch in the graph toolbar, sharing one canvas and selection: **Evidence trail** (endpoints, collections, evidence, findings; as today) and **Activity** (hosts, accounts, processes, files and addresses, findings), columns left to right in that order, each kind with its own shape. A finding selected in one view stays selected in the other.
- Lower panel: Findings table (severity, title, host, count, first and last seen, techniques) and a new Timeline tab. Inspector for a finding: what matched in plain words, rule credits and references (links open in a new tab with `rel="noopener noreferrer"`), technique ids, the evidence item, and a table of occurrences with channel, event id, record id and the allow-listed fields; "Show in graph" and "Show evidence".
- Evidence rows show the analysis state as a status pill (`Analysing`, `Analysed: 12 findings`, `Analysis failed`, `Not an event log`).
- Wording rule from Global Constraints is checked by a test over the UI strings ("Attack detected" and similar are banned).
- Graph chunk and entry budgets as in the design spec.

## Task 6: exit check and site (DG-1, DG-3)

On the real stack with the launcher: upload a public sample log with known attack activity → findings appear without a page reload, each opening to its occurrences; the Activity view shows the hosts, accounts and processes involved; hash of the evidence unchanged; upload the same file again → nothing new; upload a truncated log → `Analysis failed` in plain words, worker alive; a 1 GiB log finishes or ends `partial` within the limits with memory under the cap; collect from the Linux test client → event-log detection is not triggered, no noise; kill the detect container mid-run → the run completes after restart with no duplicates; only `127.0.0.1:7780` published. Then a browser check of the portal and an independent security review of Tasks 1 to 4. The site's "How it works" and "Status" pages are updated to say what M1a to M1c do.

## Not in M1c

Linux and macOS log detection; analyst triage of findings (confirm, dismiss, notes); correlation across evidence; any model use (M1d); Hayabusa (owner decision pending).

## API contract as built (Tasks 1 to 4)

This section is the contract the portal builds against. It describes the code in `internal/api` as it is, with one real example for each response. All routes need a session; every non-GET needs the request header; errors have the shape `{"error": code, "message": plain words}`. Ids are UUIDs and a bad id is `404 not_found`. Times are UTC, RFC 3339. Examples are cut (long lists to one element, long text shortened) and ids are real values from the live check.

Wording: a finding says `Rule matched: <rule title>`; `certainty` of a rule match is `observed`. Nothing in the API says that an attack happened (a test scans the source for such wording).

Changes after the security review (2026-12-13) are marked "(review)" in the sections below and listed together in "Amendments after the security review" at the end of this file. Two rules apply to the whole API:

* **Text from evidence is written out at the API.** Every text that comes from an event log, a file name or a host name (finding titles and summaries, host names, rule authors, entity displays, evidence names, occurrence `fields`, graph labels, hosts and messages) leaves the API with control characters (below U+0020, U+007F, U+0080 to U+009F), bidirectional controls (U+200E, U+200F, U+202A to U+202E, U+2066 to U+2069, U+061C) and zero-width characters written as `\uXXXX`. The portal still shows every such value through `showText`; the escape is a second line of defence, not a reason to render the value as HTML. A NUL is stored as U+FFFD.
* **Cursors are bound to what they belong to.** A cursor holds the case id (or the finding id) it was made for. A malformed, tampered or foreign cursor gets `400 bad_request`, never an empty page. Id-only routes (`/evidence/{id}`, `/findings/{id}`, ...) check that the case of the item exists and answer `404 not_found` otherwise.

### Evidence items (changed): `GET /api/v1/cases/{id}/evidence`, `GET /api/v1/evidence/{id}`, the upload response

Every field of M1a stays. New: `event_log`, `display_kind`, `analysis`. `kind` is what the sender said and never changes. `display_kind` is `Windows event log` when the stored bytes start with the event-log magic, otherwise it equals `kind`. `analysis.status` is one of `not_event_log`, `not_analysed`, `queued`, `running`, `done`, `partial`, `failed`; `message` is plain words for the pill or tooltip; `findings` counts the findings of the latest run; `run_id` is null until a run exists.

```json
{"items": [{"id": "4b2118e8-cf15-4167-a94f-545c81341b7f", "case_id": "ab03cead-...", "sha256": "befcc72a...6752",
  "size_bytes": 69632, "kind": "file", "original_name": "Security-atexec.evtx", "source": {"type": "upload"},
  "collected_at": null, "added_at": "2026-12-12T13:18:57.408025Z", "added_by": "operator",
  "event_log": true, "display_kind": "Windows event log",
  "analysis": {"status": "done", "message": "The analysis is complete.", "findings": 2, "run_id": "831c496d-..."}}]}
```

A text file named `.evtx` gives `"event_log": false`, `"display_kind": "file"` and `"analysis": {"status": "not_event_log", "message": "This file is not a Windows event log, so it was not analysed.", "findings": 0, "run_id": null}`. The upload response has the same fields plus `duplicate`. A cut-off log is accepted as an event log (only the first 8 bytes are read at upload) and its run later ends `failed` with the message `This event log is cut off: the file is shorter than its header says. It was not analysed.`

### `GET /api/v1/cases/{id}/findings?severity=&q=&cursor=`

Newest first, at most 200 per page (`findingsPageSize`). `severity` is one of `info low medium high critical` (else 400). `q` is text of at least 2 characters and at most 100 bytes (a shorter one is `400` "Type at least 2 characters to search."); it matches the title, rule id, ref and host name, with `%`, `_` and `\` taken literally. (review) A search looks at the 5,000 newest findings of the case only; `search_capped` is `true` when the case holds more, so the portal can say that the search is not complete. `search_capped` is in every response of this route (`false` when no search was made). `cursor` is the opaque `next_cursor` of the page before (a bad one is 400). (integration) The paging is a keyset on (`created_at`, `id`), never an offset: a finding that arrives between two pages does not move the next page (no repeat, no gap). The portal's current `listFindings` reads only the first page; it must follow `next_cursor` when it is not null.

```json
{"items": [{"id": "72266233-945a-4866-adc6-5ebc5e544fef", "case_id": "ab03cead-...", "title": "HackTool - Mimikatz Kirbi File Creation",
  "severity": "critical", "certainty": "observed", "summary": "Rule matched: HackTool - Mimikatz Kirbi File Creation",
  "occurred_at": "2020-09-11T12:10:22.398726Z", "uncertainty_s": 0,
  "source": {"engine": "chainsaw", "engine_version": "2.18.1", "ruleset_version": "sigma-552f3fe", "rule_id": "9e099d99-...", "run_id": "11012b18-..."},
  "created_by": "detect", "created_at": "2026-12-12T13:19:00.292955Z",
  "evidence": [{"evidence_id": "1c87c57b-...", "locator": {"type": "event_log", "run_id": "11012b18-..."}}],
  "ref": "F-0003", "kind": "rule_match", "rule_id": "9e099d99-...", "tactics": ["credential-access"], "techniques": ["T1558"],
  "host": {"id": "2aac5614-...", "display": "MSEDGEWIN10"}, "evidence_id": "1c87c57b-...", "run_id": "11012b18-...",
  "first_seen": "2020-09-11T12:10:22.398726Z", "last_seen": "2020-09-11T12:10:22.398726Z", "occurrence_count": 1,
  "engine_version": "2.18.1", "ruleset_version": "sigma-552f3fe"}],
 "next_cursor": null, "search_capped": false}
```

Every finding of a detection run also has `host_mismatch` (review): `true` when the computer name in the event is another host than the endpoint the log was collected from. It is a flag for the analyst, not a verdict: a forwarded log or a renamed computer gives it too. An uploaded log has no source endpoint and never gets the flag. The finding keeps the host that the event names.

M1a findings (made by hand, `kind` `manual`) have `ref`, `rule_id`, `host`, `evidence_id`, `run_id`, `first_seen`, `last_seen`, `engine_version` and `ruleset_version` null, empty `tactics` and `techniques`, and `occurrence_count` 0. `host` is null for a rule match whose event named no computer.

### `GET /api/v1/findings/{id}`

The fields above plus the rule credits, the entities, the evidence item and the first page of occurrences (50, the same size as every page of `/occurrences`; its `next_cursor` continues in `/occurrences?cursor=`, so a walk of the detail and then the list sees every occurrence once). `rule_authors` are the names to show (Sigma DRL 1.1 attribution). (review) They come back whole, up to 20 names of 512 bytes each; the first version cut the list. `host_mismatch` is in the detail too. `rule_references` holds only `http` and `https` links, at most 10; the portal opens them with `rel="noopener noreferrer"`. `entities` holds at most 200. `hosts` is the finding's host plus any host in `entities`. `run_status` is the state of the run that made the finding.

```json
{"id": "2db1580a-...", "title": "Suspicious Service Installation Script", "severity": "high", "certainty": "observed",
 "summary": "Rule matched: Suspicious Service Installation Script", "ref": "F-0005", "kind": "rule_match",
 "tactics": ["persistence", "privilege-escalation"], "techniques": ["T1543.003"], "occurrence_count": 244,
 "host": {"id": "ac438830-...", "display": "FS03.offsec.lan"}, "ruleset_version": "sigma-552f3fe", "engine_version": "2.18.1",
 "rule_authors": ["pH-T (Nextron Systems)"], "rule_references": [],
 "entities": [{"id": "ead14159-...", "kind": "account", "display": "LocalSystem", "role": "account"}],
 "hosts": [{"id": "ac438830-...", "display": "FS03.offsec.lan"}],
 "evidence_item": {"id": "088888a5-...", "original_name": "System-tchopper.evtx", "sha256": "54706872...4997", "size_bytes": 1118208},
 "run_status": "done",
 "occurrences": {"items": [{"id": 1808, "finding_id": "2db1580a-...", "evidence_id": "088888a5-...", "channel": "System", "event_id": 7045,
   "record_id": 9308, "record_id_text": "9308", "happened_at": "2021-11-03T08:15:14.789447Z", "time_as_claimed": null,
   "fields": {"AccountName": "LocalSystem", "ImagePath": "c:\\windows\\system32\\cmd.exe /c powershell ...", "ServiceName": "..."}}],
   "next_cursor": "MTg1Nw"}}
```

(The finding fields of M1a are also present: `case_id`, `occurred_at`, `uncertainty_s`, `source`, `created_by`, `created_at`, `evidence`, `evidence_id`, `run_id`, `first_seen`, `last_seen`.) At most 200 occurrences are kept for a finding; `occurrence_count` keeps counting. So a finding with count 244 shows 200 occurrences. `fields` holds only allow-listed names (24 names, see `docs/decisions/M1c-entity-rules.md`), as text, each at most 4 KiB. No raw event is served. Show every value through `showText`.

(review) Occurrence items (here, in `occurrences` and in the timeline) have three changed or new fields. `record_id` is a JSON number that holds the full unsigned 64-bit record id; a JSON number above 9,007,199,254,740,991 loses digits in JavaScript, so the portal must show `record_id_text` (the same value as a string). `happened_at` is null when the event time was outside 1990-01-01 to two days from now; then `time_as_claimed` holds the text that the log claimed (64 bytes at most, escaped) and the portal shows it as a claim: "The log says: ...". `time_as_claimed` is null otherwise. A log record cannot give a time in the future or before 1990 a place in the timeline.

### `GET /api/v1/findings/{id}/occurrences?cursor=`

At most 50 per page (`occurrencesPerPage`, also the size of the page in the finding detail), in the order they were stored. The same item shape as above. (review) The cursor holds the finding id: a cursor of another finding is `400`.

```json
{"items": [{"id": 1808, "finding_id": "2db1580a-...", "evidence_id": "088888a5-...", "channel": "System", "event_id": 7045, "record_id": 9308, "record_id_text": "9308",
   "happened_at": "2021-11-03T08:15:14.789447Z", "time_as_claimed": null, "fields": {"AccountName": "LocalSystem"}}],
 "next_cursor": "MTkwNw"}
```

### `GET /api/v1/cases/{id}/timeline?from=&to=&cursor=`

Occurrences of all findings in time order (events without a time last), at most 200 per page. (review) The page is read through an index on (case, time, id) with a keyset cursor, so a case with 100,000 occurrences costs one page, not a sort of everything; the cursor holds the case id, the time and the id, and a malformed, tampered or other-case cursor is `400`. Events whose time was outside the allowed range have no time and come last, with `time_as_claimed`. `from` and `to` are RFC 3339 times, both inclusive (else 400). Each item is an occurrence plus its finding.

```json
{"items": [{"id": 1607, "finding_id": "72266233-...", "evidence_id": "1c87c57b-...", "channel": "Microsoft-Windows-Sysmon/Operational",
   "event_id": 11, "record_id": 385052, "record_id_text": "385052", "happened_at": "2020-09-11T12:10:22.398726Z", "time_as_claimed": null,
   "fields": {"Image": "C:\\Windows\\system32\\lsass.exe", "TargetFilename": "C:\\Windows\\System32\\mimilsa.log"},
   "finding_ref": "F-0003", "finding_title": "HackTool - Mimikatz Kirbi File Creation", "severity": "critical",
   "host": {"id": "2aac5614-97a1-4ad6-b6b4-4c3fee2ebe7a", "display": "MSEDGEWIN10"}, "host_display": "MSEDGEWIN10"}],
 "next_cursor": "MTYzNTkyNzQ1Nzg0NTMwMXwxNzA2"}
```

(integration, 2026-12-12) `host` is an object `{id, display}`, as on a finding, and is null when the finding has no host; it was a string. The string stays as `host_display`. `host.id` is the id for `GET /api/v1/entities/{id}`.

### `GET /api/v1/cases/{id}/graph`

One document for the case. `version` is the id of the newest case event: it rises with every change and equals the `id:` of the newest event on the stream. The response has `ETag: "g<version>-<endpoints_outside>-<live>"` and `Cache-Control: private, no-cache`; a request with a matching `If-None-Match` gets `304` and no body. (integration) `<live>` is a digest of what changes without a case event: the status, progress and message of every collection of the case, whether the collection service reaches Velociraptor, and for each endpoint of the case whether it counts as connected (seen in the last 120 s). So a collection that moves, or an endpoint that falls silent, gives a new tag and a `200`; a `304` is never a stale answer. The document also has `case_id` and `collector` (`{"reachable": bool, "since": time}`), so the portal needs no second request. Re-fetch on `graph.updated`, `evidence.added`, `finding.recorded` or `detection.updated`; a `304` is cheap.

Node ids are `kind:uuid`, with `kind` one of `endpoint`, `collection`, `evidence`, `finding`, `entity`. The case node is not in the document; the portal makes it. Evidence that no collection produced has no incoming edge; the portal attaches it to the case node as before. Which fields a node has depends on its kind:

* endpoint: `label` (host name), `os`, (integration) `first_seen`, `last_seen` (the endpoint's own times), `connected` (true when the collection service reaches Velociraptor and the endpoint was seen in the last 120 s; the same rule as `GET /api/v1/endpoints`). Only the endpoints that this case collected from are nodes; `endpoints_outside` counts the others in the fleet.
* collection: `label` (profile), `status` (the M1b collection status), `message`, `at`, (integration) `progress` (`files_done`, `files_total`, `files_failed`, `bytes_done`, as in `GET /cases/{id}/collections`).
* evidence: `label` (original name), `size_bytes`, `sha256`, `event_log`, `status` (the `analysis.status` above), `at`.
* finding: `label` (title), `severity`, `certainty`, `ref`, `count` (occurrences), `host` (an object `{id, display}`, left out when the finding has no host; (integration) it was a string), `host_display` (the same name as text), `at`, `first_seen`, `last_seen`.
* entity: `entity_kind` (`host`, `account`, `process`, `file`, `address`), `label` (display), `links` (edges plus findings that touch it), `attrs` (for example `{"builtin": true, "domain_unknown": true}`), `first_seen`, `last_seen`.

Edge kinds: provenance `collected_from` (endpoint to collection), `produced` (collection to evidence), `supports` (evidence to finding), `involves` (finding to entity, with `role`); activity `logged_on_to` (account to host), `ran_on` (process to host), `started` (parent to child process), `ran_as` (process to account), `wrote` (process to file), `connected_to` (process to address), `connected_from` (address to host or process). Activity edges carry `certainty`, `count`, `first_seen`, `last_seen`. (review) `certainty` is `inferred` when either end of the edge is a process or a file: the path in the event says where a process ran or wrote, but the event does not prove it as a fact about the host. `logged_on_to` and `connected_from` (address to host) stay `observed`. When the same edge is seen again as `observed`, it becomes `observed` and is never lowered. The finding node has `host_mismatch` (true only; absent when false). Labels are escaped as written above.

When there would be more than 5,000 nodes, nodes are left out in this order (review): what is kept first is the host of a high or critical finding, then any entity that is linked to a finding, then the rest by the number of links (most first), then by id; so the entities with no finding and the fewest links go first and the host of a high or critical finding goes last (it stays unless more than 5,000 such hosts exist). Then the findings with the lowest severity. `truncated` is true and `dropped_nodes` gives the count. At most 50,000 edges; the edges of left-out nodes are left out too. The entity query is one grouped query over the edges (no query per entity); a test builds a case of 50,000 entities and 100,000 edges and reads the graph in under 500 ms, and checks the plan with EXPLAIN.

```json
{"case_id": "ab03cead-...", "version": 423, "truncated": false, "dropped_nodes": 0, "endpoints_outside": 4,
 "collector": {"reachable": true, "since": "2026-12-12T11:06:03.382907Z"},
 "nodes": [
  {"id": "evidence:4b2118e8-...", "kind": "evidence", "label": "Security-atexec.evtx", "status": "done", "size_bytes": 69632,
   "sha256": "befcc72a...6752", "event_log": true, "at": "2026-12-12T13:18:57.408025Z"},
  {"id": "finding:ca66cf38-...", "kind": "finding", "label": "HackTool - CrackMapExec Execution Patterns", "severity": "high",
   "certainty": "observed", "ref": "F-0002", "count": 1, "host": {"id": "8eb8e5ee-...", "display": "fs01.offsec.lan"}, "host_display": "fs01.offsec.lan", "at": "2026-12-12T13:18:58.929887Z",
   "first_seen": "2021-06-10T21:21:26.39075Z", "last_seen": "2021-06-10T21:21:26.39075Z"},
  {"id": "entity:ead14159-...", "kind": "entity", "entity_kind": "account", "label": "LocalSystem", "links": 2,
   "attrs": {"builtin": true, "domain_unknown": true}, "first_seen": "2021-11-03T08:15:14.789447Z", "last_seen": "2021-11-03T08:21:10.084518Z"}],
 "edges": [
  {"id": "supports:088888a5-...>07675aed-...", "kind": "supports", "source": "evidence:088888a5-...", "target": "finding:07675aed-..."},
  {"id": "involves:07675aed-...>4144209b-...:file", "kind": "involves", "source": "finding:07675aed-...", "target": "entity:4144209b-...", "role": "file"},
  {"id": "started:1d789efc-...>bf02ff56-...", "kind": "started", "source": "entity:1d789efc-...", "target": "entity:bf02ff56-...",
   "certainty": "observed", "count": 1, "first_seen": "2021-06-10T21:21:26.39075Z", "last_seen": "2021-06-10T21:21:26.39075Z"}]}
```

### `GET /api/v1/entities/{id}?findings_cursor=&neighbours_cursor=` (integration, 2026-12-12)

One entity of a case, with the findings that involve it and the entities next to it. The id is the plain uuid (the `id` of a finding's `host`, of an entry of `entities` or of a neighbour; a graph node id is `entity:<uuid>`, so strip the prefix). Unknown or malformed id: `404 not_found`; the case of the entity must exist, else `404`. Both lists are bounded and paged; each has its own opaque cursor, bound to the entity (a bad one, or one of another entity, is `400`). `findings` holds at most 50 per page, newest first, by a keyset on (`created_at`, `id`); `neighbours` holds at most 100 per page, busiest edge first, by a keyset on (`count`, edge id). `total` is the full count of the list. A finding is listed when it links the entity or has it as its host; `roles` are the link roles (`host` is added for the host). `direction` is `out` when the edge leaves this entity and `in` when it arrives. Text is written out as everywhere else.

```json
{"id": "8eb8e5ee-...", "case_id": "ab03cead-...", "kind": "host", "display": "fs01.offsec.lan", "attrs": {},
 "first_seen": "2021-06-10T21:21:26.39075Z", "last_seen": "2021-06-10T21:21:26.39075Z",
 "findings": {"items": [{"id": "ca66cf38-...", "ref": "F-0002", "title": "HackTool - CrackMapExec Execution Patterns", "severity": "high",
   "certainty": "observed", "roles": ["host"], "created_at": "2026-12-12T13:18:58.929887Z"}], "next_cursor": null, "total": 2},
 "neighbours": {"items": [{"edge_id": "5b5c...", "edge_kind": "logged_on_to", "direction": "in", "certainty": "observed", "count": 1,
   "first_seen": "2021-06-10T21:21:26.39075Z", "last_seen": "2021-06-10T21:21:26.39075Z",
   "entity": {"id": "4144209b-...", "kind": "account", "display": "CORP\\alice"}}], "next_cursor": null, "total": 3}}
```

### `GET /api/v1/cases/{id}/detection`

The engine that the detection service reported (null until it has started once), the runs of the case newest first (at most 500), and the event logs that wait for a first run.

```json
{"engine": {"name": "chainsaw", "version": "2.18.1", "ruleset_version": "sigma-552f3fe"},
 "runs": [{"id": "f9fab646-...", "evidence_id": "088888a5-...", "evidence_name": "System-tchopper.evtx", "status": "done", "message": "",
   "matched_events": 244, "findings": 2, "engine": "chainsaw", "engine_version": "2.18.1", "ruleset_version": "sigma-552f3fe",
   "created_at": "2026-12-12T13:19:00.317511Z", "started_at": "2026-12-12T13:19:00.317511Z", "finished_at": "2026-12-12T13:19:01.759043Z", "source_endpoint": "web-01"}],
 "waiting": [{"evidence_id": "...", "evidence_name": "..."}]}
```

Run `status`: `running`, `done`, `partial` (the `message` says why: a limit of events, findings or graph items; skipped parts of the log; engine output without a summary; see "Amendments after the security review"), `failed` (`message` says why in plain words). A run is never `queued` in this table; a waiting file is in `waiting`. (review) `source_endpoint` (optional, left out when empty) is the host name of the endpoint that the evidence was collected from; it is what `host_mismatch` is compared with. A run of an uploaded log has none.

### `POST /api/v1/evidence/{id}/analyse`

No body. `202` `{"queued": true, ...}` when a job was queued. `200` `{"queued": false, ...}` with a plain `message` when one is already waiting or running (`An analysis of this file is already waiting or running.`) or the same engine and rules already analysed it (`This file was already analysed with the current rules. Nothing new was queued.`). A failed run is queued again. `422` `not_event_log` for a file that is not an event log. `404` for an unknown id.

```json
{"queued": false, "message": "This file was already analysed with the current rules. Nothing new was queued.",
 "analysis": {"status": "done", "message": "The analysis is complete.", "findings": 2, "run_id": "831c496d-..."}}
```

### New case events on `GET /api/v1/cases/{id}/events`

`evidence.added` now has `event_log`. New: `detection.updated` (`run_id`, `evidence_id`, `status`, `matched_events`, `ruleset_version`; also `message` on a state change), `finding.recorded` (`finding_id`, `ref`, `title`, `severity`, `rule_id`, `evidence_id`, `run_id`, `occurrence_count`), `finding.updated` (`finding_id`, `occurrence_count`), `graph.updated` (`new_entities`, `changed_edges`). Events are written in batches of at most 500 matches, so a run with many matches gives many events over time; one `graph.updated` per batch at most.

## Deviations from the plan and open items (Tasks 1 to 4)

Deviations:

1. The M1a `findings` table was altered, not replaced; new column `kind` defaults to `manual` (the plan said `rule_match`); the detection writer sets `rule_match`.
2. The unique key of a finding is (run, rule, host), not (case, rule, host, evidence). A new ruleset is a new run with new findings; the old stay.
3. The 50,000 limit counts distinct events, not detection lines (one event matches many rules).
4. Chainsaw does not stream (it prints all detections at the end), so the limit does not save its memory. A cut-off log is silent in Chainsaw (exit 0, no output); fartex checks the structure itself. Details in `docs/decisions/M1c-chainsaw-contract.md`.
5. The Sigma rules come from the SigmaHQ release zip (2,240 Windows rules); Chainsaw loads 2,210.
6. An evidence item that is not an event log gets no run at all (not a `failed` run), and its `analysis.status` is `not_event_log`.
7. `detection_runs.status` allows `queued` but the code never writes it; "queued" in the API is derived from the job.
8. The graph document has no case node (the portal makes it) and no `kind`-less nodes; ids are `kind:uuid`.
9. The development overlay `deploy/compose/dev-detect.yaml` (slow batches for the kill test) is not embedded in the launcher and not part of the kit.

Open items:

1. All services still use one database role (`fartex`). The detect service has its own connection settings (`FARTEX_DB_URL` in its own block), so a separate role is a change of configuration and a migration of grants, not of code.
2. The detect container's memory limit is 3.5 GiB and its scratch is a 1.1 GiB tmpfs that counts against that limit. The engine is killed at 2 GiB resident. What happens at a kernel out-of-memory kill is: the job lease runs out (45 s) and the job is retried; after 20 attempts the run ends `failed` with a plain message. This was reasoned and unit tested, not forced live.
3. One engine process at a time. A queue of many large logs is slow.
4. Hosts are matched by first DNS label (see `M1c-entity-rules.md`); two computers in different domains with one short name merge.
5. GitHub source archives of a tag are not guaranteed to keep their bytes; the commit id names the source in any case.
6. A 1 GiB log was not run. Time and memory for it are an estimate (about 3 minutes, memory limited by the guards).
7. The portal's `listFindings` takes the first page only (200 findings); it must follow `next_cursor`.

## Amendments after the security review (2026-12-13)

These changes follow an independent security review of part M1c. Where they differ from the tasks above, they win. Each has a test; the names are in brackets.

1. **One database role for each service.** `fartex_api`, `fartex_collector` and `fartex_detect` are LOGIN roles with a connection limit (64, 32, 32). They are not superusers, own no table, hold no `pg_*` role (so no `COPY ... PROGRAM`), cannot create roles or databases, cannot `ALTER TABLE ... DISABLE TRIGGER`, cannot set `session_replication_role`, and have no TEMP and no CREATE on `public`. Rights are granted by table and, where useful, by column; sequences get USAGE only. The api alone can read and write sign-in data (`operators`, `login_links`, `sessions`), creates cases and collection requests, adds evidence and reads detection results; the collector writes endpoints, collections, collection files and the evidence it stores, and cannot read sessions or write findings; detect reads evidence and writes only the detection tables (`findings`, `finding_occurrences`, `finding_entities`, `entities`, `edges`, `edge_sources`, `graph_events`, `detection_runs`, `detection_match_keys`) and cannot read sessions. `custody_events`, `case_events` and `audit_log` are append only for every role: INSERT and SELECT, never UPDATE or DELETE. Evidence identity columns are not updatable by any service role (only `event_log` is).-e The matrix of rights is a test that must make a decision for every table: a table that nobody decided about fails it [`TestRolesHaveExactlyTheDecidedPrivileges`, `TestEveryRoleIsRefusedTheDangerousStatements` (checks SQLSTATE 42501), `TestRolesCannotReadWhatIsNotTheirs`, `TestServiceRolesAreNotPowerful`, `TestRolesCanDoTheirJobs`, `TestRolesMigrationCanRunAgain`]. The grants are in `internal/ledger/migrations/0008_roles.sql`, which must stay the last migration that adds a table decision (a later migration that adds a table adds its grants).
2. **Passwords are files, set by the owner, never in a migration.** The launcher writes `<state>/secrets/db_owner`, `db_api`, `db_collector` and `db_detect` (64 hex characters each; the directory is 0700; the files are 0444 on Linux and macOS because Docker Compose ignores the uid, gid and mode of a file secret outside swarm and bind-mounts the host file, so the container user must be able to read it; on Windows an owner-only ACL). Each service gets only its file at `/run/secrets/<name>`; the services read `FARTEX_DB_PASSWORD_FILE`, not a password variable. The one-shot step `ledger-init` (the api image, command `migrate`) connects as the owner, applies the migrations, and sets the three role passwords from the files with a SCRAM-SHA-256 verifier that it computes itself, so no plaintext password goes to the server or into a statement log [`TestSetRolePasswordsSendsOnlyAVerifier`]. It runs at every start and can run again. The api no longer migrates. The api, collector and detect services start after `ledger-init` and also wait for the schema version they need [`TestMigrateCommand*`, `TestWaitForSchema*`]. No service connects as the owner. A launcher test checks the secrets mapping of `kit.yaml` service by service (the ledger gets `db_owner`, `ledger-init` gets all four, each service gets only its own, `collector-init` and `velociraptor` get none) [`internal/launcher/kit_secfix_test.go`, `secrets_secfix_test.go`].
3. **In-place upgrade.** A database from before the roles gets them at the next start: the migration creates the roles, the launcher makes the secret files, `ledger-init` sets the passwords, and no row is lost [`TestExistingDatabaseUpgradesInPlaceWithoutLosingData`, and the live upgrade check below]. The "already running" shortcut of the launcher also needs the secret files, so an old stack is upgraded and not skipped.
4. **The detect service locks its own memory before any child starts.** It opens the password file once, reads it, and calls `prctl(PR_SET_DUMPABLE, 0)` before Chainsaw or any other child is started, so a child of the same user cannot read its memory through `/proc/<pid>/mem` or ptrace [`TestDetectReadsTheSecretAndLocksTheProcessBeforeAnyChildCanStart`, the same for the collector, `internal/procsec`]. The review also asked that Chainsaw run under another uid. That is not possible without capabilities: with `--user 65532 --cap-drop ALL --security-opt no-new-privileges`, `Credential{Uid: 65533}` fails with `fork/exec ...: operation not permitted` (it needs CAP_SETUID and CAP_SETGID). The service does not get those capabilities, so Chainsaw runs as the same uid. See the open item on this below.
5. **The graph cost is bounded.** One grouped query replaces the query per entity; `edges_src_idx` is added (0007); a test with 50,000 entities and 100,000 edges reads the graph in under 500 ms and checks with EXPLAIN that no part of the plan runs once for each entity [`TestTheGraphOfALargeCaseIsFastAndHasNoQueryPerEntity`]. Limits: 20,000 new entities, 50,000 new edges and 5,000 findings for a run, 100,000 entities for a case. At a limit the run continues, keeps its findings, and ends `partial` with a plain message [`TestEntityLimitOfARunKeepsFindingsAndSaysSo`, `TestEdgeLimitOfARun`, `TestEntityLimitOfACaseCountsEntitiesOfEarlierRuns`, `TestFindingLimitOfARunSkipsTheMatchesOfNewFindings`, `TestWorkerGraphLimitKeepsFindingsAndEndsPartial`, `TestWorkerFindingLimitEndsPartialAndKeepsWhatWasRecorded`]. A graph cut keeps the hosts of high and critical findings [`TestTruncationKeepsTheHostOfACriticalFinding`].
6. **Engine output is complete or the run says it is not.** stderr is kept as head and tail; exit 0 without the summary line is `partial`; a SIGKILL from outside says that the system most likely ran out of memory [`TestNoisyStderrKeepsHeadAndTailAndTheSummary`, `TestNoSummaryLineIsPartialNotDone`, `TestPartialMessagesAreJoinedInOrder`, `TestKilledBySignalGetsItsOwnMessage`].
7. **Event log structure is checked in full.** The file header checksum, every chunk's header checksum and every chunk's event-records checksum are checked, and the records of each chunk are walked. A bad chunk is left out: a repacked copy of the file without it goes to Chainsaw, and the run is `partial` with "N of M parts of this log could not be read and were skipped." (with the sentence about a log that was in use when `LiveLikely`). A log without a single readable chunk is `failed` [`TestEveryChunkOfEveryRealSamplePasses`, `TestAFlippedByteIsDetected`, `TestBadChunksAreSkippedAndReported`, `TestZeroReadableChunksFails`, `TestRepackFailureFailsTheRunWithAPlainMessage`, `TestRandomDamageNeverBreaksTheCheck`, `FuzzCheck`]. Chainsaw itself ignores checksums, and some damage (a flipped chunk magic, a flipped first record signature) makes it exit 1 for the whole file; the repacked copy avoids that. Details in `docs/decisions/M1c-chainsaw-contract.md`.
8. **The 50,000 limit keeps the most severe events.** It no longer keeps "the first". The engine is read to the end and a selector keeps events by severity, channel and record id, at most 50,000 events and 256 MiB. Message: "Analysis kept N matches and left out M lower-severity matches at the limit." The left-out matches are counted by severity (`Stats.DroppedBySeverity`). Matches that an event had in excess of 100 are counted apart (`Stats.DroppedPerEvent`) and have their own message; the 1 GiB run found that they had been reported as "lower-severity matches left out" [`TestPerEventCapIsNotReportedAsLowerSeverityLeftOut`] [`TestSelector...` (seven tests), `TestLimitKeepsTheMostSevereEventsAndReadsToTheEnd`, `TestLimitReadsTheWholeOutput`].
9. **kit.yaml resilience.** Every long-running service has `restart: unless-stopped`, `init: true` and a `pids_limit`. The one-shot steps have `restart: "no"`. Detect has `cpus` from `FARTEX_DETECT_CPUS` (default 4, written to `compose.env`), `mem_limit` and `memswap_limit` 3.5 GiB. Every tmpfs has a size and `noexec,nosuid,nodev` (the scratch tmpfs of detect is 1,152 MiB, 0700, owned by 65532). [`internal/launcher/kit_secfix_test.go`; live check below.]
10. **Memory accounting (experiment).** The watchdog reads `VmRSS` of the Chainsaw process. The tmpfs copy of the log is not part of it: Chainsaw does not map its input (`RssShmem` stayed 0; the file never appeared in `/proc/<pid>/maps`). The tmpfs counts against the container's cgroup only. Numbers in the contract doc.
11. **Hostile values.** Times are clamped to 1990-01-01 to now plus 2 days, with `time_as_claimed`; JSON is read with `UseNumber`; event ids are 0 to 65,535; record ids are full uint64 (`numeric(20,0)` with a CHECK, text in the API); text is escaped at the API; newlines are removed from log lines [`TestParseHostileNumerics`, `TestParseClampsEventTimes`, `TestLogTextCannotForgeALine`, `TestEngineTextCannotForgeALogLine`, `TestRecordIdsHoldTheFullUnsignedRange`, `TestHostileNumbersThroughTheWholePath`, `TestHostileTextIsWrittenOutAtTheBoundary`, `TestVersion7UpgradesExistingDetectionDataAndKeepsIt`].
12. **Entities.** The source endpoint of a run is recorded and `host_mismatch` is set; dotted-numeric host names are not split; path-derived edges are `inferred` (the rule is written in `docs/decisions/M1c-entity-rules.md`); the first display of an entity stays and is bounded [`TestHostMismatchFlag`, `TestHostMismatchAndTheSourceEndpoint`, `TestNumericDottedHostNamesAreNotSplit`, `TestEdgesFromPathsAreInferred`, `TestEdgeCertaintyIsStoredAndObservedWins`, `TestTheFirstDisplayNameOfAnEntityStays`].
13. **Smaller items.** `CopyTo` checks the stored size before it hashes and fails with `ErrTooLarge` or `ErrIntegrity` [`TestCopyToChecksTheSizeBeforeHashing`, `TestSizeThatDiffersFromTheRecordedSizeFailsBeforeAnyAnalysis`]. The timeline is a keyset page and a bad cursor is 400 [`TestTimelineIsAKeysetOverTheIndexAndSortsOnlyAPage`, `TestCursorsBelongToTheirOwnCaseAndFinding`]. Text search needs 2 characters and looks at the 5,000 newest findings (`search_capped`). `rule_authors` come back whole. `findings` has a CHECK on `kind` (`findings_run_kind_ck`). Id-only routes check that the case exists [`TestIdOnlyRoutesNeedTheirCaseAndAnUnknownIdIsNotFound`]. The `FARTEX_TEST_*` hooks exist only in files with the build tag `fartextest` (the Dockerfiles take `ARG GOTAGS`; a release image is built without it), and a source test fails if the text `FARTEX_TEST_` appears in any other file [`cmd/testhooks_secfix_test.go`]. The runtime images are built from a source stage (`testsrc`), not from the `test` stage, so a test stage cannot leak into a release. The source offer text (`deploy/detect/SOURCE-OFFER.txt`) is now a valid offer to anyone who receives the image: it names the tag, the commit, the exact archive URL and its SHA-256, and the three-year period [`TestSourceOfferNamesThePinnedSources`, `TestSourceOfferIsValidForAnyoneWhoReceivesTheImage` in `deploy/detect/offer_secfix_test.go`].
14. **Missing tests added.** A re-run under another ruleset version keeps the old findings and adds new ones [`TestRerunUnderANewRulesetKeepsOldFindingsAndAddsNew`]; two workers after a lease takeover leave one run's rows [`TestWorkerAfterALeaseTakeoverTwoWorkersLeaveOneRunsRows`]; cross-case isolation of ids [`TestIdOnlyRoutesNeedTheirCaseAndAnUnknownIdIsNotFound` and the cursor tests]; hostile numbers; bidi in fields. The existing api, collector and detect suites now run against the pool of their own role, with the owner pool doing the seeding [`TestTheServerRunsAsTheApiRole`, `newRig` in `internal/collector` and `internal/detect`].
15. **Dependencies (item 12 of the review follow-up).** `github.com/jackc/pgx/v5` v5.7.6 to v5.9.2 and `golang.org/x/crypto` v0.37.0 to v0.52.0 (indirect; `go mod tidy` then dropped it from `go.mod`, because pgx v5.9.2 no longer needs it), `golang.org/x/text` v0.24.0 to v0.41.0 and `golang.org/x/sync` v0.13.0 to v0.22.0. The `go` line moved from `go 1.25` to `go 1.25.0` because pgx v5.9.2 needs it; the toolchain is unchanged (Go 1.25.5). `govulncheck` (v1.1.4, the newest that runs on Go 1.25) found 77 entries before (pgx 3, x/crypto 19, x/text 2, the rest in the Go 1.25.5 standard library) and 53 after (all in the standard library, of which 38 are reachable from fartex code). No test needed a code change for the pgx update.

16. **Live check on a separate copy of the stack (2026-12-13).** A copy of the kit with every fixed name renamed (project `fxsec`, port 7791, volumes `fxsec-*`) and the three new images started with `docker compose -p fxsec`, while the real stack was not touched. Results: the database was first made as the old version made it (migrations 1 to 6, the owner `fartex` as the only role, one case and one manual finding); then the new kit started: `ledger-init` applied migrations 7 and 8 ("2 migrations applied now", "The passwords of the 3 database roles are set"), the case and the finding were still there, and the api, collector, detect, velociraptor and ledger were healthy, each with its own role. Four sample logs gave 6 findings (1 critical, 3 high, 1 medium, 1 low) and the graph document loaded. `psql` as each of the three roles (password from its own secret file) was refused `COPY ... TO PROGRAM`, `CREATE ROLE`, `ALTER TABLE ... DISABLE TRIGGER`, `SET session_replication_role`, and `UPDATE` and `DELETE` on `audit_log` and `custody_events`; the collector and detect roles were also refused `sessions` and `login_links`. `docker inspect` of the detect container: `unless-stopped`, init on, `pids_limit` 256, 4 CPUs, memory and swap 3.5 GiB, read-only root, user 65532, tmpfs `/scratch` `size=1152m,uid=65532,gid=65532,mode=0700,noexec,nosuid,nodev` and `/tmp` `size=16m,mode=1777,noexec,nosuid,nodev`; no environment variable of any service holds a password. A `kill -9` of the `fartex-detect` process (from a second container that shares the process namespace, as uid 65532) was followed by an automatic restart of the container (restart count 1, healthy in under 12 seconds), and the 200 MiB log that was being analysed ended `done` (246 events, 5 findings) after the lease of the job ran out and the restarted worker took it over. The 1 GiB log, through the whole stack with 4 CPUs, took 11 minutes and ended `partial` (see the contract doc for why and for the memory numbers). Not run live: the real old binaries (the `:dev` images had been rebuilt with the new code by then, so the old state was made by applying the old migrations by hand), the launcher itself (`fartex up`), and Windows.

## Open items after the security review

1. **Chainsaw runs as the same user as the detect service.** It can read `/run/secrets/db_detect` and reach the ledger as `fartex_detect`. A stolen password gives only the rights of that role (no sessions, no custody records, no other tables' writes), and the detect network has no route out. A different uid is not possible without CAP_SETUID. Candidate fix: a Landlock or seccomp profile applied to the child before `exec` (Chainsaw needs to read its rules and the scratch copy, write nothing, and make no network call). Needs its own design and a kernel check on the target hosts.
2. **The Go standard library of the base image has known advisories (38 reachable).** Base images are pinned by digest; a rebuild with a newer Go toolchain (the advisories say Go 1.26.x) must be a deliberate step of the release milestone, with the digests updated and the whole suite and the live checks run again. Not done here because the toolchain is part of the pinned build.
3. **The source offer promises a release page.** The offer says that the same source is also on the release page of the fartex project. That page does not exist yet. It must exist when the first image is published (release milestone).
4. **Memory limits for `api`, `collector`, `ledger` and `velociraptor` are not set** (process limits are). The detect limit is 3.5 GiB and leaves about 384 MiB for the worker when the engine and the scratch copy are at their limits; that is enough for the numbers measured but has no large margin.
5. **Database connections use `sslmode=disable`** on the compose networks. The detect network is internal; the default network is shared by the ledger, api, collector, velociraptor. Encrypting the link needs a certificate that the ledger image does not have.
6. **A role can change its own password** with `ALTER ROLE ... PASSWORD` (PostgreSQL does not allow revoking that), and the postgres image trusts local connections to 127.0.0.1 inside the ledger container. Neither is reachable from another container.
7. **Live logs and the dirty flag.** A log that was copied while Windows had it open can have a last chunk that the checksums do not cover. Fartex reports "N of M parts ... skipped" and adds the sentence that the log was probably in use; it does not distinguish that from damage with certainty. The decision rule is `LiveLikely` (dirty flag set, or the only bad chunk is the last one).
8. **An event that is dropped from the 50,000 selection and seen again at a higher severity** is kept again with only its later detection lines (a rule that matched it earlier is not listed for it). The set of kept events is correct and deterministic; the list of rules per kept event can be shorter.
9. **The finding-limit check can over-count by a few at the limit** but never lets more than 5,000 findings in.
10. **`source_endpoint` is the host name of the earliest collection file** that holds the evidence. An item that several collections hold gets the first one.
11. **The real-engine path for a damaged log** is covered with injected check and repack functions in the worker tests, and by `evtx.Repack` on real samples, but a worker test with a real damaged `.evtx` and the real Chainsaw is not written.
12. **A 1 GiB log is near the time limit.** Through the whole stack with 4 CPUs it took 11 minutes (660 s) on a shared machine; the limit is 15 minutes. A slower host fails such a log with the message that names the 15 minutes. Candidates: a higher default for `FARTEX_DETECT_CPUS`, a lower `MaxEvidenceBytes`, or a longer time limit that scales with the file size. Also, one engine runs at a time, so a queue of large logs is slow. Numbers: `docs/decisions/M1c-chainsaw-contract.md`.
13. **Portal.** The portal has to show `record_id_text`, `time_as_claimed`, `host_mismatch`, `search_capped`, and draw `inferred` edges differently from `observed` ones. It was not changed here.

## Superseded by the amendments

Of the "Deviations from the plan and open items (Tasks 1 to 4)" above: open item 1 (one database role) is closed by amendment 1 and 2; open item 2 (the kernel out-of-memory kill "reasoned, not forced live") is now covered by a unit test of the message and the memory numbers in the contract doc, but a kernel OOM kill was still not forced live (the kill that was tested live is a SIGKILL of the worker); open item 6 (a 1 GiB log was not run) is closed by the contract doc. Deviation 3 ("the 50,000 limit counts distinct events") still holds, and what is kept at the limit is now chosen by severity (amendment 8). The words "Earlier matches were kept." in the contract doc and in the API contract are gone.

## Amendments after the integration run (2026-12-12)

The tree was built and started as the real dev stack (in-place upgrade of the dev volumes), and the API contract points of the portal were fixed. Changes:

1. **Go 1.26.12.** The build images in every Dockerfile and the `go` line of `go.mod` moved from Go 1.25.5 to Go 1.26.12 (`golang:1.26.12-bookworm`, pinned by the digest of the multi-platform index: `sha256:3b99e9aa...3ff`). It is the newest 1.26 patch on Docker Hub; 1.27.5 exists but 1.26.12 is the newest release of the line that was asked for. `govulncheck` v1.11.0 reports no vulnerability on `./...` for Linux, Windows and macOS (53 standard-library entries, 38 reachable, before). The whole suite passes.
2. **Compiler fault in Go 1.26.12 and 1.27.5 (worked around).** A function that collected SQL arguments with a closure that appends to a captured slice, and then returned the slice, lost the boxed `int` in the result when the slice went on to pgx: the timeline query failed with `runtime: nameOff ... not in ranges` (a fatal runtime error, not a Go panic). `-gcflags=-l` made it disappear, so it is an inlining fault. A standalone program of 40 lines shows the same (a segfault in `reflect.(*rtype).String`). `buildTimelineSQL` and the findings query now collect their arguments with a small type (`sqlArgs`), and the entity route uses it too. The tests that catch the fault are the database tests of the timeline (`TestTimelineIsAKeysetOverTheIndexAndSortsOnlyAPage`, `TestTimelineIsInTimeOrderAndFiltered`); `TestSQLArgsKeepTheirValuesAndTypes` checks the shape only. Do not write that closure form again; re-test when a newer Go is chosen.
3. **Change to the role matrix: the collection service may DELETE from `jobs`.** The first real start found `the sync job could not be queued: permission denied for table jobs`: `EnsurePeriodicJob` removes finished sync jobs after an hour with a DELETE, and migration 0008 gave the collector SELECT, INSERT and UPDATE only. Without it the endpoint list was never refreshed from Velociraptor (a new client never appeared). Fixed test first (`TestRolesCanDoTheirJobs` and `TestRolesHaveExactlyTheDecidedPrivileges` in `roles_db_test.go`): migration 0008 grants it for a new ledger, and the new migration `0009_collector_deletes_finished_jobs.sql` grants it to a ledger that holds 0008. No other role and no other table changed; custody, case events and the audit log stay append only.
4. **API contract (see "API contract as built").** (a) `host` is an object `{id, display}` on timeline items and graph finding nodes, with the string kept as `host_display`. (b) New `GET /api/v1/entities/{id}`. (c) The graph document has `case_id`, `collector`, per-collection `progress` and per-endpoint `connected`, `first_seen`, `last_seen`; the ETag includes the live state. (d) The finding detail and `/occurrences` use one page size (50) and one cursor scheme. (e) Findings paging was already a keyset on (`created_at`, `id`) and is now covered by a test that adds findings between two pages (`TestFindingsPagingIsStableWhileNewFindingsArrive`); no change was needed.
5. **Not changed, for the portal.** Reads of `host` as a string on timeline items and graph finding nodes must use `host.display` or `host_display`.

## Portal as built (real-data pass, 2026-12-12)

The portal was checked against the real dev stack (cases C-0016 and C-0017) in a real Chrome at 1440x900 and 1920x1080, not only against mocks.

1. **Contract fixes in the portal.** It reads `host` as `{id, display}` (with `host_display`) on timeline items and graph finding nodes; it uses `GET /api/v1/entities/{id}` for the entity inspector (findings and neighbours, each with its own cursor and `total`, "Show more" buttons); it reads `case_id`, `collector`, per-collection `progress`, and per-endpoint `connected`, `first_seen`, `last_seen`. Mocks and fixtures use the real shapes.
2. **Shown now.** `host_mismatch` (flag "host differs" with a plain explanation, not a verdict), `time_as_claimed` ("The log says: ..." when `happened_at` is null), `record_id_text` (never the number), and `inferred` edges (short-dashed line, legend entry, "(inferred)" in the edge label and a pill on neighbours). `search_capped` has no display: the portal never sends `q`, so the flag cannot be true today. Add a notice when a search box is added. The list of findings now says so when the portal stopped at its page limit and the server has more.
3. **Hosts overview.** A new view, "Hosts" (key 3; 1 is Evidence trail, 2 is Activity). One row per host: worst finding, counts by severity, first and last activity (UTC, to the minute), and the links between hosts. A click drills into Activity focused on that host and opens its inspector. Findings without a host (or with an unknown one) are in a "No host named" row, so the rows add up to all findings. **Rule for the first view of a case:** Hosts when findings sit on two or more hosts; the Evidence trail when they sit on one host or none. A choice made by a person always wins.
4. **Links between hosts are derived, not asserted.** An account that logged on to, or an address that connected from or to, two to six hosts gives a link (built-in accounts are skipped; more than six hosts is listed, not drawn as pairs). A link is "inferred" if any edge behind it is inferred. The text says a link shows that the evidence connects two hosts, not which way anything moved or why. The words "lateral movement" are not used.
5. **Casing break fixed.** `src/graph/minimap.ts` and `Minimap.ts` differed only by case (build error TS1149 on Windows and macOS); the math moved to `minimapMath.ts`.
6. **Dev only.** `vite.config.ts` proxies `/api` with the Host and Origin the gateway accepts (127.0.0.1 or localhost, same origin); `FARTEX_DEV_MOCK=1` adds a made-up case at `#/cases/mock-huge` (`devmock.ts`). Neither is in the production build.
7. **Verified on mocks only.** `host_mismatch`, host-to-host links and `time_as_claimed`: the real cases have none. The "740 item" mock is 30 hosts, 60 accounts, 250 processes, 200 files, 160 addresses and 40 findings.

## Relationship labels (owner requirement, 2026-12-13)

> please make sure when this graph is created there are no lines connecting things together without a label such as runs as or is member of or connects to and similar. Have a button that controls relationship labels on and off for the analyst

The graph document already provides the edge kind, endpoints, and where applicable, the role and certainty. The API, ledger and schema are unchanged. In the evidence trail and Activity (including host focus), phrases read from the source toward the arrowhead. Compact cards show direction with an arrow in the label. Folded cards keep the relationship of their underlying records. Activity labels add `(log)` for event-reported relations or `(inferred)` when the ledger marks them inferred. Merged Activity edges also give the number of relationships represented.

| View and edge kind | Direction and label | Data source |
| --- | --- | --- |
| Trail · `collected_from` | Endpoint → collection · **is source for** | `collections.endpoint_id` in the graph document |
| Trail · `produced` | Collection → evidence or its group · **produced** | `collection_files.evidence_id` in the graph document |
| Trail · `supports` | Evidence or its group → finding · **supports** | `finding_evidence` in the graph document |
| Trail · case evidence | Case → evidence or its group · **holds** | Evidence in the case-scoped document without a collection link |
| Trail · case finding | Case → finding · **records** | Finding in the case-scoped document without a drawable evidence link |
| Activity · `involves` | Finding → entity · **involves** or **involves the [role]** | `finding_entities`, including its role |
| Activity · `logged_on_to` | Account → host · **logged on to** | Ledger event edge |
| Activity · `ran_on` | Process → host · **ran on** | Ledger event edge |
| Activity · `started` | Parent → child process · **started** | Ledger event edge |
| Activity · `ran_as` | Process → account · **ran as** | Ledger event edge |
| Activity · `wrote` | Process → file · **wrote** | Ledger event edge |
| Activity · `connected_to` | Process → address · **connected to** | Ledger event edge |
| Activity · `connected_from` | Address → host or process · **was source of connection to** | Ledger event edge |
| Hosts · row arcs and circular map chords | Undirected · **shares account**, **shares address**, or **shares account and address**, with **(log)** or **(inferred)** | A shared typed `logged_on_to` or `connected_from` edge, or a typed address edge joined through a process's `ran_on` edge |
| Unrecognized or missing kind | **unknown relation**, with a warning-coloured stroke | Edge endpoints are available and the kind has no recognized label |

The synthetic/demo trail uses its fixture's case membership, collection endpoint ID, matching collection flow ID and finding evidence references for the same provenance labels. The minimap shows node marks and the viewport rectangle. Timeline tracks and graph grid lines are guides. Entity details list neighbours as text.

**Relationship labels** defaults to on and saves the display preference in localStorage when available. Press **l** or use the toolbar button, which has a tooltip and a pressed state. Turning the labels off preserves the lines. Hover a line to read it. In the trail or Activity, use **[** and **]** with graph focus to move through the visible relationships, then **Enter** to inspect one. In Hosts, Tab focuses the curves and Enter or Space inspects them. Clicking a line also opens the relationship inspector, which gives the label and its endpoints.

Persistent graph labels are omitted below scale 0.25, with a zoom hint. Placement skips labels that overlap node or relationship labels and accepts up to 36 per graph canvas. Narrow card gutters wrap the text and suppress labels that cannot fit. Large layouts defer automatic labels until the view comes to rest. Host curves use the same collision rule and a cap of 30 labels per drawing. Hover and keyboard focus still show the active label.

Verification used portal tests and CPU-side timing on the 60-host, 740-finding, 6,000-item preview fixture. Actual browser rendering and interaction, dark and light appearance at 1440 and 1920 pixels, and end-to-end frame and view-switch timing remain unverified. No browser was started and no screenshots were taken for this change.

## As built, 2026-12-16

- **Combined limits.** Three of four database tests in `internal/ledger/detection_combined_limits_db_test.go` failed before the fix. The reciprocal control passed. All four passed afterward and caught all three deliberate mutations. A rejected match consumes neither an event nor a finding slot. Unresolved hosts share a finding slot, and retries preserve entity allocation. See `internal/ledger/detection_batch.go` line 212 and `internal/ledger/detection_limits.go` lines 22, 144 and 214. `TestAHundredThousandMatchesAreOneFinding` passed in 7.92 seconds on one fixture.
- **Damaged log.** `TestM1cWorkerDamagedLogWithRealEngine` passed with pinned Chainsaw 2.18.1. The worker recorded a partial run with the skipped-part warning, retained matches, preserved the original and processed the clean log next. The test caught removal of the warning. The Chainsaw and EVTX package tests passed.
- **Batch admission review (provisional, awaiting owner).** On PostgreSQL 17, `TestAdmissionSplitReplay` exposed a stale `occurred_at` when a later batch supplied an earlier timestamp or the first known time. Migration `0040_detection_occurrence_time.sql` synchronizes that field when `first_seen` moves earlier or gains a value on a native rule finding. It adds no detector privileges and performs no historical backfill.
- **Admission checks.** All five tests in `internal/ledger/detection_admission_db_test.go` passed after the fix and caught eight of eight mutations. They compare logical results across replay and reordered batches, check both graph caps and event/finding budgets against a model (seed 731), and observe two overlapping writers waiting on the case lock. Removing that lock let three events and three findings through with caps of two. When input exceeds capacity, order can determine which keys fit. With one event slot, reversing two events in separate batches changes the winner. Replay preserves the committed winner.
- **Relationship labels.** `scripts/test/browser/m1.browser.mjs DIST --graph` ran against the built portal with intercepted fixture responses. The one-edge case passed twice in light and dark at 1440×900 and 1920×1080 with reduced motion. It checked the default, button toggle, persistence after reload, L shortcut, bracket-key focus and pointer inspection of the directed label and endpoints. It caught a changed label. Enter intermittently failed to open the inspector in an earlier run. The follow-up below resolves that failure. Large graphs, frame timing and view-switch performance remain unverified.

### As-built, 2026-12-16 — relationship keyboard activation

**Portal defect, provisional, awaiting owner.** In 32 sealed Chromium runs, all 32 announced the bracket selection and 29 opened the inspector. In each failure a collections refresh landed between `]` and Enter. The graph still had keyboard focus and remained in card mode, but the announcement had cleared. The new list rebuilt the graph geometry and `GraphView.tsx` unconditionally reset the focused relationship. It now preserves the stable relationship ID across refreshes while both ends remain shown. Filters, view and mode changes still clear focus. Enter checks the current navigable edges.

`scripts/test/browser/m1.browser.mjs DIST --graph` now holds the first live collections refresh after reload until the bracket announcement, then waits for the updated tab count before pressing Enter. This timed out on the original portal. After the fix, all 32 runs passed with networking disabled, eight per theme at each of 1440×900 and 1920×1080. Each checked the directed label and endpoints by keyboard, closed the inspector and independently exercised the pointer. The test caught both mutations (2/2), disabling Enter and disabling pointer inspection separately. All 1,070 portal tests passed. The build measured 189,824 initial JavaScript bytes and 224,197 graph bytes.

**As-built, 2026-12-16 — provisional, awaiting owner.** [Migration 0045](../../internal/ledger/migrations/0045_custody_append.sql) supersedes the direct custody and audit inserts granted in 0008 and the audit insert granted to the isolated briefs role in 0034. The API can append `received`, `duplicate_add`, `read` and `verify_failed`. The collector can append the first two and detect can append only `verify_failed`. The general audit function checks actions and actors by role, reserves custody hashes for the custody function and leaves collection authority receipts to their dedicated paths. Operator checks establish that an operator exists. The API still authenticates the person.
