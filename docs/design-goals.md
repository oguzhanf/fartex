# Design goals

The analyst is in the middle of an incident, short on time and sleep. Every design choice is judged by one question: does it get the analyst to the right decision sooner?

**Function over beauty. Brutal efficiency. Not ugly.** The interface must be clean and consistent, because a confusing screen costs time. It must never spend the analyst's attention on decoration.

The implementation plan refers to these goals by ID. A feature that fails its goal's check is not done.

## Deploy

| ID | Goal | Check |
|---|---|---|
| DG-1 | **One command to a working portal.** Nobody deploys tools during an incident; they respond to it. | From download to an open portal: 15 minutes or less cold, 2 minutes or less with images already present. |
| DG-2 | **No hand-edited configuration.** Defaults for everything; a first-run wizard asks only what cannot be guessed. | The wizard asks 5 questions or fewer. No file is edited by hand on the default path. |
| DG-3 | **Preflight tells you exactly what is wrong.** A missing prerequisite names itself and its fix. | Every preflight failure prints the cause and one command or step that fixes it. |
| DG-4 | **Works where the incident is.** Laptop, server, cluster, cloud, or no internet at all. | The same release installs from an offline bundle with no network access. |

## Focus

| ID | Goal | Check |
|---|---|---|
| DG-5 | **One screen, one case.** The analyst never opens another tool's console. | Zero visits to an upstream console for any required task. |
| DG-6 | **The next decision is always on screen.** A single "needs you now" queue holds pending approvals, contradictions and blocked agents, ranked by urgency and impact. | From any view, the top pending decision is visible without scrolling or navigating. |
| DG-7 | **Quiet by default, loud when it matters.** Agents summarize; only time-critical decisions interrupt. | No notification fires for an event that needs no human action. |
| DG-8 | **Never lose the thread.** Work survives a shift change, a crash or a closed laptop. | "What changed since I last looked" is one action; a new analyst can state the case status in 2 minutes. |

## Trust

| ID | Goal | Check |
|---|---|---|
| DG-9 | **Evidence is one click from every claim.** Findings, graph links and brief sentences all open the record that supports them. | No claim is shown without a working link to its evidence. |
| DG-10 | **Honest state.** Observed, inferred and possible look different. Unknowns and collection gaps are shown, not hidden. | Nothing is shown as confirmed or contained until it is verified. |
| DG-11 | **Agents are transparent co-workers.** For each agent: what it is doing, why, what it found, what blocks it. | Any agent can be stopped or redirected in one action; its reasoning for a conclusion is readable. |
| DG-12 | **Safe speed.** An approval shows the exact target, impact, reversibility and expiry in one panel. | Approving takes one deliberate action; approving a target that changed since it was shown is impossible. |

## Speed

| ID | Goal | Check |
|---|---|---|
| DG-13 | **The interface is never the slow part.** | Local interactions respond in 100 ms; common queries in 1 second; a committed finding appears on screen within 2 seconds. |
| DG-14 | **Nothing blocks.** Long operations show progress and run in the background. | No modal wait during an incident, apart from first-run setup. |
| DG-15 | **Keyboard first.** A command palette reaches everything; frequent actions have shortcuts. | Every frequent action is reachable in 2 steps or fewer from the case screen, without the mouse. |

## Clarity

| ID | Goal | Check |
|---|---|---|
| DG-16 | **Density over decoration.** Show more useful information per screen; no ornamental space or motion. | Animation is used only to show what changed. Colour carries meaning (severity, state) and nothing else. |
| DG-17 | **The graph tells the story.** It grows live, keeps its shape, highlights what is new and follows the active attack path. The whole case graph is one key away. | Adding nodes does not move existing ones; an analyst can trace the attack path from the graph alone. |
| DG-18 | **Plain words.** Labels in plain language, one term per meaning, times always with a timezone. | "Targeted", "authenticated" and "compromised" are never used interchangeably. |
| DG-19 | **Readable at 3 a.m.** Dark and light themes, one type scale, consistent spacing, high contrast. | Usable on a 13-inch laptop and on a wall display; every view passes WCAG 2.2 AA contrast. |

## Communication

| ID | Goal | Check |
|---|---|---|
| DG-20 | **Briefs write themselves; people sign them.** Drafts appear on schedule from the reviewed case record. | A reviewer sees each sentence's evidence and approves in one step. |
| DG-21 | **One set of facts at every depth.** The executive, medium and extreme outbriefs never contradict each other. | A limit stated in one level (for example incomplete logs) appears at every level that discusses it. |

## Resilience

| ID | Goal | Check |
|---|---|---|
| DG-22 | **Useful when degraded.** If the model, the network or the identity provider is down, the portal says so and keeps working. | Collection, search, the graph and human-directed response work with the model unreachable. |
| DG-23 | **Usable without a mouse or a screen.** | The graph has a table and outline equivalent with the same evidence access. |
| DG-24 | **Bring your own model.** Any AI provider can be selected, and switching is a setting. | Changing provider needs no code change. The portal shows which model each agent uses and whether that model is qualified for the role. |

## What we will not do

- Build dashboards that exist to look busy.
- Offer customization before the defaults are right.
- Require reading documentation in the middle of an incident.
- Add a feature that makes the default path slower to deploy.

## How the goals are tested

Each check above is a test in the acceptance suite or a measured step in the live lab exercise. The exercise records time to the first justified decision, time to a verified containment, the number of actions the analyst took, and whether a newcomer can take over the case.
