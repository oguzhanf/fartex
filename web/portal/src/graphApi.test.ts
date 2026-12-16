import { afterEach, expect, it, vi } from "vitest";
import { openEventStream } from "./events";
import {
  createGraphClient, fetchGraphAssertion, fetchGraphChanges, fetchGraphProjection,
  type GraphAssertion, type GraphChanges, type GraphProjection,
} from "./graphApi";

const revision = "9007199254740993";
const stamp = "2026-01-01T00:00:00Z";
const node = (id: string) => ({ id, kind: "entity" as const, label: id });
const edge: GraphAssertion = {
  id: "e", sourceId: "a", targetId: "b", predicate: "involves", label: "involves",
  certainty: "observed", review: "unreviewed", revision, recordedAt: stamp,
  evidence: [], reason: null,
  time: { claimed: "", zone: "", basis: "", bestUtc: null, earliestUtc: null,
    latestUtc: null, observedAt: stamp, ingestedAt: stamp, precisionNs: "0" },
};
const base: GraphProjection = {
  revision, scope: "A+/", nodes: [node("a"), node("b")], edges: [edge],
  coverage: [{ sourceId: "a", state: "unknown", reasonCode: "unavailable", evidence: [] }],
  caseStatus: "open", nextCursor: null, knownFrom: stamp, recordedAt: stamp,
};
const delta: GraphChanges = {
  after: revision, through: "9007199254741005", scope: "B", reset: false,
  upsertNodes: [node("c"), { ...node("a"), label: "updated" }],
  upsertEdges: [{ ...edge, id: "f", targetId: "c" }],
  removeNodeIds: ["b"], removeEdgeIds: ["e"], coverage: [], caseStatus: "closed",
};
const changed = { id: "7", type: "graph.changed", data: "{}" };

function fixture() {
  const fetcher = vi.fn<typeof fetch>();
  vi.stubGlobal("fetch", fetcher);
  const publish = vi.fn<(p: GraphProjection | null) => void>();
  const error = vi.fn();
  const client = createGraphClient(publish, error);
  const stream = client.select("c1");
  return { fetcher, publish, error, client, stream };
}
afterEach(() => vi.unstubAllGlobals());

it("encodes scoped reads and preserves exact revisions and request cancellation", async () => {
  const { fetcher } = fixture();
  fetcher.mockResolvedValueOnce(Response.json(base)).mockResolvedValueOnce(Response.json(edge));
  const signal = new AbortController().signal;
  await fetchGraphProjection("c/1", { at: revision, focusId: "x+y", cursor: "a&b", whole: false, limit: 4 }, signal);
  expect(await fetchGraphAssertion("c/1", "a/b", revision, signal)).toEqual(edge);
  expect(fetcher.mock.calls.map(([url]) => url)).toEqual([
    "/api/v1/cases/c%2F1/graph/projection?at=" + revision + "&focusId=x%2By&cursor=a%26b&whole=false&limit=4",
    "/api/v1/cases/c%2F1/graph/assertions/a%2Fb?at=" + revision,
  ]);
  for (const [, init] of fetcher.mock.calls) {
    expect(init?.signal).toBe(signal);
    expect(init).toMatchObject({ cache: "no-store", credentials: "same-origin" });
  }
});

it("requires a nonblank label for every relationship", async () => {
  const { fetcher } = fixture();
  const invalid = { ...edge, id: "other", label: "  " };
  fetcher.mockResolvedValueOnce(Response.json({ ...base, edges: [edge, invalid] }))
    .mockResolvedValueOnce(Response.json({ ...delta, upsertEdges: [edge, invalid] }))
    .mockResolvedValueOnce(Response.json(invalid));
  const signal = new AbortController().signal;
  await expect(fetchGraphProjection("c", {}, signal)).rejects.toThrow(/label/);
  await expect(fetchGraphChanges("c", revision, "A", signal)).rejects.toThrow(/label/);
  await expect(fetchGraphAssertion("c", "other", revision, signal)).rejects.toThrow(/label/);
});

it("assembles all pages before applying jumps, removes, upserts and replacement metadata", async () => {
  const { fetcher, publish, stream } = fixture();
  fetcher.mockResolvedValueOnce(Response.json({ ...base, scope: "", edges: [], nextCursor: "next", nodes: [node("a"), node("z")] }))
    .mockResolvedValueOnce(Response.json({ ...base, coverage: [] }))
    .mockResolvedValueOnce(Response.json(delta));
  await stream.refresh();
  expect(publish.mock.calls.filter(([p]) => p)).toEqual([[{ ...base, nodes: [node("a"), node("z"), node("b")] }]]);
  expect(fetcher.mock.calls[1][0]).toContain("cursor=next");
  await stream.refresh();
  expect(fetcher.mock.calls[2][0]).toBe("/api/v1/cases/c1/graph/changes?after=" + revision + "&scope=A%2B%2F");
  expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({
    nodes: [delta.upsertNodes[1], node("z"), node("c")], edges: delta.upsertEdges,
    scope: "B", revision: delta.through, coverage: [], caseStatus: "closed", recordedAt: "",
  }));
});

it("drops stale scope and revision replies", async () => {
  const { fetcher, publish, stream, client, error } = fixture();
  let finish!: (r: Response) => void;
  const pending = () => new Promise<Response>((resolve) => { finish = resolve; });
  fetcher.mockResolvedValueOnce(Response.json(base)).mockImplementationOnce(pending)
    .mockResolvedValueOnce(Response.json(delta)).mockImplementationOnce(pending)
    .mockResolvedValueOnce(Response.json({ ...base, scope: "new" }));
  await stream.refresh();
  const stale = stream.refresh();
  await stream.refresh();
  expect(fetcher.mock.calls[1][1]?.signal?.aborted).toBe(true);
  finish(Response.json({ ...delta, scope: "stale" }));
  await stale;
  expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ scope: "B" }));
  const switching = stream.refresh();
  const next = client.select("c2");
  expect(publish).toHaveBeenLastCalledWith(null);
  expect(fetcher.mock.calls[3][1]?.signal?.aborted).toBe(true);
  await next.refresh();
  expect(fetcher.mock.calls[4][0]).toBe("/api/v1/cases/c2/graph/projection");
  finish(new Response(null, { status: 403 }));
  await switching;
  stream.onEvent(changed);
  stream.onUnauthorized();
  expect(fetcher).toHaveBeenCalledTimes(5);
  expect(error).not.toHaveBeenCalled();
  expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ scope: "new" }));
});

it.each([{ reset: true }, { after: "2" }, { removeEdgeIds: [] }, { through: "9007199254740992" }, { scope: "" }])(
  "discards cached data and takes a fresh snapshot for %j", async (patch) => {
    const { fetcher, publish, stream } = fixture();
    fetcher.mockResolvedValueOnce(Response.json(base))
      .mockResolvedValueOnce(Response.json({ ...delta, ...patch }))
      .mockResolvedValueOnce(Response.json({ ...base, scope: "fresh", nodes: [], edges: [] }));
    await stream.refresh();
    await stream.refresh();
    expect(fetcher.mock.calls[2][0]).toBe("/api/v1/cases/c1/graph/projection");
    expect(publish.mock.calls.slice(-2)).toEqual([[null], [expect.objectContaining({ scope: "fresh", nodes: [], edges: [] })]]);
  },
);

it("restarts an expired cursor from page one", async () => {
  const { fetcher, publish, stream } = fixture();
  fetcher.mockResolvedValueOnce(Response.json({ ...base, scope: "", nextCursor: "next" }))
    .mockResolvedValueOnce(Response.json({ error: "graph_reset" }, { status: 409 }))
    .mockResolvedValueOnce(Response.json({ ...base, nodes: [], edges: [] }));
  await stream.refresh();
  expect(fetcher.mock.calls[2][0]).toBe("/api/v1/cases/c1/graph/projection");
  expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ nodes: [], edges: [] }));
});

it.each([401, 403, 404])("clears data and stops replay on HTTP %i", async (status) => {
  const { fetcher, publish, stream, error } = fixture();
  fetcher.mockResolvedValueOnce(Response.json(base)).mockResolvedValueOnce(new Response(null, { status }));
  await stream.refresh();
  await stream.refresh();
  stream.onEvent(changed);
  expect(fetcher).toHaveBeenCalledTimes(2);
  expect(publish).toHaveBeenLastCalledWith(null);
  expect(error).toHaveBeenCalledWith(expect.objectContaining({ status }));
});

it("aborts a pending change on session end and ignores replay", async () => {
  const { fetcher, publish, stream } = fixture();
  fetcher.mockResolvedValueOnce(Response.json(base)).mockResolvedValueOnce(Response.json(delta));
  await stream.refresh();
  const pending = stream.refresh();
  stream.onEvent({ ...changed, type: "session.ended" });
  expect(fetcher.mock.calls[1][1]?.signal?.aborted).toBe(true);
  await pending;
  stream.onState({ kind: "live" });
  expect(publish).toHaveBeenLastCalledWith(null);
  expect(fetcher).toHaveBeenCalledTimes(2);
});

it("resumes SSE and graph independently and resnapshots after a registered access notice", async () => {
  const { fetcher, publish, stream } = fixture();
  fetcher.mockResolvedValueOnce(Response.json(base)).mockResolvedValueOnce(Response.json(delta))
    .mockResolvedValueOnce(Response.json({ ...delta, after: delta.through }))
    .mockResolvedValueOnce(Response.json({ ...base, scope: "fresh" }));
  let first!: ReadableStreamDefaultController<Uint8Array>;
  const wire = vi.fn<typeof fetch>()
    .mockResolvedValueOnce(new Response(new ReadableStream({ start(c) { first = c; } })))
    .mockResolvedValueOnce(new Response("event: reach.access_changed\ndata: {}\n\n"))
    .mockResolvedValueOnce(new Response(null, { status: 404 }));
  const handle = openEventStream({
    ...stream, url: "/events", fetchFn: wire,
    sleep: async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      if (wire.mock.calls.length >= 2) handle.close();
    },
  });
  await vi.waitFor(() => expect(publish).toHaveBeenLastCalledWith(base));
  first.enqueue(new TextEncoder().encode("id: 7\nevent: graph.changed\ndata: {}\n\n"));
  await vi.waitFor(() => expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ scope: "B" })));
  first.close();
  await vi.waitFor(() => expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ scope: "fresh" })));
  handle.close();
  expect(wire.mock.calls[1][1]?.headers).toMatchObject({ "Last-Event-ID": "7" });
  expect(fetcher.mock.calls[2][0]).toContain("changes?after=" + delta.through + "&scope=B");
  expect(fetcher.mock.calls[3][0]).toBe("/api/v1/cases/c1/graph/projection");
  expect(publish.mock.calls.at(-2)).toEqual([null]);
  stream.onAccessDenied();
  expect(publish).toHaveBeenLastCalledWith(null);
});

it("finishes the snapshot during a burst then catches up once from its receipt", async () => {
  const { fetcher, stream, publish } = fixture();
  fetcher.mockResolvedValueOnce(Response.json({ ...base, scope: "", nextCursor: "next" }))
    .mockResolvedValueOnce(Response.json({ ...base, coverage: [] }))
    .mockResolvedValueOnce(Response.json(delta));
  const read = stream.refresh();
  for (let i = 0; i < 20; i++) stream.onEvent({ ...changed, id: String(i) });
  expect(fetcher).toHaveBeenCalledTimes(1);
  await read;
  await vi.waitFor(() => expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ scope: "B" })));
  expect(fetcher).toHaveBeenCalledTimes(3);
  expect(fetcher.mock.calls[2][0]).toContain("changes?after=" + revision + "&scope=A%2B%2F");
});

it("cancels a pending scoped delta when access changes", async () => {
  const { fetcher, stream, publish } = fixture();
  fetcher.mockResolvedValueOnce(Response.json(base)).mockResolvedValueOnce(Response.json(delta))
    .mockResolvedValueOnce(Response.json({ ...base, scope: "new" }));
  await stream.refresh();
  const old = stream.refresh();
  stream.onEvent({ ...changed, type: "reach.access_changed" });
  expect(fetcher.mock.calls[1][1]?.signal?.aborted).toBe(true);
  expect(publish).toHaveBeenLastCalledWith(null);
  await old;
  await vi.waitFor(() => expect(publish).toHaveBeenLastCalledWith(expect.objectContaining({ scope: "new" })));
  expect(fetcher.mock.calls[2][0]).toBe("/api/v1/cases/c1/graph/projection");
});

it("never publishes a snapshot with a missing endpoint", async () => {
  const { fetcher, stream, publish, error } = fixture();
  fetcher.mockResolvedValueOnce(Response.json({ ...base, nodes: [node("a")] }));
  await stream.refresh();
  expect(error).toHaveBeenCalledWith(expect.objectContaining({ message: expect.stringMatching(/endpoint/) }));
  expect(publish.mock.calls).toEqual([[null]]);
});
