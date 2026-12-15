# S6 Graph renderer under load

**Status.** provisional, awaiting owner

Compare three production-shaped portal builds on the same growing synthetic case. Keep the current renderer until the owner decides. Requirements 11 and 12 govern the unified portal and live graph. The follow-up research favours Sigma.js with Graphology and includes Cytoscape.js as a comparator. The workspace names Sigma.js and describes hover-only relationship captions. S6 informs the renderer choice and the owner's standing rule governs labels. Every relationship line has a nonblank label, every visible line has a visible label when the button is on, and the button hides those captions when off. The inspector, table and accessible relationship names retain their text in either state. [Owner requirements](../owner-requirements.md) · [Implementation plan, M4 and S6](../implementation-plan.md#research-spikes) · [Portal workspace, graph](../design/portal-workspace.md#4-the-graph)

## Candidates

| Candidate | Pin and licence | Comparison |
|---|---|---|
| Current portal | `sigma@3.0.3`, `graphology@0.26.0` and `graphology-types@0.24.8` under MIT. The first-party React cards, label overlay and camera are Apache-2.0. | Keep the existing renderer and adapt only the shared benchmark contract. Also run the untouched baseline as a diagnostic and record any failed parity check, including existing label culling. [Portal manifest](../../web/portal/package.json) · [Current renderer](../../web/portal/src/graph/GraphView.tsx) · [Label control](../../web/portal/src/graph/RelationshipTools.tsx) · [Sigma licence](https://github.com/jacomyal/sigma.js/blob/sigma%403.0.3/LICENSE.txt) · [Graphology licence](https://github.com/graphology/graphology/blob/0.26.0/LICENSE.txt) · [Project licence](../../LICENSE) |
| Sigma.js upgrade | `sigma@4.0.6` under MIT. Pin any compatible Graphology dependencies and review the resolved tree. | Use the supplied positions, fixed camera and equivalent edge/label rendering through a separate adapter. [Sigma licence](https://raw.githubusercontent.com/jacomyal/sigma.js/sigma%404.0.6/LICENSE.txt) · [Sigma documentation](https://www.sigmajs.org/docs/) |
| Cytoscape.js | `cytoscape@3.35.1` under MIT. | Use the Canvas path with preset positions and the same camera and edge/label requirements. An optional accelerated mode, if approved, gets its own recorded configuration and run. [Cytoscape licence](https://github.com/cytoscape/cytoscape.js/blob/v3.35.1/LICENSE) · [Preset layout](https://js.cytoscape.org/#layouts/preset) |

These are evaluation pins. Use independent resolved locks, review all runtime dependencies and retain notices under the [S4 licence register](S4-licence-register.md) before adding a product dependency. The baseline and upgrade are different versions of the same renderer. Keep the adapter boundary independent of capture, replay and evidence access. Changing renderer should require replacing the adapter and requalifying visuals, input, recovery and performance. Any required replacement of the shared layout or inspector interaction increases reversal cost and belongs in the decision.

## Synthetic workload

Implement `scripts/test/s6/generate.mjs` as a pure generator. Start with 10 groups of 50 nodes (500). Append 5 complete groups (250 nodes) once per second for 18 updates, finishing at 100 groups (5,000 nodes). Use integer arithmetic, zero-based indices and fixed emission order. Emit canonical UTF-8 JSON Lines, with one initial snapshot followed by one delta per update, and record its SHA-256. Inputs are synthetic and contain opaque IDs and generic display text. This injects the projection at the browser boundary to measure rendering independently of API paging, eligibility and ingestion.

1. In group `g`, give each node the ID `n-(50g+i)` using the decimal result. Emit local indices `0` host, `1..3` accounts, `4` group, `5..19` processes, `20..39` files and `40..49` peers. Display the generic kind and its synthetic ordinal. Emit groups and nodes in ascending order.
2. For each group, emit the following directed edge families in the order shown and ascend within each range. Use `e-k` for the global edge ordinal `k`. For each account `a` in `1..3`, emit `0 → a` as “has account” then `a → 4` as “is member of”. For each process `p` in `0..14`, emit `0 → 5+p` as “runs process” then `5+p → 1+(p mod 3)` as “runs as”. For each file `f` in `0..19`, emit `5+(f mod 15) → 20+f` as “writes file”. For each peer `q` in `0..9`, emit `5+q → 40+q` as “connects to”. For each `g > 0`, emit one outgoing “connects to” line from its peer `40` to host `0` of the preceding group. Expect 66 edges per group and 99 bridges at the final snapshot, for 6,699 edges.
3. For `k mod 10` of `0` use possible, for `1` or `2` use inferred, and otherwise use observed. Every edge has a synthetic evidence ID. Inferred and possible edges also carry a reasoning ID and generic explanation. Use solid, dashed and dotted strokes for observed, inferred and possible respectively and expose the same words in the inspector. Highlight the path from host `0` of group `1` through its process `5` and peer `40` to host `0` of group `0`. Select process `5` of group `1` as the selection and focus sentinel. Add a small untimed parity fixture with concurrent relationships for the same endpoints, overlap in clock bounds, and text with inert markup characters.
4. Supply the same integer layout slots to the three adapters. The group origin is `(1440 × (g mod 10), 1560 × floor(g/10))`. Add local x offsets `0, 220, 440, 660, 880, 1100` for host, account, group, process, file and peer respectively. Local y is `68 × (i - firstIndexOfKind)`, measured downwards. Use the independent rectangle `(0, 0)–(14400, 15600)` as the fixed reference frame, including for the first 500 nodes. Native renderer transforms must reproduce the common camera mapping. Keep this fixed-slot fixture in a test build and exercise the actual layout path with a second add-only integration fixture in M4.
5. Use the graph's add-only update route and production-shaped rendering path, with the fixture transport and measurement hooks confined to the test build. At every update keep the sentinel selected and focused. Compare fixed-camera screen positions and world coordinates and detect implicit camera changes. For a labels-on/off pair keep the same per-frame set of drawn relationships. In both camera views, process the highlighted path first, then other lines in edge-ID order. Admit a line where a 12 CSS pixel caption centred at one of `1/2`, `1/3` or `2/3` of its onscreen line fits the viewport without overlapping a node or accepted caption. Accept the first placement that fits. Report the admitted, omitted and grouped counts. Use the same admission mask in both label modes and report its CPU cost separately from glyph drawing. Record an additional untimed unmodified product-toggle pass with its native admission policy. Require path access via labelled edges and expansion controls. A line with no visible label in labels-on mode fails parity, including during motion or at low zoom.

## Run protocol

- Use one reviewed Linux x86-64 headless Chromium image digest and matching Playwright package lock. Serve only synthetic fixture routes and static assets on the runner's loopback. Record browser and Node versions, architecture, CPU class and allocated cores, memory limit, device pixel ratio, browser arguments, image and asset digests, and the actual graphics backend. Use the same graphics mode for each candidate comparison. Software-rendered WebGL results are a separate envelope from graphics hardware qualification. Declare unsupported initialization or fallback explicitly and retain those rows. [Playwright container documentation](https://playwright.dev/docs/docker)
- Use a 1280 × 800 CSS pixel graph viewport, device pixel ratio 1, dark theme and reduced motion. Center the growth and focused stage viewport on `(1250, 650)` world units at `0.42` CSS pixels per unit. Also run the 5,000-node stationary stage with initial centre `(7200, 7800)` at zoom `min(1248/14400, 768/15600)` for a whole-frame view. In an untimed evidence pass, repeat checks in light theme and at the wall-display viewport chosen for M4. Reset browser process, data and preference storage between trials. Run one unscored warm-up for each candidate/mode, then five scored repetitions. Run candidates serially in cyclic order (baseline, Sigma upgrade, Cytoscape, then rotate the starting candidate each repetition), alternating which label mode runs first. Warm the static assets within each trial before measuring warm navigation. Measure labels on and off from separate fresh runs with identical input and initial selection, seeded using the same analyst button. Exercise the actual button again in the untimed parity pass.
- Drive one continuous growth run and separate stationary stage runs for each repetition. In growth, release each delta at `t0 + n × 1000 ms` from an independent controller, record actual release and receipt order, retain late samples, and wait for every delta to be applied. Keep the camera fixed for the first 500 ms of each interval, then dispatch a pan from viewport fraction `(0.50, 0.50)` to `(0.60, 0.55)` in five equal pointer steps spaced 40 ms apart, followed by one wheel event at the endpoint. Alternate its signed vertical delta between `+120` and `-120` CSS pixels and reverse the next pan. Return to the saved camera before the next fixed-camera interval. For each stationary case size of 500, 2,500 and 5,000 nodes, start that snapshot at the same camera and collect 10 seconds idle, 10 seconds alternating the same pan/zoom trace at one-second intervals, then 10 seconds idle. Include a separate scripted path selection and inspection at each size. Report a phase change and its late frames even if it crosses the next input time. Fail the run as incomplete if any required sample, frame epoch, candidate build or fixture count is missing.
- Timestamp the app's input and update receipt with `performance.now()` and record the first matching render epoch after the renderer and overlay both complete. For warm case startup, warm the same build's assets in the fresh browser, navigate to the case, and measure from the navigation entry's start to the first painted case shell and graph containing the initial fixture. Exclude a placeholder or loading state. Time click-to-selection, wheel-to-zoom and button-to-caption feedback. In the fixture, report synthetic delta receipt to rendered finding and fixture response to visible search result as separate local timings. M4 integration measures authoritative ledger commit to visible finding and real request to common query result. Use a Chromium trace in a separate run to check the relationship of the marks to composited frames. Collect raw intervals from consecutive animation callbacks during each timed window and record milliseconds, p50/p95/p99 and maximum (nearest-rank percentiles). Record input, admitted and drawn node and line counts, presented frames and missed frames from the trace along the same action path. Retain trace and screenshot sequences for visual review. Keep screenshots, forced garbage collection and trace collection out of the timed runs. Timing distributions supplement individual acceptance observations.
- Sample coordinates immediately before and after each applied add-only update. For `S = beforeIDs ∩ afterIDs`, report mean displacement `sum(hypot(xAfter-xBefore, yAfter-yBefore) for each ID in S) / |S|` in layout units, plus the maximum and count of moved or missing prior IDs. Use exact integer layout coordinates before renderer conversion. With the camera fixed, compare projected CSS pixel positions and check that the camera, selected IDs and retained-node set stayed fixed. Record viewport movement caused by test input in its own phase.
- Run a separate memory pass with the identical workload and timing stages. Sample Chromium `Runtime.getHeapUsage.usedSize` and `backingStorageSize` for the page isolate and the worker targets used by that candidate. Sample cgroup v2 `memory.current` every 250 ms for the entire disposable run, including renderer/GPU subprocesses and runner overhead, and record `memory.peak` at the end. Record the blank-page baseline, final idle value, time-series maximum and deltas in bytes. After the run, close the graph to the same shell, force garbage collection on the same targets if supported, wait two seconds, and record retained size against the corresponding post-GC baseline. Mark unavailable counters with a reason. Container memory and JavaScript heap leave hardware graphics allocations unaccounted for. [Chromium heap protocol](https://chromedevtools.github.io/devtools-protocol/tot/Runtime/#method-getHeapUsage)
- Measure label cost per paired repetition, phase and size. A timed build hook wraps relationship label placement plus drawing with `performance.now()`. Report relationship label work per frame, p50/p95, stored/drawn label and line counts, and the labels-on minus labels-off differences in frame-time p95, worst update-to-render interval and peak bytes. Keep node caption policy, camera path, selection, filter and eligible line set identical. In the untimed pass record relationship IDs when lines and their onscreen glyph runs are actually drawn. With the actual product button on, assert set equality on every presented frame between onscreen line IDs and nonempty caption IDs. With it off, assert an empty caption set and verify inspector/table language remains. Script a known visible path so an empty graph fails the check. Cover normal graph, cards, compact shapes, low zoom, expanded groups and a selected/hovered line. Check screenshots for clipping, overlap and contrast, and show them to the owner.
- Build separate production-equivalent portal bundles using the existing build toolchain. Apply `web/portal/scripts/check-size.mjs` to each production candidate `dist` before adding any fixture hooks. Count initial JavaScript as the full entry, preload and transitive static closure. Apply the graph limit to the existing `GraphView-*.js` counter. Report the complete graph-only JavaScript closure as well, excluding files charged to entry, for owner review of any split. Verify that no graph JavaScript is fetched before a graph opens. Report uncompressed on-disk bytes for gates and retain asset filenames and hashes. Continue measuring other candidates when a size gate fails.

## Pass checks and owner decisions

| Check | Pass condition and source | Result |
|---|---|---|
| Add-only layout and story | No prior node moves on insertion, so mean and max displacement are both zero layout units. An analyst can trace the attack path from the graph alone. Use the M4 exit test for the independent analyst's two-minute case status check. [DG-17 and DG-8](../design-goals.md) · [M4 exit test](../implementation-plan.md#milestones) | Zero displacement for all probes. Story open. |
| Responsiveness | Local interactions including selection respond within 100 ms. Common queries take at most 1 second and a committed finding appears within 2 seconds. The browser fixture checks the local component of these limits. Qualify the full query and commitment intervals in M4 against the real API and ledger. [DG-13](../design-goals.md#speed) | Local failures for both Sigma probes. API and ledger open. |
| Workspace performance | Warm case first render within 1 second. The 5,000-node synthetic case pans and zooms without visible stutter. Give the owner the motion recording alongside the frame-time data. [Workspace budgets](../design/portal-workspace.md#8-budgets) | See warm startup and gaps below. Hardware open. |
| Package size | Initial JavaScript at most 190,000 bytes under the existing build gate, including its headroom beneath the workspace's 200 kB ceiling. Graph JavaScript lazy and at most 260,000 bytes. [Current size gate](../../web/portal/scripts/check-size.mjs) · [Workspace budgets](../design/portal-workspace.md#8-budgets) | Current build passes. Both alternatives fail GraphView. |
| Semantics, relationship toggle and access | With labels on, every drawn line has its own readable relationship label. With labels off, line captions are hidden and the evidence/reasoning navigation and relationship text remain available in the graph inspector and equivalent table and outline. Verify distinct certainty patterns and words, dark/light WCAG 2.2 AA contrast, and keyboard access. Frequent actions take no more than two steps from the case screen. Show screenshots to the owner before closing UI work. [DG-9, DG-10, DG-15, DG-19 and DG-23](../design-goals.md) · [Workspace graph and colours](../design/portal-workspace.md#3-visual-language) | Sigma 4 fails visual parity with unlabelled native lines. The untouched portal fails at low zoom. |

The sources specify no numeric p95 frame-time, memory ceiling or label-cost limit. The owner decides any such limits and the representative CPU, memory, GPU and display envelope. Publish comparative distributions and the visible-stutter assessment while those limits are open. Prefer the current adapter if it meets the gates and the alternatives offer no meaningful analyst benefit. An alternative that fails a governing gate needs a fix and rerun before selection.

| Candidate, SwiftShader | Fixed-slot layout | Local feedback, 5,000 focused | Warm startup, 5,000 focused | Size | Semantics and access |
|---|---|---|---|---|---|
| Current portal / Sigma 3 | Pass | Fail | Pass in probe | Pass | Native low zoom fails. Probe partial |
| Sigma 4 | Pass | Fail, also late synthetic findings | Fail | Fail | **Fail** — unlabelled native lines |
| Cytoscape | Pass | Pass on tested selection, wheel and button | Pass in probe | Fail | Probe partial |

## Evidence, 2026-12-15

This is a synthetic comparison. No renderer or benchmark envelope has been selected. The [S4 register](S4-licence-register.md) covers all three MIT pins. The [spike](../../scripts/test/s6/) uses the portal lock for Sigma 3, independent locks for the alternatives, and the browser harness lock for Playwright Core 1.66.0. The build receipts include versions, licence files, integrity values and asset hashes. No dependency or hook enters the shipped portal.

### Still audit, 2026-12-16

All 36 original focused PNGs matched the SHA-256 manifest. There were 24 unique hashes and exactly 12 byte-identical pairs, each pairing 2,500 with 5,000 nodes for one candidate, theme and label setting. No duplicates crossed candidates. With light theme and labels on at 5,000 nodes, Sigma 3 and Cytoscape differed at 6,644 of 1,296,000 decoded pixels.

The [S6 workload](#synthetic-workload) fixes layout slots, camera and line admission to make the same relationships comparable across candidates (steps 4–5). Later groups fall outside the fixed focused view at 0.42 CSS pixels per world unit. At both sizes the probe counts 130 nodes in view and admits 88 shared lines. Source references below are relative to [the probe](../../scripts/test/s6/).

- Sigma 3 and Sigma 4 draw WebGL dots and apply their native cameras. The adapter sets `hidden: true` on Graphology edges and requests both native label types off (`sigma3.js:1–4`, `sigma4.js:1–4`, `sigma.js:8–36`).
- Cytoscape draws Canvas dots and applies native pan and zoom. Its preset graph hides edges and supplies no node labels (`cytoscape.js:4–30`).
- The shared Canvas 2D layer checks projections, admits lines, draws strokes, arrowheads and the selection ring, and paints relationship captions when enabled. The original focused dots have no names. The shared layer draws names on parity cards and compact shapes (`adapter.js:72–171,232–236`).

The six supplementary untimed 5,000-node stills use labels on in light and dark themes. Run `--mode detail` with a separate `--out` directory and keep the PNGs in `.private/status-page/shots/s6-<candidate>-detail-<theme>.png` (`run.mjs:135–138,237–243`). At centre (2320, 144) and 2.6 CSS pixels per world unit, the dots remain native and the shared canvas reserves space for synthetic fixture names beneath them (`generate.mjs:12–20`, `adapter.js:11–14,48–70,101,163`). These views are outside the original receipt and timed workload.

**Sigma 4 fails visual parity.** The original `s6-sigma4-5000-labels-on-light.png` shows faint extra unlabelled native lines and tiny dots. In Sigma 4.0.6, `baseEdgeStyle` reads the `isHidden` state for visibility. The Graphology `hidden: true` attribute does not set that state. The wrapper supplies settings only (`locks/sigma4/package-lock.json:1396–1398`, `sigma4.js:4`, `sigma.js:23`).

All three renderers ran, so renderer absence invalidates no rows. No timings were rerun. The shared checks cannot establish native edge or label parity. All original coverage and qualification limits remain.

### Build evidence

Bytes are raw / gzip, summed per file. The deltas are against the untouched portal built from the same snapshot. The gate counts the GraphView file. The broader static closure also charges shared case code outside entry, so it is an upper bound on incremental loading when a case is already open.

| Candidate | Entry | Lazy GraphView | GraphView added | Graph static closure excluding entry | Size gate |
|---|---:|---:|---:|---:|---|
| Sigma 3.0.3 | 189454 / 61909 | 224035 / 60859 | 0 / 0 | 373172 / 106043 | Pass |
| Sigma 4.0.6 | 189454 / 61909 | 500871 / 130602 | +276836 / +69743 | 649998 / 175795 | Fail graph |
| Cytoscape 3.35.1 | 188955 / 61762 | 573230 / 174481 | +349195 / +113622 | 722357 / 219670 | Fail graph |

Typechecking and Vite succeeded for all variants. The production builds keep the existing dynamic graph import. Each initial-load diagnostic saw zero requests for its graph closure before opening a graph. The current entry has 546 bytes left. Keep the renderer behind that import. Further splitting would require measuring the full lazy closure again. The alternative size builds replace the node layer and bridge the portal camera in disposable source copies. They are estimates for those implementations, with different shape programs and incomplete interaction parity. A switch requires renewed visual, input, recovery and performance checks.

### Measurement envelope

Debian main Chromium 156.0.8078.149-1~deb12u1, Linux amd64, Node 22.16.0, Core i9-13900K, two CPUs, 2 GiB, 512 MiB shared memory, DPR 1. The runner asserted loopback only. **SwiftShader** in every browser table means software graphics through ANGLE Vulkan SwiftShader Subzero for Sigma WebGL, or Cytoscape Canvas in that same software browser. No hardware GPU result can be inferred. The timed view is dark 1280 × 800 with reduced motion. Owner stills are 1440 × 900. No wall profile was specified.

Fixture SHA-256 `6b3190b627d7c45fe06ca62ea205b82336318483b2802f3ed148651a1289a818`. The probes use the real renderer for nodes, native camera projection, the portal camera functions and relationship button. A shared Canvas layer draws admitted connections and glyphs. **Exclude Sigma 4 from like-for-like timing and memory comparisons throughout**, including growth, stationary stages and paired differences. Its recorded observations include extra native rendering work. Cards, shell, search, finding, inspector and text equivalents are synthetic. These timings isolate the fixed-slot probe. They cannot qualify a production case navigation, product layout, API query or ledger commit. Startup brackets a paint opportunity with two animation callbacks after the matching render. Each epoch also records renderer and overlay completion. A callback is not proof of physical presentation.

### Focused view at 5,000 nodes

Five attempts per mode, including late frames and failed trials. Every Sigma timing trial at this size missed requested input or matching render epochs. The callback distributions describe what Chromium delivered under load. They cannot establish equal completed work. Cytoscape delivered the complete focused trace in all ten trials. Memory peaks are maxima over five separate trials per mode. The page heap excludes graphics allocations. Container samples include the runner, subprocesses and cache. The cgroup high-water mark is cumulative across the memory job. Per-trial comparisons use sampled maxima. The closed-shell baseline is the cleared probe root.

Pooled callback intervals and input timings in milliseconds. Warm case startup uses the synthetic probe. Warm-ups excluded.

| Renderer · SwiftShader | Runs | Warm p50 / max | Motion p50 / p95 / p99 / max | Worst select / wheel / toggle / search |
| --- | --- | --- | --- | --- |
| Sigma 3 on | 5 | 534.7 / 566.6 | 224.3 / 310.6 / 332.3 / 354.3 | 294.5 / 590.4 / 307.2 / 321.7 |
| Sigma 3 off | 5 | 524.0 / 538.4 | 253.2 / 309.3 / 341.2 / 346.5 | 256.9 / 894.9 / 344.0 / 300.2 |
| Sigma 4 on | 5 | 1104.5 / 1109.7 | 506.9 / 606.5 / 621.8 / 637.9 | 538.9 / 8631.1 / 601.7 / 591.3 |
| Sigma 4 off | 5 | 1094.5 / 1137.7 | 480.0 / 610.4 / 644.3 / 653.2 | 547.0 / 7575.3 / 587.8 / 592.4 |
| Cytoscape on | 5 | 833.6 / 898.3 | 16.7 / 43.7 / 50.1 / 61.8 | 53.7 / 36.0 / 73.0 / 85.7 |
| Cytoscape off | 5 | 855.7 / 866.9 | 16.7 / 43.3 / 48.8 / 54.5 | 50.5 / 36.0 / 71.1 / 84.5 |

| Renderer · SwiftShader | Motion p50 shared lines / labels / omitted | Admission / glyph / total p95 ms | Peak heap / backing / container MiB |
| --- | --- | --- | --- |
| Sigma 3 on | 74 / 74 / 6625 | 2.20 / 0.40 / 2.40 | 16.3 / 1.9 / 515.5 |
| Sigma 3 off | 74 / 0 / 6625 | 1.60 / 0.00 / 1.60 | 16.8 / 1.9 / 512.3 |
| Sigma 4 on | 74 / 74 / 6625 | 1.60 / 0.30 / 1.90 | 36.8 / 3.7 / 432.3 |
| Sigma 4 off | 74 / 0 / 6625 | 1.70 / 0.00 / 1.70 | 36.8 / 3.7 / 429.3 |
| Cytoscape on | 74 / 74 / 6625 | 1.60 / 0.40 / 1.90 | 141.3 / 1.9 / 554.6 |
| Cytoscape off | 74 / 0 / 6625 | 1.60 / 0.00 / 1.60 | 134.9 / 1.9 / 556.4 |

### Growth from 500 to 5,000 nodes

| Renderer · SwiftShader | Updates / 90 | Worst append ms | Max mean / max shift | Moved / missing max | Max drift px | Camera / selection / focus changes |
| --- | --- | --- | --- | --- | --- | --- |
| Sigma 3 on | 90 / 90 | 606.1 | 0.000 / 0.000 | 0 / 0 | 0.000 | 0 / 0 / 0 |
| Sigma 3 off | 90 / 90 | 348.4 | 0.000 / 0.000 | 0 / 0 | 0.000 | 0 / 0 / 0 |
| Sigma 4 on | 90 / 90 | 9375.8 | 0.000 / 0.000 | 0 / 0 | 0.000 | 0 / 0 / 0 |
| Sigma 4 off | 90 / 90 | 10599.6 | 0.000 / 0.000 | 0 / 0 | 0.000 | 0 / 0 / 0 |
| Cytoscape on | 90 / 90 | 56.2 | 0.000 / 0.000 | 0 / 0 | 0.000 | 0 / 0 / 0 |
| Cytoscape off | 90 / 90 | 62.2 | 0.000 / 0.000 | 0 / 0 | 0.000 | 0 / 0 / 0 |

The fixed-slot world and screen positions stayed unchanged in every comparison. Late inputs could cross a reset or update boundary. Zero insertion displacement describes the before/after snapshots and does not establish on-time camera restoration.

| SwiftShader growth | Callback p50 / p95 / p99 / worst ms | Worst local search ms |
|---|---|---:|
| Sigma 3 on | 16.9 / 309.9 / 541.6 / 595.8 | 303.4 |
| Sigma 3 off | 16.9 / 303.6 / 532.1 / 597.2 | 303.0 |
| Sigma 4 on | 107.6 / 853.8 / 1118.9 / 1275.4 | 605.6 |
| Sigma 4 off | 114.7 / 854.7 / 1120.3 / 1264.4 | 598.3 |
| Cytoscape on | 16.7 / 34.8 / 51.2 / 65.7 | 26.5 |
| Cytoscape off | 16.7 / 34.9 / 53.2 / 69.5 | 27.1 |

### Paired differences

Labels on minus off, repetitions 1 through 5. Neither Sigma version delivered identical ordered shared line counts across the focused motion pairs. Those differences include different completed input sequences and cannot isolate the cost of captions. Cytoscape matched ordered counts in five focused pairs. Timed counts alone do not prove ID equality.

| SwiftShader | Focused motion p95 Δ ms | Worst append Δ ms | Focused peak container Δ bytes |
|---|---|---|---|
| Sigma 3 | −7.8, 0.9, 5.6, −22.2, −1.3 | 0.9, −17.4, 45.3, 302.3, 36.5 | −2764800, −1884160, 774144, 5799936, 225280 |
| Sigma 4 | −11.8, −2.2, −8.2, 8.2, 16.0 | 520.9, 150.6, −1223.8, 376.4, −970.7 | −438272, 3411968, −450560, 950272, 4976640 |
| Cytoscape | 2.4, 3.0, −0.7, −2.2, −0.8 | −3.3, 1.6, 3.5, −2.3, −8.7 | −3866624, 12333056, −1757184, 442368, −1871872 |

### Label and access evidence

**All line counts, omissions, caption ID checks and admission masks cover only the shared canvas.** They exclude Sigma 4’s extra native strokes, so matching IDs do not establish visual parity. The table gives initial counts for all three probes at 1440 × 900 in both themes. Grouped count was zero throughout. At 1280 × 800 the focused 5,000-node starting view admitted 74 lines. On every captured probe drawing epoch, the line and nonblank glyph ID sets matched with labels on, and no captions were drawn with labels off. Of 24 paired parity sequences, 23 had identical ordered admission masks. The Sigma 3 dark focused 5,000-node motion pair differed. Motion checks cannot cover undelivered inputs.

| SwiftShader, all candidates | Nodes in view | Stored relationships | Shared lines | Captions on / off | Omitted by shared layer |
|---|---:|---:|---:|---:|---:|
| 500 | 101 | 669 | 70 | 70 / 0 | 599 |
| 2,500 | 130 | 3349 | 88 | 88 / 0 | 3261 |
| 5,000 focused | 130 | 6699 | 88 | 88 / 0 | 6611 |
| 5,000 whole | 5000 | 6699 | 0 | 0 / 0 | 6699 |

The shared canvas drew no path in the whole view. Zero admitted lines says nothing about the number of native Sigma 4 strokes. Expansion exposed the path across epochs. An empty mask gives no legibility evidence. In reviewed focused stills the 12 px text is distinguishable against its backing, but lines converge and cross under other captions. The attribution of a caption to a particular stroke can be ambiguous. Cards, compact views, hover, concurrent relationships and inert text were exercised in the small parity case. Scripted bracket and Enter handling, DOM accessible names for the path, inspector text, table and outline checks passed across 16 cases per candidate. These checks exercise the probe's synthetic equivalents. Full keyboard traversal, screen-reader output, WCAG contrast, clipping on every frame and action counts remain unverified.

The untouched portal diagnostic used a synthetic Activity projection and native Fit. At 500 nodes its on/off/on state changed and the low-zoom hint remained active. Visible lines lacked relationship captions with the control on. The native 2,500 and 5,000 checks timed out. Their toggle parity is **not measured**.

The six dark 5,000-node traces include screenshot sequences. On/off screenshot counts in the SwiftShader traces were 13/12 for Sigma 3, 11/11 for Sigma 4 and 22/22 for Cytoscape. Chromium emitted at most one FramePresented event per trace and no usable dropped-frame series. Presented and missed frame totals and exact mark-to-composite correspondence are **not measured**. Drawing calls and callback gaps are separate evidence. The long Sigma stalls are consistent with visible stutter. Perceived smoothness remains open for owner review.

### Other stationary stages

Partial observations under the 120-minute limit. The 5,000-node whole-frame startup is time to the graph with zero lines admitted by the shared canvas. Time to a labelled whole-frame view is **not measured** because no caption fits. Both Sigma versions missed the 1 s search and startup thresholds in that view. All three missed inputs there.

| SwiftShader probe | Stage | Attempts | Warm p50 ms | Motion p50 / p95 / p99 / worst ms | Worst search ms |
|---|---|---:|---:|---|---:|
| sigma3 on | 500 focused | 2 | 294.1 | 16.7 / 80.3 / 96.5 / 110.1 | 87.5 |
| sigma3 off | 500 focused | 2 | 301 | 16.7 / 87 / 97.6 / 115.8 | 85.9 |
| sigma4 on | 500 focused | 2 | 513.2 | 16.7 / 102.7 / 108.4 / 180.9 | 100.1 |
| sigma4 off | 500 focused | 2 | 514.4 | 16.7 / 104.1 / 117.6 / 188.1 | 105.7 |
| cytoscape on | 500 focused | 2 | 312.5 | 16.7 / 18.3 / 19.8 / 36.3 | 45.9 |
| cytoscape off | 500 focused | 2 | 312.5 | 16.7 / 18.1 / 20.1 / 39.2 | 16.6 |
| sigma3 on | 2500 focused | 2 | 404.3 | 16.8 / 199.9 / 215 / 253 | 158.4 |
| sigma3 off | 2500 focused | 2 | 375.5 | 16.9 / 201.9 / 260.5 / 265.7 | 201.3 |
| sigma4 on | 2500 focused | 2 | 787.9 | 286.4 / 374.9 / 396.6 / 460.2 | 348 |
| sigma4 off | 2500 focused | 2 | 775 | 48.6 / 378.8 / 393.6 / 410.6 | 325.4 |
| cytoscape on | 2500 focused | 2 | 541.5 | 16.7 / 30.4 / 32.5 / 39 | 25.3 |
| cytoscape off | 2500 focused | 2 | 549.4 | 16.7 / 29.4 / 31.9 / 39.4 | 25.8 |
| sigma3 on | 5000 whole | 1 | 1371 | 16.8 / 1282.5 / 1307 / 1307 | 1123.3 |
| sigma3 off | 5000 whole | 1 | 1370 | 17 / 1244.3 / 1297.8 / 1297.8 | 1219.5 |
| sigma4 on | 5000 whole | 1 | 1973.2 | 16.8 / 1598.7 / 1623.5 / 1623.5 | 1602.5 |
| sigma4 off | 5000 whole | 1 | 2056.2 | 17.1 / 1620.3 / 1682.2 / 1682.2 | 1533.3 |
| cytoscape on | 5000 whole | 1 | 944.1 | 16.7 / 33 / 41 / 135.7 | 40.2 |
| cytoscape off | 5000 whole | 1 | 920.4 | 16.6 / 35.2 / 40.7 / 145.3 | 38.2 |

### Coverage and receipts

**Incomplete, failed.** The run began on December 15 and ended shortly after midnight Dubai time. There were 30 warm-ups and 90 of 150 scored timing attempts. Only 28 scored attempts had the required records. The remaining 62 are failed observations, including coalesced or missing pan and wheel events. All five repetitions per mode were attempted for growth and focused 5,000. Unrun repetitions in the other stages are **not measured** due to the time limit. Only 31 of 150 memory attempts ran, including five per mode per candidate at focused 5,000 and one unpaired Sigma 3 growth attempt with labels on. Ten had complete input records. Remaining memory cases are **not measured** due to the same limit. Memory values from incomplete gestures are descriptive only. The 48 parity views and three lazy-load diagnostics ran, with four incomplete motion traces. Build, still and untimed parity checks are single observations per configuration. No five-build variance or repeated screenshot variance was measured.

The qualification test exited 1 with `Qualification open. Missing renderer, candidateAndRunnerPins, benchmarkEnvironment` and the remaining null choices, approval state and protected rubric reference. A receipt hash identifies the partial evidence only.

The individual synthetic runs are in `%TEMP%\fxs6-run\results\samples.jsonl` on the measurement host. Use `summary.json` for nearest-rank distributions by candidate, phase, size, camera and label mode, paired differences, availability and failure reasons. The raw files retain receipt and release order, camera snapshots, epochs, idle intervals, late inputs, heap and cgroup samples, retained deltas and per-run failures. Null counters mean **not measured**. A phase without a draw has no label-work sample. The extra memory pass uses the same stages in fresh browsers after timing warm-ups. Memory.current was sampled every 250 ms. Only the page isolate was instrumented for heap usage.

The 36 owner PNGs are in `.private/status-page/shots/s6-<sigma3|sigma4|cytoscape>-<500|2500|5000>-labels-<on|off>-<light|dark>.png`. The external results directory also contains the whole views, scenario stills and six compressed Chromium traces with screenshot sequences. `screenshots.sha256` and `trace.sha256` are the two manifests hashed in [qualification.json](../../scripts/test/m4/qualification.json). These files are local evidence and can expire with temporary storage.

The browser image digest was `sha256:ab726cedea0e146236eaf77e5c8d17a39a00b1e130a18a87c97682aa42323175`. The initial timing and parity runner was `sha256:172e0d80399585cc3a62e400fb6aca9ef557ab392ebe77f224e44b5db3ceea9f`. The memory and resumed timing runner was `sha256:92d0ebda6cd4d5390224adad42a6a12a85ccd74f55e4178ef1c3b6e6950e0ee0`. Scheduling changed to interleave the remaining sizes by repetition. The assets, browser and build receipt stayed identical (receipt SHA-256 `80ce15281a3aaff4b5e2ffa1d6702caf6a4a39bd7f3655c55fe88840c8a8221d`). One interrupted 500-node warm-up was archived separately and repeated. An earlier forced-compositor pilot is excluded. The final browser uses the existing harness flags. Chromium reported `--use-angle=swiftshader-webgl`.

No wall display, hardware GPU, live ledger, production load, protected rubric or independent analyst was tested. The owner has no numeric p95, memory or label-cost threshold recorded. No candidate has cleared every S6 check.

## Reproducing the sealed run

Use a minimal context with both Dockerfiles, `scripts/test/browser`, `scripts/test/m2/browser.mjs`, `scripts/test/s6` and the portal sources, scripts, manifests and config. Exclude host modules and dist. The Debian harness supplies the runtime and checks its package and filesystem. The image variable records the local image identity.

```sh
docker build -f build/browser.Dockerfile -t fxs6-browser:dev .
FXS6_PLAYWRIGHT_IMAGE=$(docker image inspect --format '{{.Id}}' fxs6-browser:dev)
docker build -f scripts/test/s6/Dockerfile -t fxs6-spike:dev .
docker run --rm --init --name fxs6-run --network none --shm-size=512m \
  --cpus 2 --memory 2g --read-only --tmpfs /tmp:rw,nosuid,nodev,size=256m \
  --cap-drop ALL --security-opt no-new-privileges \
  -e FXS6_PLAYWRIGHT_IMAGE="$FXS6_PLAYWRIGHT_IMAGE" \
  -v "${FXS6_RESULTS:?writable external results directory}:/results" \
  fxs6-spike:dev node run.mjs --out /results --mode all
# Aggregate even on failure. Keep the original runner exit status.
docker run --rm --name fxs6-report --network none --cpus 2 --memory 2g \
  -v "$FXS6_RESULTS:/results" fxs6-spike:dev node report.mjs --out /results
```

Use separate `--mode parity`, `timing` and `memory` runs with a deadline. The runner writes individual JSONL files, environment and asset receipts, fixture hash, stills and traces. The report combines raw rows into `samples.jsonl` and writes coverage and nearest-rank distributions to `summary.json`. Missing epochs, gate failures or incomplete coverage leave qualification open.
