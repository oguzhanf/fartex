import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { fetchEvents, fetchEventCSV, type EventPage, type EventQuery } from "../analysisApi";
import { openEventStream } from "../events";
import { NowContext } from "../ui";
import { EventActions, EventFilters, SearchStatus } from "./EventSearch";
import { createEventSearch, subscribeAnalysis } from "./useEventSearch";

const CASE = "12345678-1234-1234-1234-123456789abc";
const OTHER = "12345678-1234-1234-1234-123456789abd";
const streamUrl = (id: string) => `/api/v1/cases/${id}/events`;
const page = (snapshot_id: string, next_cursor: string | null = null): EventPage => ({
  snapshot_id, next_cursor, items: [], total_matches: 0, truncated: !!next_cursor, snapshot_token: "pin+&=",
  coverage: { state: "complete", unknown: false, parsed: 0, skipped: 0, fallback: 0, verified_ranges: [], reason_codes: [],
    verified_ranges_total: 0, reason_codes_total: 0, truncated: false },
});
const json = (data: unknown, status = 200, headers?: HeadersInit) => Response.json(data, { status, headers });
const searchError = (status: number, error: string) => json({ error, message: "<img src=hostile>\u202e" }, status, { "Retry-After": "3" });
const query: EventQuery = { contains: "login", include_unknown: true };
const noop = () => {};
const turn = () => new Promise<void>((done) => setTimeout(done, 0));

function setup() {
  const requests: { url: URL; signal: AbortSignal; reply: (response: Response) => void }[] = [];
  vi.stubGlobal("fetch", vi.fn((url: string, options: RequestInit) => {
    if (url.endsWith("/analysis-progress")) return Promise.resolve(json({ state: "pending" }));
    return new Promise<Response>((reply) => requests.push({ url: new URL(url, "http://portal.test"), signal: options.signal!, reply }));
  }));
  const reader = createEventSearch(CASE, noop);
  reader.start();
  return { reader, requests };
}

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("analysis pagination and invalidation", () => {
  it("aborts an old filter and ignores a late response", async () => {
    const { reader, requests } = setup();
    reader.submit(query);
    expect(requests[0].signal.aborted).toBe(true);
    requests[1].reply(json(page("new")));
    await vi.waitFor(() => expect(reader.current().page?.snapshot_id).toBe("new"));
    requests[0].reply(json(page("old")));
    await turn();
    expect(reader.current().page?.snapshot_id).toBe("new");
    reader.dispose();
  });

  it("cancels and clears the previous case even if its response arrives late", async () => {
    const { reader, requests } = setup();
    requests[0].reply(json(page("previous", "cursor")));
    await vi.waitFor(() => expect(reader.current().page?.snapshot_id).toBe("previous"));
    reader.more(noop);
    reader.dispose();
    const next = createEventSearch(OTHER, noop);
    next.start();
    expect(requests[1].signal.aborted).toBe(true);
    expect(reader.current().page).toBeNull();
    expect(requests[2].url.pathname).toContain(OTHER);
    requests[1].reply(json(page("previous")));
    requests[2].reply(json(page("current")));
    await vi.waitFor(() => expect(next.current().page?.snapshot_id).toBe("current"));
    expect(reader.current().page).toBeNull();
    next.dispose();
  });

  it("cancels the cursor request, restores focus and keeps the current page", async () => {
    const { reader, requests } = setup();
    requests[0].reply(json(page("first", "opaque&cursor")));
    await vi.waitFor(() => expect(reader.current().page?.snapshot_id).toBe("first"));
    const focus = vi.fn();
    reader.more(focus);
    expect(requests[1].url.searchParams.get("cursor")).toBe("opaque&cursor");
    reader.cancelPage();
    expect(requests[1].signal.aborted).toBe(true);
    expect(focus).toHaveBeenCalledTimes(1);
    requests[1].reply(json(page("discard")));
    await turn();
    expect(reader.current().page?.snapshot_id).toBe("first");
    expect(reader.current().pending).toBeNull();
    reader.dispose();
  });

  it("coalesces committed case frames into one refetch of only the affected analysis state", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("window", new EventTarget());
    const fetch = vi.fn(async (url: string) => json(url.endsWith("/analysis-progress") ? { state: "pending" } : page("committed")));
    vi.stubGlobal("fetch", fetch);
    const reader = createEventSearch(CASE, noop);
    const other = createEventSearch(OTHER, noop);
    const stop = subscribeAnalysis(CASE, reader.invalidate);
    const stopOther = subscribeAnalysis(OTHER, other.invalidate);
    reader.start();
    other.start();
    const legacy = vi.fn();
    let wire!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start(controller) { wire = controller; } });
    const stream = openEventStream({
      url: streamUrl(CASE),
      onEvent: legacy,
      onState: noop,
      fetchFn: async () => new Response(body),
    });
    await vi.advanceTimersByTimeAsync(1000);
    expect(fetch).toHaveBeenCalledTimes(6);
    wire.enqueue(new TextEncoder().encode(
      'id: 7\nevent: finding.recorded\ndata: {}\n\nevent: analysis.updated\ndata: {}\n\nevent: analysis.updated\ndata: {}\n\n',
    ));
    await vi.advanceTimersByTimeAsync(1000);
    const calls = fetch.mock.calls.map(([url]) => url);
    expect(calls.filter((url) => url.includes(CASE) && url.includes("/event-records?"))).toHaveLength(3);
    expect(calls.filter((url) => url.includes(CASE) && url.endsWith("/analysis-progress"))).toHaveLength(3);
    expect(calls.filter((url) => url.includes(OTHER))).toHaveLength(2);
    expect(legacy.mock.calls.map(([event]) => event.type)).toEqual(["finding.recorded"]);
    stream.close();
    wire.close();
    stop();
    stopOther();
    reader.dispose();
    other.dispose();
  });

  it("clears scoped results and cancels work before checking a source-scope update", async () => {
    const { reader, requests } = setup();
    requests[0].reply(json(page("prior-scope", "cursor")));
    await vi.waitFor(() => expect(reader.current().page?.snapshot_id).toBe("prior-scope"));
    reader.more(noop);
    reader.invalidate("refresh");
    expect(reader.current().page).toBeNull();
    expect(requests[1].signal.aborted).toBe(true);
    reader.dispose();
  });

  it("keeps the original filters on a cursor page and only appends the matching snapshot", async () => {
    const { reader, requests } = setup();
    const item = (id: string) => ({ id }) as EventPage["items"][number];
    reader.submit(query);
    requests[1].reply(json({ ...page("snapshot", "cursor"), items: [item("a")] }));
    await vi.waitFor(() => expect(reader.current().page?.items.map(({ id }) => id)).toEqual(["a"]));
    reader.more(noop);
    expect(requests[2].url.searchParams.get("contains")).toBe(query.contains);
    requests[2].reply(json({ ...page("snapshot", "next"), total_matches: 7, items: [item("a"), item("b")] }));
    await vi.waitFor(() => expect(reader.current().page?.items.map(({ id }) => id)).toEqual(["a", "b"]));
    expect(renderToStaticMarkup(createElement(SearchStatus, { state: reader.current() })))
      .toContain("2 of 7 events loaded · More available");
    reader.more(noop);
    requests[3].reply(json({ ...page("other"), items: [item("wrong")] }));
    await vi.waitFor(() => expect(reader.current().error?.code).toBe("stale_cursor"));
    expect(reader.current().page?.items.map(({ id }) => id)).toEqual(["a", "b"]);
    reader.dispose();
  });

  it("pins the export check and download to the submitted search and blocks missing or stale snapshots", async () => {
    const { reader, requests } = setup();
    void reader.exportCSV();
    expect(requests).toHaveLength(1);
    requests[0].reply(json({ ...page("empty"), snapshot_token: "" }));
    await vi.waitFor(() => expect(reader.current().pending).toBeNull());
    void reader.exportCSV();
    expect(requests).toHaveLength(1);
    reader.submit(query);
    requests[1].reply(json(page("visible")));
    await vi.waitFor(() => expect(reader.current().pending).toBeNull());
    const csv = reader.exportCSV();
    expect(requests[2].url.searchParams.get("snapshot_token")).toBe("pin+&=");
    expect(requests[2].url.searchParams.get("contains")).toBe("login");
    requests[2].reply(new Response("data"));
    await csv;
    expect(renderToStaticMarkup(createElement(SearchStatus, { state: reader.current() })))
      .toContain('name="snapshot_token" value="pin+&amp;="');
    reader.submit({ contains: "new" });
    void reader.exportCSV();
    expect(requests).toHaveLength(4);
    expect(reader.current().exportCoverage).toBeNull();
    reader.dispose();
  });

  it("invalidates pending detail and export on case access loss", async () => {
    const { reader, requests } = setup();
    requests[0].reply(json(page("visible", "cursor")));
    await vi.waitFor(() => expect(reader.current().pending).toBeNull());
    reader.more(noop);
    const id = "a".repeat(64);
    const detail = reader.openDetail(id);
    const csv = reader.exportCSV();
    reader.invalidate("access");
    expect(requests.slice(1).map(({ signal }) => signal.aborted)).toEqual([true, true, true]);
    expect(reader.current().detail).toBeNull();
    expect(reader.current().progress).toBeNull();
    expect(reader.current().error?.status).toBe(403);
    requests[1].reply(json(page("stale")));
    requests[2].reply(json({ id }));
    requests[3].reply(new Response("stale"));
    await Promise.all([detail, csv]);
    expect(reader.current().exportCoverage).toBeNull();
    expect(reader.current().page).toBeNull();
    reader.dispose();
  });

  it("shows a stale cursor and restarts at page one only when requested", async () => {
    const { reader, requests } = setup();
    requests[0].reply(json(page("old", "cursor")));
    await vi.waitFor(() => expect(reader.current().page?.snapshot_id).toBe("old"));
    reader.more(noop);
    requests[1].reply(searchError(409, "stale_cursor"));
    await vi.waitFor(() => expect(reader.current().error?.code).toBe("stale_cursor"));
    const html = renderToStaticMarkup(createElement(SearchStatus, { state: reader.current() }));
    expect(html).toContain("cursor expired");
    expect(html).toContain("Showing stale results");
    expect(requests).toHaveLength(2);
    reader.submit(reader.current().query);
    expect(requests[2].url.searchParams.has("cursor")).toBe(false);
    reader.dispose();
  });

  it.each([[404, "not_found", "unavailable"], [403, "denied", "denied"], [429, "limited", "3 s"], [503, "query_unavailable", "3 s"]] as const)(
    "shows HTTP %i and avoids retry loops", async (status, code, message) => {
      const { reader, requests } = setup();
      requests[0].reply(json(page("visible")));
      await vi.waitFor(() => expect(reader.current().page).not.toBeNull());
      reader.submit(query);
      requests[1].reply(searchError(status, code));
      await vi.waitFor(() => expect(reader.current().error?.status).toBe(status));
      const html = renderToStaticMarkup(createElement(NowContext.Provider, { value: new Date() },
        createElement(SearchStatus, { state: reader.current() })));
      expect(html).toContain(message);
      expect(html).not.toMatch(/<img|\u202e/);
      expect(reader.current().page === null).toBe(status === 403 || status === 404);
      if (status === 429 || status === 503) reader.submit(query);
      expect(requests).toHaveLength(2);
      reader.dispose();
    },
  );

  it("encodes literal UTC offsets and filters, and reads export coverage without a cursor", async () => {
    const fetch = vi.fn(async (_url: string) => json(page("ok"), 200, {
      "X-Fartex-Coverage": "partial", "X-Fartex-Coverage-Unknown": "true",
    }));
    vi.stubGlobal("fetch", fetch);
    const signal = new AbortController().signal;
    const filters = { from: "2026-12-13T09:00:00+04:00", contains: "a&b", cursor: "opaque" };
    await fetchEvents(CASE, filters, signal);
    const csv = await fetchEventCSV(CASE, filters, "pin", signal);
    expect(fetch.mock.calls[0][0]).toContain("09%3A00%3A00%2B04%3A00");
    expect(fetch.mock.calls[0][0]).toContain("contains=a%26b");
    expect(fetch.mock.calls[0][0]).toContain("cursor=opaque");
    expect(fetch.mock.calls[1][0]).not.toContain("cursor=");
    expect(fetch.mock.calls[1][0]).toContain("snapshot_token=pin");
    expect(csv.url).toBe(fetch.mock.calls[1][0]);
    expect(csv.coverage).toBe("partial");
    expect(csv.unknown).toBe(true);
    const reader = createEventSearch(CASE, noop);
    const html = renderToStaticMarkup(createElement(SearchStatus, { state: { ...reader.current(), pending: null, exportCoverage: csv } }));
    expect(html).toContain(`action="/api/v1/cases/${CASE}/event-records.csv"`);
    expect(html).toContain('name="contains" value="a&amp;b"');
    expect(html).toContain("CSV coverage at export check");
    expect(html).toContain("Download events CSV");
  });

  it("gives keyboard-native filter, paging and export controls accessible names", () => {
    const html = renderToStaticMarkup(createElement(EventFilters, { onSubmit: noop }));
    for (const name of ["Message contains", "From (UTC or offset)", "To (UTC or offset)", "Match field", "Exact value", "Include unknown time", "Search events"]) {
      expect(html).toContain(name);
    }
    expect(html).toContain('type="submit"');
    expect(html).not.toContain('tabindex="-1"');
    const actions = renderToStaticMarkup(createElement(EventActions, {
      more: true, paging: true, exporting: false, retry: true, onMore: noop, onCancel: noop, onExport: noop, onRetry: noop,
    }));
    for (const name of ["Load more events", "Cancel loading more events", "Export events CSV", "Restart event search"]) {
      expect(actions).toContain(name);
    }
    expect(actions).not.toContain('tabindex="-1"');
  });
});
