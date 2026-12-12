# M1e: install and deploy

**Goal:** A person with a clean Windows, Linux or macOS machine installs and starts fartex with one step, without building anything and without knowing Docker. When something cannot work, the installer says why, fixes what it safely can, offers another way, and leaves the machine as it found it if the install fails.

**Architecture:** Three layers. (1) Published artefacts: launcher binaries and container images, built reproducibly, with checksums and signatures, plus an offline bundle. (2) A small bootstrap per platform (`install.ps1`, `install.sh`) that only downloads, verifies and starts the launcher. (3) The launcher itself, which does all real work: `fartex install` (guided), `doctor`, `update`, `backup`, `restore`, `uninstall`. Logic lives in the launcher (Go, tested), not in shell scripts.

**Tech stack:** Go launcher (stdlib), PowerShell 5.1+ and POSIX `sh` bootstraps, GitHub Releases and GitHub Container Registry for distribution, `cosign` or `minisign` for signatures (decision below).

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
- Signing: see Open decisions.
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
- The site's Quick start becomes: one step per platform, what the installer will do, how to verify the download by hand, the offline and remote paths, how to update, back up and remove.
- **Exit test:** on a clean VM or container of each platform family (Windows 11, Ubuntu, Fedora, macOS if a machine is available): the one-step install reaches the sign-in page; every Review Focus case behaves as specified; interrupted installs resume or roll back; update from the previous release keeps data; uninstall leaves nothing but the data folder; offline bundle installs with the network unplugged.

## Open decisions (owner)

| Decision | Default taken until told otherwise |
|---|---|
| Publishing release binaries and images publicly on GitHub (Releases and the container registry) under a pre-release version | Build everything locally; publish nothing until the owner says yes. |
| Signature scheme | `minisign` with a project key kept offline by the owner (simple, no service). `cosign` keyless needs a CI identity, which conflicts with the no-Actions rule. |
| Windows code signing (removes the SmartScreen warning; a certificate costs money each year) | Not bought. The site explains the warning and how to verify the checksum. |
| macOS notarisation (needs a paid Apple developer account) | Not bought. Same explanation. |
