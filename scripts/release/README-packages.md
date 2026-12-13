# fartex convenience packages

`packages.sh` builds these files from an existing fartex release.

- Debian package for `amd64`.
- Debian package for `arm64`.
- RPM package for `x86_64`.
- RPM package for `aarch64`.
- Three winget manifests for the Windows x64 portable launcher.
- One Homebrew formula for macOS and Linux on Intel and ARM.

From the repository root, run the script with the release directory and a Unix
timestamp in seconds.

```bash
SOURCE_DATE_EPOCH=<unix time> bash scripts/release/packages.sh <release-dir>
```

The host needs Docker, Bash, GNU coreutils, and standard utilities such as `sed`.
On Windows, use Git Bash with Docker Desktop in Linux container mode. All build
containers run natively as `linux/amd64`; the arm64 packages are made from the
arm64 launcher without running any arm64 code (a package is only an archive).
It needs access to the Debian and Fedora images and to Fedora's package
repositories for `rpm-build`.

The release directory must contain all five launchers, `SHA256SUMS`, and
`release.json`. The script rejects a missing directory or input, a missing or
invalid version, and a missing or non-integer `SOURCE_DATE_EPOCH`. Each launcher
must have exactly one valid SHA-256 entry that matches the file. All five
checksums are checked before building.

The script recreates `<release-dir>/packages/` after validating the inputs,
then prints the SHA-256 digest and path of each output. The Debian and RPM
packages include the release `NOTICE` when present and a project notice
otherwise.

Each package installs only the launcher and runs nothing at install time.
The packages are unsigned, and the script creates no signing key. The
Homebrew formula runs `fartex version` when invoked with `brew test`.

With the same inputs, `SOURCE_DATE_EPOCH`, and container build tools, the
Debian packages, the RPM packages and the generated text files reproduce byte
for byte. Two runs on the same host gave identical checksums for all four
packages (checked with the release 0.1.0 launchers and `SOURCE_DATE_EPOCH=0`).
The Fedora image and its `rpm-build` package are not pinned, so a later Fedora
release can change the RPM bytes.

The output filenames retain the release version. In RPM metadata, a
prerelease separator becomes `~` and subsequent hyphens become `_`. Hyphens
in a `+` suffix also become `_`. A Debian version ending in a hyphen gains
a trailing `~` in its metadata so it has a valid revision.

## Checked

- The amd64 `.deb` installs with `dpkg -i` on Debian, `fartex version` runs, the installed launcher has the same SHA-256 as the release launcher, and `dpkg -r` removes it.
- The x86_64 `.rpm` installs on Fedora, runs, verifies with `rpm -V` and is removed with `rpm -e`. Fedora's current `rpm` refuses an unsigned package unless it is told `--nosignature` (or `dnf --no-gpgchecks`). The packages stay unsigned until the owner's signing key exists, so the site must say that.
- The aarch64 `.rpm` and the arm64 `.deb` were built and their metadata read; they were not installed (no arm64 machine or emulation here).
- `ruby -c` accepts the Homebrew formula. `brew audit` and `brew test` were not run (no Homebrew, no macOS).
- `winget validate --manifest` on Windows accepts the three manifests. A `winget install` from them was not run, because it changes the machine.
