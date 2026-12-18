import { fetchReplay, type GraphAssertion, type GraphCoverage, type ReplayPage, type ReplayQuery, type Revision } from "../graphApi";
import type { GraphDocNode } from "../api";

export type WindowUTC = { from: string; through: string };

export function formatPrecision(ns: string) {
  if (!/^[1-9]\d*$/.test(ns)) return "unknown";
  // Strip only complete groups of zeroes so the displayed unit is exact.
  if (ns.endsWith("000000000")) return ns.slice(0, -9) + " s";
  if (ns.endsWith("000000")) return ns.slice(0, -6) + " ms";
  if (ns.endsWith("000")) return ns.slice(0, -3) + " µs";
  return ns + " ns";
}

export function formatWindow({ from, through }: WindowUTC) {
  if (from.slice(0, 10) !== through.slice(0, 10)) return from + "–" + through;
  return from.slice(11, -1) + "–" + through.slice(11, -1) + " UTC";
}

export function replayVisibility(pinnedEpoch: number | undefined, liveEpoch: number, liveRevision?: string | number) {
  if (pinnedEpoch === undefined) return "live";
  return pinnedEpoch !== liveEpoch || !liveRevision ? "withdrawn" : "ready";
}

export function availableBounds(query: ReplayQuery | null, page?: ReplayPage, saved?: { knownAt: Revision; window: WindowUTC }) {
  if (!query || page?.projection.revision !== query.knownAt || saved?.knownAt !== query.knownAt) return;
  return saved.window;
}

export function newRevisions(query: ReplayQuery, live: Revision) {
  return String(BigInt(live) - BigInt(query.knownAt));
}

export function stepReplay(query: ReplayQuery, direction: -1 | 1, live: Revision, bounds?: WindowUTC): ReplayQuery {
  if (query.mode === "revision") {
    const next = BigInt(query.knownAt) + BigInt(direction);
    if (next < 1n || next > BigInt(live)) return query;
    return { mode: "revision", knownAt: String(next) };
  }
  if (!bounds) return query;
  const next = instant(query.through) + BigInt(direction) * 60000000000n;
  const through = next <= instant(query.from) ? query.from :
    next >= instant(bounds.through) ? bounds.through :
      new Date(Date.parse(query.through) + direction * 60000).toISOString()
        .replace(/\.\d{3}Z$/, query.through.match(/\.\d+Z$/)?.[0] ?? ".000Z");
  return through === query.through ? query : { ...query, through };
}

// Keep all pages private until the cursor chain has completed under one authorization.
export async function loadReplay(caseId: string, query: ReplayQuery, signal: AbortSignal): Promise<ReplayPage> {
  const nodes = new Map<string, GraphDocNode>();
  const edges: GraphAssertion[] = [], unknownTime: GraphAssertion[] = [], coverage: GraphCoverage[] = [];
  const seen = new Set<string>();
  let page = await fetchReplay(caseId, query, signal);
  for (;;) {
    signal.throwIfAborted();
    for (const node of page.projection.nodes) nodes.set(node.id, node);
    edges.push(...page.projection.edges);
    coverage.push(...page.projection.coverage);
    unknownTime.push(...page.unknownTime);
    const cursor = page.nextCursor;
    if (cursor === null) break;
    if (!cursor || seen.has(cursor)) throw new Error("Invalid replay cursor");
    if (seen.size >= 99) throw new Error("Replay page limit reached");
    seen.add(cursor);
    page = await fetchReplay(caseId, { ...query, cursor }, signal);
  }
  for (const row of [...edges, ...unknownTime]) {
    if (!nodes.has(row.sourceId) || !nodes.has(row.targetId)) throw new Error("Missing replay endpoint");
  }
  return { projection: { ...page.projection, nodes: [...nodes.values()], edges, coverage }, unknownTime, nextCursor: null };
}

// Compare the full fractional part. Date.parse alone rounds to milliseconds.
function instant(value: string) {
  const fraction = value.match(/\.(\d+)/)?.[1] ?? "";
  return BigInt(Date.parse(value.replace(/\.\d+/, ""))) * 1000000n + BigInt(fraction.padEnd(9, "0"));
}

export function clockGroups(rows: readonly GraphAssertion[]) {
  const unknown: GraphAssertion[] = [];
  const timed: { row: GraphAssertion; start: bigint; end: bigint }[] = [];
  for (const row of rows) {
    const { earliestUtc, latestUtc, bestUtc } = row.time;
    if (!bestUtc) unknown.push(row);
    else if (earliestUtc && latestUtc && instant(earliestUtc) <= instant(latestUtc)) {
      timed.push({ row, start: instant(earliestUtc), end: instant(latestUtc) });
    } else timed.push({ row, start: instant(bestUtc), end: instant(bestUtc) });
  }
  timed.sort((a, b) => a.start < b.start ? -1 : a.start > b.start ? 1 : 0);
  const ranges: GraphAssertion[][] = [];
  let last: bigint | undefined;
  for (const { row, start, end } of timed) {
    if (last === undefined || start > last) ranges.push([]);
    ranges[ranges.length - 1].push(row);
    if (last === undefined || end > last) last = end;
  }
  return { ranges, unknown };
}

// Match the server's available history even when a claimed clock falls outside it.
export function incidentBounds(page: ReplayPage): WindowUTC {
  const { knownFrom: from, recordedAt: through } = page.projection;
  return { from, through };
}

export function inWindow(window: WindowUTC, bounds: WindowUTC) {
  const valid = (value: string) => /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?Z$/.test(value) && Number.isFinite(Date.parse(value));
  return valid(window.from) && valid(window.through) && instant(window.from) >= instant(bounds.from)
    && instant(window.through) <= instant(bounds.through) && instant(window.from) <= instant(window.through);
}
