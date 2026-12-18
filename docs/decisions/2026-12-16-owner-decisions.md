# Owner decisions and review requests, 2026-12-16

Only the items explicitly decided below have owner approval. All other choices remain provisional, awaiting owner. No milestone exit was granted.

## Decisions

- **Graph.** Use [Cytoscape with fartex’s own label layer](S6-graph-renderer.md). Allow a separate lazy graph chunk. The measured increase over Sigma 3 is about 349 KB raw / 114 KB gzip. Keep the 190,000-byte entry chunk limit. The other 25 M4 Task 0 choices remain open.
- **Release 1.0.** Linux amd64, Linux arm64, Windows 11 with Docker Desktop and macOS with Docker Desktop each require their own install and exit evidence.
- **Signing.** The owner generates and holds an offline Ed25519 key pair and supplies only the public key. The private key never enters the repository, a log, model context or any agent. The public key has not been supplied. Trust roots remain unset and all eight M1e installer findings remain open.
- **Database restore.** Cancel every restored pending or approved request. The analyst must request and approve again with a fresh preview. Implementation is a separate task.
- **Delegation.** Claude agents may perform only the independent security review and the M3 rendering-safety browser test. All other agent work stays on Codex.
- **Licences.** The owner accepted the seven [S4 register](S4-licence-register.md) entries for OpenTelemetry Go core, log, metric and trace, and the distroless cc-debian12, golang and rust images.
- **Housekeeping.** Deletion was authorized only for the eight named untracked scratch folders and two named private temporary copies in the request. Execution is recorded separately in the private progress notes.

## Earlier review and requests

- **UI.** The owner found the briefs, reports and agent roster screenshots on the private status page fine. The review covered only those screenshots.
- **Thresholds, lab and containment.** The owner requested threshold and M6 proposals and a private isolation checklist for review. The decisions below supersede those requests.

## Decisions (second set)

- **Release signing format.** “minisign (Recommended)”. Use minisign as the only release signature format. Move Go trust verification in `internal/release/trust.go` to minisign in a later code task. The owner generates the pair offline and supplies only the public key, still outstanding. The private key never enters the repository, a log, model context or any agent.
- **Custody keys.** “Separate container (Recommended)”. Use [Option A](custody-service-split-proposal.md), a separate custody-signer container with its own login and key over a local socket. Resource limits, timing of broker and approval key isolation and retention or rotation of the custody signing key remain open.
- **Older backups restored into a newer release.** “Migrate on restore (Recommended)”. The newer release restores and upgrades the older backup in one step. This replaces the current refusal and is not yet implemented.
- **Thresholds.** “Accept all as starting values (Recommended)”. Adopt the [whole table](thresholds-proposal.md) for M0, M5, M7 and M9. Record each later change and its reason and keep the original results.
- **Spend caps.** “Approve these caps (Recommended)”. USD 10 for role qualification, USD 20 for the M5 exit including repeats, USD 5 each for live exercises A, B and C, USD 50 total per candidate. The caps authorize no spending. Each exercise needs a dated quote showing expected and maximum spend before the owner gives the go-ahead.
- **M6 actions that may enter qualification.** “A1 Isolate Windows host (Recommended)”, “A2 Disable AD account”, “A3 Revoke Entra sessions”, “A4 Stop Windows process”. All start disabled. A3 stays fixture-only until Entra is qualified. Each live trial needs separate owner approval.
- **M6 rules.** “Accept as proposed (Recommended)”. Adopt [B1–B5, D1–D6 and V1–V4](M6-containment-rules-proposal.md). The M6 build may start. Fresh authentication for A3 and a clean restart for A4 are acceptable recovery paths. Every live trial still needs owner approval.
- **Lab.** On 2026-12-16 the owner said “do not isolate the lab or anything like that for now”. Until the owner says otherwise, no lab isolation work, lab network change or live ARTEX run. All lab-dependent work, including M6 live trials, live exit tests and M9 live exercises, is blocked. No failure or exit pass is recorded.

2026-12-17 — owner approved go-ldap (github.com/go-ldap/ldap/v3, MIT) for the AD account-disable adapter, fixtures only.

> Add github.com/go-ldap/ldap/v3 (MIT) and its licence notice; build the AD account-disable adapter on fixtures only.

2026-12-17 — owner approved one live ARTEX exercise against idlab machines without lab isolation. The owner said: "dude it'ws fine I ran artext on my home network before it found nothing to exploit", then chose:

> Do you approve running ARTEX against the idlab machines without isolating the lab first (ARTEX's own scope setting is the only limit), with fartex watching and collecting only? — "Yes, idlab only"

Scope: ARTEX scope limited to the idlab address range; one exercise of about ten minutes against one lab endpoint; no lab network change; fartex observes and collects only (no containment). The defender's model provider and spend cap are still to be named by the owner ("I'll tell you"); no model-backed run starts before that. Containment live trials (M6) still need their own approval.

2026-12-17 — owner named the defender's model provider for the first live exercise: abliteration.ai, model `abliterated-model-large-v2`, through the OpenAI-compatible gateway adapter. The key is held in an owner-only file outside the repository. Owner spend approval: "you can use 10 usd from this" — USD 10 total for route qualification with synthetic input plus the first live idlab exercise.

2026-12-17 — owner direction on remaining work and test scope:

> generate a minisign key yourself, fix all issues security or otherwise, do not extend the test too much you can close on certain aspects of testing like entra nad others if you are confident on the code and there are no two ways about it. do a code review to close most things and we'll get feedback if anything breaks from users on github that make use of this

Consequences:
- The orchestrator generates the release minisign key pair. The secret key and its password stay in an owner-only folder outside the repository; only the public key is committed.
- All open security and non-security items are fixed.
- Where a gate needs an environment that is not available (for example a live Entra tenant, Mac, Windows 11, arm64, Kubernetes, GPU or a screen reader) and the code path is unambiguous, the gate may close on fixture tests plus an independent code review. Each such closure is recorded as "closed by review, not live-verified" in the milestone's As-built note and in the final report. Gates with real doubt stay open.
- Live containment trials and making the repository or site public still follow their own approvals.

2026-12-18 — the owner will run the ARTEX side of the live idlab exercise separately. The fartex project does not configure, target or start ARTEX. fartex prepares only its defensive side (stack, collector enrolment on the chosen endpoint, qualified model routes, spend cap) and analyses whatever the owner's exercise produces.
