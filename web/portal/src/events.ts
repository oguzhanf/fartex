/**
 * Live event stream for one case. It reads Server-Sent Events over `fetch`
 * (not `EventSource`) so that a reconnect can send `Last-Event-ID`, and so
 * that a 401 stops the retries.
 */
import { formatClockUtc } from "./text";

export interface StreamEvent {
  id: string | null;
  type: string;
  data: string;
}

export type LiveState =
  | { kind: "connecting" }
  | { kind: "live" }
  | { kind: "reconnecting" }
  | { kind: "offline"; since: Date };

export function describeLive(s: LiveState): string {
  switch (s.kind) {
    case "live":
      return "Live";
    case "connecting":
      return "Connecting";
    case "reconnecting":
      return "Reconnecting";
    case "offline":
      return `Offline since ${formatClockUtc(s.since)}`;
  }
}

/** Wait before reconnect attempt `n` (1, 2, ...): 0.5 s, doubling, up to 30 s. */
export function backoffMs(n: number): number {
  return Math.min(30000, 500 * 2 ** Math.max(0, n - 1));
}

/** Incremental parser for the text/event-stream format. */
export class SseParser {
  private buf = "";
  private id: string | null = null;
  private type = "";
  private data: string[] = [];

  feed(chunk: string): StreamEvent[] {
    this.buf += chunk;
    const out: StreamEvent[] = [];
    const re = /\r\n|\n|\r/g;
    let start = 0;
    for (;;) {
      const m = re.exec(this.buf);
      if (!m) break;
      // A lone CR at the very end may be the first half of CRLF: wait.
      if (m[0] === "\r" && m.index + 1 === this.buf.length) break;
      this.line(this.buf.slice(start, m.index), out);
      start = m.index + m[0].length;
    }
    this.buf = this.buf.slice(start);
    return out;
  }

  private line(line: string, out: StreamEvent[]): void {
    if (line === "") {
      if (this.data.length > 0) {
        out.push({
          id: this.id,
          type: this.type || "message",
          data: this.data.join("\n"),
        });
        this.id = null;
      }
      this.type = "";
      this.data = [];
      return;
    }
    if (line.startsWith(":")) return;
    const c = line.indexOf(":");
    const field = c < 0 ? line : line.slice(0, c);
    let value = c < 0 ? "" : line.slice(c + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "id") this.id = value;
    else if (field === "event") this.type = value;
    else if (field === "data") this.data.push(value);
  }
}

export interface StreamOptions {
  url: string;
  onEvent: (e: StreamEvent) => void;
  onState: (s: LiveState) => void;
  onUnauthorized?: () => void;
  onAccessDenied?: () => void;
  fetchFn?: typeof fetch;
  sleep?: (ms: number) => Promise<void>;
  now?: () => Date;
  /** Failed attempts in a row before the state reads Offline. */
  offlineAfter?: number;
  /** Silence longer than this means the connection is dead. */
  idleMs?: number;
  /** The id of the last event an earlier stream of this case delivered: the server then sends only what came after. */
  lastEventId?: string;
}

export interface EventStreamHandle {
  close(): void;
  /** The id of the last event delivered, to start the next stream after it. */
  lastId(): string | undefined;
}

export function openEventStream(o: StreamOptions): EventStreamHandle {
  const fetchFn = o.fetchFn ?? ((...a: Parameters<typeof fetch>) => fetch(...a));
  const sleep = o.sleep ?? ((ms: number) => new Promise<void>((r) => setTimeout(r, ms)));
  const now = o.now ?? (() => new Date());
  const offlineAfter = o.offlineAfter ?? 3;
  const idleMs = o.idleMs ?? 45000;
  let closed = false;
  let ctl: AbortController | null = null;
  let lastId: string | undefined = o.lastEventId;
  let lastNum = -Infinity;
  if (lastId !== undefined && Number.isFinite(Number(lastId))) lastNum = Number(lastId);
  const state = (s: LiveState) => {
    if (!closed && typeof window !== "undefined") window.dispatchEvent(new Event(o.url + ":attention:" + (s.kind === "live" ? "sync" : "lost")));
    if (!closed) o.onState(s);
  };
  const analysis = (notice: "refresh" | "access") => {
    if (!closed && typeof window !== "undefined") window.dispatchEvent(new Event(`${o.url}:analysis:${notice}`));
  };

  const deliver = (e: StreamEvent) => {
    if (e.type === "analysis.updated") {
      if (e.id === null && e.data === "{}") analysis("refresh");
      return;
    }
    if (e.id !== null) {
      const n = Number(e.id);
      if (Number.isFinite(n)) {
        if (n <= lastNum) return; // already delivered
        lastNum = n;
      }
      lastId = e.id;
    }
    if (typeof window !== "undefined" && ["reach.access_changed", "reach.updated", "graph.changed", "agent.run"].includes(e.type)) {
      window.dispatchEvent(new CustomEvent(o.url + ":attention:" + (e.type === "reach.access_changed" ? "access" : "change"),
        { detail: { type: e.type, data: e.type === "reach.updated" ? e.data : "" } }));
    }
    if (e.type === "reach.access_changed") analysis("refresh");
    o.onEvent(e);
  };

  void (async () => {
    state({ kind: "connecting" });
    let failures = 0;
    let since: Date = now();
    while (!closed) {
      const c = new AbortController();
      ctl = c;
      let timer: ReturnType<typeof setTimeout> | undefined;
      const arm = () => {
        clearTimeout(timer);
        timer = setTimeout(() => c.abort(), idleMs);
      };
      try {
        arm();
        const headers: Record<string, string> = { Accept: "text/event-stream" };
        if (lastId !== undefined) headers["Last-Event-ID"] = lastId;
        const res = await fetchFn(o.url, {
          headers,
          signal: c.signal,
          cache: "no-store",
          credentials: "same-origin",
        });
        if (res.status === 401) {
          clearTimeout(timer);
          analysis("access");
          o.onUnauthorized?.();
          return;
        }
        if (!closed && (res.status === 403 || res.status === 404)) {
          analysis("access");
          o.onAccessDenied?.();
        }
        if (!res.ok || !res.body) throw new Error(`status ${res.status}`);
        failures = 0;
        state({ kind: "live" });
        analysis("refresh");
        const reader = res.body.getReader();
        const dec = new TextDecoder();
        const parser = new SseParser();
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          arm();
          for (const ev of parser.feed(dec.decode(value, { stream: true }))) {
            if (closed) return;
            deliver(ev);
          }
        }
      } catch {
        /* a dropped or silent connection: fall through to reconnect */
      } finally {
        clearTimeout(timer);
      }
      if (closed) return;
      failures += 1;
      if (failures === 1) since = now();
      state(
        failures >= offlineAfter
          ? { kind: "offline", since }
          : { kind: "reconnecting" },
      );
      await sleep(backoffMs(failures));
    }
  })();

  return {
    close() {
      closed = true;
      ctl?.abort();
    },
    lastId: () => lastId,
  };
}
