/**
 * Run a job for a burst of requests: at once when it has been quiet, never two at the same
 * time, and with at least `minGapMs` between two starts. Requests that come while the job is
 * running or waiting are folded into one later run.
 */
export interface Refetcher {
  request(): void;
  cancel(): void;
}

export function createRefetcher(run: () => Promise<unknown>, o: { minGapMs: number }): Refetcher {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let running = false;
  let pending = false;
  let dead = false;
  let lastStart = -Infinity;

  const start = () => {
    timer = undefined;
    if (dead || running || !pending) return;
    pending = false;
    running = true;
    lastStart = Date.now();
    void run()
      .catch(() => undefined)
      .finally(() => {
        running = false;
        if (pending) schedule();
      });
  };
  const schedule = () => {
    if (dead || running || timer !== undefined) return;
    const wait = Math.max(0, lastStart + o.minGapMs - Date.now());
    timer = setTimeout(start, wait);
  };
  return {
    request() {
      if (dead) return;
      pending = true;
      schedule();
    },
    cancel() {
      dead = true;
      pending = false;
      clearTimeout(timer);
      timer = undefined;
    },
  };
}
