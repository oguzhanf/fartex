# Separating custody from remote collection

**Status — provisional, awaiting owner** · Applies to the entire document. No implementation or deployment is authorized.

## Current layout

The kit gives one container both database logins, the custody signing seed, the broker key and the reach approval verification key. It mounts the broker, collected evidence and restricted evidence volumes there too. The container has a 512 MiB memory limit and one CPU (`deploy/compose/kit.yaml:98-134`).

The process opens the connector login, loads the approval key when serving and starts the broker (`cmd/fartex-connectors/main.go:119-176`). It opens the custody login, builds the Ed25519 signer and runs custody alongside the SSH and Kubernetes connectors (`cmd/fartex-connectors/main.go:221-263`). Separate database roles therefore share a process that parses remote input. A failure that gives someone control of that process could also give them control of custody records.

## Option A · Separate custody service

Add one container with its own user, configuration file, health check and database connection. Move the custody login, seed and both evidence write mounts out of connectors. Keep the broker key and connector login with connectors. Both services would still need approval verification under the current design.

Use a private Unix socket on a shared runtime volume. Accept only capture, checkpoint and finish requests with size limits. Custody would check the active attempt and policy independently, hash incoming bytes, build records itself and sign them. Give it no source network access. This protects the signing key and stored files from the parser. A connector could still supply false bytes where the source provides no independent proof.

**Cost and rollout.** Higher effort. Stream data with bounded buffers and measure peak memory and CPU on the smallest kit before setting limits. Pause collection, drain work, change mounts and start custody first. Preserve key references and volume contents. Restore the matching ledger, files and protected key material together. Recreate the socket at startup.

**Tests.** Check access from each container, reject stale attempts and duplicate requests, interrupt a transfer, restart custody and verify restored records from before and after the upgrade.

## Option B · Verify signatures in the database

Keep one connector container and all existing secret files and mounts. Add a trusted public key registry and require database verification of the exact record and attempt on every custody write. This rejects unsigned or altered records even if application checks are skipped. It leaves the parser able to sign new records and change evidence files.

**Cost and rollout.** Medium effort if the supported database image can verify Ed25519. Otherwise a custom image and ongoing maintenance may outweigh the savings. No extra service memory, but each write costs database CPU. Benchmark collection on the smallest kit. Migrate the schema, load trusted keys and validate old records before enforcing checks. Include historical public keys in backups and restore verification support before loading records.

**Tests.** Check valid and altered records, unknown keys, replay across attempts, key rotation and restoration on a clean kit.

## Recommendation and owner questions

Choose A to keep signing authority out of the remote parser. Consider B later as a second check. Neither option isolates the broker key or removes the shared approval key from connectors.

- Is one more container acceptable, and what memory and throughput limits must it meet?
- Should broker and approval key isolation be part of the same release?
- Should the upgrade retain the signing key or rotate it and preserve the previous public key for verification?
