# M3 event lake writer and query boundary

**Status** Proposed, owner decides

**Decision.** Write immutable Parquet with `parquet-go` in the static Go normalization worker. Embed DuckDB in a separate query-only service using prepared bindings. Confine CGO to that service if the Go driver is selected. Keep DuckDB CLI as the measured subprocess comparator and a fallback only if an adapter can bind the same typed requests without accepting caller SQL. The preferred combined service was not timed. The measurements isolate the pure-Go writer, subprocess scan of its output, and the embedded query engine over DuckDB-written Parquet.

## Candidates

| Candidate | Fit | Licence and cost to reverse |
|---|---|---|
| DuckDB v2.0.1 CLI in a separate container | A static Go adapter starts the trusted CLI over stdin/stdout. The spike exercised a fresh CLI process per fixed query. A product adapter must enforce scoped typed requests, and avoid CLI commands or SQL fragments from callers. Ship the correct libc and dependencies inside a dedicated image. | MIT, keep the notices. Reversing the subprocess transport entails replacing the adapter, revisiting expiry and cancellation, then proving path policy and latency again. Reuse existing Parquet. [Tagged licence](https://github.com/duckdb/duckdb/blob/v2.0.1/LICENSE) |
| `duckdb-go/v2` v2.20001.0 with embedded DuckDB v2.0.1 | A Go process uses `database/sql` and the native engine. The measured binary needs CGO and a dynamic loader on Linux. That makes it a fit for the dedicated query runtime, while an in-process API embed would change the normal Go build and put native memory faults in the API failure domain. | MIT, keep driver, binding and engine notices and review exact linked dependency grants. To reverse, replace the query adapter and the CGO image and rerun parity, containment and latency tests. Existing Parquet stays readable. [Driver licence](https://github.com/duckdb/duckdb-go/blob/v2.20001.0/LICENSE) |
| `parquet-go` v0.33.1 with DuckDB for queries | Separate write and read failure domains. Pure-Go writer batches 4,096 rows, uses Zstd and a tested 122,880-row group limit, and keeps the normal build `CGO_ENABLED=0`. DuckDB scans committed Parquet using the narrow boundary. | Apache-2.0 for `parquet-go`, MIT for DuckDB. Carry both sets of notices. A writer switch needs schema, compression and readback parity tests, with a new generation rebuilt from originals when a layout or mapping change requires it. Old Parquet generations and custody references can remain readable. [Writer licence](https://github.com/parquet-go/parquet-go/blob/v0.33.1/LICENSE) |

See the [S4 licence register](S4-licence-register.md) for pins and redistribution review. Placement interprets the implementation plan's embedded DuckDB as embedding in the private query service. Owner confirmation is needed before adding that service or a native runtime to the Kit image bundle.

## Measured, Linux amd64

Docker 29.10.1, one vCPU, cgroup v2, 512 MiB memory with no additional swap, read-only root, UID:GID `65532:65532`, dropped capabilities, no network, 56 MiB `/tmp` and a disposable lake volume. Go 1.26.12. The official Go base's Linux amd64 OCI manifest digest was `sha256:e3f6547f673c938b5f12db74f18a76c619f4c424cdd2939a56fd8b49d18e169c`. The DuckDB Linux amd64 CLI archive checksum was `b676268be4d39e4e41a904442c9796c9914e645cc085c7505f048f2c992b5eca`.

Deterministic Windows-style counts use seven columns with one increasing source timestamp, eight recurring Windows event IDs, three channels, 1,024 generated hosts, 2,500 generated users, unique synthetic command strings and messages, and a literal marker every 113 rows. CSV was 96,507,484 bytes at 1M and 985,075,320 bytes at 10M. The two DuckDB writers consume pre-generated local CSV. The pure-Go writer generates the same typed rows inside its timed path and has no CSV parse step. All timed writes include staging, close, file sync, rename and directory sync. Ingest is one observation for each cell. Cgroup `memory.peak` includes page cache and subprocesses, so it measures charged memory and does not quantify heap or process RSS alone.

| Rows | Write and query lane | Ingest s | Rows/s | Parquet bytes | Write / query peak MiB | Time range median / max ms | Equality median / max ms | Literal substring median / max ms |
|---:|---|---:|---:|---:|---:|---:|---:|---:|
| 1,000,000 | CLI write + CLI scan | 1.172 | 853,525 | 2,135,677 | 157.7 / 51.1 | 319.2 / 402.2 | 336.8 / 354.3 | 359.3 / 393.5 |
| 1,000,000 | CGO write + embedded scan | 1.191 | 839,312 | 2,135,677 | 164.8 / 62.1 | 34.1 / 299.3 | 31.6 / 41.7 | 76.3 / 84.1 |
| 1,000,000 | Pure-Go write + CLI scan | 0.651 | 1,535,627 | 2,653,535 | 46.9 / 48.2 | 352.3 / 504.4 | 347.6 / 360.1 | 426.5 / 562.5 |
| 10,000,000 | CLI write + CLI scan | 9.023 | 1,108,246 | 21,097,830 | 512.0 / 55.2 | 329.7 / 362.6 | 365.1 / 397.3 | 777.0 / 802.4 |
| 10,000,000 | CGO write + embedded scan | 8.843 | 1,130,901 | 21,097,830 | 313.9 / 64.6 | 39.9 / 302.0 | 56.8 / 67.1 | 468.3 / 473.8 |
| 10,000,000 | Pure-Go write + CLI scan | 6.184 | 1,617,117 | 26,372,480 | 74.1 / 48.9 | 347.7 / 496.2 | 425.2 / 497.2 | 761.3 / 839.0 |

Each scan used seven repeats per shape and checked every result. The 1M and 10M count vectors were `1000/977/8850` and `1000/9766/88496`. The ranges cover a fixed 1,000-second interval, one generated host and a literal command-line marker. CLI timings include spawn and settings; the embedded timings include opening/configuring an in-process database per query. The first embedded range query is visible in the maxima. Filesystem cache could carry between writes and reads. These are count scans, with no cold-cache enforcement, JSON pages, IPC, authorization, competing workers, EVTX decoding, OCSF normalization or realistic payload entropy. Preserve those differences when evaluating the one-second analyst response goal.

### At the resource limit

| Probe | Result |
|---|---|
| 10M high-cardinality distinct query, 96 MiB cgroup, DuckDB 32 MiB memory and 48 MiB spill maximum | All three read lanes stopped at the spill cap, status 1, cgroup peak 96 MiB and zero OOM kills. The normal 10M CLI writer also reached its 512 MiB cgroup ceiling and finished under reclaim. |
| Same distinct query, 64 MiB cgroup, DuckDB limit kept at 320 MiB | Each lane hit 64 MiB peak and the kernel killed the engine once. The CLI wrappers reported exit 1 and Docker `OOMKilled=true`; the driver wrapper reported exit 137 and `OOMKilled=true`. Treat child death and engine errors distinctly from zero results. |
| 10M write, 32 MiB cgroup, DuckDB limit 20 MiB | CLI and CGO failed on a roughly 30.5 MiB allocation with status 1 and no OOM kill. Pure Go was killed (137, one OOM kill), leaving a `.pending` file. All three final paths were absent. |

Reserve process memory outside DuckDB's own budget, set a bound on writable spill and distinguish retryable pressure from a failed job. The product worker must publish only after file and directory sync under the ledger lease. Recover or sweep staged leftovers without advancing a watermark. The spike checked filesystem staging, not a product manifest or lease transaction. [DuckDB memory settings](https://www.duckdb.org/docs/2.0/configuration/overview)

## Query configuration, verified and planned

Both CLI and embedded driver allowed the selected Parquet file (1,000,000 rows) and denied 6/6 checks: a CSV outside the lake, an unlisted CSV within the lake, loading `httpfs`, reenabling external access, exporting to another path, and attaching another database. The settings applied to one in-memory engine per request. Files in the allowlist and SQL statements were trusted fixture literals. The checks exercised the engine and container settings, not a request parser or arbitrary SQL safety boundary.

```sql
SET threads=1;
SET memory_limit='320MiB';
SET temp_directory='/tmp/lake-spill';
SET max_temp_directory_size='48MiB';
SET autoinstall_known_extensions=false;
SET autoload_known_extensions=false;
SET allow_unsigned_extensions=false;
SET allow_community_extensions=false;
SET allow_persistent_secrets=false;
SET allowed_paths=['/lake/approved.parquet'];
SET enable_external_access=false;
SET lock_configuration=true;
```

For the product, build images without external extensions and writable extension caches, use a read-only process root and an isolated no-egress query worker, and mount only the authorized derived files for a request, with a private size-bounded spill location. Authorize the opaque case and evidence manifest IDs before resolving paths. Use exact server-generated immutable paths, reject symlinks and verify scope and generation before returning a response. Set the allowlist before disabling external access. Accept a bounded request with named time-range, exact-value or literal substring filters, an allowlisted field enum, deadline, cursor and page size. Use parameter bindings for scalar values and internally formed SQL from fixed templates. Give the worker no raw evidence mount, database credentials, general file API, cloud identity or runtime socket. Use authenticated private IPC and a request deadline enforced outside the query process. Verify cancellation, escape resistance, parser limits and resource partitioning again when this interface exists. [DuckDB security guidance](https://duckdb.org/docs/preview/operations_manual/securing_duckdb/overview)

## Packaging and commands

The pure-Go binary was built for amd64 and arm64 and neither had a requested ELF program interpreter. The amd64 scratch smoke wrote 10,000 rows and 34,686 bytes successfully. The Linux GNU amd64 CLI and CGO binary request glibc; the amd64 CLI used `libstdc++`, `libm`, `libgcc_s` and libc. The amd64 and arm64 musl releases also request a dynamic loader. The scratch amd64 CLI failed without its loader, and arm64 execution of both CLI and Go binary hit `exec format error` on this engine. No native arm64 or emulated runtime results, arm64 CGO compile, static native DuckDB build, multi-arch release, prepared-bind IPC, or protected live-lab workload was measured. M3 needs pinned multi-arch runtime images for the isolated native engine and a native arm64 qualification lane.

The benchmark tools and logs ran from system temp. A Python wrapper verified the public OCI manifest and blob SHA-256 values, assembled a rootfs tar and ran `docker image import` to `fxm3lake-base:go126` with a spike label. This avoided pulling a foreign image tag into Docker. The release archive was checked with `Get-FileHash -Algorithm SHA256`. `build.sh` ran the following in that isolated toolchain container. A final optional ELF inspection command in the build exited 127 due to an absent inspection utility after the binaries had compiled. A separate `readelf`/`ldd` run verified the resulting binaries.

```sh
CGO_ENABLED=0 go build -trimpath -o cli .
CGO_ENABLED=1 go build -trimpath -tags duckcg -o cgo .
GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o cli-arm64 .
```

The detached harness ran `bench.py` and `limited.py` under Python in system temp. It created `fxm3lake-data` once, then ran these invocation forms for each size and engine. `<mode>` was `fixture`, `bench`, `search`, `safety`, `limit` or `limitedwrite`; the lake mount was read-only for query and safety probes. The harness captured `docker wait`, `docker logs` and `docker inspect --format` exit and OOM status, and the container scripts read `memory.max`, `memory.peak` and `memory.events` before exit. The CLI adapter invoked `/spike/duckdb -bail -list -noheader :memory:`. The driver used `sql.Open("duckdb", "")`, one connection and the same setup and scan SQL.

```sh
docker volume create fxm3lake-data
docker run -d --pull never --name fxm3lake-<lane> --network none \
  --user 65532:65532 --cap-drop ALL --security-opt no-new-privileges \
  --read-only --memory <cap> --memory-swap <cap> --cpus 1 --pids-limit 96 \
  --tmpfs /tmp:rw,nosuid,nodev,noexec,size=56m,mode=1777 \
  --mount type=volume,src=fxm3lake-data,dst=/lake \
  --mount type=bind,src=<system-temp-spike>,dst=/spike,readonly \
  fxm3lake-base:go126 /bin/sh /spike/run.sh <mode> <engine> <count> <engine-cap>
docker wait fxm3lake-<lane>
docker logs fxm3lake-<lane>
docker inspect --format 'exit={{.State.ExitCode}} oom={{.State.OOMKilled}}' fxm3lake-<lane>
```

Fixture generation wrote typed CSV in the same order as the pure-Go generator. Both DuckDB writer paths used `COPY` from explicit typed CSV columns to Parquet with Zstd and `ROW_GROUP_SIZE 122880`. All scans used `SELECT count(*) FROM read_parquet` with fixed time-range, equality or `contains` predicates. Stress used `count(DISTINCT command_line)`. Scratch images were imported with the spike label and an explicit `linux/amd64` or `linux/arm64` platform and tested in read-only containers. The compiler, runtime and corpus remained separate from the repository product builds.

Cleanup removed the 33 named `fxm3lake` containers, its three imported images, its data volume and its build network. Prefix-filtered listings for all four object types returned empty.
