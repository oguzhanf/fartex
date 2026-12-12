---
title: Status
description: What works today and what is planned.
---

fartex is in early development. This page lists what works.

## Works today (M0)

- `fartex up` checks your machine, starts the stack and opens the portal.
- `fartex down`, `fartex status`, `fartex doctor`, `fartex preflight` and
  `fartex version`.
- An empty portal at `http://127.0.0.1:7780`. It shows the system state
  (Ready, Starting or Cannot reach the server) and says "No cases yet".
- A status API with a version and a database check.

## Tested so far

- Windows with Docker Desktop. This is the only setup fartex has been run on.
- The Linux, macOS and other-engine builds exist but are not tested yet.
- The first run needs internet access to pull the PostgreSQL image.

## Not available yet

- Release downloads. No launcher file and no container images are published.
  You build the API image and the launcher from the source code (see
  [Quick start](../quick-start/)). A one-step download is planned.
- Any way to open a case or add evidence.

## Planned

- Cases, a timeline and an evidence inspector.
- Evidence storage with hashes and custody records.
- Parsers and analyzers.
- Collection from machines and cloud logs.
- Agents and a choice of AI model provider.
- Approvals for response actions.
- A graph of the attack path.
- Briefs for reviewers.
- Podman support.
- An offline install bundle.
