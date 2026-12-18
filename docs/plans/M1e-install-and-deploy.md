# M1e: install and deploy

**Goal:** A person with a clean Windows, Linux or macOS machine installs and starts fartex with one step, without building anything and without knowing Docker. When something cannot work, the installer says why, fixes what it safely can, offers another way, and leaves the machine as it found it if the install fails.

**Architecture:** Three layers. (1) Published artefacts: launcher binaries and container images, built reproducibly, with checksums and signatures, plus an offline bundle. (2) A small bootstrap per platform (`install.ps1`, `install.sh`) that only downloads, verifies and starts the launcher. (3) The launcher itself, which does all real work: `fartex install` (guided), `doctor`, `update`, `backup`, `restore`, `uninstall`. Logic lives in the launcher (Go, tested), not in shell scripts.

**Tech stack:** Go launcher (stdlib and `aead.dev/minisign`), PowerShell 5.1+ and POSIX `sh` bootstraps, GitHub Releases and GitHub Container Registry for distribution, offline Ed25519 release signatures.

## Owner decisions, 2026-12-16

Release 1.0 requires **Linux amd64**, **Linux arm64**, **Windows 11 with Docker Desktop** and **macOS with Docker Desktop**. Each needs its own installation and exit evidence.

Use minisign only for release signatures. The owner generates and holds the Ed25519 key pair offline and supplies only the public key. The private key must never enter the repository, logs, model context or any agent. On 2026-12-16 the public key and Go verifier were still pending. See the 2026-12-17 as-built record below. All eight M1e unsigned bootstrap findings remain open.

A newer release must restore and upgrade an older backup in one step. This is not yet implemented. After a database restore, cancel every restored pending or approved request. The analyst must request and approve again with a fresh preview. Implementation and verification remain separate work.

**Spec:** `docs/owner-requirements.md` (27, 17), `docs/design-goals.md` (DG-1, DG-2, DG-3, DG-20), `docs/decisions/M1-decisions.md` (4).

## Global Constraints

- **One step.** Windows: one PowerShell line or a downloaded installer. Linux and macOS: one shell line or a downloaded script. No build tools, no Git, no Go, no Node on the user's machine.
- **Verify before run.** The bootstrap verifies the launcher's SHA-256 against a signed checksum file before running it. The launcher verifies every image by digest (digests are compiled into the launcher release) before starting it. A failed check stops the install with a plain message. Nothing is ever piped to a shell without verification, and the documented one-liner downloads to a file, verifies, then runs.
- **Preflight before any change.** Nothing is installed or changed until the checks have run and the person has seen the plan: what will be installed, where, how much disk, which ports.
- **Every step is undoable.** The installer keeps a journal of what it did. A failed install rolls back exactly those steps. `uninstall` removes exactly what fartex created, and asks separately before removing case data (default: keep).
- **Never touch what is not ours.** Only resources labelled as fartex's are stopped, changed or removed. An existing engine, other containers, other compose projects, firewall rules and proxies are never changed without an explicit yes for that one change.
- **No administrator rights unless needed.** The default install is per-user. A step that needs elevation says why and can be declined, with the alternative shown.
- **Plain words.** Every failure has: what happened, why it matters, what fartex will do or what the person can do, and where the log is. No stack traces on screen.
- **Works without internet** from an offline bundle (incident responders often have no internet on the affected network).
- **No telemetry.** The installer contacts only the release host and the image registry, and says so.
- Secrets are generated locally, never printed, never sent anywhere.

## Review Focus

1. No container engine, or one that is installed but not running, too old, or not usable by this user.
2. Windows without WSL2 or virtualisation, or where the person cannot get administrator rights.
3. A proxy, a TLS-inspecting firewall, no internet, or a registry rate limit during image download.
4. Port 7780 in use; less disk or memory than needed; a previous half-finished install.
5. Interrupted install (power loss, Ctrl+C, closed window) at every step: the next run resumes or rolls back cleanly.
6. Update from an older version with data: migrated in place, with an automatic backup first and a working rollback if the new version does not become healthy.
7. A tampered download (wrong checksum, wrong signature, wrong image digest): refused.

## Deployment alternatives (chosen by `fartex install`, in this order)

| Situation | Path offered |
|---|---|
| A supported engine is present and running (Docker Engine, Docker Desktop, Podman, Rancher Desktop, Colima) | Use it. Nothing else is installed. |
| No engine; Linux | Offer to install Podman from the distribution's own packages (shows the exact command; needs sudo), or print the steps to do it by hand. |
| No engine; Windows | Offer Podman with WSL2 (enables WSL2 if absent; needs one restart and administrator rights). If WSL2 or virtualisation is not possible: offer the remote path below. |
| No engine; macOS | Offer Podman or Colima through Homebrew if present; otherwise the Podman installer package. |
| This machine cannot run containers at all | **Remote path:** install only the launcher here and deploy to a Linux host over SSH (`fartex install --host user@server`), with the portal reached through an SSH tunnel the launcher manages. |
| No internet | **Offline path:** `fartex install --bundle fartex-bundle-<version>.tar` loads images from the bundle. |
| A team or cluster deployment | Pointer to the Team and Cluster profiles (later milestones). Not offered as working until it is. |

Docker Desktop is never installed by fartex (its licence is paid for larger organisations); it is used if already present.

## Task 1: release artefacts (DG-1, DG-20)

- `build/release.Dockerfile` and `scripts/release/` build, from a clean checkout of a tag: five launcher binaries with the image digests compiled in; all service images, multi-arch (amd64, arm64); `SHA256SUMS`; an SBOM per image; the offline bundle per architecture; third-party licence bundle and source offers.
- Images go to `ghcr.io/oguzhanf/fartex-<service>` and are referenced only by digest.
- Builds run locally in containers, not in GitHub Actions. Publishing is a separate, explicit command.
- Use the owner’s offline Ed25519 release signature. Verify with the independently authenticated public key.
- Test: a release built twice from the same tag gives the same launcher checksums (or the differences are listed and justified).

## Task 2: bootstraps (DG-1, DG-2)

- `scripts/install.ps1` (Windows PowerShell 5.1 and PowerShell 7) and `scripts/install.sh` (POSIX sh; Linux and macOS). Each: detects OS and architecture; downloads the launcher and `SHA256SUMS` (+ signature) for the chosen version (default: latest release) over TLS to a temporary folder; verifies; installs the launcher per-user (`%LOCALAPPDATA%\Programs\fartex`, `~/.local/bin`) and adds it to the user PATH only with consent; then runs `fartex install`. Flags: `-Version`, `-Bundle`, `-NoRun`, `-Proxy`. Honour `HTTPS_PROXY`. Re-running is safe.
- The scripts contain no deployment logic. They are short enough to read in a minute, and the site shows them in full.
- Tests: `shellcheck` and PSScriptAnalyzer clean; run in clean containers (Linux distributions: Debian, Ubuntu, Fedora, Alpine) and in Windows containers or a Windows VM for PowerShell 5.1; tampered checksum refused; proxy honoured; no internet gives the offline instructions.

## Task 3: `fartex install` and `doctor` (DG-1, DG-2, DG-3)

- `fartex doctor`: all preflight checks as a readable report with a fix for each failed line, `--json` for tools, and `--fix` to apply the safe fixes one by one with consent. Checks: engine present, running, version, usable by this user, compose support; virtualisation and WSL2 state on Windows; memory, disk, CPU architecture; ports; proxy and registry reachability; clock skew; leftovers of an earlier install; file permissions of the state folder.
- `fartex install`: runs doctor, shows the plan, picks the path from the table above, pulls and verifies images with progress and resume, writes the journal, starts the stack, waits for health, prints the sign-in step. `--yes` for unattended installs with a recorded answers file; `--dry-run` prints the plan only.
- Journal and rollback: every step (`create folder`, `write secret`, `pull image`, `create volume`, `start service`, `add PATH entry`) is recorded before it runs and marked after; rollback walks it backwards. Tested by injecting a failure after each step.
- Podman support (rootless), including the differences that matter (socket, compose provider, volume ownership, `host.containers.internal`). This closes decision 4 of the M1 decisions, moved up from M2.

## Task 4: `update`, `backup`, `restore`, `uninstall` (DG-3, DG-20)

- `fartex backup` writes one file: a consistent database dump, the evidence store, and the configuration without secrets by default (`--with-secrets` encrypts them with a passphrase). `fartex restore` verifies and restores into an empty or same-version install.
- `fartex update`: checks the new release's signature, takes a backup, pulls and verifies images, stops, migrates, starts, waits for health; on failure restores the previous images and the backup and says so. Never automatic; `fartex doctor` mentions when a newer version exists only if asked to check (`--check-update`), so there is no silent network call.
- `fartex uninstall`: removes containers, networks, images and the launcher; keeps case data unless `--remove-data` is confirmed by typing the deployment name.

## Task 5: remote and offline paths (DG-1)

- `fartex install --host user@server [--identity file]`: preflight over SSH, copy or pull images on the remote host, start the stack there bound to the remote loopback, and `fartex connect` opens a managed SSH tunnel to the portal. Host keys are verified (first use shows the fingerprint and asks).
- `fartex bundle create|verify` and `install --bundle`.

## Task 6: packages, site and exit test

- Convenience packages built from the same artefacts: a `winget` manifest, a Homebrew formula, `.deb` and `.rpm` (each only installs the launcher). An MSI is built only if code signing is decided (Open decisions).
- The site's Quick start becomes: one step per platform, what the installer will do, how to verify the download by hand, the offline and remote paths, how to update, back up and remove. Until a release exists, this text stays in `docs/drafts/quick-start.md` and is not part of the site build; the site shows only that fartex is being built.
- **Exit test** — On each of the four release targets above, record a clean one-step install reaching sign-in, each Review Focus case, interruption and resume or rollback, update preserving data, uninstall retaining only the data folder and a disconnected offline install. Keep the distribution and engine regression results separate.

## Open decisions (owner)

| Decision | Default taken until told otherwise |
|---|---|
| Publishing release binaries and images publicly on GitHub (Releases and the container registry) under a pre-release version | Build everything locally; publish nothing until the owner says yes. |
| Release trust provisioning | The owner supplies the public key for independent authentication. The signing scheme and custody are settled. No production root is configured. |
| Windows code signing (removes the SmartScreen warning; a certificate costs money each year) | Not bought. The site explains the warning and how to verify the checksum. |
| macOS notarisation (needs a paid Apple developer account) | Not bought. Same explanation. |

## As built (M1e)

Written after the work, from what ran. "Verified" means it ran and passed on the machine and in the lane named. Nothing here was run on macOS. Nothing here was run on a clean Windows 11 machine.

### M1e exit rerun after M2, M3 and M4, 2026-12-15

Base HEAD was `76ecaa67252737a5067c874ef8a63cb972c425af`. The run used a Git archive and matching index in a disposable Docker engine with 2 CPUs and 2 GiB of memory. The final results include the following uncommitted fixes.

- The formatting gate identified `custody_recovery.go` and `fakeengine_test.go`. Only whitespace changed. The race run's `TestRunnableScriptsHaveExecutableIndexMode` identified four scripts with mode 100644. The M2 and M3 exit scripts, M2 canaries and M3 positive script now have mode 100755.
- The launcher build failed on missing imports. Its Dockerfile now copies auth, evidence, reach and safetext. ShellCheck SC2034 flagged the bundle helper's output nameref. The helper now checks that it returned four arguments.
- Debian and Ubuntu Docker failed the automatic rollback assertion. The 0.3.0 fixture helper hard-coded five services, so the launcher lacked the connectors digest and rejected the update as a development build. The helper now reads every image digest from the release manifest, including the three analysis images. All 17 focused Debian Docker update checks passed after rebuilding the fixture. The restore and migration checks needed no code or schema change.

The controller built fresh 0.1.0 and 0.2.0 releases and an unhealthy 0.3.0 fixture. After the fixture correction, `bash scripts/test/m1e-exit.sh --jobs 1 --reuse-release --out /out` reran all eight lanes in sequence. Formatting, vet, whole-module tests, race tests, Windows and Darwin cross-vet, ShellCheck and checksum verification passed. The independent 0.1.0 rebuild matched all 415 checksum lines. Both Debian lanes passed healthy resume and clean rollback at all 23 journal interruption points.

| Lane | Passed | Failed | Not run in lane | Open finding |
|---|---:|---:|---:|---|
| Debian Docker | 138 | 0 | 2 | Missing SHA256SUMS.minisig |
| Ubuntu Docker | 133 | 0 | 2 | Missing SHA256SUMS.minisig |
| Fedora Docker | 133 | 0 | 2 | Missing SHA256SUMS.minisig |
| Alpine Docker | 133 | 0 | 2 | Missing SHA256SUMS.minisig |
| Fedora Podman | 154 | 0 | 1 | Missing SHA256SUMS.minisig |
| Debian Podman | 157 | 0 | 2 | Missing SHA256SUMS.minisig |
| Alpine Podman | 152 | 0 | 2 | Missing SHA256SUMS.minisig |
| Ubuntu Podman | 152 | 0 | 2 | Missing SHA256SUMS.minisig |

In every lane, `install.sh` refused the unsigned release with exit 3. Closing each finding requires signing the release checksums with the offline key, supplying the matching signature and verifying bootstrap in that lane. Docker skipped the Podman Compose and rootless cases. Podman skipped the stopped-daemon case. Only Fedora Podman had the additional `podman-compose` provider.

The five controller exclusions were macOS, clean Windows 11 with WSL2 and PowerShell, arm64 images and offline bundle, release signing, and native Docker Desktop, Rancher Desktop or Colima. The controller exited 1.

```text
M1e exit test: 14 passed, 0 failed, 8 open findings, 5 not run
VERDICT: NOT PASS. Everything that ran passed, but 8 finding(s) are open and 5 item(s) could not run (all listed above).
```

After the lanes, Go 1.26.12 ran both suites with `-p 1 -count=1` against disposable PostgreSQL 17.12 with UTF-8 and SCRAM. Default recorded 2,523 passed, 0 failed and 26 skipped. The `fartex_fake` suite recorded 2,537 passed, 0 failed and 26 skipped. Both ran and passed the executable-mode test against the snapshot index. Each recorded one more pass and one fewer skip than the supplied baseline.

### Final-tree verification, 2026-12-13

| Check | Result |
|---|---|
| Go formatting | Passed across `cmd` and `internal` with Go 1.26.12. |
| Go vet | Passed on the whole module for Linux, Windows and Darwin. |
| Portal, Node 22.16.0 | TypeScript and Vite build passed. Vitest passed 976 tests across 69 files. Initial JavaScript 189,061 of 190,000 bytes, graph chunk 224,230 of 260,000 bytes. Size check and npm audit passed, with 0 reported vulnerabilities. |
| ShellCheck | Passed at warning severity on the bootstrap, release and exit scripts and the M1e lane scripts listed by the exit runner. |
| PSScriptAnalyzer 1.22.0 | Installer bootstrap and its tests reported 0 findings. The repository's recursive lint command reported 10 informational `PSAvoidUsingPositionalParameters` findings in `scripts/test/image-licenses.ps1`, outside the installer changes. |
| Windows state ownership | Targeted native Windows ACL test passed. The dev state ACL was read to identify the owner repair command. |
| Windows process cancellation | The native Job Object test killed the pipe-holding child at the two-second deadline. |
| Public page | Working file and HEAD blob matched byte for byte. |
| Initial PostgreSQL-backed tests | The first runs stopped in a new test with an uninitialised fake evidence map. Before that failure, 1,290 tests and subtests passed in the untagged run, 1,304 with `fartex_fake`, and 976 in the race run. The fake setup and two follow-up test assertions were corrected before rerunning all three suites. |
| Podman configuration and recovery | Targeted Go tests passed for the merged mount configuration delivered to Compose, a backup containing the saved overlay, and restoration of the original overlay, data and version after an unhealthy update. |
| Untagged PostgreSQL rerun | One concurrent run failed `TestMigrateCommandMigratesAsOwnerAndSetsTheRolePasswords` after 312 seconds with three suites on the same test cluster. The test passed in 0.31 seconds on a separate PostgreSQL 17 instance. A staged source copy then triggered the repository-wide test-hook scanner. The copy was moved under its existing `dist` exclusion. |
| Tagged whole module | `fartex_fake` with PostgreSQL 17 passed 1,575 tests and subtests, with 0 failed and 11 skipped. |
| Untagged whole module | PostgreSQL 17 passed 1,561 tests and subtests, with 0 failed and 11 skipped. |
| Go race detector | The final isolated PostgreSQL 17 run passed 1,247 tests and subtests with 0 failed and 0 skipped. A prior snapshot run sharing a database with the tagged suite hit PostgreSQL's `tuple concurrently updated` while applying migration 0008. |
| Lane release inputs | Built 0.1.0, 0.2.0, and the deliberately unhealthy 0.3.0 in an isolated Docker daemon with the final launcher source. The host daemon's test objects used the `fxix` prefix. |
| First lane attempt | Stopped four Docker lanes after startup failures. The Debian daemon reported `cannot enter cgroupv2 "/sys/fs/cgroup/docker" with domain controllers -- it is in an invalid state`. The outer disposable daemon had entered a threaded cgroup. The retry moved the outer daemon into a child cgroup and enabled the available controllers within its private cgroup namespace before starting it. The new namespace reported `domain` and delegated the memory and I/O controllers. |
| Real-engine image pin check | Alpine Docker 29.10.2 reported the verified OCI manifest digest as the image ID. Install accepted the exact pin during pull and refused it during startup, which was comparing only against the config digest. The new regression reproduced the refusal and passed after startup accepted either exact release pin. Both digests are persisted for subsequent starts and update rollback. The launcher rebuild reuses the existing image and bundle bytes. |
| Real-engine Podman health probe | The initial Debian and Alpine Podman attempts created containers that stayed in `starting`. Inspection showed the launcher had passed `com.docker.compose.project=fartex` as a bare filter. The probe uses `label=com.docker.compose.project=fartex` and the install-ID filter. The fake engine regression failed with the bare filter and passed after restoration. |
| Lane fixture corrections | The 1 GB tmpfs now uses `mode=0700`, so it reaches the disk-space check under the new state permissions policy. The wrong-architecture case uses the 0.3.0 test launcher without a compiled bundle checksum and requires the specific arm64 refusal after checking the supplied sum. The 0.1.0 released launcher still exercises compiled-checksum precedence. `scripts/test/m1e-exit.sh` was left untouched. |
| Podman update cleanup assertion | A standalone online install followed by failed and successful updates removed the old image. Replaying the preceding offline and restore cases exposed `docker.io/library/fartex-api:0.1.0` before installation, and the install journal recorded `localExisted=true`. Fartex correctly kept that pre-existing tag. The lane's reset and residue checks now match the Docker Hub-qualified alias alongside the short and localhost names. The corrected replay started without the old tag and removed it after the successful update. |
| Final launcher startup and isolation | Debian and Alpine Docker and Podman started with the rebuilt launchers. All four passed the socket and dual-stack peer checks. Both Podman lanes reached seven healthy services without an external health-check loop and passed the live Compose merged tmpfs and secret-mount assertions. |
| Offline and backup checks as lanes run | Debian and Alpine completed offline bundle installs on both engines, with seven healthy services on each. All four passed the live backup and restore round trip. The Debian and Alpine Podman environments reported that the test nft shim was active. |

#### Mutation checks

| Fix | Deliberate break | Result |
|---|---|---|
| P1 | Use the old process-only wait so the Compose grandchild can hold the pipe open. | The test failed at 7.50 seconds with a six-second install-and-rollback bound. Restoring the process-tree runner passed. |
| P2 | Omit the pinned Compose provider from the engine environment. | The hostile-environment test failed because the invocation did not receive the verified provider. Restoring the assignment passed. |
| P3 | Treat exit status 0 as sufficient for the engine memory probe. | The test selected the stopped Docker engine and failed. Restoring the positive-memory check passed. |
| P4 | Accept a successful TCP connect in the peer check. | A real non-loopback listener returning HTTP 403 was accepted by the mutation, which failed the test. Restoring the check rejected the IPv4 and IPv6 exposures and accepted the loopback-only baseline. |

#### Real-engine lane results

| Lane | Online | Offline | Remote SSH | Totals |
|---|---|---|---|---|
| Alpine Docker | Passed | Passed | Passed | 119 passed, 0 failed, 2 skipped, 1 finding |
| Ubuntu Docker | Passed | Passed | Passed | 119 passed, 0 failed, 2 skipped, 1 finding |
| Ubuntu Podman | Passed | Passed | Passed | 137 passed, 1 failed, 2 skipped, 1 finding. Rootless checks passed. The old-image assertion used the earlier reset rule. |
| Fedora Docker | Passed | Passed | Partial | 118 passed, 1 failed, 2 skipped, 1 finding. Install over SSH and the tunnel passed. The immediate status snapshot did not report seven healthy services. |
| Fedora Podman | Passed | Passed | Partial | 139 passed, 1 failed, 1 skipped, 1 finding. Compose provider override, image cleanup and rootless checks passed. Install over SSH and the tunnel passed, with the same status failure. |
| Alpine Podman | Passed | Passed | Passed | 137 passed, 1 failed, 2 skipped, 1 finding. Rootless checks passed. The old API image remained after a successful update. |
| Debian Docker | Passed | Passed | Passed | 122 passed, 0 failed, 2 skipped, 1 finding. Reached all 21 journal interruption points in both the resume and rollback runs. |
| Debian Podman | Passed | Passed | Passed | 140 passed, 1 failed, 2 skipped, 1 finding. Rootless checks passed and both journal runs covered all 21 interruption points. The old-image assertion used the earlier reset rule. |

Fedora's local shell resolved both engines through `/usr/sbin`, which links to `/usr/bin`. The launcher now resolves symlinks on the executable returned by PATH lookup before storing or comparing the path. It compares saved paths as strings and executes the executable discovered through PATH. The regression accepts a symlink to the original binary and refuses a different executable. The exit run uses fresh releases and this verification snapshot.
| Previous image-import scratch | Both requested directories were listed and contained only image tarballs, manifests, and digest-named blobs. The tool refused removal of both with `CreateProcess { message: "Rejected(\"approval request failed\")" }`. |

The dev directory's inherited write grants include `NT AUTHORITY\Authenticated Users`, a local sandbox group and three SIDs that no longer resolve. The owner can remove inheritance and grant full control to their own account only, in PowerShell. Verification did not run the command. `<owner SID>` is the SID that `whoami /user` prints.

```powershell
icacls.exe '<state folder>' /inheritance:r /grant:r '*<owner SID>:(OI)(CI)F'
```

#### Files changed in this verification pass

- `internal/launcher/` — `backup.go`, `bundlecmd.go`, `compose.go`, `doctor.go`, `engine.go`, `engine_selection_test.go`, `fakeengine_test.go`, `fakestream_test.go`, `install.go`, `install_options.go`, `install_rollback.go`, `journal.go`, `model.go`, `platform_unix.go`, `platform_windows.go`, `podman_health.go`, `podman_test.go`, `preflight.go`, `process_tree.go`, `process_tree_test.go`, `process_tree_unix.go`, `process_tree_windows.go`, `remote.go`, `remote_test.go`, `restore.go`, `state.go`, `state_permissions.go`, `state_permissions_unix_test.go`, `state_permissions_windows_test.go`, `stream.go`, `uninstall.go`, `up.go`, `up_test.go`, `update.go`.
- `scripts/test/m1e/` — `lane-cases.sh`, `lane.Dockerfile`, `lane-entry.sh`, `lane-lib.sh`, `nft-shim.sh`, `run-lane.sh`.
- `docs/` — `drafts/quick-start.md`, `plans/M1d-model-gateway-and-investigator.md`, `plans/M1e-install-and-deploy.md`.

### What exists

| Area | Files |
|---|---|
| Launcher commands | `internal/launcher/` (`install`, `doctor`, `update`, `backup`, `restore`, `uninstall`, `bundle`, `connect`, remote install), `cmd/fartex/`. Standard library only. No new dependency. |
| Release artefacts | `scripts/release/build.sh` (reproducible container build), `scripts/release/sign.sh` (minisign hook, makes no key), `build/launcher.Dockerfile` (digests compiled in), `internal/release/` (bundle and OCI archive code) |
| Packages | `scripts/release/packages.sh` and `README-packages.md` (`.deb`, `.rpm`, winget, Homebrew). The Quick start text is a draft in `docs/drafts/quick-start.md`; the public site stays the one page "fartex is being built" until a release exists |
| Tests | Go unit tests with a fake engine; `scripts/test/m1e/` (real engines in privileged containers); `scripts/test/m1e-exit.sh` (the exit test) |

### What works (verified)

- **Release build.** `scripts/release/build.sh` builds five launchers, five amd64 images, the offline bundle, `SHA256SUMS` (52 lines), `release.json`, an SBOM per launcher and per image binary (`go version -m`), and the licence bundle, all in containers. Built twice from the same tree, `SHA256SUMS` is identical. Digests are compiled into every launcher.
- **Install** on a real engine: preflight, plan, pull by digest with retry and backoff, journal, start, wait for health, sign-in link, real sign-in through the API. A second run is a no-op. Per-step undo.
- **Interruption.** `kill -9` of the installer after every one of the 21 journal records, in the Debian 13 / Docker 26 lane: rerunning `install` finishes healthy at every point; `install --rollback` leaves the machine clean at every point except the last (killed after `complete`, where rollback correctly says there is nothing to roll back).
- **Failures, each leaving the machine clean:** registry unreachable, pull cut part-way (retry succeeds; permanent cut rolls back), port 7780 taken (explicit port refuses; alternative port works), disk too small (real 1 GB tmpfs), engine stopped, corrupted bundle, wrong `--sha256`, bundle for another architecture.
- **Update, backup, restore, uninstall.** Update 0.1.0 to 0.2.0 keeps data, takes a pre-update backup, removes the old images, and is a no-op the second time; an older launcher refuses to go back; an update whose new api never becomes healthy is rolled back automatically (state, data, old images, failed image removed). Backup and restore round-trip database and evidence; a damaged backup is refused before anything changes; secrets are never in the backup unless `--with-secrets`, and then only encrypted. Uninstall keeps the data and says exactly what remains; `--remove-data` needs the name and leaves nothing.
- **Offline bundle**, with the network unplugged, on Docker 26 and Docker 29; `bundle create|pack|verify`; the bootstrap hands over with `--bundle`.
- **Remote install** over SSH: `--yes` without `--host-key-fingerprint` never trusts an unknown key; a wrong fingerprint is refused; the key is pinned in the launcher's own `known_hosts`; `fartex connect` opens a managed tunnel; a changed host key is refused.
- **Doctor** (text, `--json`, `--fix`, `--check-update`) on every lane and, read-only, on this Windows host with a temporary `FARTEX_HOME` (it found the live dev stack on port 7780 and said so; nothing was changed).
- **Packages.** `.deb` (amd64, arm64) and `.rpm` (x86_64, aarch64) build byte for byte the same twice. The amd64 `.deb` and x86_64 `.rpm` install, run, verify and remove cleanly in containers. `winget validate --manifest` accepts the manifests on this host. `ruby -c` accepts the formula.
- **Lints.** `go vet` (also `GOOS=windows` and `GOOS=darwin`), gofmt, `go test ./...` for the whole module, the database tests of the whole module against a throwaway PostgreSQL 17 (all passed; the only skips are the real-Chainsaw tests), `go test -race` on the launcher packages, `govulncheck` (no vulnerabilities), shellcheck (warning level) on the bootstrap and on the release and test scripts, PSScriptAnalyzer 1.22 on `install.ps1` and its tests (no warnings).

### Found by the real-engine tests and fixed

| Finding | Fix |
|---|---|
| `detect` could start before `api` and create the read-only evidence volume as root, then crash once | `kit.yaml`: `detect` waits for `api` to start |
| Restore lost the grants of the service accounts (`pg_dump --no-privileges`), so the api never reached its schema | Dump and restore keep privileges |
| `docker cp` into the read-only api container is refused, so evidence could not be backed up or restored | A throwaway tool container (no network, all capabilities dropped, read-only root) moves the evidence |
| Docker 26 prints `0` and exits 0 for `info --format` when the engine is down, so a stopped engine looked like "0.0 GB of memory" | The engine counts as running only when it prints a number above zero |
| ghcr.io answers 405 to the registry probe, which was read as "unreachable" | Any answer below 500 means reachable |
| Docker 26 cannot `docker load` the OCI archives that buildx writes | Bundle members get a `manifest.json` as well; digests are still checked |
| Docker before 29 cannot find a loaded image by digest, so the pinned database image was not found after an offline install | A bundle install names third-party images by tag, the kit file loses the digest pins for that install (`localImages` in `state.json`), and the image ID must be one the bundle names |
| Podman on Debian has no unqualified-search registries, so `postgres:17.12@sha256:...` could not be pulled | Podman is given `docker.io/library/...` |
| `uninstall` left the images of an updated version and counted images twice | It reads the saved state and the update journal and counts each image once |
| Top-level `fartex` usage listed only the old commands | Updated |
| Every Podman refused the tmpfs options `uid` and `gid` of the scratch folders, so install stopped | Podman overlay with the `U` option (see the owner table) |
| Fedora: podman-compose 1.6.0 was called "too old" and appends tmpfs lists ("duplicate mount destination") | Refused in plain words with the exact Compose v2 command (`dnf install -y docker-compose`); lane case proves Podman uses docker-compose when both exist |
| Fedora: a read-only root plus a secret file under `/run/secrets` failed in crun (`mounts.conf` mounts a folder there) | tmpfs at `/run/secrets` in the overlay |
| Podman health checks never ran without systemd, so services stayed "starting" | The launcher runs the services' configured health checks while Compose starts and while it waits for readiness. Engine subprocesses run in dedicated Unix process groups or Windows Job Objects, with bounded output draining on failure or cancellation. |
| Plain commands could select a different engine, and a stopped Docker could report zero memory with a success code | `install --engine docker\|podman` selects explicitly. Automatic selection requires a positive memory probe. Both install and plain `up` save the engine name and absolute PATH-resolved executable path. Later commands check those records before invoking an engine. Podman gets the resolved Docker Compose executable in its environment for each invocation. |
| Podman 5.4: `network ls --format` gives labels as a string, so the resource check failed on a rerun after a kill | Podman is asked by name and label filter, never by a label template |
| Podman keeps the name a digest pull gives an image, so an update left the five old images on disk | The update removes those names too (unit test) |

### Earlier lane versions and verification limits

The table below records earlier lane versions. The 2026-12-13 results are in the final-tree verification and exit tables. The harness checks engine port mappings and listening sockets and attempts raw TCP connections from a separate network namespace to non-loopback IPv4 and IPv6 addresses. A successful TCP handshake fails the check even when the application would reject the HTTP request. Same-address controls establish that the peer can reach the lane. For kernels without `nft_fib`, the disposable Podman lane image can install a test-only shim that removes netavark's `fib daddr type local` predicate. Such a run leaves native rule installation, the native predicate's behavior, and forwarding of traffic to other routed destinations unverified. The socket and peer results describe the altered rules in that test image. The launcher runs its own startup health checks in the lanes. "Online" pulls from a local registry holding byte-identical release images. "Offline" cuts network access. "Remote" connects over SSH within the lane.

| Platform | Engine (Compose) | Online | Offline bundle | Remote (SSH) |
|---|---|---|---|---|
| Debian 13 | Docker 26.1.5 (2.26.1) | verified, with the kill matrix | verified | verified |
| Ubuntu 24.04 | Docker 29.1.3 (2.40.3) | verified | verified | verified |
| Fedora 45 | Docker 29.10.1 (5.8.1) | verified | verified | verified |
| Alpine 3.25 | Docker 29.10.2 (5.8.1) | verified | verified | verified |
| Debian 13 | Podman 5.4.2 (2.26.1), root | verified, with the kill matrix | verified | verified |
| Debian 13 | Podman 5.4.2, rootless (user `fxuser`, fuse-overlayfs, cgroupfs, pasta) | verified (21 checks: install, isolation, limits, ports, no route out, uninstall) | not run | not run |
| Ubuntu 24.04 | Podman 4.9.3 (2.40.3), root | verified | verified | verified |
| Alpine 3.25 | Podman 6.2.1 (5.8.1), root | verified | verified | verified |
| Fedora 45 | Podman 6.2.1 (docker-compose 5.8.1; podman-compose 1.6.0 is refused with the exact fix) | verified | verified | verified |
| Fedora 45 | Podman 6.2.1, rootless | installs and passes the isolation checks, except the "route out" control probe, which could not reach 1.1.1.1:443 from the nested rootless network (so no-route-out is proved rootful on every lane and rootless on Debian only) | not run | not run |
| Windows 11 | Docker Desktop 29.10.1 | `doctor` and `install --dry-run` ran read-only against a temporary `FARTEX_HOME`; the install itself did not run | not verified | not verified |
| Windows 11 | Podman with WSL2 | not verified | not verified | not verified |
| macOS | any | not verified (launchers cross-compile and `go vet` clean; nothing ran) | not verified | not verified |
| any, arm64 | any | not verified (no arm64 images were built, no emulation here) | not built | not verified |

Still unverified are rootless Docker, Podman rootless deployments beyond the disposable Linux lanes, a remote install to a different physical host, pulls of Fartex's own published images, and the PowerShell 5.1 bootstrap on a clean Windows machine.

The standalone Debian Docker and Debian Podman runs each reached all 21 install journal records in both the resume and rollback cases. Update interruption at every journal record was checked with the fake engine.

### Exit test result, 2026-12-13

`scripts/test/m1e-exit.sh` completed from start to finish in the isolated `fxix` daemon, with fresh releases, the reproducibility check and all eight lanes. The unmodified script exited 1 with **13 passed, 1 failed, 8 open findings, and 5 not run**. The milestone verdict is **NOT PASS**.

It passed Go formatting, vet, the whole-module tests without a database, the launcher, release and command race tests, Windows and Darwin cross-vet, and ShellCheck. The 0.1.0 release verified and a second build reproduced all 52 lines of `SHA256SUMS`. The five unrun items were macOS, a clean Windows 11 install, arm64 images and bundle, the release signature, and native Docker Desktop, Rancher Desktop or Colima.

The unsigned-release bootstrap reports a finding in each lane because `scripts/install.sh` requires `SHA256SUMS.minisig`. The separate hand-over test uses a placeholder file and verifies the download, checksum and launcher invocation.

The Alpine Podman pull-cut case recovered and reported healthy services, but its assertion requires Fartex to print `attempt 2`. The fixed-time cut can miss a pull or be recovered inside the engine CLI before it returns to Fartex. This exit run records the failed assertion. The earlier Alpine Podman lane did observe the launcher-level retry. A deterministic regression would hold the forwarder closed until the first engine pull has returned a failure and then release it for the next launcher attempt.

The corrected image cleanup assertion passed in the Alpine, Ubuntu and Fedora Podman exit lanes. Both Fedora engines passed the SSH health check with the canonical executable path.

Debian Docker and Debian Podman passed all 21 interruption points again in the exit run, with healthy resume and clean rollback under the corrected image residue check.

| Exit lane | Passed | Failed | Skipped | Findings |
|---|---:|---:|---:|---:|
| Alpine Docker | 119 | 0 | 2 | 1 |
| Alpine Podman | 137 | 1 | 2 | 1 |
| Debian Docker | 122 | 0 | 2 | 1 |
| Debian Podman | 141 | 0 | 2 | 1 |
| Ubuntu Docker | 119 | 0 | 2 | 1 |
| Ubuntu Podman | 138 | 0 | 2 | 1 |
| Fedora Docker | 119 | 0 | 2 | 1 |
| Fedora Podman | 140 | 0 | 1 | 1 |

All eight exit lanes completed online install, offline bundle install and SSH with a healthy remote status and a working tunnel. Debian, Ubuntu, Fedora and Alpine passed the rootless Podman checks in the disposable lanes. These results apply to the tested kernels and runtime configurations. Runs with the nft shim leave native netavark rule installation and routing predicates unverified.

The host cleanup removed the isolated `fxix-exit-engine` daemon, the `fxix` PostgreSQL and test containers, all six `fxix` image tags, the `fxix-verification` network, and the `fxix-pgdata`, `fxix-engine-data`, `fxix-gocache` and `fxix-buildcache` volumes. The final inventory had zero `fxix` containers, images, volumes and networks. All seven dev containers were running: `fartex-agents-1`, `fartex-api-1`, `fartex-collector-1`, `fartex-detect-1`, `fartex-gateway-1`, `fartex-ledger-1`, and `fartex-velociraptor-1`.

The prior `.fx15-go-import` and `.fx15-postgres-import` directories and this run's `.fxix-m1e` directory remain. Filesystem cleanup returned `CreateProcess { message: "Rejected(\"approval request failed\")" }`.

### Alpine pull-cut follow-up, 2026-12-13

The six-second outage in `pull_cut` could end before the engine returned a failure to Fartex. The historical Alpine Podman exit run completed the install with no second launcher attempt recorded. A separate Alpine Podman 6.2.1 probe logged an internal retry with the registry forwarder closed and completed within the same `podman pull` process after the forwarder reopened. The historical log captures launcher output only, so it cannot confirm whether that run's timer hit an active transfer. [Podman pull documentation](https://docs.podman.io/en/v6.2.1/markdown/podman-pull.1.html)

The lane's test proxy now forwards the start of a real collector blob response, closes the connection with the advertised body incomplete, and blocks subsequent registry requests. The recovery case reopens access after Fartex reports a transient failure of the first collector pull. It requires the collector's second launcher attempt, a successful install, and seven healthy services. The permanent cut uses the same fault and requires install failure and clean rollback. Both Alpine engines passed these four checks with their ordinary pull behavior.

Each Alpine lane ran all 16 cases assigned to it by `m1e-exit.sh` in the isolated `fxiy` daemon, using the previous exit run's 0.1.0, 0.2.0, and deliberately unhealthy 0.3.0 fixtures. The 0.1.0 and 0.2.0 checksums verified. Each lane reported the existing unsigned-bootstrap finding for the missing `SHA256SUMS.minisig`. The Alpine Podman lane used the test nft shim.

| Lane | Passed | Failed | Skipped | Findings |
|---|---:|---:|---:|---:|
| Alpine Docker 29.10.2 | 119 | 0 | 2 | 1 |
| Alpine Podman 6.2.1 | 138 | 0 | 2 | 1 |

Formatting passed with Go 1.26.12, and launcher vet and tests passed both untagged and with `fartex_fake`. Each test run passed 311 tests and subtests with zero failures. ShellCheck passed at warning severity on `lane-cases.sh`, `lane-deps.sh`, and `run-lane.sh`.

This follow-up did not rerun the other six engine lanes, the Debian kill matrix, release builds or reproducibility, whole-module or race tests, or cross-platform vet. The previously unavailable macOS, clean Windows 11, arm64 images and bundle, release signature, and native desktop-engine checks were not run. The eight-lane exit verdict above is the historical result.

Host cleanup verified zero `fxiy` containers, images, networks, and volumes and seven healthy `fartex-*` containers. Both `.fx15-go-import` and `.fx15-postgres-import` remain after the deletion command was refused with `CreateProcess { message: "Rejected(\"approval request failed\")" }`.

### Decisions and facts for the owner

| Item | State |
|---|---|
| Signing key (`minisign`) | At the time of this run the release was unsigned. Bootstrap failed, Fedora 45 refused unsigned RPMs by default and update relied on compiled digests and the bundle checksum. See the 2026-12-17 release authentication record for the verifier changes. |
| Podman | **Supported, Podman 4.9 or newer (root and rootless).** `kit.yaml` is unchanged and Docker is unchanged. A Podman overlay, `deploy/compose/podman.yaml`, is added only when the engine is Podman. It replaces the tmpfs owner options `uid=65532,gid=65532` (Podman refuses them) with Podman's `U` option: same owner (65532:65532) and same mode (0700 for the scratch folders, key copies 0400). The one remaining difference: Docker names the owner in the mount, Podman takes it from the container user (both are 65532 for these services; the lanes check it). Fedora and RHEL mount a host folder at `/run/secrets` in every container, which fails with a read-only root, so the overlay also adds a 64 KiB tmpfs (0555, noexec, nosuid, nodev) at `/run/secrets` for services that have secrets. Read-only root, dropped capabilities, no-new-privileges, internal networks and the 127.0.0.1-only publish are unchanged and were proved on Podman. podman-compose is not supported (it appends tmpfs lists and fails with "duplicate mount destination"); `doctor` and `install` say so and print the Compose v2 install command. Decision for the owner: none open. |
| arm64 | Launchers for arm64 are built; arm64 images and the arm64 bundle are not. `detect` needs an arm64 Chainsaw. |
| Failure log location | A failed install removes the state folder, so its log is written to the operating system's temporary folder (`fartex-install-failed-<time>.log`, no secret). This is the one place outside the state folder that an install writes to. |
| Publishing | Nothing was published. Releases were built with a local registry name; real releases use `ghcr.io/oguzhanf`. |
| Windows signing, macOS notarisation | Not bought (unchanged). |
| Docker Desktop | Never installed by Fartex (unchanged). It is on this host and `doctor` found it. |
| Third-party image pins | A bundle install on Docker before 29 drops the digest pins of the database and Velociraptor images from `kit.yaml` and relies on the bundle checksum and the image ID instead (see the table above). |

## Amendments after the installer security review

| Finding | Change and remaining scope |
|---|---|
| H1 | Engine records accept Docker and Podman and compare the saved executable path against a fresh PATH lookup before use. Podman receives only the resolved and verified Docker Compose provider. Journal paths must stay inside the state folder before and after symlink resolution. Image cleanup uses the kit and install or update records. The default home is the current user's `.fartex` directory, with `FARTEX_HOME` supported. This checkout's `C:\fartex\.fartex` has inherited grants to other ordinary principals. `doctor` identifies the grants and prints the owner command. `doctor --fix` verifies a protected creation record that binds an install ID to a directory Fartex created. |
| H2 | A compiled-in bundle sum takes precedence over a supplied sum. Unknown bundles require an explicit checksum and a trust warning. Remote install selects the sum for the remote architecture before sending the bundle. Own member digests must match the release, and third-party member metadata must match its archive. Where the engine exposes the kit's digest reference after load, it must resolve to the same image. Older engines can lack that reference and use the checked bundle checksum, matching kit member reference and archive config digest. |
| H3 | SSH refuses changed identification and existing keys, including hashed entries resolved by `ssh-keygen -F`. The installer serialises first-use writes and disables automatic host-key updates. The lane now retries install with the replacement key's fingerprint and checks that the pinned key is unchanged. |
| H4 | Uninstall uses named state files and image creation records. It retains preexisting tags, backups by default, and foreign files even when data removal is confirmed. It reports what remains. Older journal entries without sufficient image ownership information can leave images for manual review. |
| H5 | Update rollback writes a durable restore marker before undoing any records. Recovery finishes the previous restore before starting another update. Other stateful commands refuse while recovery is pending. The fake-engine test interrupts every rollback record and verifies recovery of the old data. |
| H6 | Backups authenticate their manifest and part hashes with an installation key or a passphrase-derived HMAC. Legacy or otherwise unauthenticated input needs `--allow-unauthenticated` and typed confirmation. Restore checks the PostgreSQL archive contents before dropping the database. Approved unauthenticated archives use a restricted database login. Evidence is checked for regular, bounded files with clean relative paths and safe metadata before extraction. The regular-file rule also applies to older evidence archives, which may contain directory entries. The PostgreSQL allowlist permits the Fartex migration functions. Live Debian and Alpine Docker and Podman lanes passed the database and evidence round trip. |
| M1 | The launcher uses the release registry grammar, quotes dynamic remote arguments and validates the home, launcher and port from the saved connection record before using them. |
| M2 | New state records an install ID and Compose applies it to services, networks and volumes. Destructive operations compare the project's resources against that ID. An older running project can establish its origin through the original Compose working-directory label. Fartex records that origin before a legacy stop. A label-free project with no verifiable origin is refused. The existing dev stack was not exercised. |
| M3 | The launcher checks archive tag declarations before load and checks changes to the engine's image names afterward. It reverts unexpected tags and refuses the archive. A digest-only load can receive the required local tag after verification. |
| M4 | Release service starts check image IDs against the exact released config or manifest digest. A pinned manifest names the corresponding config by digest. State carries both pins across launcher versions. Older dev state without release digests retains the local build and image-presence checks. |
| M5 | The evidence helper uses the local ledger image on an offline bundle installation. The regression test covers the local reference without an engine pull. |
| M6 | A new Windows state folder receives an owner-only inheritable DACL. State permission checks inspect the owner and ACL, and refuse write access for other ordinary principals. Windows administrators and SYSTEM retain their OS privileges. |
| M7 | An external remote launcher needs signed release sums or an explicit checksum. A supplied checksum prompts a trust warning. The project key remains a placeholder, so the current external-launcher path uses `--sha256`, or `--remote-launcher-sha256` when a bundle also needs a checksum. |
| L1–L2 | Failure logs use an exclusive randomly named file. Failure output and its log redact installation passwords and the model credential. |
| L3–L4 | Secret extraction checks local paths and refuses overwrites. Version comparison follows SemVer prerelease precedence and ignores build metadata. |
| L5–L7 | The two unused flags were removed. Journal reads run under the installation lock. Oversized or corrupt complete records fail, and a torn final write is discarded before resuming. |
| L8–L9 | Update output validates release versions and sanitises host text. The wrong-digest test requires one exact message. An untagged build has a test for the absent kill hook. |

The unsigned-release bootstrap finding remains open. The kit security settings are unchanged.

The pinned Go 1.26.12 container passed formatting, vet for Linux, Windows and macOS, and the package tests with and without the race detector. Each run passed 327 tests and subtests. The native Windows ACL test and ShellCheck also passed. All 13 High and Medium mutations caused the intended regression test to fail, and the fixes were restored before the final checks.

### Exit test rerun on the M2 tree, 2026-12-14

The first attempt on the original Git modes failed to start any of the eight lanes. The lane Dockerfile used `lane-entry.sh` as an executable entrypoint, and the Linux source archive preserved its nonexecutable Git mode `100644`. The Dockerfile now invokes the script through `/bin/sh`. Twenty audited runnable scripts were staged with mode `100755`. The sourced `lane-lib.sh` was outside that set. `TestRunnableScriptsHaveExecutableIndexMode` flagged all 20 paths before the change and passed with the corrected index. It skipped as designed when run from the archive without a Git index.

The full exit test used base commit `0b45a71b354ff815d34143edd65f3b9799dc6b64` with staged mode fixes. The resulting source tree was `8a496cd073af24e4433000b6e533181e81637f14`. A temporary Git index combined the base with the audited script modes and the lane and release file mode fixes. The archive kept the base commit's timestamp and excluded `site/`, `.private/` and `.fartex/`. The content of `scripts/test/m1e-exit.sh` stayed unchanged. The script completed in the isolated `fxix` engine and exited with status 1.

```text
M1e exit test: 6 passed, 8 failed, 8 open findings, 5 not run
VERDICT: FAIL
```

Go formatting, vet and whole-module tests without a test database passed, along with the launcher, release and command race tests, Windows and Darwin cross-vet, and ShellCheck. The script built fresh 0.1.0 and 0.2.0 releases and the deliberately unhealthy 0.3.0 rollback fixture. The 0.1.0 checksums verified and all 54 lines of `SHA256SUMS` reproduced. The earlier reproducibility check repeated builds from a single source snapshot, and inspection of its OCI output showed that license files inherited mode `0664`, leaving equality across checkouts unverified. A 0.1.0 build with source data presented as mode `0777` by a Windows bind mount matched all 54 checksums from the Linux source with data mode `0664`. Artifact checks verified OCI service executables at `0755`, OCI licenses and bundle file entries at `0644`, and Linux and Darwin launchers and both architectures of the Debian and RPM package payloads at `0755`.

The full exit script produced these lane results.

| Lane | Passed | Failed | Skipped | Findings |
|---|---:|---:|---:|---:|
| Debian Docker | 25 | 17 | 2 | 1 |
| Ubuntu Docker | 23 | 16 | 2 | 1 |
| Fedora Docker | 25 | 14 | 2 | 1 |
| Alpine Docker | 25 | 14 | 2 | 1 |
| Fedora Podman | 26 | 17 | 1 | 1 |
| Debian Podman | 40 | 20 | 2 | 1 |
| Alpine Podman | 25 | 16 | 2 | 1 |
| Ubuntu Podman | 38 | 19 | 2 | 1 |

The first private daemon bypassed Docker-in-Docker's cgroup delegation. Diagnostics showed threaded cgroups and missing `memory.max`, which prevented nested services from starting with their configured limits. The lane retry corrected the private runner's cgroup domain and memory delegation and reused the fresh release fixtures. All eight lanes started successfully. Both Debian lanes passed all 21 journal interruption points, with healthy resume and clean rollback. Alpine Podman passed all four pull-cut checks, including the second launcher attempt and healthy recovery.

| Lane after cgroup correction | Passed | Failed | Skipped | Findings |
|---|---:|---:|---:|---:|
| Debian Docker | 105 | 10 | 2 | 1 |
| Ubuntu Docker | 93 | 12 | 2 | 1 |
| Fedora Docker | 105 | 7 | 2 | 1 |
| Alpine Docker | 105 | 7 | 2 | 1 |
| Fedora Podman | 126 | 7 | 1 | 1 |
| Debian Podman | 125 | 9 | 2 | 1 |
| Alpine Podman | 124 | 7 | 2 | 1 |
| Ubuntu Podman | 113 | 11 | 2 | 1 |

The cgroup-corrected lanes exposed an M2 backup compatibility regression. The restore validator rejected 23 functions and eight views introduced by migrations 0015–0017, blocking restore and automatic rollback. `TestM2BackupDumpObjects` reproduced rejection of five valid entries before the fix, then passed with the exact function signatures and views allowed for the expected schema and owner. The launcher suite passed, including the existing security rejection tests. In a separate check, the updated validator rejected zero of the 444 entries in the `pg_restore --list` output for a schema-only dump from a live database.

The focused rerun used source tree `b58e7ea8bbdfd36875aaea28c0177b93e64642e0`. It copied the same release fixtures, rebuilt only their launchers, and reran `backup_restore` and `update` in each affected lane. The full exit script and full lane suites were not rerun after this product fix.

| Lane for backup, restore and update | Passed | Failed | Skipped | Findings |
|---|---:|---:|---:|---:|
| Debian Docker | 26 | 0 | 0 | 0 |
| Ubuntu Docker | 26 | 0 | 0 | 0 |
| Fedora Docker | 26 | 0 | 0 | 0 |
| Alpine Docker | 26 | 0 | 0 | 0 |
| Fedora Podman | 26 | 0 | 0 | 0 |
| Debian Podman | 26 | 0 | 0 | 0 |
| Alpine Podman | 26 | 0 | 0 | 0 |
| Ubuntu Podman | 26 | 0 | 0 | 0 |

Fourteen checks in the cgroup-corrected lane run failed for causes outside the M2 restore change. Debian and Ubuntu Docker each failed three pull-cut checks. The proxy dropped additional `Accept` values, and the registry rejected the API OCI manifest before the collector pull could be cut. Debian and Ubuntu Podman each failed two pull-cut checks. Timing probes showed that `mawk` buffered the first launcher retry notification until EOF. The Ubuntu Podman markers recorded a cut without a reopen, and the retries exhausted. Ubuntu Docker and Ubuntu Podman each failed two SSH checks because the fixture rejected `/run/sshd`. The Ubuntu Podman directory had system ownership and mode `0777`. The Ubuntu Docker directory mode was unavailable. These cases were left open.

Each full lane reported the unsigned-bootstrap finding for the missing `SHA256SUMS.minisig`. The script also reported five items as not run. They were macOS, a clean Windows 11 installation, arm64 images and offline bundle, release signing, and native Docker Desktop, Rancher Desktop or Colima.

Targeted cleanup removed the `fxix` engine container, backing volume and private network, including the nested Docker objects. The final host inventory showed zero `fxix` containers, images, volumes and networks and seven healthy `fartex-*` containers.

### Exit test rerun after lane fixes, 2026-12-14

The rerun used base commit `3717abac89aa6b5dda7f60ca00d3524763b35154`. A temporary Git index applied the two fixture edits in `scripts/test/m1e/pull-cut-proxy.py` and `scripts/test/m1e/lane-cases.sh` to the base and produced the clean source archive for tree `b200b18562f8ed7a5e7e3600dc828f6fc93d9845`. `TestRunnableScriptsHaveExecutableIndexMode` passed against a copy of the checkout index.

- The pull-cut proxy had forwarded only one value per request header. The registry rejected the Debian Docker API manifest because the forwarded `Accept` field omitted OCI manifest support. The proxy now forwards every value for `Accept`, `Range` and `If-Range`.
- On Debian and Ubuntu Podman, `mawk` buffered launcher output until EOF. The watcher now uses Bash to read and write each retry event as it arrives. It reopens the registry only after the proxy records a real collector blob cut and the launcher reports its first collector backoff. The retry check still requires a second collector attempt and a successful install, and the lane checks service health.
- OpenSSH rejected `/run/sshd` in both Ubuntu lanes. The SSH fixture now sets the directory to `root:root` and mode `0755` before starting the daemon.

The focused runs exposed two more fixture issues. Debian Docker spent about 150 seconds on engine-internal blob retries before the launcher reported its first backoff, after the watcher's separate 120-second deadline. The watcher now runs for the lifetime of the install, which retains its 300-second timeout and five-second kill grace period. Ubuntu Docker 29's containerd resolver attempted HTTPS at the plain HTTP proxy and stopped before reading the API manifest. Python's default malformed-request response had omitted the HTTP status line. The proxy now emits an HTTP/1.0 status line for malformed probes, which lets the resolver recognize the plain HTTP response and fall back. [containerd resolver](https://github.com/containerd/containerd/blob/main/core/remotes/docker/resolver.go#L977-L1023) and [Python HTTP request parser](https://github.com/python/cpython/blob/3.12/Lib/http/server.py#L244-L261).

Forty focused checks passed before the full run. Debian Docker and Debian Podman each passed all four pull-cut checks in `focused-final/lane-debian-docker.log` and `focused/lane-debian-podman.log`, respectively. Ubuntu Docker passed all 12 SSH checks in `focused/lane-ubuntu-docker.log` and all four pull-cut checks in `focused-http/lane-ubuntu-docker.log`. Ubuntu Podman passed all 16 pull-cut and SSH checks in `focused/lane-ubuntu-podman.log`.

The full exit test ran once after all fixture fixes, in the isolated daemon with memory cgroup delegation, using `M1E_PREFIX=fxix bash scripts/test/m1e-exit.sh --jobs 4 --out /fxix/full`. Go formatting, vet, whole-module tests, launcher, release and command race tests, Windows and Darwin cross-vet, and ShellCheck passed. The script verified the 0.1.0 release checksums and reproduced all 54 lines of `SHA256SUMS` in a second build. It also built 0.2.0 and the deliberately unhealthy 0.3.0 rollback fixture. Both Debian lanes tested all 21 journal interruption points and passed healthy resume and clean rollback at every point.

| Lane | Passed | Failed | Skipped | Findings |
|---|---:|---:|---:|---:|
| Debian Docker | 122 | 0 | 2 | 1 |
| Ubuntu Docker | 119 | 0 | 2 | 1 |
| Fedora Docker | 119 | 0 | 2 | 1 |
| Alpine Docker | 119 | 0 | 2 | 1 |
| Fedora Podman | 140 | 0 | 1 | 1 |
| Debian Podman | 141 | 0 | 2 | 1 |
| Alpine Podman | 138 | 0 | 2 | 1 |
| Ubuntu Podman | 138 | 0 | 2 | 1 |

The Docker lanes skipped the Podman Compose and rootless cases. The Podman lanes skipped the stopped-daemon case, and the Debian, Alpine and Ubuntu Podman lanes also skipped the `podman-compose` provider case because that provider was absent. All lane checks that ran passed in the full run.

The script exited with status 1. Each lane reported the existing unsigned-bootstrap finding because `SHA256SUMS.minisig` was missing. Five items remained untested in this run. They were macOS, a clean Windows 11 installation, arm64 images and the arm64 offline bundle, release signing, and native Docker Desktop, Rancher Desktop or Colima.

```text
M1e exit test: 14 passed, 0 failed, 8 open findings, 5 not run
VERDICT: NOT PASS. Everything that ran passed, but 8 finding(s) are open and 5 item(s) could not run (all listed above).
```

### Focused migration 0018 and approval-key rerun, 2026-12-14

The focused rerun used the private engine with memory cgroup delegation. The 0.1.0 and 0.2.0 API OCI fixtures were rebuilt from `bf80024` to include `0018_import_and_download.sql` and pinned to their new digests. The remaining image fixtures, including the unhealthy 0.3.0 fixture, were reused. The launchers were rebuilt with the approval-key change. The existing extended allowlist accepted the objects in the restored dumps.

| Lane | Case | Passed | Failed | Skipped |
|---|---|---:|---:|---:|
| Debian Docker | `backup_restore` | 16 | 0 | 0 |
| Debian Docker | `update` | 17 | 0 | 0 |
| Debian Docker | `happy` (install) | 12 | 0 | 0 |
| Debian Docker | `uninstall` | 15 | 0 | 0 |
| Debian Docker | `kill_matrix` | 3 | 0 | 0 |
| Ubuntu Docker | `backup_restore` | 16 | 0 | 0 |
| Ubuntu Docker | `update` | 17 | 0 | 0 |
| Fedora Docker | `backup_restore` | 16 | 0 | 0 |
| Fedora Docker | `update` | 17 | 0 | 0 |
| Alpine Docker | `backup_restore` | 16 | 0 | 0 |
| Alpine Docker | `update` | 17 | 0 | 0 |
| Debian Podman | `backup_restore` | 16 | 0 | 0 |
| Debian Podman | `update` | 17 | 0 | 0 |
| Ubuntu Podman | `backup_restore` | 16 | 0 | 0 |
| Ubuntu Podman | `update` | 17 | 0 | 0 |
| Fedora Podman | `backup_restore` | 16 | 0 | 0 |
| Fedora Podman | `update` | 17 | 0 | 0 |
| Alpine Podman | `backup_restore` | 16 | 0 | 0 |
| Alpine Podman | `update` | 17 | 0 | 0 |

The Debian Docker kill matrix verified healthy resume and clean rollback at all 21 journal interruption points. The focused cases reported zero findings.

## As built, 2026-12-16

All three new tests in `internal/launcher/backup_m1e_test.go` failed on their respective mutations and passed on unmodified code. A changed `kit.yaml` inside the backup failed the configuration checksum during verification and restore. Failure to save the pre-restore backup left current data intact. A failed final rename left no partial file. These are fake-engine fixtures. The integrity check covers the archived kit only. The eight unsigned bootstrap findings and existing exclusions remain unchanged. Classification remains provisional, awaiting owner.

### As built, 2026-12-16 — bootstrap signature checks

With a configured release key and no minisign, both installers now exit 4 even with `--yes` or `-Yes`. Only `--allow-unsigned` or `-AllowUnsigned` permits checksum-only installation in that case, with a warning. Strict mode takes precedence. A failed signature or checksum still stops installation.

Both focused harness cases first reproduced exit 0 with automatic consent. They then passed under Git sh and PowerShell 7, with the PowerShell case also passing under Windows PowerShell 5.1. These isolated runs used stub downloads and temporary fixture names, with Linux platform selection simulated under Git sh. The tests caught eight of eight mutations across both scripts covering automatic consent, missing warnings, strict mode and rejected signatures. The full platform matrix and real signing were not exercised.

That run retained placeholder keys and skipped the key agreement test in `internal/release/release_test.go` while the format was undecided. The eight unsigned bootstrap findings remained open. The owner chose minisign on 2026-12-16. The Go verifier was still pending then.

### As built, 2026-12-17 — release authentication

The [Go verifier](../../internal/release/signature.go) and both installers pin the owner's public key with ID `624DB6AA91A398FD`. The installers require minisign. The launcher verifies in process with [aead.dev/minisign v0.4.0](../decisions/S4-licence-register.md#release-verification). It checks the key ID, the file signature over SHA256SUMS (BLAKE2b-512 for `ED`, raw bytes for legacy `Ed`) and the global signature over the file signature followed by the trusted comment.

The [signing script](../../scripts/release/sign.sh) appends the literal filename `SHA256SUMS` to the four fields `fartex <version> <channel> <unixSeconds>`. Each asset is bound by its exact filename and digest in the signed manifest. The timestamp is a positive decimal Unix time in seconds. It does not establish freshness. The implementation uses `stable`. Release channel policy remains provisional, awaiting owner.

The launcher checks the signed manifest beside an offline bundle or a launcher supplied for remote installation. A supplied digest adds a check and cannot waive signature verification. An older or equal update requires `--allow-downgrade`, which leaves signature checks in force. The launcher refuses the override if it cannot record the version change in `downgrade.log`.

The [Go tests](../../internal/release/signature_test.go) exercised disposable Ed25519 keys, including a key copying the production ID and a signature from minisign 2.0.1. The installer key agreement test runs again. The tests caught 17/17 verifier mutations, including individual changes to key ID, file signature and global signature checks. The shell and PowerShell installer harnesses each passed 17 cases and caught 13/13 mutations. The signing harness passed four cases and caught 4/4 mutations.

The code and fixture tests resolve the unsigned bootstrap behavior. Docker containers ran each distribution's native `sh`, minisign 2.0.1 and a temporary installer copy pinned to a disposable key. A local curl stand-in served a synthetic launcher. In all four distributions, a missing signature stopped installation with exit 3 before the launcher download. A valid signature allowed the installer to fetch, install and run the launcher. These checks stopped before engine handover. Closing each historical finding still requires an owner-signed release and verified handover in that lane. The historical NOT PASS stands.

| Distribution | Bootstrap fixture | Docker handover with owner signature | Podman handover with owner signature |
|---|---|---|---|
| Debian bookworm-slim | Both cases passed | Open, unverified | Open, unverified |
| Ubuntu 24.04 | Both cases passed | Open, unverified | Open, unverified |
| Fedora latest | Both cases passed | Open, unverified | Open, unverified |
| Alpine latest | Both cases passed | Open, unverified | Open, unverified |

### As built, 2026-12-18 — signing and bootstrap rerun

New regression tests failed before the fixes. The launcher now accepts safe nested paths emitted by the release build while requiring an exact asset name. The signer rejects duplicate `release.json` entries and checks that both inputs still match the private copies before publishing the signature. The lane runner records a missing signature at handover as a finding.

With real minisign and disposable keys, the shell installer passed 18 cases, PowerShell passed 17 and the signer passed 6. The harnesses caught 14/14, 13/13 and 6/6 mutations respectively. Seven transport lanes passed 158 shell and 16 PowerShell cases with a stand-in verifier. Debian, Ubuntu, Fedora and Alpine each passed both native-shell fixtures, refusing the missing signature and running the signed synthetic launcher.

Owner-signed engine handovers verified **0/8**. Each distribution still requires a release signed by the owner and a successful handover on both Docker and Podman. All eight findings remain open.

### As built, 2026-12-18 — independent release signing review

The review reproduced a changed launcher reaching the signing step. The [offline signer](../../scripts/release/sign.sh) now checks every listed SHA-256 digest before invoking minisign. It accepts the two-space format emitted by the release build and rejects duplicate names, traversal, symlinks and non-regular files. It signs the staged manifest and compares the manifest and release metadata with their staged copies before publishing. Other assets are checked before signing only. Keep the release directory unchanged throughout signing.

The signer passes the signing input through a file descriptor and leaves Minisign prompts and errors on standard error. The [sign-mode harness](../../scripts/test/installer-trust.sh) passed 14 cases, including a visible password prompt, a wrong-password diagnostic and successful signing with an encrypted disposable key. The harness checked that the output disclosed neither the password nor the key path or contents.

The Go verifier and both installers now accept only prehashed Ed25519 (`ED`) and reject legacy `Ed`. Both installers require Minisign with `-H`, display the verified version and signature timestamp, and parse the verified manifest once in memory. They require an exact, unique launcher entry. The minimum version for `latest` is `0.1.0`. Both installers cap downloads at 1 MiB for the manifest, 4 KiB for its signature and 128 MiB for the launcher. The version floor and download limits are provisional, awaiting owner.

On Linux the bootstrap stores `SHA256SUMS` and `SHA256SUMS.minisig` in `.fartex-release` beside the installed `fartex`. Remote installation verifies that executable against the signed `fartex-linux-<arch>` entry. It checks adjacent files from older installations only when the sidecar directory is absent.

The Windows installer applies a current-user-only ACL when creating the temporary directory, before writing any content. Isolated native ACL probes passed under Windows PowerShell 5.1 and PowerShell 7. These probes covered directory creation only. The seven transport lanes used a stand-in verifier and passed 162 shell and 18 PowerShell cases. This evidence does not establish a full native Windows installation or an owner-signed engine handover. The historical **NOT PASS** stands.
