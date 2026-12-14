# M2 disposable qualification

Use a fresh, disposable Linux amd64 machine with private cgroup v2 delegation for each attempt. The privileged Debian controller owns a nested Docker engine. Give the outer container no network, published ports, engine socket, existing installation, real credentials or live sources. The installer may bind the inner portal to loopback. The controller uses synthetic data and the M1d fake model. **No run here closes M2.**

## Choose a lane

Pass one name to `sh scripts/test/m2-exit.sh --lane NAME` inside the controller. The default image command uses `disposable`, which runs staged fixtures and adds installed checks when a bundle is present.

| Name | Work performed |
| --- | --- |
| `m2-install-and-upgrade` | Checks checksum refusal, permissions and warm readiness. Without `/m1` it tests cold install. With `/m1` it tests a historical upgrade. Rollback runs separately in the M1e update case. |
| `m2-source-matrix` | Runs the available Go, OpenSSH and kind fixtures without installing a kit. Windows, AD and API examples exercise staged JSON custody only. The macOS profile uses synthetic responses. |
| `m2-secret-canaries-and-outages` | Tests installed audit failure, outages and canary scans of logs, journal, backup and expanded dump. The separate Go suite covers mid-session withdrawal and cumulative budget exhaustion. |
| `m2-custody-restore` | Checks original bytes, custody, damaged backup refusal and restore. The optional checker adds independent signed recovery. Enabling analysis adds synthetic EVTX replay. |
| `m2-analyst-walkthrough` | Checks isolation and writes an unverified skip with exit 3. No reviewed pinned browser harness is available. The controller never launches a browser. |
| `m2-authorized-live-exit` | Alias of `authorized-live`. Refuses with exit 2 before engine startup. Even a valid owner attestation cannot enable live execution here. |

The three installed names select the same work and need no fixture images. Run `disposable` to combine their results with the fake model and source fixtures in one report.

### Optional installed checks

For the historical run, mount a verified schema-14 M1 release at `/m1` read-only, in the same layout as `/rel`. Use a newer candidate at `/rel` and leave analysis off for this run. The old launcher installs its own bundle. The controller uploads real bytes and seeds synthetic enrolled collection and finding rows linked to that upload, then checks the full relationship and original custody receipt after update. No client is contacted.

For a separate cold run with the full fleet, set `FARTEX_ANALYSIS=1` and use an amd64 bundle with all analysis images. The controller grants processing and reader access explicitly to each synthetic upload as the fixture database owner. It replays only the bytes read back from restored custody in a fresh case. The new event and scoped Sigma receipt must match the original digest, locator and rule digest. This does not establish a grant provisioning policy or a retention hold.

Only use a disposable kit. The outage checks temporarily prohibit approval audit inserts and remove read permission on one mounted test secret at a time. They restore the constraint state and original file modes, require a failed startup followed by healthy recovery and scan each service log. The separate Go fixture container needs Python 3.11 or newer for `gateway_traffic.py`. This tests one real loopback HTTP exchange with a fake echo provider. It cannot establish coverage of deployed gateway traffic.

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
