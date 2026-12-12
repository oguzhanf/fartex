import type { Occurrence } from "../api";

/** Technique ids for a table cell: the first few, then a count. `full` is for the tooltip. Both are raw: the caller uses showText. */
export function techniqueText(techniques: readonly string[] | undefined | null, show = 3): { short: string; full: string } {
  const list = techniques ?? [];
  if (list.length === 0) return { short: "", full: "" };
  const full = list.join(", ");
  if (list.length <= show) return { short: full, full };
  return { short: `${list.slice(0, show).join(", ")} +${list.length - show}`, full };
}

/** Add a page of occurrences to the rows so far. An occurrence that is already there (by id) stays once. */
export function mergeOccurrences(rows: readonly Occurrence[], page: readonly Occurrence[]): Occurrence[] {
  const seen = new Set(rows.map((r) => r.id));
  const out = rows.slice();
  for (const o of page) {
    if (seen.has(o.id)) continue;
    seen.add(o.id);
    out.push(o);
  }
  return out;
}

/** The record id of an event as text. The number holds only 53 bits; the server gives the full value as `record_id_text`. */
export function recordIdOf(o: { record_id: number | null; record_id_text?: string | null }): string {
  if (o.record_id_text) return o.record_id_text;
  return o.record_id === null || o.record_id === undefined ? "" : String(o.record_id);
}

export type EventTime = { kind: "time"; iso: string } | { kind: "claimed"; text: string } | { kind: "none" };

/**
 * The time of an event. The server gives no time when the one in the log was before 1990 or more than two days ahead;
 * then `time_as_claimed` holds what the log said. That is a claim, and the portal shows it as one.
 */
export function eventTime(o: { happened_at: string | null; time_as_claimed?: string | null }): EventTime {
  if (o.happened_at) return { kind: "time", iso: o.happened_at };
  if (o.time_as_claimed) return { kind: "claimed", text: o.time_as_claimed };
  return { kind: "none" };
}
