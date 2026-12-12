# M1b: Velociraptor commands that worked (spike, 2026-12-12)

Everything here was run against the real image in throwaway containers. Observations only: no keys, no secrets.

## Image

- Reference: `ghcr.io/velocidex/velociraptor-server:0.77.4`
- Digest (index): `sha256:cc6b012eadea16d21b9e3ab9cc13dad81396f66be4e344aad3fe8efd53b20756`
- `velociraptor version`: 0.77.4, commit f48c1eb, built 2026-11-23, go1.27.4, linux/amd64.
- Alpine 3.24, a static binary at `/bin/velociraptor` (96 MB), no `/licenses` directory. Default user is root. The default command is `/bin/entrypoint`; it creates an `admin` user with the password `password`. fartex never uses it: the service command is `velociraptor --config <file> frontend`.
- The service runs as uid 65532 with `cap_drop: ALL`, `no-new-privileges`, a read-only root file system and a tmpfs `/tmp`. It needs only its config (read) and its datastore (write).

## Server configuration (non-interactive)

```
velociraptor config generate --nobanner --merge '<json merge patch>'   # config on stdout
```

Merge patch used (RFC 7396):

```
{"Client":{"server_urls":["https://velociraptor:8000/"]},
 "API":{"bind_address":"0.0.0.0","bind_port":8001,"bind_scheme":"tcp","hostname":"velociraptor"},
 "GUI":{"bind_address":"127.0.0.1"},
 "Datastore":{"location":"/vr-data","filestore_directory":"/vr-data"},
 "defaults":{"artifact_definitions_directories":["/vr-config/artifacts"]}}
```

- The generated file holds the CA private key, the frontend key and the GUI key. Mode must be 0600 and never logged.
- `Frontend` binds `0.0.0.0:8000`, the API `0.0.0.0:8001`, the GUI `127.0.0.1:8889` (inside the container only; never published).
- Logging has no output directory: logs go to the container's stderr.
- Every `config` and `acl` command fails with `lstat /vr-config/artifacts: no such file or directory` while the directory named in `defaults.artifact_definitions_directories` does not exist. The bootstrap creates it first.
- `config show --json` prints the configuration as JSON (used to read `Client.server_urls`); `config show --merge <json>` prints the configuration with a merge patch applied (used to follow a changed endpoint address). `acl show <name>` prints the policy as one JSON line; for an identity that was created with `--role api` and not yet granted, it prints `{"roles":["api"]}`; for an unknown name it fails with `NotFoundError`.
- `velociraptor --config server.config.yaml config client` writes the client configuration (CA certificate, nonce, server URLs; no private key). `Client.writeback_linux` is `/etc/velociraptor.writeback.yaml`, so a client container needs a writable `/etc`.

## API identities

```
velociraptor --config server.config.yaml config api_client --name <name> --role api <out.yaml>   # file mode 0600
velociraptor --config server.config.yaml acl grant <name> '<policy json>'
velociraptor --config server.config.yaml acl show [--effective] <name>
```

- `config api_client` without `--role` writes the file but creates **no user**: every query then fails with `User not found`. Give it `--role api`, then replace the policy with `acl grant`.
- The principal name is the certificate common name (`--name`).
- The file holds `ca_certificate`, `client_cert`, `client_private_key`, `api_connection_string` (`velociraptor:8001`) and `name`.
- **Users and grants are read when the server starts.** A new identity or a changed grant was ignored for at least 60 seconds and worked after `docker restart`. Bootstrap therefore runs before the server's first start. After any change, restart the server.
- `acl grant` and `config api_client` write to the datastore. The bootstrap must mount the server config and the datastore.

### Narrowest policies that work (v0.77.4)

| identity | policy | used for |
|---|---|---|
| `reader` | `{"any_query":true,"read_results":true}` | `clients()`, `flows()`, `flow_results()`, `flow_logs()`, `uploads()`, `artifact_definitions()` |
| `collector` | `{"any_query":true,"collect_client":true}` | `collect_client()`, `cancel_flow()` |
| `transfer` | `{"any_query":true,"read_results":true}` | `uploads()`, `read_file(accessor="fs")`, `hash(accessor="fs")` |

- `any_query` alone is not enough, and **it fails silently**: `clients()`, `flows()`, `uploads()`, `read_file()`, `hash()` and `flow_results()` all returned zero rows with no error. `cancel_flow()` returned `null` for a principal without `collect_client`. fartex therefore never trusts an empty answer: each identity runs a self-check at start (`SELECT ... FROM scope()` for the query right, a known row for the read right) and the worker cross-checks counts.
- `FILESYSTEM_READ` is **not** needed to read or hash uploaded bytes through the `fs` accessor in 0.77.4 (the S2 research said it was). `reader` and `transfer` therefore have identical effective rights. They stay two key files so the credentials can be tightened separately later; the split is key hygiene, not a permission boundary today.
- `collector` can schedule `Generic.Collectors.File` and `Linux.Sys.Pslist` with only `collect_client`. `Windows.Triage.Targets` declares no `required_permissions`.

## Queries through the API

```
velociraptor --api_config <identity.yaml> query --format jsonl --env Name=Value ... '<constant VQL>'
```

- `--env` values are always strings. The VQL converts with `int(int=...)` and `parse_json(data=...)`.
- Rows come out one JSON object per line. Errors go to stderr with exit code 1.
- A gRPC response is limited to 4 MiB by the client. (Security review, 2026-12-12: reading many small files one by one was too slow, so files of at most 64 KiB are read in batches; see "Reading small files in one call" below.) Rows are batched up to 1000 per response and `--max_wait` does not change that: a query that returns many large rows fails with `received message larger than max`. A 2 MiB chunk (about 2.8 MB of base64) per call works. Each call costs about 1.1 s of start-up, so one call per chunk gives about 1.7 MB/s (300 MB in about 3 minutes); the collector reads up to four chunks at the same time.

Constant queries that worked (values only in `--env`):

```
SELECT client_id, os_info.fqdn AS fqdn, os_info.system AS os, last_seen_at, last_ip FROM clients()
SELECT collect_client(client_id=ClientId, artifacts=parse_json_array(data=Artifacts), spec=parse_json(data=Spec),
       timeout=int(int=Timeout), cpu_limit=int(int=CpuLimit), max_bytes=int(int=MaxBytes)).flow_id AS FlowId FROM scope()
SELECT session_id, state, status, start_time, total_uploaded_files, total_uploaded_bytes,
       total_collected_rows, artifacts_with_results, request.max_upload_bytes AS max_upload_bytes
       FROM flows(client_id=ClientId, flow_id=FlowId)
SELECT session_id, create_time, request.creator AS creator, request.artifacts AS artifacts
       FROM flows(client_id=ClientId) ORDER BY create_time DESC LIMIT 200      -- reader identity; run live in the review
SELECT * FROM flow_results(client_id=ClientId, flow_id=FlowId, artifact=ArtifactName)
SELECT vfs_path, Upload.Path AS Path, Upload.StoredSize AS StoredSize,
       hash(path=vfs_path, accessor="fs", hashselect=["SHA256"], max_size=int(int=MaxBytes)).SHA256 AS SHA256
       FROM uploads(client_id=ClientId, flow_id=FlowId)
SELECT base64encode(string=read_file(filename=vfs_path, accessor="fs", offset=int(int=Offset), length=int(int=ChunkSize))) AS Chunk
       FROM uploads(client_id=ClientId, flow_id=FlowId) WHERE str(str=vfs_path) = VfsPath
SELECT cancel_flow(client_id=ClientId, flow_id=FlowId) AS Cancelled FROM scope()
```

Observations:

- `vfs_path` in `uploads()` is a path object; compare it with `str(str=vfs_path) = VfsPath`. Joining through `uploads()` keeps a read inside the one flow even if a value is wrong.
- `Upload.Size` is wrong for a symbolic link (`/etc/os-release`: 21, the link; stored 188). Use `Upload.StoredSize`. The server-side SHA-256 of the stored bytes matched `sha256sum` on the client for all test files, including the link target.
- The offset equal to the size returns `{"Chunk":""}`; a short last chunk is returned as it is.
- `flow_results(artifact=...)` accepts a variable for the name, **but not a variable named `Artifact`**: with `--env Artifact=...` the query returns zero rows and no error (found in the real stack; the first live collection ended "done" with no tables). Any other name works; fartex uses `ArtifactName`.
- A result is read by its exact name. A single-source artifact (`Linux.Sys.Pslist`) is read by its own name. A multi-source artifact is read by `Artifact/Source` only: `Linux.Network.Netstat` alone returns nothing, `Linux.Network.Netstat/TCP4` returns the rows. `flows()` lists the exact names in `artifacts_with_results`, and only names that have rows, for example `Linux.Sys.Crontab/CronTabs`, `Linux.Sys.Crontab/Uploaded`, `Generic.Collectors.File/Uploads`, `Linux.Sys.Pslist`, `Linux.Network.Netstat/TCP4`. The collector stores the result names from that list whose artifact the profile lists under `tables`.
- Flow states seen: `RUNNING` with `start_time` 0 while the client is offline (waiting for the endpoint), `IN_PROGRESS` while the client works, `FINISHED`, `ERROR`. A flow has no structured field for the reason: only `state`, `status` and counters. On an `ERROR` flow the status can be influenced by the endpoint, so fartex reads only exact strings that the server writes. A flow cancelled with `cancel_flow` is `ERROR` with the status `Cancelled by VQL query` (exact). A flow that reaches its upload limit is `ERROR` with the status `Cancelled` and `total_uploaded_bytes` at or just over `request.max_upload_bytes` (checked live on 0.77.4, 1 MiB limit, 3 MiB file: 1050444 bytes uploaded). The collector takes `Cancelled` as a limit stop only together with those counters. The text `Upload bytes N exceeded limit M for flow F. Cancelling.` was also seen as a status in an earlier probe; it counts only when it names this flow. Any other text is a plain error, and the collection message never repeats it (it stays in the scrubbed collector log). `uploads()` lists only the files that completed. `total_uploaded_*` stay 0 until the flow finishes, so live byte progress is not available from Velociraptor; the transfer phase is counted by fartex.
- `last_seen_at` is in epoch microseconds.

## Reading small files in one call (security review, 2026-12-12)

```
SELECT str(str=vfs_path) AS VfsPath, base64encode(string=read_file(filename=vfs_path, accessor="fs", offset=0, length=int(int=ChunkSize))) AS Chunk
  FROM uploads(client_id=ClientId, flow_id=FlowId) WHERE str(str=vfs_path) IN parse_json_array(data=VfsPaths)
```

One query with the list of paths in `--env VfsPaths` (a JSON array) reads up to 32 files of at most 64 KiB each in about 1.2 s, instead of one call (about 1.1 s) for each file. The chunk length is 64 KiB + 1, so a file that is longer than the listing said shows as longer, and fartex fails that file. Files above 64 KiB, and a batch call that fails, use the one-file read. Large files stay at about 1.7 MB/s per reader; very many tiny files are now bounded by about 30 files per second. VQL has no `OFFSET` (probed: it returns nothing), so a long list cannot be paged; `ListUploads` reads at most the file limit plus one row and then stops the program.

## Finding a flow after a crash (security review, 2026-12-12)

`collect_client` takes no marker or user data, unknown artifact parameters and `env=` are dropped, and a flow request records only `creator` (the identity name, `collector`), `artifacts`, `specs` and `create_time`. So a flow cannot be searched by a marker. Done instead: the collector records the time of its intent to start a flow (`collections.start_intent_at`) before it calls `collect_client`. On a retry that finds the intent already recorded, it lists the newest flows of the client with the reader identity (`flows()` with the collector identity returns zero rows without an error). A flow is adopted when its creator is `collector`, its artifact list equals the profile's, it was created at or after the intent minus 5 seconds, and no collection holds its id. Exactly one match is adopted. More than one match: the collector cannot tell them apart, so it queues a cancel for each and fails the collection with a plain message. No match: it starts a flow. If the collection reaches its deadline before a flow is found, an orphan flow can stay on the endpoint and ends by its own timeout.

## Identity separation (security review, 2026-12-12)

- Velociraptor volumes and identities are prepared by a one-shot service, `collector-init`, which runs `fartex-collector bootstrap` from the collector image and exits. It is the only fartex service that mounts `fartex-vr-config` and `fartex-vr-data` writable, and the only one that writes `client.config.yaml` (to the volume `fartex-vr-client`) and the API identity files (to `fartex-collector-keys`). The Velociraptor server and the collector start only after it has ended with success.
- The long-running `collector` mounts `fartex-collector-keys` read-only and the evidence volume, and nothing else. Checked live with `docker inspect`: it runs, drives collections and reads results without `fartex-vr-config` or `fartex-vr-data`. The API client configuration of each identity file holds what it needs (the server address and the certificates), so the runtime collector does not need the server configuration.
- The `reader` and `transfer` identities are separate files, but in 0.77.4 both have the same effective rights (`any_query` and `read_results`; there is no narrower policy that still lets `uploads()` and `read_file` work), so the split is key hygiene and not a security boundary.
- The Velociraptor server itself writes its own data volume (`fartex-vr-data`) and reads the configuration read-only; that is its normal operation.
- A test client mounts only `fartex-vr-client`, which holds `client.config.yaml` and nothing else. The overlay `deploy/compose/dev-endpoint.yaml` is not embedded in the launcher.

## Test-only deadline override

The collector reads `FARTEX_TEST_DEADLINE_SECONDS` (1 to 3600) and, when it is set, sets the wait allowance, the grace and the timeout cap to that many seconds each; the overall deadline of a collection is then three times that value after it was requested. It exists only so that a test of the deadline does not wait about 50 minutes. It is set by `deploy/compose/dev-short-deadline.yaml`, never by `kit.yaml`, and the collector logs a TEST MODE line when it is on. Checked live with 20 seconds: a running flow whose client was paused ended as failed after 61 seconds.

## Artifacts

- Built in: `Generic.Collectors.File` (parameters `collectionSpec` as CSV with a `Glob` column, and `Root`; on Linux `Root` must be `/`, the default `C:` finds nothing), `Linux.Sys.Pslist`, `Linux.Network.Netstat`, `Linux.Sys.Crontab`, `Linux.Syslog.SSHLogin`, `Windows.System.Pslist`, `Windows.Network.Netstat`, `Windows.System.TaskScheduler`, `Windows.EventLogs.Evtx`. `Windows.KapeFiles.Targets` is not built in.
- `Windows.Triage.Targets`: one YAML file from `https://triage.velocidex.com/artifacts/Windows.Triage.Targets.zip` (see `deploy/collector/artifacts/SOURCE.txt`). A server loads it from a directory named in `defaults.artifact_definitions_directories`; after a restart `artifact_definitions()` lists it.

## Client (test endpoint)

```
velociraptor --config client.config.yaml client -v      # official image, runs as root, enrols on first contact
```

It appeared in `clients()` within about 15 seconds. The client container needs a writable `/etc` for its writeback file.

## Not verified

- A Windows endpoint, `Windows.Triage.Targets` running, and its result table names.
- Behaviour when the server restarts while a flow is in progress.
