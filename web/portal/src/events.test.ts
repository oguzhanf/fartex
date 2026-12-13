import { describe, expect, it } from "vitest";
import {
  backoffMs,
  describeLive,
  openEventStream,
  SseParser,
  type LiveState,
  type StreamEvent,
} from "./events";

const enc = new TextEncoder();

function streamResponse(parts: (string | Uint8Array)[], status = 200) {
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      for (const p of parts) c.enqueue(typeof p === "string" ? enc.encode(p) : p);
      c.close();
    },
  });
  return new Response(body, {
    status,
    headers: { "Content-Type": "text/event-stream" },
  });
}

describe("SseParser", () => {
  it("parses id, event and data", () => {
    const p = new SseParser();
    expect(p.feed('id: 7\nevent: evidence.added\ndata: {"a":1}\n\n')).toEqual([
      { id: "7", type: "evidence.added", data: '{"a":1}' },
    ]);
  });

  it("handles CRLF, split chunks, comments and multi-line data", () => {
    const p = new SseParser();
    expect(p.feed(": hello\r\nid: 1\r\nev")).toEqual([]);
    expect(p.feed("ent: x\r\ndata: a\r\ndata: b\r\n\r\n")).toEqual([
      { id: "1", type: "x", data: "a\nb" },
    ]);
  });

  it("defaults the type to message and ignores a block with no data", () => {
    const p = new SseParser();
    expect(p.feed("id: 2\n\n")).toEqual([]);
    expect(p.feed("data: z\n\n")).toEqual([
      { id: "2", type: "message", data: "z" },
    ]);
  });

  it("does not give an unnumbered access change the previous event's id", () => {
    const p = new SseParser();
    expect(p.feed("id: 7\nevent: reach.updated\ndata: {}\n\nevent: reach.access_changed\ndata: {}\n\n")).toEqual([
      { id: "7", type: "reach.updated", data: "{}" },
      { id: null, type: "reach.access_changed", data: "{}" },
    ]);
  });
});

describe("describeLive", () => {
  it("says each state in words", () => {
    expect(describeLive({ kind: "live" })).toBe("Live");
    expect(describeLive({ kind: "connecting" })).toBe("Connecting");
    expect(describeLive({ kind: "reconnecting" })).toBe("Reconnecting");
    expect(
      describeLive({ kind: "offline", since: new Date("2026-12-12T14:03:40Z") }),
    ).toBe("Offline since 14:03 UTC");
  });
});

describe("backoffMs", () => {
  it("doubles from 500 ms and stops at 30 s", () => {
    expect([1, 2, 3, 4].map(backoffMs)).toEqual([500, 1000, 2000, 4000]);
    expect(backoffMs(20)).toBe(30000);
  });
});

describe("openEventStream", () => {
  it.each([403, 404])("reports a %i access denial on reconnect", async (status) => {
    let calls = 0;
    let handle: { close(): void } | undefined;
    await new Promise<void>((resolve) => {
      handle = openEventStream({
        url: "/x",
        fetchFn: (async () => ++calls === 1 ? streamResponse([": live\n\n"]) : new Response(null, { status })) as typeof fetch,
        sleep: async () => {},
        onState: () => {},
        onEvent: () => {},
        onAccessDenied: () => {
          handle?.close();
          resolve();
        },
      });
    });
    expect(calls).toBe(2);
  });

  it("sends Last-Event-ID on reconnect and drops repeated events", async () => {
    const seen: StreamEvent[] = [];
    const sentIds: (string | undefined)[] = [];
    let calls = 0;
    let handle: { close(): void } | undefined;
    const done = new Promise<void>((resolve) => {
      const fetchFn = (async (_url: string, init: RequestInit) => {
        const h = init.headers as Record<string, string>;
        sentIds.push(h["Last-Event-ID"]);
        calls += 1;
        if (calls === 1) {
          return streamResponse(["id: 1\nevent: evidence.added\ndata: {}\n\n"]);
        }
        // The server repeats id 1 by mistake, then sends id 2.
        return streamResponse([
          "id: 1\nevent: evidence.added\ndata: {}\n\n",
          "id: 2\nevent: evidence.added\ndata: {}\n\n",
        ]);
      }) as unknown as typeof fetch;
      handle = openEventStream({
        url: "/api/v1/cases/c1/events",
        fetchFn,
        sleep: async () => {},
        onState: () => {},
        onEvent: (e) => {
          seen.push(e);
          if (e.id === "2") resolve();
        },
      });
    });
    await done;
    handle?.close();
    expect(sentIds).toEqual([undefined, "1"]);
    expect(seen.map((e) => e.id)).toEqual(["1", "2"]);
  });

  it("starts after a known event id and tells the last id it saw, so a paused stream can come back", async () => {
    const sentIds: (string | undefined)[] = [];
    let handle: { close(): void; lastId(): string | undefined } | undefined;
    await new Promise<void>((resolve) => {
      const fetchFn = (async (_u: string, init: RequestInit) => {
        sentIds.push((init.headers as Record<string, string>)["Last-Event-ID"]);
        return streamResponse(["id: 8\nevent: x\ndata: {}\n\n", "id: 9\nevent: x\ndata: {}\n\n"]);
      }) as unknown as typeof fetch;
      handle = openEventStream({
        url: "/x",
        fetchFn,
        sleep: async () => {},
        lastEventId: "7",
        onState: () => {},
        onEvent: (e) => {
          if (e.id === "9") resolve();
        },
      });
    });
    expect(sentIds[0]).toBe("7");
    expect(handle?.lastId()).toBe("9");
    handle?.close();
  });

  it("decodes a character split across two chunks", async () => {
    const bytes = enc.encode('id: 1\ndata: "é"\n\n');
    const cut = bytes.indexOf(0xc3) + 1;
    let handle: { close(): void } | undefined;
    const got = await new Promise<string>((resolve) => {
      const fetchFn = (async () =>
        streamResponse([
          bytes.slice(0, cut),
          bytes.slice(cut),
        ])) as unknown as typeof fetch;
      handle = openEventStream({
        url: "/x",
        fetchFn,
        sleep: async () => {},
        onState: () => {},
        onEvent: (e) => resolve(e.data),
      });
    });
    handle?.close();
    expect(got).toBe('"é"');
  });

  it("reports live, then reconnecting, then offline with the time of the first drop", async () => {
    const states: LiveState[] = [];
    let calls = 0;
    let handle: { close(): void } | undefined;
    const t0 = new Date("2026-12-12T14:03:10Z");
    await new Promise<void>((resolve) => {
      const fetchFn = (async () => {
        calls += 1;
        if (calls === 1) return streamResponse([": hi\n\n"]);
        if (calls >= 5) resolve();
        throw new TypeError("network down");
      }) as unknown as typeof fetch;
      handle = openEventStream({
        url: "/x",
        fetchFn,
        sleep: async () => {},
        now: () => t0,
        onState: (s) => states.push(s),
        onEvent: () => {},
      });
    });
    handle?.close();
    const kinds = states.map((s) => s.kind);
    expect(kinds[0]).toBe("connecting");
    expect(kinds[1]).toBe("live");
    expect(kinds).toContain("reconnecting");
    const off = states.find((s) => s.kind === "offline");
    expect(off && off.kind === "offline" && off.since).toEqual(t0);
    expect(kinds.lastIndexOf("live")).toBe(1);
  });

  it("goes back to live and stops counting failures after a good connect", async () => {
    const states: LiveState[] = [];
    let calls = 0;
    let handle: { close(): void } | undefined;
    await new Promise<void>((resolve) => {
      const fetchFn = (async () => {
        calls += 1;
        if (calls === 1) throw new TypeError("down");
        if (calls === 2) return streamResponse([": ok\n\n"]);
        resolve();
        throw new TypeError("down");
      }) as unknown as typeof fetch;
      handle = openEventStream({
        url: "/x",
        fetchFn,
        sleep: async () => {},
        onState: (s) => states.push(s),
        onEvent: () => {},
      });
    });
    handle?.close();
    expect(states.map((s) => s.kind).slice(0, 3)).toEqual([
      "connecting",
      "reconnecting",
      "live",
    ]);
  });

  it("stops and reports a 401 instead of retrying", async () => {
    let calls = 0;
    let unauth = 0;
    const fetchFn = (async () => {
      calls += 1;
      return new Response("{}", { status: 401 });
    }) as unknown as typeof fetch;
    const handle = openEventStream({
      url: "/x",
      fetchFn,
      sleep: async () => {},
      onState: () => {},
      onEvent: () => {},
      onUnauthorized: () => {
        unauth += 1;
      },
    });
    await new Promise((r) => setTimeout(r, 30));
    handle.close();
    expect(calls).toBe(1);
    expect(unauth).toBe(1);
  });

  it("treats a silent connection as dead and reconnects", async () => {
    let calls = 0;
    let handle: { close(): void } | undefined;
    await new Promise<void>((resolve) => {
      const fetchFn = ((_url: string, init: RequestInit) => {
        calls += 1;
        if (calls === 2) resolve();
        // Headers arrive, then nothing, until the client aborts.
        const body = new ReadableStream<Uint8Array>({
          start(c) {
            init.signal?.addEventListener("abort", () =>
              c.error(new DOMException("aborted", "AbortError")),
            );
          },
        });
        return Promise.resolve(new Response(body, { status: 200 }));
      }) as unknown as typeof fetch;
      handle = openEventStream({
        url: "/x",
        fetchFn,
        sleep: async () => {},
        idleMs: 40,
        onState: () => {},
        onEvent: () => {},
      });
    });
    handle?.close();
    expect(calls).toBeGreaterThanOrEqual(2);
  });
});
