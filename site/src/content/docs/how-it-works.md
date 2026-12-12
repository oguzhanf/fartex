---
title: How it works
description: The parts of fartex and what each one does.
---

fartex is built from the parts below. Only the launcher, the portal, the
API and the ledger exist today, and they are early. The other parts are
planned.

| Part | What it does | Today |
|---|---|---|
| Launcher (`fartex`) | Checks your machine. Starts and stops the stack. | M0 |
| Portal | The one screen the analyst uses. | M0, empty shell |
| API | The only thing the browser talks to. | M0, status only |
| Ledger | Keeps cases, findings, approvals and the audit trail. It is PostgreSQL. | M0, empty |
| Evidence store | Keeps original files with hashes and custody records. | Planned |
| Query | Runs SQL over event files. | Planned |
| Workers | Parse and analyze evidence with open-source tools. | Planned |
| Collection | Gathers data from machines and cloud logs. | Planned |
| Agent runtime | Runs the lead investigator and helper agents. | Planned |
| Model gateway | The only route to any AI model provider. | Planned |
| Policy and executor | Decide and carry out changes. Each change needs approval. | Planned |
| Credential broker | Keeps credentials. Other parts see only references. | Planned |
| Briefs | Drafts reports for people to review and sign. | Planned |

## Where it runs

fartex runs on your own machine with Docker Compose. Every port binds to
`127.0.0.1`. Other machines cannot reach it.

## The AI model

No AI model is set up in M0. The portal says "AI model: not configured".
