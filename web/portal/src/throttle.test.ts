import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createRefetcher } from "./throttle";

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-12T10:00:00Z"));
});
afterEach(() => vi.useRealTimers());

/** A job that finishes after `ms` of fake time. */
function job(ms = 0) {
  const log: number[] = [];
  let running = 0;
  let maxRunning = 0;
  const run = async () => {
    running += 1;
    maxRunning = Math.max(maxRunning, running);
    log.push(Date.now());
    if (ms > 0) await new Promise((r) => setTimeout(r, ms));
    running -= 1;
  };
  return { run, log, max: () => maxRunning };
}

describe("createRefetcher", () => {
  it("runs the first request at once", async () => {
    const j = job();
    const r = createRefetcher(j.run, { minGapMs: 1000 });
    r.request();
    await vi.advanceTimersByTimeAsync(0);
    expect(j.log).toHaveLength(1);
  });

  it("runs a burst of requests as one request now and one request later: never more than one a second", async () => {
    const j = job();
    const r = createRefetcher(j.run, { minGapMs: 1000 });
    for (let i = 0; i < 50; i++) {
      r.request();
      await vi.advanceTimersByTimeAsync(10);
    }
    await vi.advanceTimersByTimeAsync(3000);
    // 500 ms of events: the first one went at once, the rest were folded into one request a second later.
    expect(j.log).toHaveLength(2);
    expect(j.log[1] - j.log[0]).toBeGreaterThanOrEqual(1000);
  });

  it("keeps one second between starts also when events keep coming for a long time", async () => {
    const j = job();
    const r = createRefetcher(j.run, { minGapMs: 1000 });
    for (let i = 0; i < 100; i++) {
      r.request();
      await vi.advanceTimersByTimeAsync(100);
    }
    await vi.advanceTimersByTimeAsync(2000);
    for (let i = 1; i < j.log.length; i++) expect(j.log[i] - j.log[i - 1]).toBeGreaterThanOrEqual(1000);
    expect(j.log.length).toBeLessThanOrEqual(12);
    expect(j.log.length).toBeGreaterThanOrEqual(9);
  });

  it("never runs two at once, and a request that comes while one runs is done after it", async () => {
    const j = job(2500);
    const r = createRefetcher(j.run, { minGapMs: 1000 });
    r.request();
    await vi.advanceTimersByTimeAsync(1500);
    r.request();
    await vi.advanceTimersByTimeAsync(500);
    // The first job runs until 2500 ms. The request of 1500 ms waits for it.
    expect(j.log).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(5000);
    expect(j.log).toHaveLength(2);
    expect(j.log[1] - j.log[0]).toBeGreaterThanOrEqual(2500);
    expect(j.max()).toBe(1);
  });

  it("does nothing without a request, and a request after a quiet time runs at once", async () => {
    const j = job();
    const r = createRefetcher(j.run, { minGapMs: 1000 });
    await vi.advanceTimersByTimeAsync(5000);
    expect(j.log).toHaveLength(0);
    r.request();
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(5000);
    r.request();
    await vi.advanceTimersByTimeAsync(0);
    expect(j.log).toHaveLength(2);
  });

  it("goes on after a job fails", async () => {
    let n = 0;
    const r = createRefetcher(
      async () => {
        n += 1;
        if (n === 1) throw new Error("no");
      },
      { minGapMs: 1000 },
    );
    r.request();
    await vi.advanceTimersByTimeAsync(0);
    r.request();
    await vi.advanceTimersByTimeAsync(1500);
    expect(n).toBe(2);
  });

  it("cancel drops a waiting request and later requests are ignored", async () => {
    const j = job();
    const r = createRefetcher(j.run, { minGapMs: 1000 });
    r.request();
    await vi.advanceTimersByTimeAsync(0);
    r.request();
    r.cancel();
    await vi.advanceTimersByTimeAsync(5000);
    r.request();
    await vi.advanceTimersByTimeAsync(5000);
    expect(j.log).toHaveLength(1);
  });
});
