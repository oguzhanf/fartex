/**
 * A tab that nobody looks at gives up its event stream.
 *
 * Why: the portal reads one long-lived stream per open case. Chrome allows six connections to one host over HTTP/1.1,
 * for all tabs together. With six case tabs open the six slots are all streams, and the next page, script or request
 * to the same host waits in a queue until a stream ends. A hidden tab does not need live updates: it loads everything
 * again when it is shown, and it resumes the stream after the last event it saw.
 */

/** How long a tab stays hidden before it gives up its stream. A short look at another tab does not cost a reconnect. */
export const HIDDEN_PAUSE_MS = 3000;

export type PageEvent = "visibility" | "pagehide" | "pageshow";

/** What the watcher needs from the page. It is a parameter so that a test can move time and visibility by hand. */
export interface VisibilityEnv {
  hidden(): boolean;
  listen(cb: (ev: PageEvent) => void): () => void;
  setTimer(fn: () => void, ms: number): unknown;
  clearTimer(id: unknown): void;
}

export interface VisibilityHooks {
  pause(): void;
  resume(): void;
}

/** Calls `pause` after the page was hidden for HIDDEN_PAUSE_MS (or at once when it is put away) and `resume` when it is back. Returns a stop function. */
export function watchPageVisibility(env: VisibilityEnv, hooks: VisibilityHooks): () => void {
  let paused = false;
  let timer: unknown = null;
  const clear = () => {
    if (timer !== null) env.clearTimer(timer);
    timer = null;
  };
  const pause = () => {
    clear();
    if (paused) return;
    paused = true;
    hooks.pause();
  };
  const resume = () => {
    clear();
    if (!paused) return;
    paused = false;
    hooks.resume();
  };
  const arm = () => {
    if (paused || timer !== null) return;
    timer = env.setTimer(() => {
      timer = null;
      pause();
    }, HIDDEN_PAUSE_MS);
  };
  const off = env.listen((ev) => {
    if (ev === "pagehide") pause();
    else if (ev === "pageshow") {
      if (!env.hidden()) resume();
    } else if (env.hidden()) arm();
    else resume();
  });
  if (env.hidden()) arm();
  return () => {
    off();
    clear();
  };
}

/** The real page. */
export function browserVisibilityEnv(): VisibilityEnv {
  return {
    hidden: () => document.visibilityState === "hidden",
    listen(cb) {
      const v = () => cb("visibility");
      const h = () => cb("pagehide");
      const s = () => cb("pageshow");
      document.addEventListener("visibilitychange", v);
      window.addEventListener("pagehide", h);
      window.addEventListener("pageshow", s);
      return () => {
        document.removeEventListener("visibilitychange", v);
        window.removeEventListener("pagehide", h);
        window.removeEventListener("pageshow", s);
      };
    },
    setTimer: (fn, ms) => setTimeout(fn, ms),
    clearTimer: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
  };
}
