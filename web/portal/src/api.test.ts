import { describe, expect, it, vi } from "vitest";
import { ApiError, createApi } from "./api";

type Call = { url: string; init: RequestInit };

function setup(status: number, body?: unknown) {
  const calls: Call[] = [];
  const fetchFn = (async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(body === undefined ? null : JSON.stringify(body), {
      status,
      headers: body === undefined ? {} : { "Content-Type": "application/json" },
    });
  }) as unknown as typeof fetch;
  const onUnauthorized = vi.fn();
  return { calls, api: createApi({ fetchFn, onUnauthorized }), onUnauthorized };
}

const header = (c: Call, name: string) =>
  (c.init.headers as Record<string, string>)[name];

describe("api request headers", () => {
  it("adds X-Fartex-Request to a POST", async () => {
    const { api, calls } = setup(201, { id: "1", ref: "C-0001" });
    await api.createCase("Phishing");
    expect(calls[0].url).toBe("/api/v1/cases");
    expect(calls[0].init.method).toBe("POST");
    expect(header(calls[0], "X-Fartex-Request")).toBe("1");
    expect(calls[0].init.body).toBe(JSON.stringify({ title: "Phishing" }));
  });

  it("adds X-Fartex-Request to logout and login", async () => {
    const a = setup(204);
    await a.api.logout();
    expect(header(a.calls[0], "X-Fartex-Request")).toBe("1");
    const b = setup(204);
    await b.api.login("tok");
    expect(header(b.calls[0], "X-Fartex-Request")).toBe("1");
    expect(b.calls[0].url).toBe("/api/v1/session/login");
  });

  it("does not add it to a GET", async () => {
    const { api, calls } = setup(200, { items: [] });
    await api.listCases();
    expect(header(calls[0], "X-Fartex-Request")).toBeUndefined();
    expect(calls[0].init.method ?? "GET").toBe("GET");
  });

  it("returns the items of a list", async () => {
    const { api } = setup(200, { items: [{ id: "a" }] });
    expect(await api.listCases()).toEqual([{ id: "a" }]);
  });
});

describe("api 401 handling", () => {
  it("calls onUnauthorized and throws on a 401", async () => {
    const { api, onUnauthorized } = setup(401, { error: "unauthorized" });
    await expect(api.listCases()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it("does not redirect when the sign-in link is refused, and keeps the server message", async () => {
    const msg =
      "This sign-in link has expired or was already used. Run: fartex login-link";
    const { api, onUnauthorized } = setup(401, {
      error: "link_invalid",
      message: msg,
    });
    const err = await api.login("old").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).message).toBe(msg);
    expect((err as ApiError).code).toBe("link_invalid");
    expect(onUnauthorized).not.toHaveBeenCalled();
  });

  it("reports a 401 from the session check without throwing noise twice", async () => {
    const { api, onUnauthorized } = setup(401, { error: "unauthorized" });
    await expect(api.getSession()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });
});

describe("api errors", () => {
  it("turns a network failure into an ApiError with status 0", async () => {
    const fetchFn = (async () => {
      throw new TypeError("failed");
    }) as unknown as typeof fetch;
    const api = createApi({ fetchFn, onUnauthorized: () => {} });
    const err = await api.listCases().catch((e: unknown) => e);
    expect((err as ApiError).status).toBe(0);
    expect((err as ApiError).message).toMatch(/Cannot reach the server/);
  });

  it("uses a plain fallback message when the body is not JSON", async () => {
    const { api } = setup(500);
    const err = await api.listCases().catch((e: unknown) => e);
    expect((err as ApiError).status).toBe(500);
    expect((err as ApiError).message.length).toBeGreaterThan(10);
  });

  it("builds the content link from the evidence id", () => {
    const { api } = setup(200);
    expect(api.contentUrl("a/b")).toBe("/api/v1/evidence/a%2Fb/content");
  });
});

describe("api: findings", () => {
  it("follows next_cursor for every page of findings and keeps the order", async () => {
    const pages: Record<string, unknown> = {
      "": { items: [{ id: "a" }, { id: "b" }], next_cursor: "p2" },
      p2: { items: [{ id: "c" }], next_cursor: "p3" },
      p3: { items: [{ id: "d" }], next_cursor: null },
    };
    const urls: string[] = [];
    const fetchFn = (async (url: string) => {
      urls.push(url);
      const cursor = new URL(url, "http://x").searchParams.get("cursor") ?? "";
      return new Response(JSON.stringify(pages[cursor]), { status: 200 });
    }) as unknown as typeof fetch;
    const api = createApi({ fetchFn });
    const seen: number[] = [];
    const all = (await api.listFindings("c1", (list) => seen.push(list.length))).items;
    expect(all.map((f) => f.id)).toEqual(["a", "b", "c", "d"]);
    expect(seen).toEqual([2, 3, 4]);
    expect(urls[0]).toBe("/api/v1/cases/c1/findings");
    expect(urls[1]).toBe("/api/v1/cases/c1/findings?cursor=p2");
  });

  it("says when it stopped at its limit and the server has more", async () => {
    let n = 0;
    const fetchFn = (async () => {
      n += 1;
      return new Response(JSON.stringify({ items: [{ id: `f${n}` }], next_cursor: `c${n}` }), { status: 200 });
    }) as unknown as typeof fetch;
    const r = await createApi({ fetchFn, maxFindingPages: 3 }).listFindings("c1");
    expect(r.items).toHaveLength(3);
    expect(r.more).toBe(true);
  });

  it("encodes the cursor", async () => {
    const urls: string[] = [];
    let n = 0;
    const fetchFn = (async (url: string) => {
      urls.push(url);
      n += 1;
      return new Response(JSON.stringify({ items: [{ id: `f${n}` }], next_cursor: n === 1 ? "a b&c=" : null }), { status: 200 });
    }) as unknown as typeof fetch;
    await createApi({ fetchFn }).listFindings("c1");
    expect(urls[1]).toBe("/api/v1/cases/c1/findings?cursor=a%20b%26c%3D");
  });

  it("asks for one finding, one page of occurrences, and one page of the timeline", async () => {
    const a = setup(200, { id: "f1" });
    await a.api.getFinding("f/1");
    expect(a.calls[0].url).toBe("/api/v1/findings/f%2F1");
    const b = setup(200, { items: [], next_cursor: null });
    await b.api.listOccurrences("f1", "cur");
    expect(b.calls[0].url).toBe("/api/v1/findings/f1/occurrences?cursor=cur");
    const c = setup(200, { items: [], next_cursor: null });
    await c.api.listTimeline("c1", "cur");
    expect(c.calls[0].url).toBe("/api/v1/cases/c1/timeline?cursor=cur");
    const d = setup(200, { items: [], next_cursor: null });
    await d.api.listTimeline("c1", null);
    expect(d.calls[0].url).toBe("/api/v1/cases/c1/timeline");
  });
});

describe("api: the graph", () => {
  const doc = { version: 7, truncated: false, dropped_nodes: 0, endpoints_outside: 0, nodes: [], edges: [] };
  it("sends the tag that it holds and returns the document with the new tag", async () => {
    const calls: Call[] = [];
    const fetchFn = (async (url: string, init: RequestInit = {}) => {
      calls.push({ url, init });
      return new Response(JSON.stringify(doc), { status: 200, headers: { ETag: '"g7-0"' } });
    }) as unknown as typeof fetch;
    const api = createApi({ fetchFn });
    const r = await api.getGraph("c1", '"g6-0"');
    expect(calls[0].url).toBe("/api/v1/cases/c1/graph");
    expect(header(calls[0], "If-None-Match")).toBe('"g6-0"');
    expect(r).toEqual({ notModified: false, doc, etag: '"g7-0"' });
  });

  it("does not send the header when it holds no tag", async () => {
    const a = setup(200, doc);
    await a.api.getGraph("c1", null);
    expect(header(a.calls[0], "If-None-Match")).toBeUndefined();
  });

  it("says that nothing changed on a 304 and does not read a body", async () => {
    const fetchFn = (async () => new Response(null, { status: 304 })) as unknown as typeof fetch;
    const r = await createApi({ fetchFn }).getGraph("c1", '"g7-0"');
    expect(r).toEqual({ notModified: true });
  });

  it("still throws on a real error", async () => {
    const { api } = setup(500, { error: "x", message: "Broken." });
    await expect(api.getGraph("c1", null)).rejects.toBeInstanceOf(ApiError);
  });
});

describe("api: analysis", () => {
  it("posts to analyse an evidence item, with the request header", async () => {
    const { api, calls } = setup(202, { queued: true });
    const r = await api.analyse("e/1");
    expect(calls[0].url).toBe("/api/v1/evidence/e%2F1/analyse");
    expect(calls[0].init.method).toBe("POST");
    expect(header(calls[0], "X-Fartex-Request")).toBe("1");
    expect(r.queued).toBe(true);
  });
  it("reads the detection state of a case", async () => {
    const { api, calls } = setup(200, { engine: null, runs: [], waiting: [] });
    await api.getDetection("c1");
    expect(calls[0].url).toBe("/api/v1/cases/c1/detection");
  });
});

describe("api: entity", () => {
  it("asks for one entity, and for the next page of each list with its own cursor", async () => {
    const a = setup(200, { id: "e1" });
    await a.api.getEntity("e/1");
    expect(a.calls[0].url).toBe("/api/v1/entities/e%2F1");
    const b = setup(200, { id: "e1" });
    await b.api.getEntity("e1", { findings: "f c" });
    expect(b.calls[0].url).toBe("/api/v1/entities/e1?findings_cursor=f+c");
    const c = setup(200, { id: "e1" });
    await c.api.getEntity("e1", { findings: "a", neighbours: "b" });
    expect(c.calls[0].url).toBe("/api/v1/entities/e1?findings_cursor=a&neighbours_cursor=b");
  });
});

describe("the investigator routes", () => {
  const CASE = "22222222-2222-4222-8222-222222222222";
  const RUN = "11111111-1111-4111-8111-111111111111";
  it("starts a run with an empty body and the request header", async () => {
    const { api, calls } = setup(201, { id: RUN });
    await api.startInvestigation(CASE);
    expect(calls[0].url).toBe(`/api/v1/cases/${CASE}/investigations`);
    expect(calls[0].init.method).toBe("POST");
    expect(header(calls[0], "X-Fartex-Request")).toBe("1");
    expect(calls[0].init.body).toBe("{}");
  });
  it("stops a run with a POST", async () => {
    const { api, calls } = setup(200, { id: RUN });
    await api.stopInvestigation(RUN);
    expect(calls[0].url).toBe(`/api/v1/investigations/${RUN}/stop`);
    expect(calls[0].init.method).toBe("POST");
    expect(header(calls[0], "X-Fartex-Request")).toBe("1");
  });
  it("reads the model, the runs, a run and the notes with GET and passes a cursor on", async () => {
    const m = setup(200, { configured: false });
    await m.api.getModel();
    expect(m.calls[0].url).toBe("/api/v1/model");
    expect(m.calls[0].init.method ?? "GET").toBe("GET");
    const r = setup(200, { items: [], next_cursor: null });
    await r.api.listInvestigations(CASE, "abc");
    expect(r.calls[0].url).toBe(`/api/v1/cases/${CASE}/investigations?cursor=abc`);
    await r.api.listNotes(CASE);
    expect(r.calls[1].url).toBe(`/api/v1/cases/${CASE}/notes`);
    const d = setup(200, { run: {}, steps: { items: [], next_cursor: null }, notes: [] });
    await d.api.getInvestigation(RUN, "7");
    expect(d.calls[0].url).toBe(`/api/v1/investigations/${RUN}?cursor=7`);
  });
  it("encodes an id, so that no other path can be built from it", async () => {
    const { api, calls } = setup(200, { run: {}, steps: { items: [], next_cursor: null }, notes: [] });
    await api.getInvestigation("../x?y");
    expect(calls[0].url).toBe("/api/v1/investigations/..%2Fx%3Fy");
  });
});
