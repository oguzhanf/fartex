import { afterEach, expect, test, vi } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { NeedsAttention } from "./shell/NeedsAttention";
import { attentionTracker, invalidatesReview, loadAttention, pollDelay, rankAttention, reviewHref } from "./attention";
import { fetchAttention, fetchAttentionPreview, type AttentionItem } from "./attentionApi";

const item: AttentionItem = {
  caseId: "example", targetId: "request", id: "approval:request", revision: "1", title: "Collect audit records",
  kind: "approval", urgency: 1, impact: 2, openedAt: "2026-01-01T00:00:00Z", dueAt: null, interrupt: true,
};
const now = Date.parse("2026-01-02T00:00:00Z");
afterEach(() => vi.unstubAllGlobals());

test("interrupts only a new actionable time-critical decision", () => {
  const update = attentionTracker();
  const passive = { ...item, interrupt: false };
  const critical = { ...item, revision: "2" };
  expect(update([item], now).changes).toEqual([]);
  expect(update([passive], now).changes).toEqual([]);
  expect(update([critical, critical], now).changes).toEqual([critical]);
  expect(update([critical], now).changes).toEqual([]);
  const revised = { ...item, revision: "3" };
  expect(update([revised], now).changes).toEqual([revised]);
  expect(update([], now).changes).toEqual([]);
  expect(update([critical], now).changes).toEqual([]);
  expect(update([{ ...item, revision: "4" }], now).changes).toEqual([{ ...item, revision: "4" }]);
  expect(update([{ ...item, revision: "4" }], now).changes).toEqual([]);
  expect(update([{ ...item, id: "expired", dueAt: new Date(now).toISOString() }], now).changes).toEqual([]);
});

test("a deadline crossing can become critical at the same revision, once", () => {
  const update = attentionTracker();
  update([{ ...item, interrupt: false }], now);
  expect(update([item], now).changes).toEqual([item]);
  expect(update([item], now).changes).toEqual([]);
  update([{ ...item, interrupt: false }], now);
  expect(update([item], now).changes).toEqual([]);
});

test("a completion fences stale revisions while allowing a later reopening", () => {
  const update = attentionTracker();
  update([], now);
  const latest = { ...item, revision: "9007199254740993" };
  expect(update([latest], now).changes).toEqual([latest]);
  update([], now);
  expect(update([{ ...item, revision: "9007199254740992" }], now).changes).toEqual([]);
  expect(update([latest], now).changes).toEqual([]);
  const reopened = { ...item, revision: "9007199254740994" };
  expect(update([reopened], now).changes).toEqual([reopened]);
});

test("expired and completed rows stay out of the displayed queue", () => {
  const update = attentionTracker();
  expect(update([item], now).visible).toEqual([item]);
  update([], now);
  expect(update([item], now).visible).toEqual([]);
  expect(update([{ ...item, revision: "2", dueAt: new Date(now).toISOString() }], now).visible).toEqual([]);
});

test("orders by urgency, impact, exact instant and stable ID without mutating the input", () => {
  const rows = [
    { ...item, id: "b", openedAt: "2026-01-01T00:00:00.000002Z" },
    { ...item, id: "a", openedAt: "2026-01-01T00:00:00.000002Z" },
    { ...item, id: "c", openedAt: "2026-01-01T01:00:00.000001+01:00" },
    { ...item, id: "d", impact: 3 }, { ...item, id: "e", urgency: 2, impact: 0 },
  ];
  expect(rankAttention(Object.freeze(rows)).map(row => row.id)).toEqual(["e", "d", "c", "a", "b"]);
});

test("loads a complete scoped snapshot with encoded cursors and newest revision per identity", async () => {
  const fetch = vi.fn()
    .mockResolvedValueOnce(Response.json({ items: [item], nextCursor: "a&b" }))
    .mockResolvedValueOnce(Response.json({ items: [{ ...item, revision: "2" }, item], nextCursor: null }));
  vi.stubGlobal("fetch", fetch);
  expect(await loadAttention(item.caseId, new AbortController().signal)).toEqual({
    items: [{ ...item, revision: "2" }], more: false, stale: false,
  });
  expect(fetch.mock.calls.map(args => args[0])).toEqual([
    "/api/v1/cases/example/attention", "/api/v1/cases/example/attention?cursor=a%26b",
  ]);
});

test("backs off unchanged and hidden polls, then resets after a change", () => {
  expect([0, 1, 2, 10].map(count => pollDelay(count, false))).toEqual([5000, 10000, 20000, 30000]);
  expect(pollDelay(0, true)).toBe(60000);
});

test("bounds even unique cursors and keeps a lower bound on pending decisions", async () => {
  let n = 0;
  const fetch = vi.fn(async () => Response.json({ items: [{ ...item, id: String(++n) }], nextCursor: n < 5 ? String(n) : null }));
  vi.stubGlobal("fetch", fetch);
  const result = await loadAttention(null, new AbortController().signal);
  expect(fetch).toHaveBeenCalledTimes(3);
  expect(result).toMatchObject({ more: true, stale: false, items: [{ id: "1" }, { id: "2" }, { id: "3" }] });
  expect(renderToStaticMarkup(createElement(NeedsAttention, { ...result, onOpen: vi.fn() }))).toContain("At least +2 more");
});

test.each([409, 503])("keeps the first page when a threshold change interrupts paging (%i)", async status => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json({ items: [item], nextCursor: "next" }))
    .mockResolvedValueOnce(Response.json({}, { status })));
  expect(await loadAttention(null, new AbortController().signal)).toEqual({ items: [item], more: true, stale: true });
});

test.each([401, 403, 404])("a loss of access on page two discards the first page (%i)", async status => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json({ items: [item], nextCursor: "next" }))
    .mockResolvedValueOnce(Response.json({}, { status })));
  await expect(loadAttention(null, new AbortController().signal)).rejects.toMatchObject({ status });
});

test("preserves scoped rows on repeated cursor but rejects a foreign case and late cancelled response", async () => {
  const ctl = new AbortController();
  let reads = 0;
  const fetch = vi.fn(async () => Response.json({ items: [item], nextCursor: ++reads <= 3 ? "again" : null }));
  vi.stubGlobal("fetch", fetch);
  await expect(loadAttention("other", ctl.signal)).rejects.toThrow();
  expect(fetch).toHaveBeenCalledTimes(1);
  expect(await loadAttention(null, ctl.signal)).toEqual({ items: [item], more: true, stale: true });
  expect(fetch.mock.calls[1]).toContain("/api/v1/attention");
  const late = fetchAttention(null, null, ctl.signal);
  ctl.abort();
  await expect(late).rejects.toThrow();
});

test("a failed second read cannot consume urgent announcements, and a truncated list cannot retire them", () => {
  const update = attentionTracker();
  const passive = { ...item, interrupt: false };
  const other = { ...item, id: "other" };
  update([passive], now);
  update([], now, { more: true });
  update([item, other], now, { preview: true });
  expect(update([item, other], now).changes).toEqual([item, other]);
  expect(update([item, other], now).changes).toEqual([]);
});

test("links to the item's own live review surface", () => {
  expect(reviewHref(item)).toBe("#/cases/example/collections");
  expect(reviewHref(item, item.caseId)).toBeNull();
  expect(reviewHref({ ...item, kind: "contradiction" })).toBe("#/cases/example");
  expect(reviewHref({ ...item, kind: "blocked_agent" })).toBe("#/cases/example");
});

test("restores a returning decision only after a fresh matching read, quietly", () => {
  const update = attentionTracker();
  update([item], now);
  update([], now);
  const returning = update([item], now);
  expect(returning.visible).toEqual([]);
  expect(returning.recheck).toEqual([item]);
  expect(update([], now, { confirmed: returning.recheck }).visible).toEqual([]);
  expect(update([{ ...item, targetId: "other" }], now, { confirmed: returning.recheck }).visible).toEqual([]);
  const confirmed = update([item], now, { confirmed: returning.recheck });
  expect(confirmed.visible).toEqual([item]);
  expect(confirmed.changes).toEqual([]);
});

test("keeps an approval confirmation on unrelated traffic but fences its own updates", () => {
  expect(invalidatesReview(item, "graph.changed", "{}")).toBe(false);
  expect(invalidatesReview(item, "agent.run", "{}")).toBe(false);
  expect(invalidatesReview(item, "reach.updated", '{"request_id":"other"}')).toBe(false);
  expect(invalidatesReview(item, "reach.updated", '{"request_id":"request"}')).toBe(true);
  expect(invalidatesReview(item, "reach.updated", "invalid")).toBe(true);
  expect(invalidatesReview(item, "reach.access_changed", "{}")).toBe(true);
});

test("binds the older approval preview to the authorized case, target and revision", async () => {
  const review = { id: item.targetId, case_id: item.caseId, revision: 1, state: "pending", can_approve: true };
  const page = { items: [item], nextCursor: null, review };
  const fetch = vi.fn().mockResolvedValueOnce(Response.json(page))
    .mockResolvedValueOnce(Response.json({ ...page, review: { ...review, case_id: "other" } }))
    .mockResolvedValueOnce(Response.json({ ...page, review: { ...review, revision: 2 } }))
    .mockResolvedValueOnce(Response.json({ ...page, items: [{ ...item, targetId: "other" }] }))
    .mockResolvedValueOnce(Response.json({ ...page, items: [] }));
  vi.stubGlobal("fetch", fetch);
  const read = () => fetchAttentionPreview(item, new AbortController().signal);
  expect(await read()).toEqual(review);
  expect(fetch.mock.calls[0][0]).toBe("/api/v1/cases/example/attention?preview=request&revision=1");
  for (let i = 0; i < 4; i++) await expect(read()).rejects.toThrow();
});
