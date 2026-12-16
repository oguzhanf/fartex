# S6 Graph renderer under load

**Status.** decided by owner 2026-12-16

Use Cytoscape with fartex’s own label layer. The owner was shown the increase over Sigma 3 of about 349 KB raw / 114 KB gzip, loaded lazily. The bundle-size gate must allow a separate lazy graph chunk. The 190,000-byte entry chunk limit stays unchanged. The other 25 M4 Task 0 choices remain provisional, awaiting owner. Qualification remains open.

Compare three production-shaped portal builds on the same growing synthetic case. Requirements 11 and 12 govern the unified portal and live graph. The follow-up research favours Sigma.js with Graphology and includes Cytoscape.js as a comparator. The workspace names Sigma.js and describes hover-only relationship captions. S6 informs the renderer choice and the owner's standing rule governs labels. Every relationship line has a nonblank label, every visible line has a visible label when the button is on, and the button hides those captions when off. The inspector, table and accessible relationship names retain their text in either state. [Owner requirements](../owner-requirements.md) · [Implementation plan, M4 and S6](../implementation-plan.md#research-spikes) · [Portal workspace, graph](../design/portal-workspace.md#4-the-graph)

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

The pass conditions apply to both studies. The result column and candidate table below describe the [December 15 study](#evidence-2026-12-15), including corrections from the [still audit](#still-audit-2026-12-16). Keep those findings separate from the new protocol.

| Check | Pass condition and source | Result |
|---|---|---|
| Add-only layout and story | No prior node moves on insertion, so mean and max displacement are both zero layout units. An analyst can trace the attack path from the graph alone. Use the M4 exit test for the independent analyst's two-minute case status check. [DG-17 and DG-8](../design-goals.md) · [M4 exit test](../implementation-plan.md#milestones) | Zero displacement for all probes. Story open. |
| Responsiveness | Local interactions including selection respond within 100 ms. Common queries take at most 1 second and a committed finding appears within 2 seconds. The browser fixture checks the local component of these limits. Qualify the full query and commitment intervals in M4 against the real API and ledger. [DG-13](../design-goals.md#speed) | Local failures for both Sigma probes. API and ledger open. |
| Workspace performance | Warm case first render within 1 second. The 5,000-node synthetic case pans and zooms without visible stutter. Give the owner the motion recording alongside the frame-time data. [Workspace budgets](../design/portal-workspace.md#8-budgets) | See warm startup and gaps below. Hardware open. |
| Package size | Initial JavaScript at most 190,000 bytes under the existing build gate, including its headroom beneath the workspace's 200 kB ceiling. Graph JavaScript lazy and at most 260,000 bytes. [Current size gate](../../web/portal/scripts/check-size.mjs) · [Workspace budgets](../design/portal-workspace.md#8-budgets) | Current build passes. Both alternatives fail GraphView. |
| Semantics, relationship toggle and access | With labels on, every drawn line has its own readable relationship label. With labels off, line captions are hidden and the evidence/reasoning navigation and relationship text remain available in the graph inspector and equivalent table and outline. Verify distinct certainty patterns and words, dark/light WCAG 2.2 AA contrast, and keyboard access. Frequent actions take no more than two steps from the case screen. Show screenshots to the owner before closing UI work. [DG-9, DG-10, DG-15, DG-19 and DG-23](../design-goals.md) · [Workspace graph and colours](../design/portal-workspace.md#3-visual-language) | Sigma 4 fails visual parity with unlabelled native lines. The untouched portal fails at low zoom. |

The sources specify no numeric p95 frame-time, memory ceiling or label-cost limit. The owner decides any such limits and the representative CPU, memory, GPU and display envelope. Publish comparative distributions and the visible-stutter assessment while those limits are open. Fix and rerun failed checks before qualification.

| Candidate, SwiftShader | Fixed-slot layout | Local feedback, 5,000 focused | Warm startup, 5,000 focused | Size | Semantics and access |
|---|---|---|---|---|---|
| Current portal / Sigma 3 | Pass | Fail | Pass in probe | Pass | Native low zoom fails. Probe partial |
| Sigma 4 | Pass | Fail, also late synthetic findings | Fail | Fail | **Fail** — unlabelled native lines |
| Cytoscape | Pass | Pass on tested selection, wheel and button | Pass in probe | Fail | Probe partial |

## Protocol addendum, 2026-12-16

**Provisional, awaiting owner.** Repeat the synthetic study with the same fixture, cameras, label switch, interaction thresholds and independent release deadlines. Keep the following two workloads separate in every comparison.

| Probe | Work measured | Interpretation |
|---|---|---|
| `--variant overlay` | Native dots and camera plus the shared Canvas line admission, stroke and caption work in workload step 5. | Compare only after checking for stray native strokes and matching admission masks. Retain placement and glyph timings. |
| `--variant native` | Each library draws its own nodes, names, edges and captions without the shared drawing layer. Keep the graph and node settings fixed when switching relationship labels. | Compare the resulting library behaviour. Line populations and caption policies can differ. Isolated placement and glyph times are unavailable. |

The [native audit](../../scripts/test/s6/adapter.js) checks projected segments against the viewport and records the source of the library evidence. Keep unavailable lines, culled, truncated, small and clipped captions visible in the results. Sigma 4 can expose IDs before shader clipping, so the footprint estimate cannot establish legibility. In untimed parity, compare the two composited screenshots above the toolbar and check that the camera, node counts and name counts stayed fixed. Changed pixels show an aggregate difference only. Per-line identity, readable placement and labels-off suppression remain separate gates. The untouched product diagnostic (`--mode native`) is distinct from the native rendering variant.

### Input control and measurement boundary

The original CDP controller sent 50 moves in a focused 5,000-node Sigma 3 warm-up with labels off. The control in `.private/fxs6-native/control/timing.jsonl` records ten pointer downs, ten ups and ten wheels. Chromium delivered **17 pointer-move packets**. Their coalesced counts totalled 50, with a maximum of five in one packet. The application recorded 17 pan samples, leaving 33 requested moves without separate receipt and render records. This accounts for the gap in that control. Other historical failures require their own evidence.

The [controller](../../scripts/test/s6/protocol.mjs) schedules all releases in Node before waiting for acknowledgements. With `--input dom`, each scheduled pointer or wheel event goes through the stage's DOM handlers with a sequence ID. The window capture listener records receipt and the handler carries that ID into its queued render epoch. This removes the previous 10 ms matching cutoff. Record release lateness, acknowledgement, page receipt lateness, render completion, late resets and the time to drain queued work beyond the planned motion window. Retain failed and late observations. A missing input or matching epoch still fails the trace.

These events are untrusted and directly targeted. They bypass browser pointer hit testing, native pointer capture and input coalescing. They measure the application response to a prescribed event stream. A completed epoch does not imply a distinct presented frame. Use `--input cdp` in a separate output directory to investigate trusted browser delivery. That diagnostic matches scheduled coordinates to delivered packets and carries each packet's capture ID into the handler. Keep CDP and DOM timing distributions separate.

### Priorities within 150 minutes

The [schedule](../../scripts/test/s6/schedule.mjs) interleaves separate timing and memory trials. With both variants and all candidates it plans 12 unscored focused 5,000-node warm-ups, one per candidate, variant and label state, shared by both passes. Each variant targets 150 scored timing trials and 150 memory trials across five repetitions. Rotate candidate order and alternate the first label state, pass and variant by repetition.

1. Run the first focused and whole-view 5,000-node repetition, then one growth repetition.
2. Finish the remaining focused and whole 5,000-node repetitions, then the remaining growth repetitions.
3. Run 500 and 2,500 stationary cases in repetition order.

The runner checks its absolute deadline before starting each trial. A running trial can cross it. Mark unstarted work **not measured** and report incomplete and failed attempts separately. A partial run cannot clear qualification.

### Reproducing this protocol

Use the minimal build context described [below](#reproducing-the-sealed-run). Use a fresh writable evidence directory for each reproduction. The recorded run mounted `.private/fxs6-native` at `/results`. Supply the absolute cutoff in Unix epoch milliseconds for the 150-minute budget. Reserve time for reporting. Run the detail stills and both sets of 5,000-node parity views before the scored schedule. This stills subset omits the smaller parity cases and product diagnostics.

```sh
docker build -f build/browser.Dockerfile -t fxs6-browser:dev .
FXS6_PLAYWRIGHT_IMAGE=$(docker image inspect --format '{{.Id}}' fxs6-browser:dev)
docker build -f scripts/test/s6/Dockerfile -t fxs6-spike:dev .
fxs6_trial() {
  docker run --rm --init --name fxs6-run --network none --shm-size=512m \
    --cpus 2 --memory 2g --read-only --tmpfs /tmp:rw,nosuid,nodev,size=256m \
    --cap-drop ALL --security-opt no-new-privileges \
    -e FXS6_PLAYWRIGHT_IMAGE="$FXS6_PLAYWRIGHT_IMAGE" \
    -v "${FXS6_RESULTS:?fresh absolute results path}:/results" \
    fxs6-spike:dev node run.mjs --input dom "$@"
}
status=0
fxs6_trial --variant native --mode detail --out /results/final/native || status=1
fxs6_trial --variant both --mode stills --out /results/final || status=1
fxs6_trial --variant both --mode benchmark --out /results/final \
  --until "${FXS6_UNTIL:?absolute cutoff in epoch milliseconds}" || status=1
# Reproduce the final two rows only if the same pair remains and time allows.
fxs6_trial --variant both --mode benchmark --out /results/final \
  --resume --maxRows 2 || status=1
for variant in overlay native; do
  docker run --rm --name fxs6-report --network none --cpus 2 --memory 2g \
    -v "$FXS6_RESULTS:/results" fxs6-spike:dev node report.mjs \
    --out "/results/final/$variant" || status=1
done
exit "$status"
```

Keep each variant's `environment.json`, build and fixture receipts, raw JSONL files, summary, PNGs and compressed traces together. Use `--resume` only for an interrupted schedule with matching receipts. Retain previous failures. The runner checks the input mode and source hashes before appending.

## Evidence, 2026-12-16

**No candidate meets all gates.** Every native renderer lost readable captions. The shared overlay admitted no lines at whole-case zoom. Both alternatives exceeded the package budget. The [CDP control](#input-control-and-measurement-boundary) and the DOM trials answer different questions. A complete DOM input sequence establishes that the application handled the prescribed work, with no guarantee of interactive playback.

### Build and environment

The two variants share a build receipt and fixture. All three candidate builds typechecked, bundled and produced working probes. These size gates apply to the disposable portal builds before fixture instrumentation. The static closure excludes entry and includes shared case code. The stills schedule did not repeat the lazy-load diagnostic.

| Candidate | Entry, raw / gzip bytes | GraphView, raw / gzip bytes | Graph static closure, raw / gzip bytes | Size result |
|---|---:|---:|---:|---|
| Sigma 3 and untouched build | 189,454 / 61,909 | 224,035 / 60,859 | 373,172 / 106,043 | Pass |
| Sigma 4 | 189,454 / 61,910 | 503,125 / 131,587 | 652,252 / 176,777 | Fail by 243,125 bytes |
| Cytoscape | 188,955 / 61,762 | 574,668 / 174,998 | 723,795 / 220,195 | Fail by 314,668 bytes |

Linux x64, Intel Core i9-13900K, two CPUs of quota, 2 GiB memory limit, Node 22.16.0, Playwright Core 1.66.0, Chromium 156.0.8078.149, DPR 1 and ANGLE SwiftShader WebGL. The container had loopback only. The synthetic measurements cover software rendering. Hardware GPU, physical presentation, production navigation, live ledger and service timings remain unmeasured.

| Receipt | SHA-256 |
|---|---|
| Browser image | `75d146dab093527286af0d9cd1e8427d1aee4341992f3dd38cff1ce636ab83c1` |
| Runner image | `cf031e9ebf67a7f04997e8d84822979dbe89ca7592d14aa373afae9ac433bf1d` |
| Build receipt | `36e8fcd76e41e270dfa0d3316e2fb5044ceaceb67ce38df042df048159d94363` |
| Fixture | `6b3190b627d7c45fe06ca62ea205b82336318483b2802f3ed148651a1289a818` |

### Native captions at 5,000 nodes

**All 24 native parity runs failed.** Each row below gives the initial labels-on state at 1440 × 900. Counts agreed in light and dark themes. The pixel columns compare that screenshot with the same scene after switching labels off, over 1,248,480 pixels above the toolbar. The scene checks passed. All labels-off samples reported zero relationship captions. The ordered line IDs matched across each of the 12 on/off pairs.

| View and renderer | Node names | Lines | Full | Clipped | Culled | Truncated | Text wider than line | Changed pixels, dark / light |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Focused Sigma 3 | 130 | 265 | 170 | 95 | 0 | 0 | 0 | 43,822 / 43,837 |
| Focused Sigma 4 | 130 | 265 | 174 | 10 | 81 | 0 | 0 | 48,629 / 49,163 |
| Focused Cytoscape | 130 | 265 | 176 | 89 | 0 | 0 | 0 | 78,756 / 66,793 |
| Whole Sigma 3 | 5,000 | 6,699 | 399 | 0 | 4,300 | 2,000 | 4,300 | 76,093 / 80,324 |
| Whole Sigma 4 | 131 | 6,699 | 55 | 0 | 6,644 | 0 | 6,300 | 9,828 / 10,051 |
| Whole Cytoscape | 5,000 | 6,699 | 6,699 | 0 | 0 | 0 | 6,300 | 322,333 / 340,561 |

“Full” means the available draw or geometry record survived text, size and viewport checks. No initial record fell into the small-text or unavailable-line categories. The width check compares the reported or estimated text width with the segment between the node boundaries. It overlaps the other columns and uses the truncated width when supplied. Cytoscape's whole-view count illustrates the limit of that evidence. Even with 6,699 full records, 6,300 captions exceed their line's available length. The probe cannot establish separation from other captions or unambiguous attribution to each line. The readability gate therefore stays failed.

Sigma 3 uses displayed IDs and Canvas text draws. Cytoscape exposes rendered label geometry and style without a glyph ID API. Sigma 4 reports IDs before WebGL clipping. The separate Sigma 4 pilot in `.private/fxs6-native/wholecheck/parity.jsonl` forced all 6,699 caption IDs. It changed 228,113 pixels, had 6,300 captions wider than their lines and took about 25 seconds to redraw. It is excluded from the scored results. The [final configuration](../../scripts/test/s6/sigma4.js) forces the three path captions and lets Sigma choose the others using named endpoints and its 50 px label grid. This culling remains a parity failure.

### Shared overlay and trace checks

All 24 overlay runs passed the probe's automated parity checks. Ordered line IDs matched across all 12 pairs. The focused view admitted 88 lines with 88 captions on and zero off. The whole view admitted **zero lines**, leaving no relationship text or path to assess in that initial view. The [Sigma adapter](../../scripts/test/s6/sigma.js) now omits edges from the Sigma 4 overlay graph to avoid its earlier duplicate native strokes. Its dots still appear unusually small. The overlay therefore compares shared drawing work with different underlying graph and node rendering costs. It cannot establish equivalent native visuals.

Each variant retained six dark focused traces. All 12 traces recorded 24 input receipts apiece and 22 screenshot events apiece. Chromium reported 22–24 `Display::FrameDisplayed` events per trace. These event counts do not provide a one-to-one match between render epochs and displayed frames. The local evidence directories are `.private/fxs6-native/final/native` and `.private/fxs6-native/final/overlay`.

The 18 verified native stills at `.private/status-page/shots/s6n-*.png` are 1440 × 900. They comprise 12 focused views with labels on and off and six untimed detail views with labels on, covering all three renderers in light and dark themes. Whole views remain in the evidence directories only.

### First growth repetition

All 12 timing trials and their 12 separate memory trials applied 18 updates each, ending at 5,000 nodes and 6,699 edges. Across these 432 updates, mean and maximum displacement, moved or missing prior IDs and maximum projected drift were zero. Camera, selection and focus were stable across each insertion. All 12 timing trials captured all 144 requested input events. The table reports the worst app receipt-to-render time among 18 updates and the time beyond the 18-second schedule needed to finish queued work. Each number is from one trial. Longer waits include earlier work in the queue.

| Renderer | Overlay update max ms, on / off | Overlay drain ms, on / off | Native update max ms, on / off | Native drain ms, on / off |
|---|---:|---:|---:|---:|
| Sigma 3 | 9,911.5 / 9,899.3 | 10,596.4 / 10,664.6 | 32,399.4 / 30,497.0 | 33,215.6 / 31,538.0 |
| Sigma 4 | 858.0 / 958.1 | 1,204.3 / 1,398.7 | 144,058.4 / 67,761.1 | 146,898.6 / 69,277.6 |
| Cytoscape | 48.4 / 66.8 | 52.2 / 67.6 | 6,795.1 / 3,708.5 | 6,852.0 / 3,922.1 |

Every native timing trial and both Sigma 3 overlay trials exceeded the two-second synthetic finding budget. Both Sigma overlay variants also missed local interaction limits. Only the two Cytoscape overlay growth timing trials had no trial-level failures. Its package and whole-view limitations remain.

### Coverage and time budget

**Incomplete coverage, with complete inputs in all recorded trials.** The final benchmark ran from 00:44:05 to 03:13:18 Dubai time on December 16, including warm-ups. The original control used another 36.465 seconds, bringing the combined measurement time to about 149 minutes 49 seconds. Pilots and stills were separate. The first cutoff reserved 210 seconds for finishing work. The final two resumed rows completed the last label pair.

Each variant recorded six unscored warm-ups, **26 of 150 timing trials** and **26 of 150 separate memory trials**. No recorded scored trial had incomplete inputs or an unsupported renderer. Each pass had 124 unmeasured trials per variant. Keep failures in the distributions. The following counts apply independently to each variant and each pass.

| Stage | Measured | Repetitions measured per renderer and label state | Not measured |
|---|---:|---|---|
| Stationary 5,000 focused | 12 / 30 | 1–2 | 3–5 |
| Stationary 5,000 whole | 8 / 30 | 1 for all, plus 2 for Sigma 4 | 2–5 for Sigma 3 and Cytoscape, 3–5 for Sigma 4 |
| Growth | 6 / 30 | 1 | 2–5 |
| Stationary 500 and 2,500 | 0 / 60 | None | All |

Each variant also recorded 24 of 51 parity and lazy-load cases and zero of three untouched product toggles. The unmeasured cases include both smaller parity sizes and three lazy-load diagnostics. See `tables.md` and `summary.json` under each variant's local evidence directory for the distributions and individual trial records.

### Focused comparison at 5,000 nodes

Each row covers two timing repetitions and two separate memory repetitions at 1280 × 800. Times are milliseconds. Warm startup uses nearest rank, so p50 is the lower of the two observations. Motion pools animation callback intervals, including work that ran past the nominal schedule. Interaction times include the wait for queued rendering after receipt. Every trial exercises both toggle directions. Captions and lines are separate motion medians. Moved nodes is the maximum from the matching growth trial. Memory columns give sampled maxima for the container and page heap across the separate memory runs. They exclude unobserved hardware allocations. No numeric memory limit for acceptance has been set.

#### Shared overlay

| Renderer and labels | Warm p50 / max | Motion p50 / p95 | Worst select / wheel / toggle / search | Captions / lines p50 | Peak container / heap MiB | Moved nodes | GraphView raw / gzip bytes |
|---|---:|---:|---:|---:|---:|---:|---:|
| Sigma 3 on | 535.9 / 550.5 | 295.5 / 317.4 | 265.4 / 11114.8 / 312.1 / 308.6 | 74 / 74 | 515.8 / 16.0 | 0 | 224,035 / 60,859 |
| Sigma 3 off | 533.0 / 538.4 | 290.7 / 322.8 | 254.5 / 10963.0 / 313.6 / 324.3 | 0 / 74 | 513.3 / 16.0 | 0 | 224,035 / 60,859 |
| Sigma 4 on | 368.3 / 399.0 | 142.5 / 186.0 | 142.5 / 2114.0 / 173.2 / 174.4 | 74 / 74 | 415.9 / 27.9 | 0 | 503,125 / 131,587 |
| Sigma 4 off | 391.2 / 396.6 | 142.2 / 186.4 | 150.3 / 1970.0 / 190.4 / 143.3 | 0 / 74 | 412.3 / 28.0 | 0 | 503,125 / 131,587 |
| Cytoscape on | 805.1 / 856.3 | 16.7 / 43.1 | 73.5 / 106.2 / 56.0 / 51.6 | 74 / 74 | 559.2 / 146.0 | 0 | 574,668 / 174,998 |
| Cytoscape off | 839.7 / 850.8 | 16.7 / 42.7 | 47.9 / 105.8 / 41.9 / 93.6 | 0 / 74 | 565.6 / 137.3 | 0 | 574,668 / 174,998 |

Cytoscape had the shortest callback intervals here. Its worst wheel feedback exceeded 100 ms in both label states. Overlay label work p95 with labels on / off was 1.7 / 1.5 ms for Sigma 3, 1.4 / 1.2 ms for Sigma 4 and 2.3 / 1.4 ms for Cytoscape. The overlay admitted a median of 74 of 6,699 lines in motion.

#### Native rendering

| Renderer and labels | Warm p50 / max | Motion p50 / p95 | Worst select / wheel / toggle / search | Captions / lines p50 | Peak container / heap MiB | Moved nodes | GraphView raw / gzip bytes |
|---|---:|---:|---:|---:|---:|---:|---:|
| Sigma 3 on | 841.1 / 842.3 | 496.9 / 572.0 | 422.8 / 25723.7 / 304.0 / 553.9 | 144 / 195 | 616.7 / 47.0 | 0 | 224,035 / 60,859 |
| Sigma 3 off | 785.4 / 822.9 | 490.0 / 554.3 | 458.8 / 25000.4 / 282.9 / 506.5 | 0 / 195 | 569.2 / 74.6 | 0 | 224,035 / 60,859 |
| Sigma 4 on | 1494.8 / 1584.8 | 1201.8 / 1405.6 | 550.5 / 77587.6 / 180.0 / 1398.2 | 146 / 195 | 490.6 / 64.2 | 0 | 503,125 / 131,587 |
| Sigma 4 off | 1177.1 / 1257.8 | 689.7 / 800.4 | 430.9 / 39312.3 / 212.9 / 786.7 | 0 / 195 | 463.8 / 55.7 | 0 | 503,125 / 131,587 |
| Cytoscape on | 2023.2 / 2039.1 | 47.5 / 602.6 | 230.3 / 6414.1 / 494.6 / 210.7 | 146 / 195 | 852.1 / 326.5 | 0 | 574,668 / 174,998 |
| Cytoscape off | 1866.0 / 1877.6 | 32.1 / 496.1 | 195.5 / 3560.4 / 648.2 / 184.2 | 0 / 195 | 743.7 / 287.1 | 0 | 574,668 / 174,998 |

All native renderers exceeded the local interaction budget. Sigma 4 and Cytoscape also exceeded one second for focused startup. The native probes retained a median of 195 lines in motion and reported fewer full captions than lines with labels on. Isolated native caption cost is unavailable. Differences between the two variants include different drawing workloads.

### Whole view at 5,000 nodes

Runs gives the count in **each** pass. Sigma 4 includes its extra second repetition in both variants. The other candidates have only one observation per label state. The same timing and memory definitions apply. These unequal samples cannot support a balanced ranking.

| Variant | Renderer and labels | Runs | Warm p50 / max | Motion p50 / p95 | Worst select / wheel / toggle / search | Captions / lines p50 | Peak container / heap MiB |
|---|---|---:|---:|---:|---:|---:|---:|
| overlay | Sigma 3 on | 1 | 1439.0 / 1439.0 | 1114.8 / 1272.6 | 244.8 / 70101.6 / 1302.3 / 1135.0 | 0 / 0 | 513.9 / 31.6 |
| overlay | Sigma 3 off | 1 | 1417.7 / 1417.7 | 1116.6 / 1210.9 | 216.9 / 70191.9 / 1183.4 / 1197.1 | 0 / 0 | 513.6 / 30.0 |
| overlay | Sigma 4 on | 2 | 431.3 / 464.6 | 185.5 / 203.0 | 148.7 / 3510.0 / 243.7 / 184.5 | 0 / 0 | 416.0 / 47.3 |
| overlay | Sigma 4 off | 2 | 434.7 / 438.0 | 186.1 / 203.6 | 144.2 / 3519.2 / 195.7 / 187.7 | 0 / 0 | 420.6 / 46.7 |
| overlay | Cytoscape on | 1 | 981.9 / 981.9 | 16.7 / 35.6 | 48.1 / 357.0 / 52.1 / 93.3 | 0 / 0 | 574.8 / 148.1 |
| overlay | Cytoscape off | 1 | 959.7 / 959.7 | 16.7 / 35.4 | 50.8 / 357.8 / 66.7 / 41.6 | 0 / 0 | 502.1 / 83.9 |
| native | Sigma 3 on | 1 | 3569.9 / 3569.9 | 3003.3 / 3231.9 | 476.9 / 200636.4 / 902.6 / 3143.5 | 399 / 6699 | 667.4 / 45.7 |
| native | Sigma 3 off | 1 | 3469.4 / 3469.4 | 2990.8 / 3226.2 | 479.9 / 198226.3 / 932.5 / 3272.6 | 0 / 6699 | 572.7 / 75.4 |
| native | Sigma 4 on | 2 | 3683.8 / 3749.3 | 3188.4 / 3406.6 | 557.6 / 210917.5 / 151.9 / 3399.5 | 78 / 6699 | 482.6 / 70.5 |
| native | Sigma 4 off | 2 | 3596.1 / 3615.4 | 2905.4 / 3110.7 | 369.6 / 193410.9 / 207.8 / 2996.8 | 0 / 6699 | 463.3 / 51.9 |
| native | Cytoscape on | 1 | 3889.6 / 3889.6 | 599.2 / 1707.8 | 225.8 / 52368.4 / 954.4 / 619.9 | 6609 / 6699 | 1017.5 / 308.9 |
| native | Cytoscape off | 1 | 3243.5 / 3243.5 | 339.8 / 1338.1 | 310.1 / 33895.1 / 1119.1 / 440.5 | 0 / 6699 | 977.2 / 271.2 |

### Gate outcomes across measured stages

Pass counts below require a trial with no recorded failures. The memory column counts passing trials during the instrumented pass, including the same feedback checks. It does not impose a memory threshold. The timing column excludes those instrumented trials. Both columns exclude warm-ups. The size gate and untimed parity checks are separate.

| Variant | Renderer | Timing passed | Memory passed | Timing limits exceeded | Size | Parity passed |
|---|---|---:|---:|---|---|---:|
| Overlay | Sigma 3 | 0 / 8 | 0 / 8 | Startup, selection, wheel, toggle, search, update | Pass | 8 / 8 |
| Overlay | Sigma 4 | 0 / 10 | 0 / 10 | Selection, wheel, toggle | Fail | 8 / 8 |
| Overlay | Cytoscape | 3 / 8 | 5 / 8 | Wheel | Fail | 8 / 8 |
| Native | Sigma 3 | 0 / 8 | 0 / 8 | Startup, selection, wheel, toggle, search, update | Pass | 0 / 8 |
| Native | Sigma 4 | 0 / 10 | 0 / 10 | Startup, selection, wheel, toggle, search, update | Fail | 0 / 8 |
| Native | Cytoscape | 0 / 8 | 0 / 8 | Startup, selection, wheel, toggle, update | Fail | 0 / 8 |

The overlay recorded 23 timing failures and 21 memory-trial failures. The native variant recorded 26 in each pass. Native trials also failed caption checks. The automated overlay parity passes do not resolve the empty whole view. The recorded keyboard, inspector, table and outline checks had no failures. Manual accessibility, contrast and readable placement across presented frames remain open.

## Evidence, 2026-12-15

**Historical results.** The following tables, receipts and reproduction notes refer to the earlier CDP study. Source line references in the still audit refer to that snapshot.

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
