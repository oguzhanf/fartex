# fartex

fartex is an open-source incident response system for defenders investigating
AI-driven attacks. It brings evidence collection, detection and investigation
into one case. AI agents help analysts review findings. Agents can propose
containment actions only in test fixtures. fartex has no offensive capability
and does not support hack-back.

The project is under construction. All live containment actions are disabled.

## Working a case

Open the case workspace to follow a finding back to its source. Three views
share the same canvas.

![Case workspace with the investigation graph on the central canvas](docs/readme/workspace.png)

Press `1` for Evidence trail. Follow a collection to its evidence, then open
the finding inspector to check the supporting record.

![Finding inspector open beside the evidence trail](docs/readme/finding.png)

Press `2` for Activity. Press `l` to toggle the relationship labels. In a dense
graph, select a link count to expand the longer connections from that record.

![Activity graph with labels describing how records are connected](docs/readme/graph-labels.png)

Press `3` for Hosts to see the case by machine.

![Hosts view grouping case records by machine](docs/readme/hosts.png)

Open Briefs to review draft claims against their citations.

![Briefs view showing draft claims and their supporting citations](docs/readme/briefs.png)

The case workspace follows the browser’s dark colour scheme.

![Case graph in the dark theme](docs/readme/workspace-dark.png)

## Architecture

![fartex components and the paths for evidence, model requests and containment](docs/readme/architecture.svg)

[View the architecture diagram as a PNG](docs/readme/architecture.png)

**Portal.** The browser displays the case graph, tables and inspector.
Selecting a record opens its details alongside the graph.

**API.** The API is the browser's gateway to the case. It checks the session
and case permissions, serves records and streams changes over server-sent events.

**Model gateway.** Investigators use a separate gateway for model requests.
It handles provider credentials, checks model selection and tracks usage.
The provider adapters include Anthropic and an OpenAI-compatible interface.

**Credential broker.** Collection jobs refer to registered targets and
credentials by reference. The broker checks the approved scope and opens the
connection. The investigator does not need the target's password.

**Executor.** The containment path has its own policy checks and queue.
In fixtures, the executor claims a job under a lease and checks the signed
grant before dispatch to an adapter.

**Observer.** An independent observer submits a signed report under its own
identity. The ledger checks the observer's identity and key against those of
the writer and executor. Dispatch alone cannot establish that containment worked.

**Ledger.** PostgreSQL holds the case record, findings, graph assertions,
jobs, decisions and audit history. Analysis workers write event data to
Parquet files for queries with DuckDB.

**Collectors.** The Windows collection path uses headless Velociraptor.
Tests exercise brokered SSH collection against a disposable OpenSSH server.
The default installation supplies no SSH target or route to one.
Detection workers can run Chainsaw
with pinned Sigma rules against collected Windows event logs.

**Custody and backup.** The evidence store keeps the original files.
The ledger records their hashes and custody history. The launcher backs up
the database and evidence. Restore rebuilds the schema from shipped migrations
and loads the saved rows. Restored approvals cannot authorise fresh work.

## Containment safeguards

The [containment tests](docs/plans/M6-containment.md) exercise these controls
with synthetic targets and test keys. No live adapter is qualified.

- An agent can propose an action. One named person must request it or adopt the
  proposal. A different named person must approve it for a single target.
- An Ed25519 signature binds the grant to the reviewed action, target and
  deadline. A change to the target invalidates the preview.
- A global stop blocks new admissions and invalidates old grants. It leaves
  existing effects in place. Two authorised people must rearm the system.
- The observer must supply independent evidence of the effect. An uncertain
  result stays unresolved until it can be reconciled.

## Build and test locally

Use Docker with Linux containers. Run these commands from the root of a clean
checkout. The builder copies the build context, so keep private files and
incident data outside that checkout.

```sh
docker build -f build/api.Dockerfile --target test .
docker build -f build/api.Dockerfile --target portal .
docker build -f build/api.Dockerfile --target runtime -t fartex-api:dev .
```

The first command runs `go vet` and the Go tests. The second tests and builds
the portal. The third packages the API and portal together. These commands
start no services.

Database tests skip without `FARTEX_TEST_DB_URL`. The comments at the top of
[build/api.Dockerfile](build/api.Dockerfile) give the commands for a disposable
PostgreSQL 17 instance and the `dbtest` image. Use a dedicated test database.

## Status

fartex is pre-1.0. Every milestone has some code. **All ten milestone exits
remain open.** All lab work is blocked, including isolation work, network
changes and ARTEX runs. The [test records](docs/plans/) describe fixture
runs, including browser checks and disposable databases.

| Milestone | Code in the repository | Outstanding exit evidence |
| --- | --- | --- |
| M0 | Launcher, preflight and site | Timed startup, preflight fixes and a reachable site |
| M1 | Collection, detection, case graph and read-only investigator | Findings traced to a live ARTEX exercise on one lab host |
| M2 | Broker and guided collection | Collection across the required hosts, directory and cluster |
| M3 | Analysis workers, event search and timeline | A searchable full lab run and all review checks |
| M4 | Graph projections, layout and relationship inspection | An unfamiliar analyst tracing the attack path and briefing the case in two minutes |
| M5 | Agent roles, read tools and roster fixtures | Read-only reconstruction with two live model providers |
| M6 | Policy, grants, executor and observer fixtures | Approved live containment with independently verified effect |
| M7 | Briefs, review and reporting tested on fixtures | Five consistent, evidence-backed products from the M6 exercise |
| M8 | Deployment, scale and teardown fixtures | Fresh offline install, multi-terabyte ingestion and verified export and teardown |
| M9 | Scoring and release checks | Three scored live exercises and a published first-finding walkthrough |

The [implementation plan](docs/implementation-plan.md#milestones) lists the full exit criteria.

## Licence

Apache-2.0. See [LICENSE](LICENSE), [NOTICE](NOTICE) and [third_party/](third_party/).
