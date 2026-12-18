# Fartex bootstrap installers

> **Fartex is not released yet.** There is no release on GitHub, so these scripts have nothing to download until the first release is published. Until then they only work against a test server (see [Tests](#tests)). Do not expect `latest` to resolve.

Use Windows PowerShell 5.1 or PowerShell 7 on Windows AMD64, or a POSIX shell on Linux and macOS with AMD64 or ARM64. The bootstrap installs the launcher for the current user, without administrator rights or `sudo`, at `%LOCALAPPDATA%\Programs\fartex\fartex.exe` on Windows or `$HOME/.local/bin/fartex` on Linux and macOS. It contacts only the release host (`github.com/oguzhanf/fartex/releases` and the download host GitHub redirects to). It sends no telemetry. [Fartex releases](https://github.com/oguzhanf/fartex/releases)

The scripts only detect the platform, download the launcher, `SHA256SUMS` and `SHA256SUMS.minisig` into a private temporary folder, verify them, install the launcher, optionally add it to your user PATH, and run `fartex install`. They never use `eval` or `Invoke-Expression`, never pipe a download into an interpreter, and never change the execution policy.

Install [Minisign](https://jedisct1.github.io/minisign/) from a trusted source and make it available on PATH before running the bootstrap. Both scripts stop if verification cannot run. They pin the Fartex public key with ID `624DB6AA91A398FD`. Verify the bootstrap script independently before relying on that pin.

## Download, review, and run

Download the script to a file, read it, check its digest, then run it. Do not pipe it into a shell. The examples download from `main`. To pin it, replace `refs/heads/main` in the URL with a trusted tag or commit.

**Windows PowerShell 5.1 or 7**

```powershell
if ($PSVersionTable.PSVersion.Major -eq 5) {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
}
Invoke-WebRequest -UseBasicParsing -Uri 'https://raw.githubusercontent.com/oguzhanf/fartex/refs/heads/main/scripts/install.ps1' -OutFile .\install.ps1
Get-Content -LiteralPath .\install.ps1
```

After reviewing the script, obtain its expected SHA-256 digest independently from a trusted source. Run the script only if the digests match.

```powershell
$expected = Read-Host 'Enter the trusted SHA-256 digest of install.ps1'
if ((Get-FileHash -Algorithm SHA256 -LiteralPath .\install.ps1 -ErrorAction Stop).Hash -eq $expected.Trim()) {
    & .\install.ps1
} else {
    throw 'Bootstrap SHA-256 mismatch.'
}
```

If your execution policy blocks a downloaded script, read it first, then unblock only that file with `Unblock-File .\install.ps1`. The script does not change the policy.

**Linux or macOS**

```sh
curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL \
  'https://raw.githubusercontent.com/oguzhanf/fartex/refs/heads/main/scripts/install.sh' -o install.sh
cat install.sh
```

After reviewing the script, obtain its expected SHA-256 digest independently from a trusted source. Enter that digest in lowercase.

```sh
printf '%s\n' 'Enter the trusted SHA-256 digest of install.sh in lowercase.'
IFS= read -r expected
if actual=$(
  case "$(uname -s)" in
    Darwin) shasum -a 256 install.sh ;;
    Linux) sha256sum install.sh ;;
    *) false ;;
  esac
) && [ -n "$expected" ] && [ "${actual%% *}" = "$expected" ]; then
  sh ./install.sh
else
  printf '%s\n' 'Bootstrap SHA-256 verification failed.' >&2
  false
fi
```

`install.sh` downloads with `curl`, GNU Wget or BusyBox `wget` (Alpine). If none is present it stops with exit code 3.

## What the bootstrap checks

1. Both scripts invoke the preinstalled Minisign executable with `-H` to require prehashed Ed25519 (`ED`). They authenticate the original `SHA256SUMS` bytes and trusted comment before using any checksum. They require the stable channel, exact manifest filename and a positive Unix timestamp. The scripts display the signed version and timestamp before installation. A pinned tag must match the signed version. The default `latest` rejects releases below `0.1.0` (provisional, awaiting owner). Explicit pins can select older signed versions. Missing verification support, legacy signatures and mismatched details stop installation. There is no unsigned mode.
2. The launcher must match the `SHA256SUMS` line for its exact name. The line must be `<64 hex digits>`, one or two spaces (or a space and `*`), then exactly the file name. A name with a path, a longer or shorter name, a duplicate line, or extra text is refused. Hex letter case does not matter. An empty download is refused. The installed copy is hashed again after it is staged, so the file that runs is the file that was checked.
3. Transport. Only HTTPS is accepted, with TLS 1.2 or later. A redirect to plain HTTP is refused. The one exception is plain HTTP to `127.0.0.1` or `localhost`, for tests. Under BusyBox `wget`, which cannot refuse a redirect in advance, a download whose response headers show a redirect to HTTP is deleted and refused after the fact.
4. Both installers limit each download while writing it, including responses without a declared length. The limits are **1 MiB** for `SHA256SUMS`, **4 KiB** for `SHA256SUMS.minisig` and **128 MiB** for the launcher (provisional, awaiting owner). The shell installer uses a file size limit in the downloader process. PowerShell checks the declared length and counts streamed bytes. The temporary folder is private from creation, with mode 0700 on Linux and macOS and a current-user-only ACL on Windows.
5. The installer stages the launcher in its destination folder and renames it into place atomically. On Linux keep `.fartex-release/SHA256SUMS` and `.fartex-release/SHA256SUMS.minisig` beside the installed `fartex` executable. Remote installation uses this pair to authenticate the launcher against its original `fartex-linux-<arch>` entry. The bootstrap leaves unrelated checksum files in the parent folder untouched.
6. The PATH is changed only with consent (see `--add-to-path`). Without a terminal, optional questions are answered no.

## Options

Add options after `& .\install.ps1` or `sh ./install.sh`.

| PowerShell | POSIX | Behavior |
| --- | --- | --- |
| `-Version <tag>` | `--version <tag>` | Select a release such as `v0.1.0`. Defaults to `latest`. PowerShell accepts `latest` or `vMAJOR.MINOR.PATCH`. |
| `-Bundle <path>` | `--bundle <path>` | Pass an offline bundle to `fartex install`. The bootstrap still downloads the launcher and manifests. |
| `-NoRun` | `--no-run` | Install the launcher and skip running `fartex install`. |
| `-Proxy <url>` | `--proxy <url>` | HTTPS proxy. Overrides `HTTPS_PROXY`. Not used for loopback test servers. |
| `-Yes` | `--yes` | Answer yes to optional questions, add the PATH entry unless `NoPath` is set, and pass `--yes` to `fartex install`. |
| `-RequireSignature` | `--require-signature` | Compatibility option. Signature verification is always required. |
| `-ReleaseBase <url>` | `--release-base <url>` | Release download base. Overrides `FARTEX_RELEASE_BASE`. |
| `-AddToPath` | `--add-to-path` | Add the install folder to your PATH without asking. Conflicts with `NoPath`. |
| `-NoPath` | `--no-path` | Never change the PATH. Conflicts with `AddToPath`. |
| `-Help` or `-?` | `-h` or `--help` | Show help. |

PATH changes: on Windows the install folder is appended to the user `Path` variable if it is not already there. On Linux and macOS one line, ending in `# fartex installer`, is appended to `~/.profile` (`~/.zprofile` for zsh, `~/.bash_profile` or `~/.bash_login` for bash if one exists, `config.fish` for fish). A second run does not add a second line.

### Environment variables

| Variable | Used by | Effect |
| --- | --- | --- |
| `HTTPS_PROXY`, `https_proxy` | both | HTTPS proxy, unless `-Proxy` / `--proxy` is given. |
| `FARTEX_RELEASE_BASE` | both | Release base URL instead of `https://github.com/oguzhanf/fartex/releases`. HTTPS only (plain HTTP only for `127.0.0.1` and `localhost`). `-ReleaseBase` / `--release-base` wins. |
| `FARTEX_INSTALL_DIR` | both | Absolute folder that replaces `%LOCALAPPDATA%\Programs\fartex` or `~/.local/bin`. Meant for tests and packaging. The launcher is still named `fartex.exe` / `fartex`. On Linux and macOS the value must not contain quotes, `$`, backticks, backslashes or newlines. |
| `TMPDIR` | `install.sh` | Where the private temporary folder is created. |
| `HOME`, `SHELL`, `XDG_CONFIG_HOME` | `install.sh` | Install folder and PATH profile selection. |

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success. |
| 1 | Bad option or unexpected error, or `fartex install` failed (the launcher is still installed). |
| 2 | Unsupported operating system, CPU or PowerShell version. |
| 3 | Download failed: no downloader, network, proxy, missing or empty file, or a refused URL (not HTTPS, bad redirect). |
| 4 | Verification failed: checksum, manifest line, signature, or `--require-signature` not satisfiable. |
| 5 | The install folder or PATH profile cannot be written, or the launcher cannot be replaced. |

## Verify a launcher manually

From a single release, download `SHA256SUMS`, `SHA256SUMS.minisig` and your launcher. Choose `fartex-windows-amd64.exe`, `fartex-linux-amd64`, `fartex-linux-arm64`, `fartex-darwin-amd64` or `fartex-darwin-arm64`. Use a trusted machine with Minisign and confirm the full public key independently of those downloads.

Run this command in the download directory in PowerShell or a POSIX shell.

```sh
minisign -V -H -Q -m SHA256SUMS -x SHA256SUMS.minisig -P 'RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L'
```

Stop unless the command succeeds and prints exactly `fartex <version> stable <unixSeconds> SHA256SUMS`, where the version matches the intended release without its leading `v` and the timestamp is a positive integer. A valid signature alone cannot establish which release is newest. Pin a known version to avoid accepting another signed stable release.

Only after verification, compute the SHA-256 digest. On Windows use `Get-FileHash -Algorithm SHA256 -LiteralPath .\fartex-windows-amd64.exe`. On Linux use `sha256sum fartex-linux-amd64`. On macOS use `shasum -a 256 fartex-darwin-arm64`. Substitute the exact filename for your architecture. Require exactly one entry in the authenticated `SHA256SUMS` for that filename and compare all 64 hex digits before running the launcher.

## Install offline

On a connected machine, download and verify the launcher that matches the disconnected machine. Transfer the verified launcher and the original bundle together with `SHA256SUMS` and `SHA256SUMS.minisig` from that release. Keep both files beside the bundle and preserve its exact filename. The launcher authenticates the manifest before accepting the bundle, even when you supply a digest. From the directory containing the transferred launcher, run it with `install --bundle` and the path to the transferred bundle.

```powershell
& .\fartex-windows-amd64.exe install --bundle 'fartex-bundle-1.2.3-amd64.tar'
```

For Linux or macOS, set `asset` to the transferred launcher filename for that machine.

```sh
asset=fartex-linux-amd64
chmod +x "./$asset"
"./$asset" install --bundle fartex-bundle-1.2.3-amd64.tar
```

## Tests

`scripts/test/` holds a test harness that needs only Docker (plus `bash` on the host). It runs everything in `fxinst-*` containers, networks, volumes and images, and removes the runtime ones when it ends.

```sh
bash scripts/test/run.sh          # lint, install.sh matrix, install.ps1 library tests
bash scripts/test/run.sh lint     # shellcheck -s sh, dash -n, checkbashisms, PSScriptAnalyzer
bash scripts/test/run.sh sh       # install.sh in debian:stable-slim, ubuntu:24.04, fedora:latest, alpine:latest
bash scripts/test/run.sh ps       # install.ps1 functions in a Linux PowerShell 7 container
bash scripts/test/run.sh windows  # install.ps1 end to end on this Windows host (see below)
bash scripts/test/run.sh clean    # also remove the fxinst-* images
```

- A fake release (a launcher that is a shell script printing its arguments, plus `SHA256SUMS` and variants: tampered, missing, empty, crafted lines) is served by a small Python container, `fxinst-srv`. Test containers join its network namespace, so the server is on their own `127.0.0.1` and the script's rule that only loopback may use plain HTTP is exercised, not bypassed.
- Each distribution is tested as a non-root user in three variants: `plain` (no curl, no GNU wget; on Alpine this means BusyBox `wget`), `curl`, and `wget` (GNU Wget). On Debian, Ubuntu and Fedora the `plain` variant must fail with exit 3 (no downloader).
- `windows` runs `install.ps1` under `powershell.exe` (5.1) and `pwsh.exe` if present, against the fake server published on `127.0.0.1`, with `FARTEX_INSTALL_DIR` in a temporary folder and `-NoRun -NoPath`. It compares the user PATH, the registry `Path` value, the execution policies, `%LOCALAPPDATA%\Programs` and the temp folders before and after, and deletes its temporary folder. It never runs the real launcher. Add `-ProcessBypass` to the underlying script only if your execution policy blocks the local test script; that applies to the child process only.
- `install.ps1` refuses to run its main flow on non-Windows systems, so the Linux container tests its functions through dot-sourcing (`. .\install.ps1` loads the functions only) and checks that the main flow exits with code 2.
- The transport matrix uses a stand-in verifier. In an offline Linux test container with Bash, Python 3, Minisign and PowerShell 7, run `bash scripts/test/installer-trust.sh sh`, `bash scripts/test/installer-trust.sh ps` and `bash scripts/test/installer-trust.sh sign` from the source root. These tests substitute an ephemeral public key in disposable script copies and exercise real signatures. The PowerShell test substitutes the platform check, Windows ACL setup and download transport.
- Not covered: macOS (no macOS container exists; `shasum -a 256` and BSD `mktemp`/`mv` are used by reading, not by running), a real TLS download from GitHub, and the PATH update and launcher run of `install.ps1`.

## Release build, install tests on real engines, and the M1e exit test

These are for the people who build and test Fartex, not for users. Everything runs in containers; every resource they create is named `fxie-*` (set `M1E_PREFIX` to use another prefix).

- `scripts/release/build.sh VERSION OUT_DIR` builds a release from a clean checkout in containers: five launchers with the image digests compiled in, the amd64 service images (OCI archives, built reproducibly), the offline bundle, `SHA256SUMS`, `release.json`, an SBOM of every launcher and image binary, and the licence bundle. It prints what it did not build (arm64 images, the signature). `RELEASE_TEST_BINARY=1` also writes a launcher with the kill hook for the tests.
- `scripts/release/sign.sh DIR` runs offline with Bash, Python 3 and Minisign. Set the required `FARTEX_MINISIGN_SECRET_KEY` privately in the signing environment. For an encrypted key, enter the password at the Minisign prompt. Prompts and errors go to standard error. The signer checks every SHA-256 digest listed in `SHA256SUMS`, including `release.json`, and rejects duplicate names, traversal, symlinks and non-regular files. It signs the staged manifest with the stable release comment and verifies the signature with the pinned public key before publishing `SHA256SUMS.minisig`. Keep the release directory unchanged throughout signing. Only the manifest and `release.json` are compared again before publication. Signing never modifies the manifest or creates a key.
- The updater records an explicit `--allow-downgrade` decision in `downgrade.log` before starting the update. It validates the existing SHA-256 chain before appending the escaped OS username, UTC timestamp, version change and linked digests. Invalid or legacy logs block the override. A refused downgrade leaves the log untouched. The log is append-only by convention. Anyone with write access can truncate it or rebuild the chain, so retain an independent copy for audit.
- `scripts/release/packages.sh DIR` builds the `.deb`, `.rpm`, winget and Homebrew files. See `scripts/release/README-packages.md`.
- `scripts/test/m1e/run-lane.sh DISTRO RUNTIME [CASE...]` runs the real launcher against a real container engine inside a privileged container (Debian, Ubuntu, Fedora, Alpine; Docker or Podman), with a local registry that has byte-identical copies of the release images. The cases are in `lane-cases.sh`.
- `scripts/test/m1e-exit.sh` runs the whole M1e exit test: unit tests, shellcheck, a reproducible release build, every lane, and a fixed list of what cannot run on this machine. Its verdict is PASS only if every item ran and passed.
