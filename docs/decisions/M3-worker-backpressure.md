# M3 worker fleet and backpressure

Status: Proposed, owner decides

## Decision

Keep PostgreSQL as the scheduler. Extend the existing jobs table for M3 analysis kinds and keep one durable deferred analysis record per eligible evidence revision. Partition work into bounded normalization and detection lanes with separately available collection control capacity. An external broker would still need PostgreSQL for admission, custody and idempotency, and would add an installer dependency. The spike compared the current queue contract and the proposed fenced, bounded PostgreSQL variant.

Start qualification at 128 queued or active analysis jobs per case, two normalizers and one scanner per installation. These are test defaults. Measure case fairness and settle installation-wide caps and byte reserves during implementation. Bound concurrent jobs, queued jobs, reserved bytes, wall time, per-record and batch bytes, buffered bytes and scratch. Enforce limits when accepting work and while reading.

## Use and changes

- [jobs.go](../../internal/ledger/jobs.go) uses `FOR UPDATE SKIP LOCKED`, orders by availability, creation and ID, increments `attempts`, and defaults to a 45-second lease and 20 claims. [collector/worker.go](../../internal/collector/worker.go) separates collection and short control operations. The [detector](../../internal/detect/worker.go) processes one job at a time. Preserve these callers.
- Legacy completion, heartbeat, retry and release match running state and worker name. A same-name reclaim lets an old attempt appear current, and a still-unclaimed expired row can accept an old completion. The generic exhaustion sweep checks expired running rows separately, leaving queued retries eligible beyond the ceiling. For M3 verify kind, running state, worker identity, generation and expiry against the database clock on heartbeat, publication, checkpoint, finish and retry. Use a monotonically increasing generation independent of counted attempts, enforce the ceiling at claim, and return explicit terminal failure on repeated failures. Bound sweep size and retry delay, with jitter. Deferral due to pressure does not count as an attempt. A worker loss is recoverable after lease expiry.
- Protect [M2 brokered leases and custody](../../internal/ledger/brokered.go) and their [restricted SQL](../../internal/ledger/migrations/0016_brokered_custody.sql). M3 workers consume authorized evidence and acquire no upstream credential or controller socket. Restrict analysis roles to allowed kinds and evidence scope at claim and again before reads and publication. Protect source permissions separately from case membership. Lease identities are assigned by the service.
- Reserve queue slots and bytes atomically with a fixed lock order and short transactions. Use a stable unique work key binding scope, evidence, stage, version and chunk. An eligible original gets an idempotent pending-analysis intent in its evidence transaction, or via a bounded indexed reconciliation of already durable evidence after a crash. Keep the original when analysis is full and show pending coverage. The deferred set remains subject to case original-byte quotas. If original storage is full, stop the read before advancing its upstream cursor. Push admission returns a typed delay and Retry-After if retryable, or a storage-full error if persistence failed. Do not acknowledge uncommitted data. Report source retention risk and coverage gaps when upstream buffering cannot be guaranteed.
- Close and sync each staged object. Use a server-owned immutable object path or exact object version, and sync the parent directory on local filesystems. In a fenced transaction, publish its manifest reference, input checkpoint and progress event. Queries read only the manifest. After a crash between file and transaction, reconcile by work key plus digest. Reclaim only provable orphans after a grace period, within bounded scratch quotas. Failed chunks do not advance coverage. Reserve ledger and evidence capacity independently from worker scratch. Memory failure cancels the attempt where possible. A cgroup kill relies on lease expiry and durable retry. Reduce batch size or suspend admission before retrying, and show a terminal gap if attempts are exhausted.
- Expose authorized queued items/bytes, oldest wait, source or collection coverage, and last committed watermark in a case snapshot. Send a coalesced typed SSE invalidation. Display “Waiting for analysis” or “Analysis paused: storage full” beside search and timeline, with the covered interval, bytes preserved and remedy. Explain when a worker was killed for memory and when the database is unreachable and progress is stale. The case remains interactive. Sources outside the actor's processing scope contribute neither counts nor timing metadata.

## Measurements

One run on Docker 29.10.1 linux/amd64. PostgreSQL 17.12 used two virtual CPUs, 256 MiB cgroup memory, no extra swap, 32 MiB shared buffers, a private volume, read-only root and no network. The fixture uses synthetic SQL and 50,000 historic completed rows. The PostgreSQL index pin is `sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9`, linux/amd64 manifest `sha256:e711be2c7ff64c9eb8883fc87571621be6caa2f943d825a49e5d20ac5b0221d7`.

| Check | Result | Scope |
|---|---|---|
| Concurrent admission | 128 admitted, 872 deferred of 1,000, 0 SQL errors, 4.009 ms mean, 1,995 transactions/s | Eight clients share one capped reservation row. No job was inserted for a deferred request. |
| Concurrent claim | 5,000/5,000 done with exactly one attempt, 6.166 ms mean, 1,297 transactions/s | Eight clients. Each transaction claims and marks one fixture job done, without worker or heartbeat time. |
| Same-identity reclaim | Owner-only completion updated 1 stale row; generation and expiry updated 0 | Attempt 1 expired and attempt 2 claimed the same job under the same worker identity. |
| Scratch full | Write failed after 8,380,416 B on an 8 MiB tmpfs, existing checksum valid, 1 publication after freeing space | Non-root helper staged ordinary fixture bytes. The partial file stayed outside publication. |
| Cgroup memory | Exit 137, Docker `OOMKilled=true` at 48 MiB with no additional swap | An isolated non-root allocator exceeded the limit. The separate SQL fixture exercised fencing. |

Product workers, real Parquet commits, PostgreSQL/WAL ENOSPC, cancellation and restart end to end, many-case fairness, live telemetry and arm64 were not measured. The queue numbers exclude parser throughput and are unsuitable for sizing the system alone.

## Commands run

Names below are abbreviated from unique disposable `fxm3queue` objects. Harnesses, synthetic fixtures, logs and image archives lived in the system temp folder. The staging script verified each registry blob digest and emitted a Docker-load archive with a prefixed tag.

~~~text
py -3 stage-pg.py fxm3queue:db
docker load -i db-image.tar
docker volume create fxm3queue-data
docker run -d --name fxm3queue-pg --network none --read-only --cpus 2 --memory 256m --memory-swap 256m --mount type=volume,source=fxm3queue-data,target=/var/lib/postgresql/data --mount type=bind,source=<temp>,target=/fixture,readonly --tmpfs /var/run/postgresql:rw,size=2m,mode=1777 --tmpfs /tmp:rw,size=8m,mode=1777 -e POSTGRES_HOST_AUTH_METHOD=trust --pull never fxm3queue:db -c shared_buffers=32MB -c max_connections=32
docker exec fxm3queue-pg psql -U <image-default> -X -f /fixture/schema.sql
docker exec fxm3queue-pg pgbench -U <image-default> -d <image-default-db> -n -c 8 -j 2 -t 125 -f /fixture/admit.sql
docker exec fxm3queue-pg psql -U <image-default> -X -f /fixture/drain-fixture.sql
docker exec fxm3queue-pg pgbench -U <image-default> -d <image-default-db> -n -c 8 -j 2 -t 625 -f /fixture/drain.sql
docker exec fxm3queue-pg psql -U <image-default> -X -f /fixture/fence.sql
docker run -d --name fxm3queue-disk --network none --user 65534:65534 --read-only --cap-drop all --security-opt no-new-privileges --memory 64m --memory-swap 64m --mount type=bind,source=<temp>,target=/fixture,readonly --tmpfs /var/lib/postgresql/data:rw,size=1m --tmpfs /spill:rw,size=8m,mode=1777 --pull never --entrypoint /bin/sh fxm3queue:db /fixture/storage.sh
docker wait fxm3queue-disk
docker logs fxm3queue-disk
docker run -d --name fxm3queue-memory --network none --user 65534:65534 --read-only --cap-drop all --security-opt no-new-privileges --memory 48m --memory-swap 48m --tmpfs /var/lib/postgresql/data:rw,size=1m --pull never --entrypoint /usr/bin/awk fxm3queue:db 'BEGIN { for (i=0; i<100000; i++) { a[i]=sprintf("%02048d",i); } }'
docker wait fxm3queue-memory
docker inspect --format '{{.State.ExitCode}} oom={{.State.OOMKilled}}' fxm3queue-memory
~~~

The admission script updates a reservation row with `admitted < 128`, then inserts from SQL `RETURNING` in the same transaction. The claim script applied the existing job order and row-lock predicate. Counts, status and attempts were read back with SQL. The scratch script wrote a marker and checksum, attempted a 12 MiB staged write with `dd`, checked the original and absence of new publication, freed the partial, then synced and renamed the retry. The first pgbench call omitted its database argument and failed before processing any workload. The successful calls used the explicit database.

The fixture PostgreSQL container and three completed probe containers were removed. The two spike images and the private PostgreSQL data volume were removed. Filtered checks found no remaining `fxm3queue` containers, images, volumes or networks.

## Licence and cost to reverse

| Candidate | Licence | Cost to reverse |
|---|---|---|
| Current PostgreSQL jobs | PostgreSQL licence, existing S4 entry | Keep legacy callers and drain or stop new kinds before reverting M3 workers. |
| Fenced PostgreSQL admission and leases | Same PostgreSQL dependency; fartex SQL uses Apache-2.0 | A broker migration needs a ledger outbox, dispatcher, broker adapter and per-kind drain or replay, plus packaging. Keeping progress and stable work IDs in the ledger preserves replay and coverage. Changing limits or lane counts takes configuration or redeployment. |

Both candidates reuse the existing PostgreSQL entry in the [S4 register](S4-licence-register.md). [PostgreSQL licence](https://www.postgresql.org/about/licence/) · [PostgreSQL 17 row locking](https://www.postgresql.org/docs/17/sql-select.html) · [Linux cgroup v2 memory controller](https://www.kernel.org/doc/html/latest/admin-guide/cgroup-v2.html#memory) · [Docker runtime limits](https://docs.docker.com/engine/containers/resource_constraints/)

