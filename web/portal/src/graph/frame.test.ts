import { describe, expect, it } from "vitest";
import { createCoalescer } from "./frame";

/** A frame clock that runs when the test says so. */
function clock() {
  let next = 1;
  const jobs = new Map<number, () => void>();
  return {
    schedule: (cb: () => void) => {
      jobs.set(next, cb);
      return next++;
    },
    cancel: (id: number) => void jobs.delete(id),
    tick: () => {
      const run = [...jobs.values()];
      jobs.clear();
      run.forEach((f) => f());
    },
    pending: () => jobs.size,
  };
}

describe("createCoalescer", () => {
  it("writes once per frame, with the latest value, however many moves came before it", () => {
    const c = clock();
    const seen: number[] = [];
    const co = createCoalescer<number>(c.schedule, c.cancel, (v) => seen.push(v));
    for (let i = 1; i <= 50; i++) co.push(i);
    expect(seen).toEqual([]);
    expect(c.pending()).toBe(1);
    c.tick();
    expect(seen).toEqual([50]);
  });
  it("schedules again for a move after the frame, and not before", () => {
    const c = clock();
    const seen: number[] = [];
    const co = createCoalescer<number>(c.schedule, c.cancel, (v) => seen.push(v));
    co.push(1);
    c.tick();
    expect(c.pending()).toBe(0);
    co.push(2);
    co.push(3);
    c.tick();
    expect(seen).toEqual([1, 3]);
  });
  it("can write at once, and then nothing is left for the frame", () => {
    const c = clock();
    const seen: number[] = [];
    const co = createCoalescer<number>(c.schedule, c.cancel, (v) => seen.push(v));
    co.push(1);
    co.push(2);
    co.flushNow();
    expect(seen).toEqual([2]);
    c.tick();
    expect(seen).toEqual([2]);
  });
  it("can be cancelled", () => {
    const c = clock();
    const seen: number[] = [];
    const co = createCoalescer<number>(c.schedule, c.cancel, (v) => seen.push(v));
    co.push(1);
    co.cancel();
    c.tick();
    expect(seen).toEqual([]);
    expect(co.waiting()).toBe(false);
  });
  it("says whether a value waits", () => {
    const c = clock();
    const co = createCoalescer<number>(c.schedule, c.cancel, () => undefined);
    expect(co.waiting()).toBe(false);
    co.push(1);
    expect(co.waiting()).toBe(true);
    c.tick();
    expect(co.waiting()).toBe(false);
  });
});
