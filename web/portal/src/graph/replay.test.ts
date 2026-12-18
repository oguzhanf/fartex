import { afterEach, expect, it, vi } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { ReplayEvents, ReplayControls } from "./ReplayControls";
import { fetchReplay, type GraphAssertion, type ReplayPage, type ReplayQuery } from "../graphApi";
import { availableBounds, clockGroups, formatPrecision, formatWindow, incidentBounds, inWindow, loadReplay, newRevisions, replayVisibility, stepReplay } from "./replay";

const revision = "9007199254740993";
const from = "2026-01-01T00:00:00Z";
const through = "2026-01-01T00:04:00Z";
const paused = { mode: "revision", knownAt: revision } as const;
const incident = { ...paused, mode: "incident", from, through } as const;
function edge(id: string, start: string | null, end: string | null): GraphAssertion {
  return {
    id, sourceId: "a", targetId: "b", predicate: "involves", label: "involves",
    certainty: "observed", review: "unreviewed", revision, recordedAt: through, evidence: [], reason: null,
    time: { claimed: "original", zone: "+01:00", basis: "event", bestUtc: start,
      earliestUtc: start, latestUtc: end, observedAt: through, ingestedAt: through, precisionNs: "1" },
  };
}
const page: ReplayPage = {
  projection: {
    revision, nodes: ["a", "b"].map(id => ({ id, kind: "entity", label: id })), scope: "",
    edges: [edge("first", from, through)], caseStatus: "open", coverage: [],
    knownFrom: from, recordedAt: through, nextCursor: null,
  },
  unknownTime: [], nextCursor: null,
};
afterEach(() => vi.unstubAllGlobals());

it("shows precision in exact units without rounding or inventing zero precision", () => {
  expect(formatPrecision("0")).toBe("unknown");
  expect(formatPrecision("1000000000")).toBe("1 s");
  expect(formatPrecision("250000000")).toBe("250 ms");
  expect(formatPrecision("3000")).toBe("3 µs");
  expect(formatPrecision("999")).toBe("999 ns");
  expect(formatPrecision("9007199254740993")).toBe("9007199254740993 ns");
});

it("keeps fractions and shows both dates for overnight incident windows", () => {
  expect(formatWindow(incident)).toBe("00:00:00–00:04:00 UTC");
  const early = "2025-12-31T23:59:59.999999999Z";
  expect(formatWindow({ from: early, through })).toBe(early + "–" + through);
});

it("switches replay axes without moving live state", async () => {
  const head = "9007199254740995";
  const fetcher = vi.fn<typeof fetch>();
  vi.stubGlobal("fetch", fetcher);
  let finish!: (response: Response) => void;
  fetcher.mockReturnValueOnce(new Promise(resolve => { finish = resolve; }))
    .mockResolvedValueOnce(Response.json(page));
  const old = new AbortController();
  const stale = loadReplay("example", paused, old.signal);
  old.abort();
  const next = await loadReplay("example", incident, new AbortController().signal);
  finish(Response.json(page));
  await expect(stale).rejects.toMatchObject({ name: "AbortError" });
  expect(next.projection.revision).toBe(revision);
  expect(newRevisions(incident, head)).toBe("2");
  expect(incident.knownAt).toBe(revision);
  const step = stepReplay(paused, 1, head);
  expect(step.knownAt).toBe("9007199254740994");
  expect(stepReplay(step, -1, head)).toEqual(paused);
  expect(stepReplay(step, 1, head).knownAt).toBe(head);
  expect(stepReplay({ ...paused, knownAt: head }, 1, head).knownAt).toBe(head);
  expect(stepReplay({ ...paused, knownAt: "1" }, -1, head).knownAt).toBe("1");
  expect(fetcher.mock.calls[1][0]).toContain("knownAt=" + revision);
});

it("joins pages at a pinned cutoff, preserving unknown time and opaque cursors", async () => {
  const unknown = edge("unknown", null, null);
  const fetcher = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ ...page, nextCursor: "a+/&" }))
    .mockResolvedValueOnce(Response.json({ ...page, projection: { ...page.projection, edges: [] }, unknownTime: [unknown] }));
  vi.stubGlobal("fetch", fetcher);
  const signal = new AbortController().signal;
  const result = await loadReplay("case/example", incident, signal);
  expect(result).toEqual({ ...page, unknownTime: [unknown] });
  expect(fetcher.mock.calls[1][0]).toBe("/api/v1/cases/case%2Fexample/graph/replay?" +
    new URLSearchParams({ ...incident, cursor: "a+/&" }));
  expect(fetcher.mock.calls[1][1]).toMatchObject({ cache: "no-store", signal });
});

it("rejects changed revisions, repeated cursors, missing endpoints and blank unknown captions", async () => {
  const bad = { ...page, nextCursor: "same" };
  const fetcher = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(Response.json({ ...page, projection: { ...page.projection, revision: "3" } }))
    .mockResolvedValueOnce(Response.json(bad)).mockResolvedValueOnce(Response.json(bad))
    .mockResolvedValueOnce(Response.json({ ...page, projection: { ...page.projection, nodes: [] } }))
    .mockResolvedValueOnce(Response.json({ ...page, unknownTime: [{ ...edge("bad", null, null), label: " " }] }));
  vi.stubGlobal("fetch", fetcher);
  const signal = new AbortController().signal;
  await expect(fetchReplay("example", paused, signal)).rejects.toMatchObject({ status: 409 });
  await expect(loadReplay("example", incident, signal)).rejects.toThrow(/cursor/i);
  await expect(loadReplay("example", incident, signal)).rejects.toThrow(/endpoint/i);
  await expect(fetchReplay("example", incident, signal)).rejects.toThrow(/label/i);
});

it("rejects a chain of unique replay cursors before fetching page 101", async () => {
  let n = 0;
  const fetch = vi.fn(async () => Response.json({ ...page, nextCursor: ++n <= 100 ? String(n) : null }));
  vi.stubGlobal("fetch", fetch);
  await expect(loadReplay("example", paused, new AbortController().signal)).rejects.toThrow(/limit/i);
  expect(fetch).toHaveBeenCalledTimes(100);
});

it("isolates markup, bidi and controls in replay labels, coverage source IDs and timestamps", () => {
  const hostile = "<img>\u202e\u0001";
  const row = edge("bad", null, null);
  const fixture = { ...page, projection: { ...page.projection, knownFrom: hostile, recordedAt: hostile,
    nodes: [{ ...page.projection.nodes[0], label: hostile }],
    coverage: [{ sourceId: hostile, state: "partial", reasonCode: "gap", evidence: [] }],
    edges: [{ ...row, label: hostile, recordedAt: hostile, time: { ...row.time, observedAt: hostile, ingestedAt: hostile } }],
  } };
  const html = renderToStaticMarkup(createElement(ReplayEvents, { page: fixture, onEvidence: vi.fn() })) +
    renderToStaticMarkup(createElement(ReplayControls, { page: fixture, query: paused, liveRevision: revision, onChange: vi.fn() }));
  expect(html).not.toMatch(/<img|\u202e|\u0001/);
  expect(html.match(/&lt;img&gt;<span class="esc">U\+202E<\/span><span class="esc">U\+0001<\/span>/g)).toHaveLength(7);
});

it("groups touching and transitive overlaps without losing sub-millisecond gaps", () => {
  const stamp = (n: number) => "2026-01-01T00:00:00.00000000" + n + "Z";
  const a = edge("a", from, stamp(2)), b = edge("b", stamp(2), stamp(4));
  const c = edge("c", stamp(3), stamp(5)), d = edge("d", stamp(6), through);
  const unknown = edge("unknown", null, null);
  expect(clockGroups([d, c, unknown, a, b])).toEqual({ ranges: [[a, b, c], [d]], unknown: [unknown] });
  expect(a.time.claimed).toBe("original");
});

it("steps incident windows without advancing case knowledge", () => {
  const query: ReplayQuery = { ...incident, through: "2026-01-01T00:01:00Z" };
  const bounds = { from, through };
  const next = stepReplay(query, 1, "9007199254740995", bounds);
  expect(next).toMatchObject({ knownAt: revision, from, through: "2026-01-01T00:02:00.000Z" });
  expect(stepReplay(incident, 1, revision, bounds)).toEqual(incident);
});

it("clamps to recording history despite outlying claims and preserves incident precision", () => {
  const early = "2025-12-31T23:58:00.000000123Z";
  const late = "2026-01-02T00:00:00Z";
  expect(incidentBounds({ ...page, projection: { ...page.projection, edges: [edge("late", early, late)] } })).toEqual({ from, through });
  const bounds = { from: early, through };
  const q = { ...incident, from: early, through: early };
  expect(stepReplay(q, 1, revision, bounds)).toMatchObject({ through: "2025-12-31T23:59:00.000000123Z" });
  expect(inWindow(q, bounds)).toBe(true);
  expect(inWindow({ ...q, from: early.replace("123", "122") }, bounds)).toBe(false);
  expect(inWindow({ from: through, through: from }, bounds)).toBe(false);
});

it("withdraws replay on access reset even if the live replacement arrived in the same commit", () => {
  expect(replayVisibility(3, 4, revision)).toBe("withdrawn");
  expect(replayVisibility(3, 3, undefined)).toBe("withdrawn");
  expect(replayVisibility(3, 3, revision)).toBe("ready");
  expect(replayVisibility(undefined, 3, revision)).toBe("live");
});

it("binds incident bounds to an available revision", () => {
  const prior = { knownAt: revision, window: { from, through } };
  expect(availableBounds(paused, page, prior)).toEqual(prior.window);
  expect(availableBounds(paused, undefined, prior)).toBeUndefined();
  expect(availableBounds({ ...paused, knownAt: "2" }, page, prior)).toBeUndefined();
  expect(availableBounds(paused, page, { ...prior, knownAt: "2" })).toBeUndefined();
});
