export interface StatusResponse {
  version: string;
  profile: string;
  database: "ok" | "down";
  schema_version: number;
  model: string;
  started_at: string;
  /** True only when the server's /readyz would answer 200. */
  ready: boolean;
}

/** How long one status request may take before it counts as a failure. */
export const FETCH_TIMEOUT_MS = 4000;

export type PollResult =
  | { ok: true; status: StatusResponse; at: Date }
  | { ok: false };

export type StateLabel = "Ready" | "Starting" | "Cannot reach the server";

export interface StateView {
  label: StateLabel;
  /** Time of the last good answer from the server, or null if there was none. */
  lastGoodAt: Date | null;
}

/** Map one poll result to the label shown in the top bar. */
export function describeState(
  result: PollResult,
  lastGoodAt: Date | null,
): StateView {
  if (!result.ok) {
    return { label: "Cannot reach the server", lastGoodAt };
  }
  return {
    label:
      result.status.ready === true && result.status.database === "ok"
        ? "Ready"
        : "Starting",
    lastGoodAt: result.at,
  };
}

/**
 * Ask the API for its status. Never throws: a failure is a result. The request
 * is cancelled after `timeoutMs`, or when `signal` aborts.
 */
export async function fetchStatus(
  signal?: AbortSignal,
  timeoutMs: number = FETCH_TIMEOUT_MS,
  fetchFn: typeof fetch = fetch,
): Promise<PollResult> {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), timeoutMs);
  const onAbort = () => ctl.abort();
  if (signal?.aborted) ctl.abort();
  signal?.addEventListener("abort", onAbort);
  try {
    const res = await fetchFn("/api/v1/status", {
      signal: ctl.signal,
      cache: "no-store",
    });
    if (!res.ok) return { ok: false };
    const status = (await res.json()) as StatusResponse;
    return { ok: true, status, at: new Date() };
  } catch {
    return { ok: false };
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", onAbort);
  }
}

/** Wrap an async function so a call is skipped while the last call runs. */
export function guardOverlap<T>(
  fn: () => Promise<T>,
): () => Promise<T | undefined> {
  let running = false;
  return async () => {
    if (running) return undefined;
    running = true;
    try {
      return await fn();
    } finally {
      running = false;
    }
  };
}

/** Time with a timezone, as DG-18 requires. */
export function formatTime(d: Date): string {
  return d.toLocaleTimeString(undefined, {
    hour12: false,
    timeZoneName: "short",
  });
}
