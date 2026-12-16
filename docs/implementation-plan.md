# fartex Implementation Plan

> **For agentic workers:** this is the master plan. It is executed one milestone at a time. Before any code is written in a milestone, the orchestrator writes that milestone's task-level plan in `docs/plans/` with superpowers:writing-plans, then runs it with superpowers:subagent-driven-development. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A defender starts one command and, within minutes, has a single portal in which an AI lead investigator and its defender sub-agents collect evidence, correlate it into a live graph, contain an AI-driven attack under human authority, and keep everyone briefed.

**Architecture:** A small launcher starts a set of containers: a project-owned portal and API over a PostgreSQL case ledger, an evidence store, headless open-source DFIR engines behind private adapters, and an agent runtime that reaches its AI model provider only through a model gateway. Any provider can be plugged in; Claude is the owner's default. Agents read evidence and propose actions; a separate policy service and executor, which alone hold credentials, decide what runs. The same images run on one machine with Compose or on Kubernetes with Helm.

**Tech Stack (proposed; confirmed by M0 decision records):** Go for the launcher, API, gateway, broker, executor and agent runtime. TypeScript and React for the portal, Sigma.js with Graphology for the graph. PostgreSQL for the ledger and graph. Parquet with DuckDB for events, OpenSearch and ClickHouse as scale profiles. Velociraptor for collection. Versioned Go policy evaluator for M6, OpenBao for secrets. A provider-neutral model layer with a self-hosted tool loop: Claude through the Messages API as the reference provider, plus adapters for other providers. Python only inside tool-worker images.

**Spec:** `docs/owner-requirements.md` (authoritative), `docs/design-goals.md`, and the project's private research notes.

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
- Fable never writes code. Coding follows the dated delegation rule below. Agent names start with model and effort.
- All builds and tests run in containers. GitHub Actions is not used as a test runner.
- Each design goal a milestone touches is checked by a test or a measured lab step.

## Review Focus

Failure modes the requirements imply and that feature tests would not otherwise exercise. Each is pinned to the milestone that owns the code.

1. **Hostile text in evidence.** A log line, filename or command output carries model instructions or HTML. It must stay inert in the model, the portal and every brief. Tests in M3 (portal rendering), M5 (model boundary) and M7 (briefs).
2. **The target changed after approval.** A host was re-imaged or an address reassigned between approval and execution. The executor must refuse and ask again. Test in M6.
3. **The model is unreachable or refuses.** Mid-incident, the provider times out, is rate-limited or returns a refusal. Collection, search, the graph and human response continue; paused agent work is clearly marked (DG-22). Test in M5.
4. **Partial prerequisites at deploy.** Docker is not running, a port is taken, the disk is nearly full, there is no internet. Preflight explains the fix and never leaves a half-started stack (DG-3). Test in M0 and M8.
5. **Clocks disagree.** Sources use different timezones or drift. The timeline and graph show the uncertainty and do not invent an order. Test in M3 and M4.
6. **Evidence arrives faster than it can be processed.** Ingest applies backpressure and reports lag; it does not drop data silently. Test in M3 and M8.
7. **A different or weaker model is plugged in.** It returns a malformed tool call, ignores a schema or lacks a feature the agents use. The runtime validates every tool call, says clearly what is degraded, and never acts on a malformed call. Test in M5.

## How this plan is structured

The requirements cover several independent subsystems, so this plan is a sequence of milestones, each of which ends in working, testable software. Task-level detail (files, interfaces, tests, steps) lives in one plan per milestone under `docs/plans/`, written when the milestone starts and its research is in. This avoids fixing interface details months before the facts exist.

## Components

| Component | Role | Notes |
|---|---|---|
| `fartex` launcher | Preflight, `up`, `down`, `status`, `doctor`, `bundle` | Native static binary per OS. Drives Compose or Helm. |
| Portal | The one analyst UI | Case screen, graph, timeline, evidence inspector, approvals, agent roster, briefs. |
| API | Sessions, case authorization, ledger API, live stream, adapter registry | Browser talks only to this. Live updates over Server-Sent Events. |
| Ledger | Cases, tasks, findings, graph assertions, approvals, briefs, audit, job queue | PostgreSQL. Gigabytes, not terabytes. |
| Evidence store | Originals with hashes, manifests and custody records; Parquet event files | Filesystem driver on one machine, S3-compatible driver (SeaweedFS or cloud) at scale. |
| Query | SQL over Parquet | DuckDB embedded; ClickHouse and OpenSearch as optional profiles. |
| Workers | Parsers and analyzers (Chainsaw v2.18.1 with pinned SigmaHQ rules, YARA-X, Plaso, Volatility 3, Dissect, Zeek, Suricata) | Pull jobs from the ledger queue. No container-socket access. |
| Collection | Velociraptor run headless, one-shot collectors, cloud and SaaS log export | Behind adapters; its console is never shown to the analyst. |
| Agent runtime | Lead investigator and defender sub-agents | Self-hosted, provider-neutral tool loop; durable tasks in the ledger. |
| Model gateway | The only route to any model provider | One adapter per provider, a role-to-model mapping, model allowlist, data minimization, budgets, refusal handling, fallback between providers, audit. |
| Policy and executor | Decide and carry out changes | For M6 the versioned Go policy evaluator decides; the executor alone holds action credentials. |
| Credential broker | Stores and issues credentials as opaque references | OpenBao, with short-lived and scoped credentials where the platform allows. |
| Briefs | Drafts, review, release, export | Deterministic templates plus model drafting; Pandoc and Typst for files. |
| Site | Public documentation on GitHub Pages | Built in a container, published from a branch, no Actions. |

The agent loop is self-hosted rather than run by a model provider because it must work with any provider, run inside the isolated deployment, use brokered credentials, enforce approvals, and keep working in a degraded or disconnected state.

**Model providers.** Agents and tools are written against one internal interface: messages, tool calls described in JSON Schema, structured results, usage and a normalized stop or refusal reason. Each provider gets an adapter that uses that provider's own official SDK or API; Claude is never called through a compatibility shim. Provider-specific features such as prompt caching live inside the adapter. Each agent role (lead, analysis, bulk extraction) maps to a provider and model in configuration, with an optional fallback to a second provider. A self-hosted model behind the OpenAI-compatible adapter gives an air-gapped option. A model is listed as qualified for a role only after it passes the M5 evaluation set; any other model runs marked as unqualified (DG-24).

## Deployment profiles

| Profile | Started by | Contains | For |
|---|---|---|---|
| Kit | `fartex up` | Portal, API, ledger, filesystem evidence store, DuckDB, workers, Velociraptor, agent runtime, gateway, policy, executor, broker | One laptop or server. The default, and the one that must meet DG-1. |
| Team | `fartex up --profile team` | Kit plus S3-compatible evidence store, OpenSearch, single sign-on | Several analysts on one server or a small cluster. |
| Cluster | `fartex up --k8s` | Team plus ClickHouse, autoscaled workers, high-availability ledger | Large incidents, on-prem or cloud Kubernetes. |

Every profile also installs from an offline bundle (DG-4). Heavy engines are never in the default path.

## Test lab

- All builds and tests run in containers. The Cluster profile is tested on kind (Kubernetes in containers).
- The owner's test lab is a Windows domain lab: domain controllers, member servers and clients, all Windows. It has no Linux, macOS or Kubernetes targets. Linux is tested on disposable hosts created for this project, and Kubernetes on a kind cluster.
- There is no macOS machine. See "Open decisions".
- The lab must be isolated from any real network before a live run, or ARTEX must be provably confined to lab addresses. Spike S1 produces that design, and the owner approves it. No live run starts before that.

## Milestones

Each milestone ends with an exit test. From M1 on, the exit test includes a live ARTEX run in the lab.

| # | Milestone | Delivers | Design goals | Requirements |
|---|---|---|---|---|
| M0 | Foundations | Decision records from the research spikes; lab runbook; licence register; repository skeleton with container builds; launcher with preflight and `up` that opens an empty portal; site skeleton published | DG-1 to DG-3 | 16, 17, 19, 20, 22, 24 |
| M1 | Thin slice, end to end | One Windows lab host: collect triage through headless Velociraptor, parse with Chainsaw v2.18.1 using pinned SigmaHQ rules, store evidence with custody, write findings to the ledger, show them on the case screen and as a first live graph. A minimal read-only lead investigator narrates what it sees. See the [M1 detection decision](decisions/M1-decisions.md) and [version pins](decisions/M1c-chainsaw-contract.md#versions-and-pins). | DG-5, DG-9, DG-10, DG-13, DG-17 | 2, 6, 7, 11, 12, 19 |
| M2 | Collection and credentials | Collectors for Windows, Linux and macOS; Active Directory and cloud or SaaS log export; credential broker; connection types (WinRM, SSH, API, Kubernetes); guided collection in the portal; scoped "extend reach" requests | DG-11, DG-12, DG-14 | 6, 8, 9, 10 |
| M3 | Analysis and the event lake | Worker fleet and job queue; Parquet and DuckDB; normalization to OCSF; Sigma and YARA detection; search and timeline views; inert rendering of hostile text; backpressure | DG-13, DG-14, DG-16, DG-18 | 6, 7 |
| M4 | Graph and portal depth | Assertion model with observed, inferred and possible; entity resolution; stable live layout; replay; "needs you now" queue; command palette; handoff view; table equivalent of the graph | DG-6 to DG-8, DG-15, DG-17, DG-19, DG-23 | 11, 12 |
| M5 | Agent army and model isolation | Model gateway with provider adapters (Claude first, then an OpenAI-compatible adapter that also covers self-hosted models); role-to-model mapping; provider qualification suite; lead investigator with spawned sub-agents and limits on fan-out, tokens and scope; typed read-only tools over M1 to M4; IR playbooks as data; injection defenses; refusal and outage handling; agent roster view | DG-7, DG-11, DG-22, DG-24 | 2, 3, 4, 5, 9, 26 |
| M6 | Containment | Policy rules; executor; approval panel; first action catalogue (host isolation, account disable, session revocation, process stop); verification of effect; rollback; autonomy tiers | DG-10, DG-12 | 6 |
| M7 | Communication | Executive briefing, scheduled update briefs, and executive, medium and extreme outbriefs from one reviewed record; claim-to-evidence review; release approval; export; notification-deadline tracker | DG-20, DG-21 | 13, 14, 15 |
| M8 | Deploy anywhere and scale | Offline bundle; Team and Cluster profiles; Helm chart; Podman support; Windows and macOS hosts; signed releases with SBOM; export and verified teardown of the temporary environment; measured time-to-ready | DG-1 to DG-4 | 7, 10, 20 |
| M9 | Qualification and release | Scored live ARTEX exercises; hostile-input suite; failure drills; complete site; release 1.0 | All | 19, 22 |

**Exit tests.**

- [ ] **M0:** On this machine, `fartex up` opens the portal within the DG-1 times, measured. Each preflight failure in Review Focus 4 prints its fix. The site is reachable.
- [ ] **M1:** ARTEX runs against one lab host. The resulting activity appears as evidence-linked findings and graph nodes on the case screen without opening the Velociraptor console.
- [ ] **M2:** Evidence is collected from each Windows version in the lab, from the directory, from a Linux test host and from a kind cluster, using brokered credentials that never appear in logs, the portal or model context.
- [ ] **M3:** A full lab run is parsed, searchable and on the timeline. Review Focus 1 (portal), 5 and 6 pass.
- [ ] **M4:** An analyst who did not watch the run traces the attack path from the graph alone and states the case status in two minutes.
- [ ] **M5:** The lead investigator and its sub-agents reconstruct a live ARTEX run in read-only mode. Review Focus 1 (model), 3 and 7 pass. No secret reaches the model. The same run is then repeated with a second provider through the same gateway, changing configuration only.
- [ ] **M6:** During a live run, an approved action contains ARTEX on a lab host, and the portal shows the verified effect. Review Focus 2 passes. No action runs outside policy.
- [ ] **M7:** All five communication products are produced from the M6 run. No unsupported claim; the three outbriefs agree.
- [ ] **M8:** A fresh machine installs from the offline bundle. The Cluster profile ingests a multi-terabyte synthetic case without losing data. Teardown leaves a verified evidence export and nothing else.
- [ ] **M9:** Three scored live exercises meet the thresholds the owner sets in M0. The site walks a newcomer from download to first finding.

## Research spikes

Research happens where it is needed, before the milestone that depends on it. Each spike ends in a short decision record under `docs/decisions/`.

| Spike | Question | Needed by |
|---|---|---|
| S1 | Lab runbook (kept private): how a test incident is started, scoped to lab addresses and stopped in ARTEX; how the lab is isolated from any real network; how isolation is verified before each run | M0 |
| S2 | Does the Velociraptor API cover headless collection, results and quarantine at the pinned version? | M1 |
| S3 | Model access. For Claude: CVP terms and credential rules, model choice per agent role, data-retention route, workload identity, rate limits, Go SDK surface. For other providers: tool-call and structured-output differences, data-retention terms, and whether each provider's terms allow a subscription plan, rather than API access, to back a product like this | M0, M5 |
| S4 | Licence register for every pinned component, including the container runtime end users will need | M0 |
| S5 | Secret store on a single machine: OpenBao or an embedded store, and how it unlocks without hand configuration | M2 |
| S6 | Graph renderer under load: Sigma.js against Cytoscape.js with a growing 5,000-node case | M4 |
| S7 | Site: static generator and hosting. GitHub Pages on a private repository needs a paid plan; otherwise the repository must be public | M0 |
| S8 | Containment mechanics per platform, verified in the lab: what isolates, what survives, how it is undone | M6 |
| S9 | Brief accuracy: an evaluation set for omissions and unsupported claims | M7 |
| S10 | Sizing: measured ingest rate, storage growth and latency for each profile | M8 |
| S11 | Provider layer: write thin adapters, or reuse an open-source model gateway. Weigh licence, supply-chain record, tool-call fidelity, and whether our gateway controls survive | M5 |

Default model roles for the Claude provider, to be confirmed in S3 and measured in M5: `claude-opus-5-5` for the lead investigator, `claude-sonnet-5-5` for analysis sub-agents, `claude-haiku-5-5` for bulk extraction. All are configuration, and each role can map to any provider and model. The gateway handles a refusal by trying the role's fallback provider, if one is set, and otherwise handing the task to the analyst.

## How the work is done

- **Planning.** At the start of a milestone the orchestrator writes `docs/plans/M<n>-<name>.md`: files, interfaces, tests and steps, with each task tied to its design goals.
- **Coding.** Use `codex-delegate`. The owner’s 2026-12-16 exception permits Claude agents only for the independent security review and the M3 rendering-safety browser test.
- **Known blocker.** As of 2026-12-13, Codex CLI 0.177.3 reads and edits files and runs commands in this repo. Its workspace-write sandbox cannot reach Docker on Windows. By owner decision, Docker tasks run with the sandbox off for that run.
- **Review.** A fresh agent reviews each task against the plan. The gateway, broker, executor and policy code get an independent security review.
- **Tests.** Tests are written first and run in containers, by an agent, on this machine.
- **Commits.** One body of work per commit, pushed once per milestone.
- **Site.** Documentation for a milestone ships with the milestone. The site always describes what actually works.
- **Cost.** The caps are USD 10 for role qualification, USD 20 for the M5 exit including repeats, USD 5 each for live exercises A, B and C, and USD 50 total per candidate. They authorize no spending. Each exercise needs a dated quote for expected and maximum spend followed by the owner’s go-ahead.

## Lab testing rules

**Owner hold, 2026-12-16.** Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked. This includes M6 live trials and M9 live exercises. The rules below apply after the hold is lifted.

- ARTEX targets the test lab only, following the private lab runbook.
- No run starts until the S1 isolation design is in place and the owner has approved it.
- Isolation is verified before every run. If it cannot be verified, the run does not start.
- The owner approves the first live run and any change to the lab's network or to how ARTEX is configured.
- Nothing else on the build machine or its network is touched, including other labs and other projects.
- ARTEX is not modified to add capability. It is a test stimulus, nothing more.
- fartex containment actions during tests touch lab assets only.

## Open decisions and the defaults used

[Owner record, 2026-12-16](decisions/2026-12-16-owner-decisions.md). All other choices remain provisional, awaiting owner.

| Decision | Status or provisional default |
|---|---|
| How much of the graph shows at first | The live graph follows the active attack path; one key shows the whole case graph |
| Servers on Windows and macOS | Containers in the platform's Linux VM; collectors are native |
| Brief release | A named person approves every release; routine internal updates may be set to auto-release |
| Site hosting | GitHub Pages from the public repository |
| The project's own licence | Apache-2.0 |
| First evidence sources | What the lab offers: Windows and Active Directory first; Linux, Kubernetes, cloud and SaaS in M2 |
| Lab isolation | 2026-12-16 · Blocked under the [owner hold](#lab-testing-rules). |
| macOS testing | There is no Mac here. macOS collectors are built but marked untested until the owner provides one |
| Providers in release 1.0 | Claude, plus one OpenAI-compatible adapter that covers many hosted and self-hosted models. Others are added on demand |
| Qualification thresholds | 2026-12-16 · Adopted the whole [M0, M5, M7 and M9 table](decisions/thresholds-proposal.md) as starting values. Record reasons for changes and retain original results. |
| Graph renderer | 2026-12-16 · Owner chose [Cytoscape with fartex’s own label layer](decisions/S6-graph-renderer.md). Allow a separate lazy graph chunk (increase over Sigma 3 of about 349 KB raw / 114 KB gzip). Keep the 190,000-byte entry limit. Other 25 M4 Task 0 choices open. |
| Release 1.0 platforms | 2026-12-16 · Owner chose Linux amd64, Linux arm64, Windows 11 with Docker Desktop and macOS with Docker Desktop. Separate install and exit evidence for each. |
| Release signing | 2026-12-16 · Use minisign only for release signatures. A later code task must move `internal/release/trust.go` to minisign. Owner generates and holds the offline Ed25519 pair and supplies only the public key. Private key never enters the repo, logs, model context or any agent. Public key outstanding, trust roots unset, eight M1e installer findings open. |
| Database restore | 2026-12-16 · A newer release must restore and upgrade an older backup in one step. This is not yet implemented. Owner requires cancellation of every restored pending or approved request. Analyst must request and approve again with a fresh preview. Implementation separate. |
| Agent exception | 2026-12-16 · Owner permits Claude agents only for independent security review and the M3 rendering-safety browser test. All other work stays on Codex. |
| Containment | 2026-12-16 · [M6 rules](decisions/M6-containment-rules-proposal.md) B1–B5, D1–D6 and V1–V4 adopted. Build may start. A1–A4 may enter qualification, initially disabled. A3 stays fixture-only until Entra is qualified. Each live trial needs separate owner approval. |
| Custody keys | 2026-12-16 · [Option A](decisions/custody-service-split-proposal.md), separate custody-signer container with its own login and key over a local socket. |
| UI review | 2026-12-16 · Owner found the private status page screenshots of briefs, reports and agent roster fine. Screenshot review only. No milestone exit. |
| Licence register | 2026-12-16 · Owner accepted the seven pending [S4 entries](decisions/S4-licence-register.md). |
| Scratch cleanup | 2026-12-16 · Owner authorized only the specified eight scratch folders and two private temporary copies. |

## Requirement coverage

The milestone table lists the requirements each milestone delivers. The rest are met as follows.

- Requirement 1 (purpose) is the sum of M1 to M9, proven by the M9 exercises.
- Requirement 18 (research before code) is met by the two reports.
- Requirement 21 (design goals) is met by tying every milestone to design-goal IDs.
- Requirement 23 (Docker Desktop on the owner's machine) is how every build, test and exit test runs.
- Requirement 25 (Codex first, Fable never codes) is met by "How the work is done".
