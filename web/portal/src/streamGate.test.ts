import { describe, expect, it } from "vitest";
import { HIDDEN_PAUSE_MS, watchPageVisibility, type VisibilityEnv } from "./streamGate";

/** A page whose visibility and timers the test moves by hand. */
function fakeEnv(hidden = false) {
  let isHidden = hidden;
  let listener: ((ev: "visibility" | "pagehide" | "pageshow") => void) | null = null;
  let timers: { id: number; at: number; fn: () => void }[] = [];
  let clock = 0;
  let next = 1;
  const env: VisibilityEnv = {
    hidden: () => isHidden,
    listen: (cb) => {
      listener = cb;
      return () => {
        listener = null;
      };
    },
    setTimer: (fn, ms) => {
      const id = next++;
      timers.push({ id, at: clock + ms, fn });
      return id;
    },
    clearTimer: (id) => {
      timers = timers.filter((t) => t.id !== id);
    },
  };
  return {
    env,
    setHidden(h: boolean) {
      isHidden = h;
      listener?.("visibility");
    },
    fire(ev: "pagehide" | "pageshow") {
      listener?.(ev);
    },
    advance(ms: number) {
      clock += ms;
      for (const t of [...timers].sort((a, b) => a.at - b.at)) {
        if (t.at <= clock) {
          timers = timers.filter((x) => x.id !== t.id);
          t.fn();
        }
      }
    },
    listening: () => listener !== null,
    pending: () => timers.length,
  };
}

function watch(page: ReturnType<typeof fakeEnv>) {
  const log: string[] = [];
  const stop = watchPageVisibility(page.env, { pause: () => log.push("pause"), resume: () => log.push("resume") });
  return { log, stop };
}

describe("a tab that nobody looks at gives up its stream", () => {
  it("keeps the stream while the tab is shown", () => {
    const page = fakeEnv(false);
    const { log } = watch(page);
    page.advance(10 * HIDDEN_PAUSE_MS);
    expect(log).toEqual([]);
  });

  it("pauses once the tab has been hidden for the grace time, not before", () => {
    const page = fakeEnv(false);
    const { log } = watch(page);
    page.setHidden(true);
    page.advance(HIDDEN_PAUSE_MS - 1);
    expect(log).toEqual([]);
    page.advance(1);
    expect(log).toEqual(["pause"]);
  });

  it("does not pause for a short look at another tab", () => {
    const page = fakeEnv(false);
    const { log } = watch(page);
    page.setHidden(true);
    page.advance(HIDDEN_PAUSE_MS / 2);
    page.setHidden(false);
    page.advance(10 * HIDDEN_PAUSE_MS);
    expect(log).toEqual([]);
    expect(page.pending()).toBe(0);
  });

  it("resumes when the tab is shown again, once", () => {
    const page = fakeEnv(false);
    const { log } = watch(page);
    page.setHidden(true);
    page.advance(HIDDEN_PAUSE_MS);
    page.setHidden(false);
    page.setHidden(false);
    expect(log).toEqual(["pause", "resume"]);
  });

  it("pauses a tab that opens hidden (a link opened in the background)", () => {
    const page = fakeEnv(true);
    const { log } = watch(page);
    page.advance(HIDDEN_PAUSE_MS);
    expect(log).toEqual(["pause"]);
  });

  it("pauses at once when the page is put away (back-forward cache) and resumes when it comes back", () => {
    const page = fakeEnv(false);
    const { log } = watch(page);
    page.fire("pagehide");
    expect(log).toEqual(["pause"]);
    page.fire("pageshow");
    expect(log).toEqual(["pause", "resume"]);
  });

  it("ignores a pageshow for a page that was never paused", () => {
    const page = fakeEnv(false);
    const { log } = watch(page);
    page.fire("pageshow");
    expect(log).toEqual([]);
  });

  it("stops listening and clears its timer when the case is closed", () => {
    const page = fakeEnv(false);
    const { log, stop } = watch(page);
    page.setHidden(true);
    stop();
    expect(page.listening()).toBe(false);
    expect(page.pending()).toBe(0);
    page.advance(2 * HIDDEN_PAUSE_MS);
    expect(log).toEqual([]);
  });

  it("gives a tab up after at most a quarter of a minute", () => {
    expect(HIDDEN_PAUSE_MS).toBeLessThanOrEqual(15000);
    expect(HIDDEN_PAUSE_MS).toBeGreaterThanOrEqual(3000);
  });
});
