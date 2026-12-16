# M0 Foundations Implementation Plan

**Owner record, 2026-12-16.** The owner adopted the full [threshold table](../decisions/thresholds-proposal.md) as starting values. Record each change with its reason and keep the original results. The owner accepted the seven pending [S4 entries](../decisions/S4-licence-register.md). Until the owner says otherwise, no lab isolation work, lab network changes or live ARTEX runs. All lab-dependent work, including live exit tests, is blocked. All agent work stays on Codex except for two tasks. Claude agents may perform only independent security review and the M3 rendering-safety browser test.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One command, `fartex up`, checks the machine, starts the stack and opens an empty portal, inside the DG-1 time limits.

**Architecture:** A Go launcher drives Docker Compose. Compose starts PostgreSQL and one `fartex-api` container, which runs migrations, serves the JSON API and serves the built portal as static files. The documentation site is a separate static build.

**Tech Stack:** Go (latest stable, 1.25 or later; pin the image tag), `pgx/v5`, PostgreSQL 17, React + TypeScript + Vite, Astro Starlight, Docker Compose.

**Spec:** `docs/implementation-plan.md` (milestone M0), `docs/design-goals.md` (DG-1, DG-2, DG-3, DG-10, DG-13, DG-18), `docs/decisions/`.

## Global Constraints

- No toolchain on the host. Every build and test runs in a container. The host has Docker, Compose and Node only; no Go, no Python.
- Go module path: `github.com/oguzhanf/fartex`.
- The launcher uses the Go standard library only. It adds no dependency.
- Every listening port binds to `127.0.0.1` only.
- No hand-edited configuration (DG-2). The launcher generates all secrets and files.
- Secrets are never printed, logged or committed. `.fartex/` is in `.gitignore`.
- Messages to the user are plain words: what is wrong, then how to fix it (DG-3, DG-18).
- Dependencies: only clearly open-source licences (MIT, BSD, Apache-2.0, PostgreSQL, ISC, MPL-2.0). Anything else: stop and report.
- Do not start, stop or change any container, network or volume whose compose project is not `fartex`.
- Default portal port: `7780`.

## Review Focus

1. **Docker is installed but not running.** Preflight says so and how to start it. Nothing is started. (Task 3)
2. **Port 7780 is taken.** Preflight names the port and offers `--port`. (Task 3)
3. **Low disk space** (under 20 GB free at the state directory). Preflight reports free and needed space. (Task 3)
4. **`up` fails halfway** (image missing, database never healthy). The launcher runs `down`, leaves no containers, and prints the failing service and its last log lines. (Task 3)
5. **`up` is run twice.** The second run reuses the same secrets and state and reports "already running". (Task 3)
6. **The database is slow to start.** The API retries for 60 seconds and does not exit on the first failed connection. (Task 1)

## File structure

```
go.mod, go.sum
cmd/fartex-api/main.go            API entry point
cmd/fartex/main.go                launcher entry point
internal/api/                     HTTP server, handlers, static file serving
internal/ledger/                  database connection, migrations
internal/ledger/migrations/*.sql  embedded SQL migrations
internal/launcher/                preflight, compose driver, state, commands
internal/version/version.go       version string set at build time
web/portal/                       React portal (Vite)
site/                             Astro Starlight documentation site
deploy/compose/kit.yaml           Kit profile
build/api.Dockerfile              stages: test, portal, build, runtime
build/launcher.Dockerfile         stages: test, build, export
build/site.Dockerfile             stages: build, export
.gitignore, .dockerignore
```

---

### Task 1: API service and ledger bootstrap

**Files:**
- Create: `go.mod`, `cmd/fartex-api/main.go`, `internal/api/server.go`, `internal/api/server_test.go`, `internal/ledger/ledger.go`, `internal/ledger/migrate.go`, `internal/ledger/migrate_test.go`, `internal/ledger/migrations/0001_init.sql`, `internal/version/version.go`, `build/api.Dockerfile`, `.gitignore`, `.dockerignore`

**Interfaces (produces):**
- Environment: `FARTEX_DB_URL` (required), `FARTEX_LISTEN` (default `0.0.0.0:7780` inside the container), `FARTEX_PORTAL_DIR` (default `/app/portal`).
- `GET /healthz` → `200 {"status":"ok"}` when the process is up.
- `GET /readyz` → `200 {"status":"ready"}` when the database answers and migrations are applied; otherwise `503 {"status":"starting","reason":"<plain words>"}`.
- `GET /api/v1/status` → `200 {"version":string,"profile":"kit","database":"ok"|"down","schema_version":int,"model":"not configured","started_at":RFC3339}`.
- Any other path serves files from `FARTEX_PORTAL_DIR`, falling back to `index.html`. `/api/` paths that do not exist return `404` JSON, never the portal.
- `ledger.Migrate(ctx, pool) (applied int, err error)`: applies embedded `migrations/NNNN_*.sql` in order, each in a transaction, recorded in table `schema_migrations(version int primary key, applied_at timestamptz)`.
- `0001_init.sql` creates `ledger_meta(key text primary key, value text not null)` and inserts `('created_at', now())`.
- `build/api.Dockerfile`: stage `test` runs `go vet ./... && go test ./...`; stage `portal` builds `web/portal` (Task 2); stage `runtime` is a minimal non-root image with the binary at `/app/fartex-api` and the portal at `/app/portal`.

- [ ] **Step 1: Write failing tests**
  - `TestHealthz`: `GET /healthz` returns 200 and `{"status":"ok"}`.
  - `TestReadyzStartingWhenDatabaseDown`: with a ledger that reports down, `/readyz` returns 503 with a non-empty `reason`.
  - `TestStatusShape`: `/api/v1/status` returns every field above; `model` is `"not configured"`.
  - `TestUnknownAPIPathIs404JSON`: `GET /api/v1/nope` returns 404 with `Content-Type: application/json`.
  - `TestPortalFallback`: with a temp portal dir holding `index.html`, `GET /cases/1` returns that file.
  - `TestMigrationOrder` (pure): the embedded migration list sorts by numeric prefix and rejects duplicates and gaps.
  - The server takes the ledger as an interface (`Ping(ctx) error`, `SchemaVersion(ctx) (int, error)`) so handler tests need no database.
- [ ] **Step 2: Implement.** On start, retry the database connection every 2 seconds for up to 60 seconds, then migrate, then report ready. `/healthz` answers from the start.
- [ ] **Step 3: Verify.** `docker build -f build/api.Dockerfile --target test .` exits 0. (Run by the test agent; it also runs `go mod tidy` in a container to create `go.sum`.)

### Task 2: Portal shell

**Files:**
- Create: `web/portal/package.json`, `web/portal/vite.config.ts`, `web/portal/tsconfig.json`, `web/portal/index.html`, `web/portal/src/main.tsx`, `web/portal/src/App.tsx`, `web/portal/src/status.ts`, `web/portal/src/status.test.ts`, `web/portal/src/app.css`

**Interfaces:** consumes `GET /api/v1/status` (Task 1). Produces a static build in `web/portal/dist`.

**Design rules (DG-10, DG-13, DG-16, DG-18, DG-19):**
- One screen: a top bar with the product name, the version and a system-state indicator; a main area that says "No cases yet" and what will appear here.
- The state indicator shows "Ready", "Starting" or "Cannot reach the server", each in words as well as colour. It polls `/api/v1/status` every 5 seconds and never shows stale data as current: after a failed poll it shows the time of the last good answer.
- A line states the model state honestly: "AI model: not configured".
- System font stack, no web fonts, no UI framework, no animation. Dark and light by `prefers-color-scheme`. Text contrast meets WCAG 2.2 AA.
- Total JavaScript under 200 kB before compression.

- [ ] **Step 1: Write failing tests** (Vitest) for `status.ts`: `describeState(result)` maps a good response to `"Ready"`, `database: "down"` to `"Starting"`, and a failed fetch to `"Cannot reach the server"` with the last good time kept.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Verify.** `docker build -f build/api.Dockerfile --target portal .` exits 0 and runs the Vitest suite.

### Task 3: Launcher

**Files:**
- Create: `cmd/fartex/main.go`, `internal/launcher/preflight.go`, `internal/launcher/preflight_test.go`, `internal/launcher/compose.go`, `internal/launcher/compose_test.go`, `internal/launcher/state.go`, `internal/launcher/state_test.go`, `internal/launcher/up.go`, `internal/launcher/up_test.go`, `build/launcher.Dockerfile`, `deploy/compose/kit.yaml`

**Interfaces:**
- Commands: `fartex preflight`, `fartex up [--port N] [--no-open]`, `fartex down`, `fartex status`, `fartex doctor`, `fartex version`. Exit code 0 on success, 1 on failure, 2 on wrong usage.
- State directory: `.fartex/` beside the working directory by default, or `FARTEX_HOME`. It holds `state.json` (port, created time, image tags), `secrets.env` (generated database password; file mode owner-only where the OS allows) and the rendered compose environment.
- Compose project name: `fartex`. Compose file: `deploy/compose/kit.yaml`, embedded in the binary and written to the state directory.
- `kit.yaml` services: `ledger` (`postgres:17`, named volume `fartex-ledger`, healthcheck `pg_isready`, no published port) and `api` (image `fartex-api:${FARTEX_VERSION}`, depends on healthy `ledger`, publishes `127.0.0.1:${FARTEX_PORT}:7780`, healthcheck on `/readyz`).
- External commands go through one interface, `Runner.Run(ctx, name string, args ...string) (stdout, stderr string, exitCode int, err error)`, so tests use a fake.
- `Check` result: `{ID, OK bool, Problem string, Fix string}`. Checks: `runtime-installed`, `runtime-running`, `compose-available`, `port-free`, `disk-space` (20 GB), `memory` (8 GB given to the container engine), `internet` (warning only, never a failure).

**Behaviour:**
- `up` runs preflight first. Any failed check stops it before anything is started and prints each problem with its fix.
- `up` then writes state, runs `compose up -d`, waits for `/readyz` for up to 180 seconds while printing one progress line per service, prints the URL and the elapsed time, and opens the browser unless `--no-open`.
- If `up` fails after starting, it prints the failing service and its last 20 log lines, runs `compose down` (keeping volumes), and exits 1.
- A second `up` reuses `state.json` and `secrets.env` and, when already healthy, prints "already running" with the URL.
- `down` stops the stack and keeps data. `status` prints one line per service. `doctor` runs preflight plus `status` and prints versions.

- [ ] **Step 1: Write failing tests** with the fake runner:
  - `TestPreflightRuntimeNotRunning`: `docker info` exits 1 → check `runtime-running` fails; `Fix` mentions starting Docker Desktop (Windows, macOS) or the service (Linux).
  - `TestPreflightPortTaken`: a listener on the port → `port-free` fails; `Fix` names `--port`.
  - `TestPreflightLowDisk`: 5 GB free → `disk-space` fails and the message states both numbers.
  - `TestInternetIsWarningOnly`: no internet → preflight still passes.
  - `TestUpStopsBeforeStartWhenPreflightFails`: the fake runner records no `compose up` call.
  - `TestUpRollsBackOnFailure`: `compose up` exits 1 → `compose down` is called and the exit code is 1.
  - `TestSecondUpReusesSecrets`: two `up` runs leave `secrets.env` byte-identical.
  - `TestSecretsNeverPrinted`: captured output of `up` and `doctor` does not contain the generated password.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Verify.** `docker build -f build/launcher.Dockerfile --target test .` exits 0. `docker build -f build/launcher.Dockerfile --target export --output dist .` writes `dist/fartex-windows-amd64.exe`, `dist/fartex-linux-amd64`, `dist/fartex-linux-arm64`, `dist/fartex-darwin-arm64`, `dist/fartex-darwin-amd64`.

### Task 4: Documentation site skeleton

**Files:**
- Create: `site/package.json`, `site/astro.config.mjs`, `site/src/content/docs/index.mdx`, `site/src/content/docs/quick-start.md`, `site/src/content/docs/how-it-works.md`, `site/src/content/docs/status.md`, `build/site.Dockerfile`

**Rules:**
- Astro Starlight. Base path `/fartex/`. No analytics, no external fonts or scripts.
- Pages: Home (what fartex is, who it is for, in under 150 words), Quick start (the real M0 steps and nothing else), How it works (the components table from the master plan, in plain words), Status (what works today: M0 only; what is planned).
- The site states only what works. Planned features are labelled "planned".
- No secret, no real address, no personal name anywhere in the site.

- [ ] **Step 1: Implement.**
- [ ] **Step 2: Verify.** `docker build -f build/site.Dockerfile --target export --output site-dist .` exits 0 and `site-dist/index.html` exists. `site-dist/` is in `.gitignore`. Publishing waits for the owner's decision.

### Task 5: Exit test

- [ ] **Step 1:** Build the images and the launcher. Run `dist/fartex-windows-amd64.exe up --no-open` on this machine. Record the warm time (images present). Expected: at most 2 minutes, `/api/v1/status` returns `database: "ok"`.
- [ ] **Step 2:** Run `up` again. Expected: "already running".
- [ ] **Step 3:** Run `preflight --port <a port already in use>`. Expected: the port check fails with its fix.
- [ ] **Step 4:** Run `down`, then confirm no `fartex` containers remain and the volume is kept.
- [ ] **Step 5:** Record what could not be tested here: the true cold time (needs published images, M8), Docker-not-running and low-disk on a real machine (covered by unit tests only).

**As-built, 2026-12-16 — provisional, awaiting owner.** The [warm kit fixture](../../scripts/test/m1-kit.sh) reached portal HTML, readiness and database status `ok` in **16 seconds**. It used a private Docker engine with remapped resource names and ports, no host port publications, PostgreSQL 17.12 on a named volume with SCRAM, and idle stand-ins for collector bootstrap, collector, Velociraptor and detect. Occupied-port preflight and startup refused with a fix before setup. Repeat startup kept the same containers. Shutdown and restart preserved the database marker and port. The checks caught 1/1 port-check mutation and both runtime faults (missing marker and unavailable database).

The [startup tests](../../cmd/fartex-api/startup_db_test.go) checked the API and ledger-init policy of a two-second retry interval and a 60-second limit. A failed connection followed by a real PostgreSQL ping, a shortened timeout and cancellation all passed. The tests caught 2/2 mutations.

Five Go 1.26.12 development launcher cross-builds produced nonempty files with verified build metadata. The local site build produced its index. All 1,070 portal tests and the portal build passed. Native launcher execution, Dockerfile exports, a browser opening the full kit and cold startup remain unverified.

The extended fixture reached the same warm checks in **17 seconds** with schema 39, following the earlier 16-second run. It then exercised the M1a case and evidence lifecycle over HTTP across a kit restart. Neither timing includes browser rendering or the subsequent evidence checks.
