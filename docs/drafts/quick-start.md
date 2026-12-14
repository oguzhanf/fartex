<!--
DRAFT. Not part of the site build. The public site stays one page ("fartex is being built")
until a release exists (owner rule). Move this text into site/src/content/docs/ when the first
release is published. The commands here work only after that release is published.
-->

# Quick start (draft)


## Windows

Use PowerShell 5.1 or PowerShell 7 on AMD64.

Download the bootstrap script to a file, read it, check its SHA-256 digest, then run it. Do not pipe it into a shell.

```powershell
if ($PSVersionTable.PSVersion.Major -eq 5) {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
}
Invoke-WebRequest -UseBasicParsing -Uri 'https://raw.githubusercontent.com/oguzhanf/fartex/refs/heads/main/scripts/install.ps1' -OutFile .\install.ps1
Get-Content -LiteralPath .\install.ps1
```

Read the script. Get its expected SHA-256 digest from a trusted source, not from the same download. Run the script only if the digests match.

```powershell
$expected = Read-Host 'Enter the trusted SHA-256 digest of install.ps1'
if ((Get-FileHash -Algorithm SHA256 -LiteralPath .\install.ps1 -ErrorAction Stop).Hash -eq $expected.Trim()) {
    & .\install.ps1
} else {
    throw 'Bootstrap SHA-256 mismatch.'
}
```

If your execution policy blocks the downloaded script, read it first, then run `Unblock-File .\install.ps1`. The script does not change the execution policy.

## Linux and macOS

Use AMD64 or ARM64.

Download the bootstrap script to a file, read it, check its SHA-256 digest, then run it. Do not pipe it into a shell.

```sh
curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL \
  'https://raw.githubusercontent.com/oguzhanf/fartex/refs/heads/main/scripts/install.sh' -o install.sh
cat install.sh
```

Read the script. Get its expected SHA-256 digest from a trusted source, not from the same download. Enter that digest in lowercase. Run the script only if the digests match.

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

The script uses `curl`, GNU Wget or BusyBox `wget`. If none is present it stops with exit code 3.

## What the installer will do

- It checks this machine first (container engine, memory, disk, ports, proxy and registry access).
- It shows you the plan before it changes anything: what it installs, where, how much disk, and which ports.
- It installs per user. It does not need administrator rights or `sudo` for the default path.
- It pulls container images by digest and checks each one before it starts it.
- It keeps a journal of every step.
- If the install fails, it undoes the steps in the journal.
- It contacts only the release host (`github.com`, and the download host GitHub redirects to) and the image registries: `ghcr.io` for the Fartex and Velociraptor images, and Docker Hub (`registry-1.docker.io`) for the database image.
- It sends no telemetry.

## Verify the download by hand

The bootstrap checks the launcher against `SHA256SUMS` and expects `SHA256SUMS.minisig`. The project's minisign public key has yet to be published. Locally built unsigned releases require separate verification and manual launcher setup.

The download has `SHA256SUMS`, `SHA256SUMS.minisig`, and the launcher for your system, named `fartex-windows-amd64.exe`, `fartex-linux-amd64`, `fartex-linux-arm64`, `fartex-darwin-amd64` or `fartex-darwin-arm64`.

```powershell
$key = Read-Host 'Enter the trusted project minisign public key'
minisign -Vm SHA256SUMS -x SHA256SUMS.minisig -P $key
if ($?) {
    Get-FileHash -Algorithm SHA256 -LiteralPath .\fartex-windows-amd64.exe
    Select-String -LiteralPath .\SHA256SUMS -SimpleMatch 'fartex-windows-amd64.exe'
}
```

```sh
asset=fartex-linux-amd64
printf '%s\n' 'Enter the trusted project minisign public key.'
IFS= read -r key
if minisign -Vm SHA256SUMS -x SHA256SUMS.minisig -P "$key"; then
  case "$(uname -s)" in
    Darwin) shasum -a 256 "$asset" ;;
    Linux) sha256sum "$asset" ;;
  esac
  grep -F "$asset" SHA256SUMS
fi
```

Continue only if the two SHA-256 values are the same. Set `asset` to your launcher file name in the shell block. Until the project publishes its minisign public key, the first command has no key to use, so the checksum is the only check.

## Offline install

On a machine with no internet, copy the verified launcher and the offline bundle from a connected machine. Then run:

```sh
fartex install --bundle fartex-bundle-<version>-<arch>.tar --sha256 <hex from SHA256SUMS>
```

Replace `<version>` with the release version and `<arch>` with your architecture. Use the SHA-256 of the bundle from `SHA256SUMS`.

## Remote install

If this machine cannot run containers, install only the launcher here and deploy to a Linux host over SSH:

```sh
fartex install --host user@server
```

Then open the portal through an SSH tunnel:

```sh
fartex connect
```

The host key is checked. The first time, fartex shows the fingerprint and asks you to confirm it.

## Alternatives

- Use `fartex install --engine podman` or `fartex install --engine docker` to choose. By default, Fartex tries Docker first and uses Podman when Docker is unavailable. Commands for that installation keep using the saved engine.
- Podman requires version 4.9 or later, access to the Podman socket, and Docker Compose v2 (2.20 or later). Fartex runs the container health checks during startup, including on hosts without systemd timers. If Compose is missing, `fartex doctor` shows the install command for supported distributions.
- Another port. Use `--port` with `fartex install`.
- The default state folder is `.fartex` in your home directory. To use a different private folder, set `FARTEX_HOME` before running Fartex.

## Request evidence in a case

This workflow is under qualification. Synthetic Linux SSH, Kubernetes and staged export checks do not establish support for a particular live source or for recovery of its signed evidence.

1. Ask the kit owner to register the case, verified source, collection profile and authorized time window. The owner must grant request and approval rights for that target and profile to separate people. An owner can create a reviewer with `fartex operator add --approver reviewer`. Deliver the one-time link privately. The account still needs the target membership.
2. Open the case and press `r` for **Guided collection**. Choose **New request**, a delegated source and profile, then the UTC start and end. Check the retention period, expiry and limits. Describe why you need the evidence. Leave credentials and connection details out of the reason. You can submit a request without a model.
3. Have the reviewer open **Collection requests**, check the source owner, scope, limits, expected impact and stop behavior, then choose **Approve** or **Deny** and confirm. If the preview changes, review the current request before deciding again.
4. Compare the requested and covered windows in **Progress and coverage**. Record any gaps in the handoff. Partial coverage leaves part of the question open. If access must stop, **Revoke** ends remaining reads and keeps evidence already preserved.
5. Open a verified item and record its evidence ID and size. The receipt identifies the preserved original. Keep the case ID, requested and covered windows, gaps and next decision with the handoff. Verify the original separately through an authorized custody read before claiming integrity.

After restoring data, check the scope and credential bindings with the kit owner before starting another collection. A backup alone does not establish that old grants are valid or that every restricted original can be recovered.

## Update

Run this to update to a newer release:

```sh
fartex update
```

Before it changes anything, `fartex update` takes a backup. If the new version does not become healthy, it restores the previous version and the backup. It never runs by itself.

## Back up and restore

```sh
fartex backup --out file
fartex restore file
```

`fartex backup --out file` authenticates the backup with a key stored in this installation. To restore on a different installation, create the backup with `--with-secrets --passphrase-file FILE` and supply the same passphrase file to restore. Fartex encrypts the included secrets and authenticates the backup using the passphrase.

An older or otherwise unauthenticated backup requires `fartex restore file --allow-unauthenticated` and typed confirmation.

## Check the machine

```sh
fartex doctor
```

It prints each check, and a fix for each check that failed.

## Remove

```sh
fartex uninstall
```

This removes fartex, and keeps your case data.

```sh
fartex uninstall --remove-data
```

This also removes case data. fartex asks you to type the deployment name first.

