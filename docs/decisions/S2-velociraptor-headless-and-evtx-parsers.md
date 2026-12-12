# Headless Windows incident-response stack

*Research snapshot: December 12, 2026. Release and licence findings were checked against upstream sources. The commands and queries below were reviewed against documentation and source. Runtime behavior in Docker Compose and on the target Windows versions remains unverified.*

## Part A — Velociraptor headless

### Release, container, and bootstrap

**Velociraptor v0.77.4**, released **November 23, 2026**, is the latest stable release I verified. Its tagged licence is **GNU Affero General Public License v3**. The project has published an official server image since 0.77. Start with its Compose file and pin `ghcr.io/velocidex/velociraptor-server:0.77.4` by digest. Persist configuration and datastore volumes. Publish the endpoint frontend port, keep gRPC on the private Compose network, and remove the sample Compose file’s GUI port publication. The image accepts an existing server configuration and skips configuration generation when it finds one. [Release](https://github.com/Velocidex/velociraptor/releases/tag/v0.77.4) · [Tagged licence](https://github.com/Velocidex/velociraptor/blob/v0.77.4/LICENSE) · [Official image](https://github.com/Velocidex/velociraptor/pkgs/container/velociraptor-server) · [Docker deployment](https://docs.velociraptor.app/docs/deployment/server/docker/)

Generate the server configuration once and derive the client configuration from it. `--merge_file` takes a JSON Merge Patch object and `--patch_file` takes a JSON Patch operations array. Inline equivalents are `--merge` and `--patch`. Set `Client.server_urls` to the endpoint-reachable HTTPS or WSS URL, set the matching frontend identity and TLS settings, and configure the datastore on the mounted volume. For a separate adapter container, set `API.bind_address` to a container-reachable address and `API.hostname` to the Compose service name. The API docs show TCP **8001**. Check the generated configuration and configure the adapter from its actual connection string. [Configuration commands](https://docs.velociraptor.app/docs/cli/commands/config/) · [Merge and patch examples](https://docs.velociraptor.app/knowledge_base/tips/merging_config/) · [API listener configuration](https://docs.velociraptor.app/docs/server_automation/server_api/)

```sh
velociraptor config generate --merge_file deployment.json > server.config.yaml
velociraptor --config server.config.yaml config client > client.config.yaml
velociraptor --config server.config.yaml config api_client \
  --name portal-reader --role api portal-reader.yaml
velociraptor --config server.config.yaml acl grant portal-reader --role api,reader
```

The certificate’s common name identifies the ACL principal. The API YAML contains its private key, certificate, CA and connection settings. Mount it as a secret, keep the CA signing key out of the adapter, and inspect the effective policy with `acl show`. Upstream documents a server restart after CLI policy changes. Mint separate collection and evidence-transfer identities so the portal’s inventory and result reads use the narrowest credential. [API certificate and roles](https://docs.velociraptor.app/docs/server_automation/server_api/) · [ACL administration](https://docs.velociraptor.app/docs/deployment/security/)

### gRPC, permissions, and Go integration

The service is `proto.API`. Its main external entry point is server-streaming `Query(VQLCollectorArgs) → VQLResponse`. The tagged proto also defines `WatchEvent`, `Check`, `ListClients`, `CollectArtifact`, `GetFlowDetails`, `CancelFlow`, `GetTable` and `VFSGetBuffer`. Use `Query` and documented VQL as the adapter’s main contract. Upstream identifies the GUI’s REST API as internal and unstable. I found no blanket compatibility guarantee for the gRPC methods or artifact schemas across releases. Pin the server, proto and artifact definitions and check the workflow before upgrades. [API documentation](https://docs.velociraptor.app/docs/server_automation/server_api/) · [Tagged service proto](https://github.com/Velocidex/velociraptor/blob/v0.77.4/api/proto/api.proto)

The upstream Go module is `www.velocidex.com/golang/velociraptor`, with generated bindings under `api/proto`. Import the pinned bindings or generate them from the tagged `api/proto/api.proto` and its imports. Python’s `pyvelociraptor` is the officially supported external client package I verified. In Go, load the issued keypair and CA into gRPC TLS credentials and verify the API server’s pinned certificate name, commonly `VelociraptorServer`. Dial, open `Query`, receive batches and decode their JSON rows, and handle query logs and RPC errors. Open a completion stream on a separate context before scheduling, persist the returned flow ID, then reconcile terminal status before retrieving results. This sequence follows upstream examples and was **not runtime-verified** here. [Go module](https://github.com/Velocidex/velociraptor/blob/v0.77.4/go.mod) · [Official client and examples](https://github.com/Velocidex/pyvelociraptor) · [Query example](https://github.com/Velocidex/pyvelociraptor/blob/master/pyvelociraptor/client_example.py)

| Operation | ACL for the adapter |
|---|---|
| Open `Query` or watch events | `api` grants `ANY_QUERY`. |
| List clients, monitor completion, inspect flows, read result rows or enumerate uploads | `READ_RESULTS`. Use `api,reader` for this identity. |
| Schedule endpoint artifacts | `COLLECT_CLIENT` plus the selected artifact’s declared `required_permissions`. Grant the individual permissions needed. `api,investigator` is a broader convenience role. |
| Read stored bytes or hash them with the VQL below | `FILESYSTEM_READ` for `read_file()` and `hash()`, plus `READ_RESULTS` for upload enumeration and `fs` access. `FILESYSTEM_READ` can read server files beyond this flow, so isolate this credential. |
| Quarantine later | `LABEL_CLIENT` for label-driven isolation. Direct scheduling additionally needs `COLLECT_CLIENT` and the remediation artifact’s declared permissions. |

The ACL is organization-scoped. Enforce case and endpoint authorization in the portal. The v0.77.4 notes also require `DATASTORE_ACCESS` for the filestore gRPC API. The older official `VFSGetBuffer` example illustrates offset-based transfer, but its existence does not establish that a reader can run it on v0.77.4. Keep this internal-use permission out of the portal’s ACL. [ACL and permission matrix](https://docs.velociraptor.app/docs/deployment/security/) · [v0.77.4 security changes](https://github.com/Velocidex/velociraptor/releases/tag/v0.77.4) · [Upstream export example](https://github.com/Velocidex/pyvelociraptor/blob/master/pyvelociraptor/fetch_flow_uploads.py)

### VQL for one-host triage

Run these as separate queries. Bind `WantedClient`, `WantedFlow` and `WantedUpload` from adapter-controlled state. `ByteOffset` starts at numeric zero. Open the completion watch with the client filter alone before scheduling, then match its `FlowId` in Go. Use the exact two-ID filter below when the flow ID is already known. On reconnect or timeout, query `flows()` to recover state, including failed or partial collections. `last_seen_at` is in epoch microseconds. [Client inventory](https://docs.velociraptor.app/docs/server_automation/) · [Collection parameters](https://docs.velociraptor.app/vql_reference/server/collect_client/) · [Completion example](https://docs.velociraptor.app/exchange/artifacts/pages/server.monitor.flowcompletion/) · [Flow status](https://docs.velociraptor.app/vql_reference/server/flows/)

```sql
SELECT client_id AS ClientId, os_info.fqdn AS Host,
       timestamp(epoch=last_seen_at / 1000000) AS LastSeen
FROM clients()

SELECT collect_client(
    client_id=WantedClient,
    artifacts=["Windows.Triage.Targets", "Windows.System.Pslist"],
    spec=dict(`Windows.Triage.Targets`=dict(
        HighLevelTargets='["_KapeTriage"]')),
    timeout=900, cpu_limit=25, max_bytes=1073741824) AS Collection
FROM scope()

SELECT * FROM watch_monitoring(artifact="System.Flow.Completion")
WHERE ClientId = WantedClient AND FlowId = WantedFlow

SELECT * FROM flows(client_id=WantedClient, flow_id=WantedFlow)

SELECT * FROM flow_results(client_id=WantedClient, flow_id=WantedFlow,
                          artifact="Windows.System.Pslist")

SELECT vfs_path, Upload
FROM uploads(client_id=WantedClient, flow_id=WantedFlow)

SELECT base64encode(string=read_file(
           filename=vfs_path, accessor="fs",
           offset=ByteOffset, length=65536)) AS Chunk
FROM uploads(client_id=WantedClient, flow_id=WantedFlow)
WHERE Upload.Path = WantedUpload

SELECT Upload.Path AS Path,
       hash(path=vfs_path, accessor="fs",
            hashselect=["SHA256"], max_size=1073741824).SHA256 AS SHA256
FROM uploads(client_id=WantedClient, flow_id=WantedFlow)
```

Use the returned collection flow ID and select each named artifact source independently. For bytes, use the upload path returned by enumeration, decode each base64 chunk, and advance by the decoded length. Verify the final byte count and independently hash the received file in Go before committing it to evidence storage. Record the case, client, flow, original path, byte count and SHA-256. `hash()` defaults to a 100 MB limit, so set an explicit ceiling and treat a missing hash as an error. The queries are source-derived. Exact transfer behavior for compressed, sparse and resumed uploads needs an end-to-end check. [Flow results](https://docs.velociraptor.app/vql_reference/server/flow_results/) · [Upload metadata](https://docs.velociraptor.app/docs/file_collection/#enumerating-uploads-using-vql) · [Filestore accessor](https://docs.velociraptor.app/vql_reference/accessors/fs/) · [Byte reads](https://docs.velociraptor.app/vql_reference/popular/read_file/) · [Hash function](https://docs.velociraptor.app/vql_reference/encode/hash/)

### Artifacts and Windows deployment

Use **`Windows.Triage.Targets`** from the separately distributed **MIT-licensed** Triage Artifact project. `Windows.KapeFiles.Targets` stopped shipping as a built-in in 0.75. The successor uses targets sourced from the MIT-licensed KapeFiles definitions. Pin and import a reviewed artifact pack. Start with the `EventLogs` target for a smaller raw-EVTX acquisition or `_KapeTriage` for broader preservation. Add `Windows.EventLogs.Evtx` for parsed rows, `Windows.System.Pslist` for processes, `Windows.Network.Netstat` for connections, `Windows.Sysinternals.Autoruns` for autostarts and `Windows.System.TaskScheduler` for tasks. The Autoruns artifact uses an external Sysinternals tool. Review its terms separately before bundling it. [Migration notes](https://www.velociraptor-docs.org/blog/2025/2025-09-28-adaptive-collections/) · [Targets](https://triage.velocidex.com/docs/windows.triage.targets/) · [Pack repository and licence](https://github.com/Velocidex/velociraptor-triage-collector) · [EVTX](https://docs.velociraptor.app/artifact_references/pages/windows.eventlogs.evtx/) · [Processes](https://docs.velociraptor.app/artifact_references/pages/windows.system.pslist/) · [Network](https://docs.velociraptor.app/artifact_references/pages/windows.network.netstat/) · [Autoruns](https://docs.velociraptor.app/artifact_references/pages/windows.sysinternals.autoruns/) · [Tasks](https://docs.velociraptor.app/artifact_references/pages/windows.system.taskscheduler/)

Repack the matching upstream MSI with the client configuration, then deploy it through domain software distribution or an elevated install. The default service is `Velociraptor`, running as Local System with delayed automatic startup. Endpoints connect outbound to the configured frontend via HTTPS or WSS, commonly TCP **8000** for the self-signed deployment or **443** when served there. On first connection they self-enrol with their generated identity. The client configuration carries the organization nonce and the endpoint persists its identity in writeback state. Verify Server 2016 through 2025 and Windows 11 individually. I did not verify a full support matrix for these exact builds. [Windows deployment](https://docs.velociraptor.app/docs/deployment/clients/) · [Client configuration and transport](https://docs.velociraptor.app/config_reference/) · [Enrolment and security](https://docs.velociraptor.app/docs/deployment/security/) · [Installer flags](https://learn.microsoft.com/en-us/windows/win32/msi/standard-installer-command-line-options)

```powershell
velociraptor.exe config repack --msi upstream.msi client.config.yaml triage-client.msi
msiexec.exe /i triage-client.msi /quiet /norestart
```

For a one-shot **offline** run, use `velociraptor collector` to emit a sample YAML spec, select the Windows executable and artifacts, then build with `velociraptor --config server.config.yaml collector --definitions ./artifact_definitions collector-spec.yaml`. Run the resulting EXE elevated on the endpoint. Hash and transfer its collection ZIP, then use `Server.Utils.ImportCollection` or `import_collection(filename=...)` from a trusted server workflow with access to the ZIP. An X.509 container encrypted for that server can be opened during import. Keep collector and server versions aligned. [Collector CLI](https://docs.velociraptor.app/docs/cli/commands/collector/) · [Offline import](https://docs.velociraptor.app/docs/deployment/offline_collections/collection_data/)

### Operational limits and quarantine

Stream result batches. For portal pages over completed collections, `source()` supports `start_row` and `count`. Configure timeout, row and upload caps, CPU and IOPS limits. CPU and IOPS throttles do not govern external programs invoked by artifacts. Track pending transfers with `upload_transactions()` when resumable uploads are enabled. A changing file can yield inconsistent bytes if a transfer resumes mid-file. The datastore holds client and flow metadata, while the filestore holds result sets and uploads under client and organization paths. Direct reads couple the portal to layout, compression and metadata details and bypass application ACL checks. Published examples include Velocidex’s gRPC Python client and Recon InfoSec’s ZIP-to-S3-to-Timesketch workflow. [Paging](https://docs.velociraptor.app/vql_reference/server/source/) · [Resource limits](https://docs.velociraptor.app/docs/clients/artifacts/resources/) · [Upload behavior](https://docs.velociraptor.app/docs/file_collection/) · [Storage layout](https://docs.velociraptor.app/knowledge_base/tips/prepopulate_server/) · [Timesketch integration](https://github.com/ReconInfoSec/velociraptor-to-timesketch)

On Windows, adding the `Quarantine` label triggers `Windows.Remediation.QuarantineMonitor`, which uses `Windows.Remediation.Quarantine` to apply IPsec isolation and periodically reapply it. The default policy preserves server connectivity and allows DNS and DHCP so the agent can remain reachable. Removing the label causes the monitor to invoke the artifact with `RemovePolicy`. Use a separate identity for this action and verify isolation and release on a test host with the deployment’s actual DNS, proxy and routing before enabling it in the portal. [Host quarantine](https://docs.velociraptor.app/docs/clients/quarantine/) · [Monitor and policy](https://docs.velociraptor.app/artifact_references/pages/windows.remediation.quarantinemonitor/) · [Label permission](https://docs.velociraptor.app/vql_reference/server/label/)

## Part B — Linux EVTX detection workers

| Tool | Latest verified release and licence | Linux release binaries |
|---|---|---|
| **Hayabusa** | **v4.5.2**, **December 8, 2026**. `RPL-1.5`. Tagged `LICENSE.txt` title: “Reciprocal Public License 1.5 (RPL1.5)”. [Release](https://github.com/Yamato-Security/hayabusa/releases/tag/v4.5.2) · [Licence](https://github.com/Yamato-Security/hayabusa/blob/v4.5.2/LICENSE.txt) | x86-64 and AArch64, both GNU and musl. |
| **Chainsaw** | **v2.18.1**, **November 29, 2026**. `GPL-3.0-only` for packaging. Tagged `LICENCE` title: “GNU GENERAL PUBLIC LICENSE”, followed by version 3. The tagged manifest calls it `GPL3`. I found no project grant of a later-version option. [Release](https://github.com/WithSecureOpenSource/chainsaw/releases/tag/v2.18.1) · [Licence](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/LICENCE) · [Manifest](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/Cargo.toml) | x86-64 and AArch64 GNU tarballs. [Assets](https://github.com/WithSecureOpenSource/chainsaw/releases/expanded_assets/v2.18.1) |

**Hayabusa’s licence reports refer to different releases.** The v2.18.0 release notes, dated October 23, 2024, explicitly record the change from GPL-3.0 to AGPL-3.0. The December 2, 2026 v4.5.1 tag still carries AGPLv3. The December 8 v4.5.2 release and manifest explicitly switch to `RPL-1.5`. Use the release tag when recording the licence in the image inventory. [v2.18.0 notes](https://github.com/Yamato-Security/hayabusa/releases/tag/v2.18.0) · [v4.5.1 licence](https://github.com/Yamato-Security/hayabusa/blob/v4.5.1/LICENSE.txt) · [v4.5.2 manifest](https://github.com/Yamato-Security/hayabusa/blob/v4.5.2/Cargo.toml)

**Coverage and output.** Hayabusa’s `dfir-timeline` emits CSV, JSON or JSONL using configurable profiles. Standard output includes timestamp, computer, channel, event ID, level, record ID, rule title, details and rule ID. Use the `all-field-info` profile or an explicit profile with `RuleAuthor` and `EvtxFile` for provenance. Its maintained Windows rule pack includes Hayabusa detections and curated Sigma rules with concrete event channels and IDs. For mixed-channel EVTX exports, upstream documents `--enable-all-rules`. [Timeline formats and profiles](https://yamato-security.github.io/hayabusa/output/) · [Rule pack](https://github.com/Yamato-Security/hayabusa-rules) · [Mixed-channel guidance](https://github.com/Yamato-Security/hayabusa/releases/tag/v4.5.2)

Chainsaw `hunt` accepts Sigma YAML with a field mapping such as `mappings/sigma-event-logs-all.yml`, plus optional native Chainsaw rules. It emits JSON, JSONL and per-group CSV. JSONL exposes detection metadata such as timestamp, authors, name, level and Sigma metadata, alongside the source event. CSV begins with timestamp, detections and path, then adds mapping-dependent columns. Prefer JSONL for normalized ingestion. Validate the exact v2.18.1 field contract with a fixture. The tagged CLI flags were verified, while the detailed serializer was inspected on upstream’s default branch. [Tagged usage](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/README.md) · [Tagged CLI](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/src/main.rs) · [Serializer](https://github.com/WithSecureOpenSource/chainsaw/blob/master/src/cli.rs)

**Performance and maintenance.** Hayabusa v4.5.2 improved literal matching and reports about one-third less CPU time for its event-preparation step in upstream testing. Chainsaw offers `--cache-to-disk` with JSONL to trade throughput and disk I/O for lower memory. Both projects published updates close to the snapshot date, including Chainsaw’s converted-regex matching fix and Hayabusa’s HTML report security fix. A comparable large-corpus benchmark for these exact releases and equivalent rule coverage was **unverified**. Measure wall time, peak RSS, scratch usage, parse failures and matched rules on the same evidence before making a performance claim. [Hayabusa release](https://github.com/Yamato-Security/hayabusa/releases/tag/v4.5.2) · [Chainsaw release](https://github.com/WithSecureOpenSource/chainsaw/releases/tag/v2.18.1) · [Chainsaw cache option](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/src/main.rs)

**Rules and redistribution.** Both `hayabusa-rules` and SigmaHQ’s detection rules use **DRL 1.1**. Preserve supplied author credits when redistributing rules, retain rule and licence links where reasonably practicable, and carry supplied author attribution into portal matches and exported alerts. Chainsaw v2 removed SigmaHQ as a submodule. Pin a SigmaHQ snapshot separately and retain notices for any native rules and mappings you package. [Hayabusa rules licence statement](https://github.com/Yamato-Security/hayabusa-rules#license) · [SigmaHQ licence](https://github.com/SigmaHQ/sigma/blob/master/LICENSE) · [DRL text](https://github.com/SigmaHQ/Detection-Rule-License/blob/main/LICENSE.Detection.Rules.md) · [Chainsaw packaging](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/README.md)

Shipping an unmodified **Chainsaw** binary in a worker image conveys object code. Preserve notices and the GPL text and make the exact Corresponding Source available through a GPLv3 §6 mechanism. For registry distribution, provide equivalent source access alongside the image. An independent worker invoking the executable through ordinary arguments and files is a strong aggregation case under §5. For unmodified **Hayabusa**, retain its licence and notices and provide the exact upstream source alongside the image as a packaging practice. RPL §6 specifically governs Extensions you create or contribute to. It covers deployed modifications, derivative works and components needed to install or run the modified software, with source publication and notice requirements. Ordinary subprocess invocation of the pristine binary supports treating the worker as separate. The legal classification of the finished packaging remains **unverified**. [GPLv3 §§5–6](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/LICENCE) · [RPL §§1 and 6](https://github.com/Yamato-Security/hayabusa/blob/v4.5.2/LICENSE.txt)

## Decisions recommended

1. Pin Velociraptor v0.77.4 and the MIT triage pack. Start with one endpoint and raw EVTX acquisition. Commit the evidence and SHA-256 manifest before starting detection. [Release](https://github.com/Velocidex/velociraptor/releases/tag/v0.77.4) · [Triage targets](https://triage.velocidex.com/docs/windows.triage.targets/)
2. Ship **Chainsaw first** with a pinned SigmaHQ snapshot, JSONL ingestion and a source bundle. Keep a second parser interface and add **Hayabusa** if its curated coverage improves results on your corpus and the RPL packaging review clears. [Chainsaw usage](https://github.com/WithSecureOpenSource/chainsaw/blob/v2.18.1/README.md) · [Hayabusa rule pack](https://github.com/Yamato-Security/hayabusa-rules)

## Risks

- `READ_RESULTS` spans the organization and `FILESYSTEM_READ` is broader still. Keep the evidence-transfer identity isolated and enforce case authorization before each read. [Velociraptor ACL model](https://docs.velociraptor.app/docs/deployment/security/)
- Partial uploads, API drift and rule-mapping changes can alter the evidence or detection record. Pin versions and record collection status, parser version, rule revision and rule authors with each run. [Upload behavior](https://docs.velociraptor.app/docs/file_collection/) · [DRL attribution](https://github.com/SigmaHQ/Detection-Rule-License)

## Open questions

- Do enrolment, completion reconciliation and verified byte transfer pass on every target Windows build, including a domain controller and a host with interrupted uploads?
- What EVTX channels, rule coverage and peak resource usage do the two pinned workers produce on the same representative corpus?
- Does the final image inventory and source distribution satisfy the terms for the Velociraptor server, parser binaries, bundled rules and any external collection tools?