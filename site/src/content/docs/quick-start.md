---
title: Quick start
description: Build and start the fartex portal on your machine.
---

This page covers only what works today (milestone M0). The portal is empty.
It shows no cases yet.

:::caution
Release downloads do not exist yet. There is no public `fartex` launcher
file and no published container images. Today you build both from the
source code. A one-step download is planned.
:::

## What you need

- A Docker-compatible container engine.
- Compose, the `docker compose` command.
- Git, to clone the repository.
- Port 7780 free on `127.0.0.1`.
- 20 GB of free disk space.
- 8 GB of memory given to the container engine. The check accepts 7.5 GB or
  more, because engines report slightly less than the amount you give them.
- An internet connection for the first run. The first run pulls the
  PostgreSQL image from the Docker registry. The preflight internet check is
  a warning only, but the first start fails without access to that image.

## Where it has been tested

So far fartex has been run on Windows with Docker Desktop only. The Linux,
macOS and other-engine builds exist, but they are not tested yet.

## Steps

Run these commands from a terminal.

1. Clone the repository and go into it.
2. Build the API image:

   ```
   docker build -f build/api.Dockerfile --target runtime -t fartex-api:dev .
   ```

3. Build the launcher. This writes the launcher files to the `dist` folder:

   ```
   docker build -f build/launcher.Dockerfile --target export --output dist .
   ```

4. Run the launcher file for your system, for example
   `dist/fartex-windows-amd64.exe up` or `dist/fartex-linux-amd64 up`.
   The files are named `dist/fartex-<os>-<arch>`.
5. The portal opens at `http://127.0.0.1:7780`.

If you do not want the browser to open, add `--no-open`.
If port 7780 is taken, add `--port <number>`. The number must be from 1 to
65535.

`up` first runs a preflight check. If a check fails, fartex starts nothing.
It tells you what is wrong and how to fix it.

If `up` fails after it starts, it prints the failing service and its last log
lines. Then it stops the stack. Your data stays.

If you run `up` again, fartex uses the same state and says "already running".

## Other commands

- `down` stops the stack. Your data stays.
- `status` prints one line for each service.
- `doctor` runs the preflight checks and `status`, and prints versions.
- `preflight` runs only the checks.
- `version` prints the version.

## What preflight checks

| Check | What it needs |
|---|---|
| Container engine installed | A Docker-compatible engine is on the system. |
| Container engine running | The engine answers. If not, start it. |
| Compose available | The `docker compose` command works. |
| Port free | Port 7780 on `127.0.0.1` is not in use. |
| Disk space | 20 GB free where fartex keeps its state. |
| Memory | 8 GB given to the container engine (7.5 GB or more passes). |
| Internet | Reachable. This is a warning, not a failure. |

## Planned

Everything else is planned. This includes cases, evidence, agents, the
graph and briefs. See [Status](../status/).
