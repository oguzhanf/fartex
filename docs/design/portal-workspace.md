# Portal workspace design

This is the visual and interaction specification for the fartex portal. It applies `docs/design-goals.md` to concrete screens. It is an original design. It learns from mature operations consoles: a persistent shell, one status vocabulary, and the graph as the centre of the work.

The owner's verdict on the first portal (2026-12-12): it looked like a bare admin table. This document replaces that look.

## 1. Principles

1. **The case is the workspace.** One persistent shell; the analyst never leaves it during a case (DG-5, DG-8).
2. **The graph is the centre**, not a tab among tabs. Tables and panels are views onto the same objects (DG-17).
3. **One status vocabulary.** A colour, a shape and a word always mean the same thing on every screen (DG-10, DG-18).
4. **Dark first, dense, calm.** Colour appears only where it carries meaning (DG-16, DG-19).
5. **Keyboard first.** Everything reachable from the command palette (DG-15).
6. **Honest liveness.** A pulse only on things really running; a freshness stamp on every stream; stale data stays on screen, marked stale (DG-10, DG-22).
7. **Nothing decorative.** No illustrations, gradients, animation for its own sake, or web fonts.

## 2. Shell

```
+------+---------------------------------------------------------------+
| rail | context bar (44px)                                            |
|      +-----------------------------------------------+---------------+
| 216  | main canvas                                   | inspector     |
| px   |  (graph, or a table view)                     | (380-560px,   |
| or   |                                               |  resizable,   |
| 48   +-----------------------------------------------+  closable)    |
|      | lower panel (activity / table), resizable     |               |
+------+-----------------------------------------------+---------------+
| status strip (26px)                                                  |
+----------------------------------------------------------------------+
```

- **Rail.** 216px; collapses to 48px icons with `Ctrl+B`; state is remembered. Top: product mark and name. Group "Cases": the case list and the open case. Group for the open case: Workspace, Evidence, Findings, Collections. Only sections that work are listed; nothing is shown as "coming soon". Items show a count where a count is useful and an attention badge when something needs the analyst. Bottom: signed-in operator, sign out.
- **Context bar.** Inside a case: case ref as a mono chip, title, state pill, time since the case was opened, and the live indicator. Right: command palette field (`Ctrl+K`), primary actions for the case (Collect, Add evidence).
- **Main canvas.** Workspace view: the graph on top, a lower panel with tabs (Activity, Evidence, Findings, Collections) that can be resized or collapsed (`Ctrl+J`). Section views (Evidence, Findings, Collections) show the same tables full height.
- **Inspector.** Opens on the right for whatever is selected, in the graph or in a table. It never navigates away. `Esc` closes it. Width is resizable and remembered.
- **Status strip.** Always visible: connection state with freshness ("Live, updated 2 s ago"), collection service state, AI model state, count of running collections, UTC clock. Transient notices (file added, copied) appear here for a few seconds; they never push content.

## 3. Visual language

Colours are CSS custom properties. Dark is the default; light follows `prefers-color-scheme: light`.

| Token | Dark | Light | Use |
|---|---|---|---|
| `--bg` | `#0b0e14` | `#f4f5f7` | app background |
| `--surface` | `#11151d` | `#ffffff` | rail, panels, cards |
| `--surface-2` | `#171c26` | `#f0f1f4` | table header, hover, inputs |
| `--canvas` | `#0d1118` | `#eceef2` | graph background |
| `--border` | `#232a37` | `#d9dce3` | hairlines |
| `--text` | `#e6e9ef` | `#14171c` | primary text |
| `--text-2` | `#9aa4b5` | `#4d5666` | secondary text |
| `--accent` | `#5b9dff` | `#1f5fd1` | selection, focus, links |

Text contrast is at least 4.5:1 for `--text-2` on `--surface`. Minimum text size is 12px.

**Status tones.** One map, used everywhere. Each tone renders as a pill: 14% tint background, 28% tint border, saturated text, with a leading glyph so colour is never the only cue.

| Tone | Hue (dark) | Glyph | Means |
|---|---|---|---|
| neutral | `#8a94a6` | ○ | open, queued, not configured |
| active | `#5b9dff` | ◐ (pulses only while truly running) | running, collecting, transferring, live |
| ok | `#3ecf8e` | ● | done, verified, ready, no inconsistency found |
| wait | `#e5a93d` | ◔ | waiting, partial, stale, reconnecting |
| bad | `#f0616d` | ▲ | failed, inconsistent, unreachable, offline |
| critical | solid `#e5484d`, white text | ◆ | critical severity only; the only solid fill |

Severity uses the same map: info and low are neutral, medium is wait, high is bad, critical is critical.

**Shape and type.** 1px borders; radius 6px (controls), 8px (panels), 4px (chips). No shadows except the palette and menus. System UI font at 13px for body and tables, 12px for chips and captions, 15px semibold for titles. System monospace for refs, hashes, times, paths and counts, with tabular numerals. Spacing on a 4px scale. Table rows 30px; table header 28px, sticky.

**Icons.** Simple inline SVG line icons, 16px, drawn for this project. Each object kind has one icon and one shape (section 4).

## 4. The graph

The graph shows what the case contains and how it is connected. In M1a and M1b it shows provenance: endpoints, collections, evidence and findings. Later milestones add the entities found in evidence (hosts, accounts, processes, files, network peers) and attack-path edges, in the same canvas.

- **Engine.** Sigma.js with Graphology (both MIT), loaded as a separate chunk only when a graph is shown. It must stay smooth with 5,000 nodes.
- **Node kinds**, each with its own shape as well as colour: case (hexagon), endpoint (square), collection (diamond), evidence (circle), finding (triangle, coloured by severity). Later kinds get new shapes, never a reused one.
- **Node state.** A ring in the status tone: active (pulsing ring while running), wait, bad. Certainty of a finding or a later inferred edge: solid for observed, dashed for inferred, dotted for possible.
- **Labels.** Short name beside the node (host name, file name through `showText`, finding title), hidden below a zoom threshold except for selected, hovered and attention nodes. Level of detail: dots when zoomed out, labelled shapes when zoomed in.
- **Edges.** Thin, low contrast, directed; labelled only on hover or selection ("collected from", "produced", "supports").
- **Layout.** Deterministic and stable. Provenance flows left to right in columns: endpoints, collections, evidence, findings. A node keeps its position when new nodes arrive; new nodes take free slots and carry a "new" marker until seen. Large sibling sets (more than 12 evidence items from one collection) fold into one group node with a count; selecting it expands it.
- **Interaction.** Click selects and opens the inspector. Selecting highlights the node's upstream and downstream path and dims the rest. `f` fits the view; `+` and `-` zoom; `/` focuses graph search (by name, hash prefix, ref); filter chips toggle kinds and severities; a legend lists shapes and tones. Arrow keys move the selection along edges.
- **Equivalent without the graph.** Every node is also a row in a table in the lower panel; selecting either selects both (DG-23).
- **Empty case.** The canvas says in one line what will appear and offers the two first actions (Collect, Add evidence) as buttons.

## 5. Tables and inspector

- Tables are dense: 30px rows, sticky header, sortable columns, a filter field (`/` when the table has focus), zebra off, hairline rows. Refs and hashes are mono chips with a copy action; a hash shows its first 16 characters and the full value on hover and in the inspector. Times show UTC as `HH:MM:SS` with the date when not today, and the relative time beside it ("3 min ago"); the exact RFC 3339 value is in the title.
- All times in the portal are UTC and say so once per view. No view mixes time zones.
- The inspector has a fixed header (icon, kind, name, ref chip, state pill) and sections separated by hairlines: Properties, Custody or Progress, Related (links that select the related node), Raw (collapsed mono block). Actions sit in the header as labelled buttons, never icon-only without a tooltip and an accessible name.
- Downloads use the `download` attribute in the same tab. No extra tab opens.

## 6. Command palette and keys

`Ctrl+K` opens the palette: jump to a case, a section, an evidence item (by name or hash prefix), an endpoint; run an action (New case, Collect, Add evidence, Sign out). Arrow keys and Enter; `Esc` closes.

Global keys: `Ctrl+B` rail, `Ctrl+J` lower panel, `g` then `c` case list, `g` then `w` workspace, `g` then `e` evidence, `g` then `f` findings, `g` then `o` collections, `c` collect, `u` add evidence, `?` key list. Keys never fire while typing in a field.

## 7. States

- **Live.** Status strip shows "Live, updated N s ago". The pulse appears only on running collections and on the live dot.
- **Stale or offline.** The strip turns to the wait or bad tone and says "Reconnecting" or "Offline since HH:MM UTC". The canvas and tables stay visible with a thin tone-coloured top border and the label "Showing data from HH:MM:SS UTC". No full-width banner pushes content down.
- **Loading.** Skeleton rows of the right height; the graph shows the last known graph or a one-line "Loading".
- **Errors.** Said in plain words where the problem is, with what to do. Never a raw error object.

## 8. Budgets

Initial JavaScript at most 200 kB uncompressed. The graph chunk loads on demand and is at most 260 kB. First render of the case screen at most 1 second on a warm start; selection feedback within 100 ms; a 5,000-node synthetic graph pans and zooms without visible stutter (DG-13).
