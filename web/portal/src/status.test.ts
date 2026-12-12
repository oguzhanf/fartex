import { describe, expect, it, vi } from "vitest";
import {
  describeState,
  fetchStatus,
  guardOverlap,
  type PollResult,
  type StatusResponse,
} from "./status";

const goodStatus: StatusResponse = {
  version: "0.0.1",
  profile: "kit",
  database: "ok",
  schema_version: 1,
  model: "not configured",
  started_at: "2026-12-12T09:00:00Z",
  ready: true,
};

const good: PollResult = {
  ok: true,
  at: new Date("2026-12-12T10:00:00Z"),
  status: goodStatus,
};

describe("describeState", () => {
  it("maps a good response to Ready", () => {
    const s = describeState(good, null);
    expect(s.label).toBe("Ready");
    expect(s.lastGoodAt).toEqual(good.ok ? good.at : null);
  });

  it("maps database down to Starting", () => {
    const down: PollResult = {
      ok: true,
      at: new Date(),
      status: { ...goodStatus, database: "down", ready: false },
    };
    expect(describeState(down, null).label).toBe("Starting");
  });

  it("maps ready false to Starting even when the database answers", () => {
    const migrating: PollResult = {
      ok: true,
      at: new Date(),
      status: { ...goodStatus, database: "ok", ready: false },
    };
    expect(describeState(migrating, null).label).toBe("Starting");
  });

  it("maps a failed fetch to Cannot reach the server and keeps the last good time", () => {
    const earlier = new Date("2026-12-12T09:59:55Z");
    const s = describeState({ ok: false }, earlier);
    expect(s.label).toBe("Cannot reach the server");
    expect(s.lastGoodAt).toEqual(earlier);
  });
});

describe("fetchStatus", () => {
  it("returns a good result when the server answers", async () => {
    const fake = (async () =>
      new Response(JSON.stringify(goodStatus), { status: 200 })) as typeof fetch;
    const r = await fetchStatus(undefined, 4000, fake);
    expect(r.ok).toBe(true);
  });

  it("gives up on a server that accepts but never answers", async () => {
    const hang = ((_url: string, init?: RequestInit) =>
      new Promise((_resolve, reject) => {
        init?.signal?.addEventListener("abort", () =>
          reject(new DOMException("aborted", "AbortError")),
        );
      })) as unknown as typeof fetch;
    const started = Date.now();
    const r = await fetchStatus(undefined, 50, hang);
    expect(r).toEqual({ ok: false });
    expect(Date.now() - started).toBeLessThan(2000);
  });

  it("uses a 4 second timeout by default", async () => {
    vi.useFakeTimers();
    try {
      let seen: AbortSignal | null | undefined;
      const hang = ((_url: string, init?: RequestInit) => {
        seen = init?.signal;
        return new Promise((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () =>
            reject(new DOMException("aborted", "AbortError")),
          );
        });
      }) as unknown as typeof fetch;
      const pending = fetchStatus(undefined, undefined, hang);
      await vi.advanceTimersByTimeAsync(3999);
      expect(seen?.aborted).toBe(false);
      await vi.advanceTimersByTimeAsync(1);
      expect(seen?.aborted).toBe(true);
      expect(await pending).toEqual({ ok: false });
    } finally {
      vi.useRealTimers();
    }
  });

  it("stops when the caller aborts", async () => {
    const ctl = new AbortController();
    const hang = ((_url: string, init?: RequestInit) =>
      new Promise((_resolve, reject) => {
        init?.signal?.addEventListener("abort", () =>
          reject(new DOMException("aborted", "AbortError")),
        );
      })) as unknown as typeof fetch;
    const pending = fetchStatus(ctl.signal, 4000, hang);
    ctl.abort();
    expect(await pending).toEqual({ ok: false });
  });
});

describe("guardOverlap", () => {
  it("skips a call while the previous one is still running", async () => {
    let release: () => void = () => {};
    let runs = 0;
    const guarded = guardOverlap(
      () =>
        new Promise<void>((resolve) => {
          runs += 1;
          release = resolve;
        }),
    );
    const first = guarded();
    await guarded();
    expect(runs).toBe(1);
    release();
    await first;
    const third = guarded();
    expect(runs).toBe(2);
    release();
    await third;
  });

  it("allows a new call after the previous one failed", async () => {
    let runs = 0;
    const guarded = guardOverlap(async () => {
      runs += 1;
      throw new Error("boom");
    });
    await guarded().catch(() => {});
    await guarded().catch(() => {});
    expect(runs).toBe(2);
  });
});
