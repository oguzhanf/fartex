# M2 Kubernetes collection

**Status** Proposed, owner decides. Task 0 spike run on 2026-12-13.

## Proposed collection boundary

Register the Kubernetes API as a read-only source for one namespace. Bind the grant to the registered cluster and API destination, namespace, named pod and container, source window and collection limits. Verify the registered API peer with the cluster CA and TLS server name before sending credentials. Record the namespace UID through source registration and bind issuance to the registered service account identity and UID. A namespace, service account or peer replacement requires revalidation. Allow-list the destination at the broker and executor boundary. Disable ambient kubeconfig, proxy, redirects and fallback credentials.

Have the broker obtain a short-lived ServiceAccount TokenRequest token for the registered audience that the API server accepts. Keep the issuer, accepted audience, expiry and registered principal part of the credential binding. Use a separate issuance identity and keep the reader unable to request tokens. Bound each session by the current grant and upstream expiry. End reads on stop or access loss and preserve evidence already committed with its actual coverage. Track the upstream token lifetime separately from the broker lease. [Service accounts](https://kubernetes.io/docs/concepts/security/service-accounts/) · [TokenRequest through kubectl](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_create/kubectl_create_token/) · [API server audience configuration](https://kubernetes.io/docs/reference/command-line-tools-reference/kube-apiserver/#options)

| API group | Namespaced resource | Verbs | Scope |
| --- | --- | --- | --- |
| `events.k8s.io` | `events` | `get`, `list` | Registered namespace. Enforce approved selectors and window in the collector. |
| Core | `pods` | `get` | Explicit `resourceNames` for the approved pod names. |
| Core | `pods/log` | `get` | Same `resourceNames`. Enforce approved container, log options, time and byte bounds in the collector. |

Use one RoleBinding to the dedicated ServiceAccount. Kubernetes RBAC constrains the resource, name and verb. The connector must validate the container, parameters, UID and time window on each acquisition. Collect namespaced event records, bounded log bytes and only the pod metadata the profile permits. Allow metadata needed for lineage, including the namespace and pod identity, container name and image identity when available. Logs have a lower time cutoff and can extend beyond the approved end, so apply the upper bound before custody. Recheck pod identity around log acquisition and withhold staged logs on a change. Record gaps for unavailable, rotated or truncated logs and event retention limits. Source reads may produce audit entries and API or kubelet load. Keep acquired evidence and processing outside the source cluster. Kubernetes control-plane audit requires a separately registered export and remains a coverage gap when absent. [Kubernetes RBAC](https://kubernetes.io/docs/reference/access-authn-authz/rbac/) · [Pod log API](https://kubernetes.io/docs/reference/kubernetes-api/core/pod-v1/#read-log-pod) · [Kubernetes auditing](https://kubernetes.io/docs/tasks/debug/debug-cluster/audit/)

Gate production issuance on current namespace and ServiceAccount UIDs from a separately scoped registration identity or a signed source registration update. The namespaced reader cannot look up Namespace objects. Deny on a missing identity receipt, same-name replacement or unverified revision. Qualify the issuing identity against only the registered namespace and ServiceAccount token subresource. Verify its effective rights and prevent other token minting or TokenReview access.

Approve the upstream response bounds before contacting the source. A client-side upper time filter does not limit which log bytes the API returns. If the source cannot enforce the approved acquisition boundary, use a separately scoped export or report the profile blocked. The case view still enforces the approved event window.

## Spike setup

| Artifact | Verified pin and use | Licence and distribution implications |
| --- | --- | --- |
| kind `v0.33.0` | Linux amd64 release binary SHA-256 `aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d`, matched upstream checksum. Test driver only. | Apache-2.0. Preserve applicable licence and notices if redistributed. [Release](https://github.com/kubernetes-sigs/kind/releases/tag/v0.33.0) · [Licence](https://github.com/kubernetes-sigs/kind/blob/v0.33.0/LICENSE) |
| kind node and `kubectl` | Kubernetes `v1.37.0`, release OCI index `sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5`, Linux amd64 manifest `sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6`. The `kubectl` binary came from the node image. | Kubernetes is Apache-2.0. Bundled Debian packages and runtimes require separate notice and source-obligation review before image redistribution. [Kubernetes licence](https://github.com/kubernetes/kubernetes/blob/v1.37.0/LICENSE) · [kind base image recipe](https://github.com/kubernetes-sigs/kind/blob/v0.33.0/images/base/Dockerfile) · [Debian licences](https://www.debian.org/legal/licenses/) |
| Docker Official Image for the nested engine | Docker Engine `29.10.2`, cached OCI digest `sha256:4dda1d83098d4c558ba4699e172b396c85b8c1f93e2f7bd8ad58ab266d902b34`. Docker used `overlay2` and cgroup v2. | Moby and upstream image recipe are Apache-2.0. Review the packaged runtime, base image, and component notices and source obligations before redistribution. [Engine licence](https://github.com/moby/moby/blob/docker-v29.10.2/LICENSE) · [Image recipe licence](https://github.com/docker-library/docker/blob/master/LICENSE) · [Official image](https://hub.docker.com/_/docker) |
| BusyBox fixture image | `1.38.0-glibc`, cached OCI index `sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4`, Linux amd64 manifest `sha256:f97baa533a26513c453a362be331a43eb60214302f449c16571b23cea141dce4`. Emits a synthetic line to stdout. | BusyBox is GPL-2.0-only. Shipping the image would require the accompanying licence notices and corresponding source provisions for BusyBox and a separate review of bundled components. [BusyBox licence](https://busybox.net/license.html) · [Official image](https://hub.docker.com/_/busybox) |

Test inputs were already-cached images and the checksum-verified kind binary. The privileged runner used `--network none`, a private cgroup namespace, a single `fxm2-kind-state` volume, and a Unix socket created by its nested Docker daemon. It had no host socket or host-published ports. Cached node and fixture archives were loaded into that daemon. Kind published its API only to the runner loopback. The first attempt failed during systemd node startup with `Failed to create /init.scope control group: Structure needs cleaning`. Moving the daemon into a child of the runner's private cgroup and delegating the available controllers within that namespace resolved the error without changing host settings. The runner used synthetic fixtures, a bootstrap administrator confined to the spike, and an independent token-only reader configuration pinned to the API CA.

## Measured result

The final run exited 0. The bootstrap administrator created the test namespaces, Role and RoleBinding, a pod with a synthetic stdout line and a synthetic Secret. The API accepted a 10-minute token issued for `https://fxm2-kind.example.invalid`. All workload reads and denial probes ran as the same authenticated reader. The wrong-audience test used a second token issued to that reader for `https://fxm2-kind-wrong.example.invalid`.

```text
kind create elapsed seconds=32
Client Version: v1.37.0
Server Version: v1.37.0
fixture namespace UID df1c8234-139b-41c9-bc3b-87dccdb62998
issued for https://fxm2-kind.example.invalid, expirationTimestamp=2026-12-13T14:15:10Z
authenticated user system:serviceaccount:fxm2-allowed:reader
allowed events:
Scheduled workload
Pulled workload
Created workload
Started workload
allowed pod UID 5c95c79d-166e-4e3b-b698-03984d20965b
allowed log 2026-12-13T14:05:09.992910171Z fxm2-kind-log-canary
wrong audience denied: error: You must be logged in to the server (Unauthorized)
RBAC and audience spike PASS
```

| Request with the accepted audience token | Observed API result |
| --- | --- |
| Get `fxm2-allowed/fxm2-secret` | `Forbidden`, cannot get `secrets`. |
| List events in `fxm2-neighbor` and across the cluster | Both `Forbidden`, cannot list `events` in the neighboring namespace or at cluster scope. |
| List nodes | `Forbidden`, cannot list `nodes` at cluster scope. |
| Get a pod or its logs under an unapproved pod name in `fxm2-allowed` | Both `Forbidden`, cannot get `pods` or `pods/log` for that name. |
| Exec and port-forward on the approved pod | Both `forbidden`, cannot create `pods/exec` or `pods/portforward`. |
| Try a `kubectl patch` on the ephemeral-container subresource | `Forbidden` on kubectl's initial GET of `pods/ephemeralcontainers`. |
| Create a ConfigMap and patch the approved pod | Both `Forbidden`, cannot create `configmaps` or patch `pods`. |
| List previously permitted events after administrator deleted the RoleBinding | `Forbidden` with the same still-current token. |

Cleanup deleted the nested kind cluster, the outer runner and its named volume, and the temporary repo-local files. The outer engine had no remaining containers, volumes, networks or image tags with the spike prefix. The same seven fartex container IDs were running before and after the spike.

The outer engine created only `fxm2-kind-engine` and `fxm2-kind-state`. Inside the private engine, the `fxm2-kind` cluster used kind's default unprefixed `kind` network and an anonymous node volume. The fixture archive brought in its upstream `busybox:latest` tag before retagging, and a version probe used an autogenerated name. The prefix exception affected only disposable nested state, which was removed.

## Remaining qualification

Task 6 still needs coverage of the implemented broker and connector, token expiry and new-session denial, peer rejection, UID change handling, bounded collection and evidence custody, and permission loss during an active collection job. The tested source is a disposable Kubernetes cluster. Live clusters, other Kubernetes versions, other engines and architectures, and control-plane audit export remain untested. Keep the above images test-only unless the exact distributed artifacts pass S4 review. Take the proposed profile, credentials and source limits to the owner before feature coding.
