# M2 disposable qualification

Use a fresh, disposable Linux amd64 machine with private cgroup v2 delegation for each attempt. The privileged Debian controller owns a nested Docker engine. Give the outer container no network, published ports, engine socket, existing installation, real credentials or live sources. The installer may bind the inner portal to loopback. The controller uses synthetic data and the M1d fake model. **No run here closes M2.**

## Choose a lane

Pass one name to `sh scripts/test/m2-exit.sh --lane NAME` inside the controller. The default image command uses `disposable`, which runs staged fixtures and adds installed checks when a bundle is present.

| Name | Work performed |
| --- | --- |
| `m2-install-and-upgrade` | Runs the shared installed checks, including bad checksum refusal, offline cold and warm readiness, and state permissions. M1 upgrade and rollback require separate evidence. |
| `m2-source-matrix` | Runs the available Go, OpenSSH and kind fixtures without installing a kit. Windows, AD and API examples exercise staged JSON custody only. The macOS profile uses synthetic responses. |
| `m2-secret-canaries-and-outages` | Runs the shared installed checks, including a synthetic credential through stdin, gateway and connector outages, and scans of available logs, the journal, backup and expanded ledger dump. Run the separate Go database suite for the audit failure test. |
| `m2-custody-restore` | Runs the shared installed checks, including original-byte and custody comparisons, damaged backup refusal and restore. The optional checker adds independent signed recovery. |
| `m2-analyst-walkthrough` | Checks isolation and writes an unverified skip with exit 3. No reviewed pinned browser harness is available. The controller never launches a browser. |
| `m2-authorized-live-exit` | Alias of `authorized-live`. Refuses with exit 2 before engine startup. Even a valid owner attestation cannot enable live execution here. |

The three installed names select the same work and need no fixture images. Run `disposable` to combine their results with the fake model and source fixtures in one report.

## Stage offline inputs

Use reviewed local images and archives from the same candidate. Pin each tool, base image and input by digest or verified SHA-256 before staging. Verify the release and archive digests independently. A checksum manifest alongside its own inputs cannot establish trust by itself. The tested preloaded run used Skopeo (Apache-2.0) for image staging.

1. Prepare a read-only directory for `/rel`. Installed checks need an executable `fartex-linux-amd64`, exactly one `fartex-bundle-*-amd64.tar` and `SHA256SUMS`. Include a unique lowercase SHA-256 entry for the launcher, bundle and each staged fixture archive, using the bare filename. Preserve the original release manifest separately when adding fixture entries to a test copy.
2. For fixture runs with a fresh engine, stage Docker image archives in the same directory. Use `dbtest.tar` for `fxm2b-dbtest:dev` from the `dbtest` stage of `build/api.Dockerfile`, `ssh.tar` for `fxm2b-ssh:dev` from `scripts/test/m2/ssh`, and `kind.tar` for `fxm2b-kind:dev` from `scripts/test/m2/kind/Dockerfile`. Include the pinned `node.tar` and `fixture.tar` required by `kind/run.sh` with the kind image. The Go runner requires Go 1.26.12 and the complete module cache. Missing optional images leave checks unverified.
3. Create a private writable results directory. Set `LANE_BASE` to the digest-qualified local M1e Debian Docker lane image with its entry script, marker, Python 3.11 or newer, OpenSSL and Compose v2. From the repository root, set `REL` and `RESULTS` to the absolute staging and results directories.

Run these commands only inside a disposable private staging engine with registry access disabled. Do not use host Buildx or build on the host engine. The example names the controller image and container explicitly. All nested objects belong to the disposable lane.

```sh
DOCKER_BUILDKIT=0 docker build --pull=false --network none --build-arg LANE_BASE="$LANE_BASE" \
  -f scripts/test/m2/Dockerfile -t fxm2k-exit:dev .
LANE=disposable
docker run --rm --name fxm2k-engine --pull never --privileged --network none --cgroupns private \
  --memory 2g --cpus 2 -v "$REL:/rel:ro" -v "$RESULTS:/results" \
  fxm2k-exit:dev sh scripts/test/m2-exit.sh --lane "$LANE"
```

## Preloaded M1e alternative

Start the matching isolated M1e Debian Docker lane through its normal entry script. Mount the reviewed source snapshot at `/src`, the verified Go module cache at `/go`, and the two kind input archives under `/fixtures`, all read-only. Keep `/rel` and `/results` as above. Stage the reviewed images inside that private engine. Use `fxm2b-go:dev` for the pinned Go toolchain instead of the dbtest archive, and the same SSH and kind tags as above. The controller shares a disposable Go build cache between runs in this lane.

For signed recovery, build the static Linux amd64 helper from `./scripts/test/m2/custody` in the offline Go environment with `CGO_ENABLED=0`. Stage it as executable `/custody` in the inner image `fxm2b-custody:dev`. The checker runs as UID and GID 65532 against the two installed original stores. It seeds signed fixture records, withdraws only the seeded objects after backup, checks their absence, then verifies the restored originals and rejects a missing trust key. A missing helper leaves this check unverified.

With no existing containers or `/fxhome`, run the selected command inside that Debian lane from `/src`.

```sh
FXM2_PRELOADED=1 sh scripts/test/m2-exit.sh --lane m2-custody-restore
```

Retire the whole disposable lane after collecting its status report. Never reuse a developer engine for these checks.

## Read the result

Each accepted attempt writes `/results/<lane>.<random>/status.json`. Exit 1 indicates a failed check, 2 a refusal and 3 an incomplete qualification. An early refusal can occur before a report exists. `fixture_groups` requires every listed component to pass. `checks` and `additional_requirements` keep native, live and other outstanding obligations visible. Empty logs stay unverified. A fixture result cannot prove native transport, live authorization, analyst accuracy or handoff quality. Keep any separate diagnostics private.
