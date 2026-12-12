/**
 * Collection helpers, kept apart from React so they can be tested. Nothing
 * here invents a state: the words follow the API status one to one.
 */
import type {
  Collection,
  CollectionStats,
  CollectionStatus,
  CollectorState,
  Endpoint,
  ProfileLimits,
} from "./api";
import { formatBytes, formatUtc, showText } from "./text";

export const ACTIVE_STATUSES: CollectionStatus[] = [
  "queued",
  "waiting_endpoint",
  "running",
  "transferring",
];

// The words live in `collectionWords.ts` (the tone map of the first screen needs them, and nothing else of this module).
export { ALL_STATUSES, statusWords } from "./collectionWords";

const has = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);

/** A collection can be cancelled while it is active. */
export function canCancel(status: string): boolean {
  return (ACTIVE_STATUSES as string[]).includes(status);
}

const count = (v: unknown): number | undefined =>
  typeof v === "number" && Number.isFinite(v) && v >= 0 ? Math.trunc(v) : undefined;

const files = (n: number) => (n === 1 ? "file" : "files");

/** "14 of 32 files, 210.0 MiB". Empty when the server sent no stats. */
export function formatProgress(stats: CollectionStats | null | undefined, status?: string): string {
  if (!stats) return "";
  const done = count(stats.files_done);
  const total = count(stats.files_total);
  const failed = count(stats.files_failed);
  const bytes = count(stats.bytes_done);
  const parts: string[] = [];
  if (total !== undefined && total > 0) {
    parts.push(`${done ?? 0} of ${total} ${files(total)}`);
  } else if (done !== undefined && done > 0) {
    parts.push(`${done} ${files(done)}`);
  }
  if (bytes !== undefined && bytes > 0) parts.push(formatBytes(bytes));
  if (failed !== undefined && failed > 0) parts.push(`${failed} failed`);
  // A collection that ended without a file has nothing more to come: "yet" would be wrong.
  const ended = status === "cancelled" || status === "failed" || status === "expired";
  return parts.length > 0 ? parts.join(", ") : ended ? "No files collected" : "No files yet";
}

/** Keep the endpoints whose host name contains the typed text. Plain text, not a pattern. */
export function filterEndpoints(list: Endpoint[], query: string): Endpoint[] {
  const q = query.trim().toLowerCase();
  if (q === "") return list;
  return list.filter((e) => String(e.hostname).toLowerCase().includes(q));
}

export function connectedWords(connected: boolean): string {
  return connected ? "Connected" : "Not connected";
}

/** The one calm line for an unreachable collection service, or null. */
export function unreachableLine(c: CollectorState | null | undefined): string | null {
  if (!c || c.reachable !== false) return null;
  return c.since
    ? `Collection service is not reachable since ${formatUtc(c.since)}.`
    : "Collection service is not reachable.";
}

/** The collection a piece of evidence came from, matched on the flow id in its source. */
export function collectionForEvidence(
  source: unknown,
  collections: Collection[],
): Collection | undefined {
  if (typeof source !== "object" || source === null || Array.isArray(source)) return undefined;
  const flow = (source as { flow_id?: unknown }).flow_id;
  if (typeof flow !== "string" || flow === "") return undefined;
  return collections.find((c) => c.flow_id === flow);
}

/** Limits in words, for the profile choice. */
export function formatLimits(l: ProfileLimits | null | undefined): string {
  if (!l) return "";
  const parts: string[] = [];
  const t = count(l.timeout_seconds);
  const b = count(l.max_bytes);
  const c = count(l.cpu_percent);
  if (t !== undefined) parts.push(`stops after ${t} s`);
  if (b !== undefined) parts.push(`up to ${formatBytes(b)}`);
  if (c !== undefined) parts.push(`${c}% CPU`);
  const s = parts.join(", ");
  return s.charAt(0).toUpperCase() + s.slice(1);
}

const SHORT: Record<CollectionStatus, string> = {
  queued: "Queued",
  waiting_endpoint: "Waiting",
  running: "Collecting",
  transferring: "Transferring",
  done: "Done",
  partial: "Partial",
  failed: "Failed",
  cancelled: "Cancelled",
  expired: "Expired",
};

/** A one-word state for a small card. The long phrase stays in `statusWords`. */
export function shortStatus(status: string): string {
  return has(SHORT, status) ? SHORT[status as CollectionStatus] : showText(String(status));
}

/** "4 of 9 files" while it runs, "20 files" when it is done, "" when nothing is known. */
export function shortProgress(stats: CollectionStats | null | undefined, status: string): string {
  if (!stats) return "";
  const done = count(stats.files_done);
  const total = count(stats.files_total);
  if (total !== undefined && total > 0) {
    return status === "done" || done === total ? `${total} ${files(total)}` : `${done ?? 0} of ${total} ${files(total)}`;
  }
  return done !== undefined && done > 0 ? `${done} ${files(done)}` : "";
}
