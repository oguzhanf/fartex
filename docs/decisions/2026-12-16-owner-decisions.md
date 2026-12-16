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

## Review and requests

- **UI.** The owner found the briefs, reports and agent roster screenshots on the private status page fine. The review covered only those screenshots.
- **Thresholds.** The owner requested [proposed M0, M5, M7 and M9 values](thresholds-proposal.md) for sign-off. No threshold is approved.
- **Lab.** The owner requested a private isolation checklist for review. Isolation is incomplete and the first live run is unapproved.
- **Containment.** The owner requested [proposed M6 rules](M6-containment-rules-proposal.md) for sign-off. No rule is approved. M6 build does not start.
