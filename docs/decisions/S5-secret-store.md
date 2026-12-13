# S5 Secret store

**Status** Proposed, owner decides. Spike run on 2026-12-13.

## Recommendation

Use OpenBao as the first Kit candidate if Task 2 proves protected local unlock, fenced recovery and a safe launcher rollback. OpenBao provided scoped tokens with expiry, explicit revocation and a working encrypted snapshot restore. It brings substantially more image bytes, a separate service and an unseal and recovery workflow. Keep access to OpenBao behind the broker. Preserve the embedded AES-GCM option if those deployment and recovery checks fail. Its small footprint comes with responsibility for authorization, lease handling, encrypted storage, crash recovery, rotation and backups.

Use a credential-free normal backup. After a normal restore, re-enter credentials and obtain new approvals. Treat a credential-store snapshot as separate operator-controlled recovery material. Restore it with worker egress blocked and no issuer or worker service running. Start in deny-by-default recovery mode. Rotate the broker identity, reconcile or revoke previously issued credentials and verify upstream denial where possible. Invalidate prior jobs and grants and require current bindings and fresh approvals. Keep the recovery generation or authorization outside the restored state. A complete rollback that also replaces that authority requires independent operator re-enrollment and source-side rotation. An old OpenBao token became usable again after a snapshot restore in this spike.

Changing stores after rollout requires migrating or re-entering secret material, rotating issuer and recovery identities, clearing live sessions, invalidating old grants and requalifying installer rollback and recovery. Keep approved connections and credential revisions behind the same broker contract. Keep the case ledger and evidence custody independent of the backend.

The independent review requires the broker to retain both store tokens and secret material. A store token's lifetime controls access to the store. A source-issued credential and an established source session have independent lifetimes. Qualify expiry and denial at the source, and report residual access when denial cannot be verified. During isolated OpenBao recovery, revoke or invalidate restored client, broker, issuer and bootstrap token lineages before reopening store access. Test the old token against the reopened store and verify that a fresh broker identity works. The owner still needs to choose the local unlock trust boundary and who may release or rotate recovery material.

## Candidates and test conditions

- **OpenBao v2.7.3.** The upstream release page and GHCR tag list showed this as the current stable release on the spike date. The exact image was `ghcr.io/openbao/openbao@sha256:ba4b133eb9586630024e71a617e66f37f29cc3534cdd46a6233e098ceded8dc9`. Its Linux amd64 manifest was `sha256:b9418c63e2185157d8ee8689a8a93265d5aadad677d6320156172bd42ad3b10b`. OpenBao is MPL-2.0 at the upstream tag. Its image also contains third-party packages. [Release](https://github.com/openbao/openbao/releases/tag/v2.7.3) · [Registry tags](https://github.com/openbao/openbao/pkgs/container/openbao/versions?filters%5Bversion_type%5D=tagged) · [Tagged licence](https://github.com/openbao/openbao/blob/v2.7.3/LICENSE)
- **Embedded AES-256-GCM.** A temporary Go 1.26.12 standard-library process in a scratch image. It used a 32-byte generated key in a separate protected volume and `cipher.NewGCMWithRandomNonce` with a version label as associated data. It synced a mode-0600 staging file, renamed it and synced the parent directory. The store held two synthetic bindings. A volatile token map enforced a single path, absolute expiry and revocation. A missing or invalid key left the service sealed. This was a spike, with no production broker code added. [Go licence](https://github.com/golang/go/blob/go1.26.12/LICENSE) · [GCM API](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce)
- **Runtime.** Docker Engine 29.10.1, Linux amd64. Each candidate ran with a read-only root filesystem, all capabilities dropped, no-new-privileges, a non-root UID and an internal network. There were no published ports. The client ran on the same network. The staged images used `--pull never`. The network reported `Internal=true`; a client connection to a reserved off-network address failed. The spike used local HTTP on this network for synthetic data. A production deployment needs authenticated, encrypted transport and a verified peer.

## Measurements

One completed run per candidate is shown. Startup starts before the Docker command and ends on the first expected health response. Bootstrap starts from the stated initial condition. Other times include the client or container command overhead. Idle is a single `docker stats --no-stream` memory reading after the expiry check. Image size is Docker's reported `.Size`; compressed registry layers and local archive bytes are included separately.

| Check | OpenBao | Embedded AES-GCM |
| --- | --- | --- |
| Image size | 274,520,363 bytes reported by Docker. Published amd64 compressed layers total 80,134,759 bytes. | 8,711,205 bytes reported by Docker. Scratch tar 6,062,080 bytes. Stripped executable 6,054,050 bytes. |
| Cached start | 840 ms to listening, uninitialized HTTP 501. | 744 ms to unlocked HTTP 200 after initialization. |
| One-command bootstrap, no questions | 8,746 ms from listening, including Raft initialization, unseal, two fixture writes and policy provisioning. | 826 ms including a transient container, key generation and fixture encryption. |
| Idle memory | 24.78 MiB. | 2.215 MiB. |
| Restart and unlock | 1,598 ms to sealed HTTP 503 after restart. Another 378 ms from submitting the retained share to active HTTP 200. Fixture read passed. | 839 ms from restart command to HTTP 200 with key volume attached. Restored ciphertext without the key returned HTTP 503. |
| Scoped issue and revoke | 1,285 ms for issue, positive read, scope denial, revoke, denied read and second issue. An 8-second token read its own path (200); the other path was denied (403). After revocation (204) and after expiry of the second token, reads returned 403. | 1,189 ms for the same sequence. Own path 200, other path 403, revoke 204, revoked and expired reads 403. Both tests waited nine seconds for the second token. |
| Backup | 197 ms, 19,993-byte Raft snapshot. | 825 ms, 98-byte ciphertext copied. Unlock key stayed on its separate volume. |
| Restore into fresh storage | 17,843 ms, including fresh initialization, attempted standard restore, forced restore and re-unseal. A different seal made standard restore return 400. Forced restore returned 204. The original share unlocked it and the fixture read returned 200. | 3,104 ms, including copy, missing-key start and restart with the original key. Fixture read returned 200. |
| Rollback | A separate 120-second token returned 403 after explicit revocation. Restoring the snapshot taken before revoke made the same token read again (200) within that lifetime. | Leases were process memory only. The restore probe used a newly issued token. Replay of an old token and an external credential were unmeasured. |
| Offline | All measured API operations succeeded with cached images and the internal network after the startup and restore adjustments below. | All measured operations succeeded with a cached scratch image and the same internal network. |

## Commands and observed failures

The spike containers, volumes, network and image tags were removed. Local harness files and staged image archives remain in the untracked `.fxm2-bao/` directory because approval for file removal failed. These commands show the container controls and the API operations the harness ran. Registry staging queried GHCR for `2.7.3`, checked the index, selected its Linux amd64 manifest and verified its SHA-256 and every referenced blob. It created a Docker image archive with only the `fxm2-bao:2.7.3` tag. It did not pull or tag an upstream-named object on the engine.

```sh
docker load --input bao.tar
docker network create --internal fxm2-bao-net
docker run -d --name fxm2-bao-server --pull never --network fxm2-bao-net \
  --read-only --cap-drop ALL --security-opt no-new-privileges --user 100:1000 \
  --mount type=volume,source=fxm2-bao-data,target=/openbao/file \
  --mount "type=bind,source=$HCL,target=/run/bao.hcl,readonly" \
  --entrypoint /usr/bin/bao fxm2-bao:2.7.3 server -config=/run/bao.hcl
docker restart fxm2-bao-server
docker stats --no-stream --format '{{.MemUsage}}' fxm2-bao-server
docker image inspect --format '{{.Size}}' fxm2-bao:2.7.3
```

The HCL used single-node Raft at `/openbao/file` with node ID `fxm2-bao-node`. It advertised the internal server name with ports 8200 and 8201. The listener bound port 8200 for local HTTP. The bootstrap helper passed the request bodies to `docker exec -i fxm2-bao-client curl -sS --connect-timeout 1 --max-time 25 --noproxy '*' -K -` on stdin. It kept synthetic tokens and the unseal share in memory. The single-share setup only measured the workflow.

| Operation | Request or configuration |
| --- | --- |
| Bootstrap | `PUT /v1/sys/init` with shares and threshold both 1, then `PUT /v1/sys/unseal` with the share. `POST /v1/sys/mounts/fxm2` with type `kv`, then `POST /v1/fxm2/a` and `/v1/fxm2/b` with synthetic material. `PUT /v1/sys/policies/acl/one` with read on only `fxm2/a`. |
| Issue and deny | `POST /v1/auth/token/create` with policy `one`, TTL and explicit maximum TTL `8s`, no default policy and no renewal. `GET /v1/fxm2/a` and `/v1/fxm2/b` with that token. `POST /v1/auth/token/revoke`, then retry the allowed path. Issue again, wait nine seconds and retry. |
| Backup and restore | `GET /v1/sys/storage/raft/snapshot` into the client's private tmpfs. For restore, start the server with fresh storage, initialize and unseal. Submit the snapshot body to `POST /v1/sys/storage/raft/snapshot`, then `/v1/sys/storage/raft/snapshot-force` under the synthetic recovery administrator. Unseal with the original share and verify reads. [Raft API](https://openbao.org/docs/api/system/storage/raft/) · [Token creation](https://openbao.org/docs/commands/token/create/) |
| Embedded | Run `CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -ldflags='-s -w' -o spike spike.go` in the cached `golang:1.26.12-bookworm` image with `--network none`. Make a scratch root tar with the binary and private directories owned by UID 10001. Use `docker import --change 'ENTRYPOINT ["/spike"]' --change 'USER 10001:10001' embedded.tar fxm2-bao-embedded:spike`. Run the same hardened Docker options with named mounts at `/state`, `/key` and, for backup and restore, `/probe`. Invoke `init`, `serve`, `backup`, or `restore`. The probe used `GET /health`, `POST /issue/a`, `GET /read/a`, `GET /read/b` and `POST /revoke`. Restart the service and check its health. Use `docker stats --no-stream` and `docker image inspect` as above. |

OpenBao's stock entrypoint with `BAO_LOCAL_CONFIG` exited 1 when it tried to write `/openbao/config/local.json`. Starting the binary directly with a mounted read-only config worked. The selected Raft directory used a writable volume owned by the container user. Setting `disable_mlock = false` exited 1. This pin reports that it removed mlock support and directs operators to disable or encrypt swap. The working config used `disable_mlock = true`. No host setting changed. Qualify the engine's actual swap protections before shipping. [Tagged entrypoint](https://github.com/openbao/openbao/blob/v2.7.3/.release/docker/docker-entrypoint.sh) · [Installation hardening](https://openbao.org/docs/install/#post-installation-hardening)

A four-second client timeout cut off the first bootstrap during Raft election. The server subsequently reported initialized and sealed. A one-step launcher needs a bounded readiness check and must reconcile this state without issuing a second bootstrap. A fresh disposable run used a 25-second API timeout. Both snapshot restore routes returned 500 with a read-only `/tmp`. The restore run succeeded with `--tmpfs /tmp:rw,nosuid,nodev,noexec,uid=100,gid=1000,mode=0700,size=16m` while the root filesystem stayed read-only. Size the recovery scratch space for the snapshot being restored.

The embedded process needed writable store and key volumes at bootstrap. The prototype has a two-file initialization boundary. A crash between writing the key and ciphertext can leave a partial setup that must fail closed and be reconciled. The one-step benchmark did not inject that failure. A mounted plaintext unlock key was enough to restart the demo. Qualify a protected local key source and a separately held recovery identity before adopting it.

## Limits

The token checks covered reads of synthetic store bindings. Source-issued credentials, revocation at a source, active session closure, broker-only credential access, TLS, audit and secret leakage were untested. The probe held the bootstrap root token and one share only for recovery measurement. Root-token retirement, split recovery custody, atomic installer rollback, crash consistency, expiry across restart, source identity provider outages, performance distributions, Podman, other architectures and a full offline Kit install were unmeasured.
