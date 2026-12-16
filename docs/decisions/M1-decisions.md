# M1 decisions (2026-12-12)

Sources: `S2-velociraptor-headless-and-evtx-parsers.md`, `S4-licence-register.md`, `S3-S7-model-access-and-site.md`.

1. **Chainsaw first, not Hayabusa.** Hayabusa changed to RPL-1.5 on 2026-12-08 (v4.5.2). Its terms for shipped packaging are unclear, so it is not added without the owner's decision. Chainsaw (GPL-3.0-only) ships unmodified in a worker image and runs as a subprocess, with notices and a source offer. The parser sits behind an interface so a second engine can be added.
2. **Velociraptor is driven through its own CLI, not linked.** The adapter runs `velociraptor --api_config <file> query ... --format jsonl` as a subprocess inside a container built from the official image. fartex code does not import the AGPL Go module or its generated bindings. This keeps the project's own licence choice open.
3. **Velociraptor v0.77.4, pinned by digest**, with the MIT triage artifact pack (`Windows.Triage.Targets`). Its GUI port is never published. Three API identities: read, collect, evidence transfer.
4. **Docker Desktop is not a requirement.** The product requires "a Docker-compatible container engine". Podman support moves from M8 to M2.
5. **Model access is operator-supplied.** fartex ships with no model access. The owner's own Claude access is used only in the owner's own deployment. Every provider is reached with API credentials, never a consumer subscription.
6. **Sign-in for the Kit profile:** the launcher prints a one-time sign-in link. No password to choose, no configuration (DG-2). Single sign-on arrives with the Team profile.
7. **M1 is built in four parts**, each with its own plan: M1a ledger, sign-in and evidence store; M1b collection through Velociraptor; M1c detection, graph and case screen; M1d model gateway and read-only lead investigator.
8. **Development does not wait for the lab.** M1b is developed against a Linux Velociraptor client in a container and M1c against public sample event logs. The lab host and the live ARTEX run are needed only for the M1 exit test, which is blocked by the [2026-12-16 lab hold](2026-12-16-owner-decisions.md). No isolation work, network changes in the lab or live ARTEX runs until the owner says otherwise.
