# fartex

fartex is open-source, defensive, AI-assisted incident response. It gives an
analyst one portal. Bring your own AI model provider.

## Status

fartex is in early development. It is not ready for real incidents.

- Milestone M0 works. One command starts an empty portal.
- Everything else is planned: cases, evidence, agents, the live graph and
  briefs.

## Try it

You need a Docker-compatible container engine, Compose, and Git. Port 7780
must be free on `127.0.0.1`.

1. Clone this repository and go into it.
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
5. The portal opens at `http://127.0.0.1:7780`.

Add `--no-open` to keep the browser closed. Add `--port <number>` to use
another port. Use `down` to stop the stack. Your data stays.

So far fartex has been run on Windows with Docker Desktop only.

## Principles

- Purely defensive. No hack-back.
- A human approves every change to a monitored system.
- Evidence integrity: originals are kept with hashes and custody records.
- No commercial-only components.

## Licence

Apache-2.0. See `LICENSE` and `NOTICE`.

## Documentation

The documentation site is being set up.
