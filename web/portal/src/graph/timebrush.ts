/**
 * The time brush of the Activity view: a histogram of what the evidence saw over the case's time range, and a range that a person
 * chooses. Things whose time does not meet the range are dimmed, not removed. Pure functions, so they can be tested.
 *
 * The times come from the graph document that is loaded already: each finding and each edge counts its occurrences at its
 * first and last sighting, and each thing counts once at each of its own sightings. There is no extra request.
 */
import type { GraphDoc } from "../api";

export interface Span {
  from: number;
  to: number;
}
export interface TimePoint {
  t: number;
  /** How many occurrences it stands for; 1 when not given. */
  w?: number;
}

const ms = (s: string | null | undefined): number | null => {
  if (!s) return null;
  const t = Date.parse(s);
  return Number.isNaN(t) ? null : t;
};

/** The points of a document: occurrences of findings and edges at their first and last time, and the sightings of the other nodes. */
export function pointsFromDoc(doc: GraphDoc): TimePoint[] {
  const out: TimePoint[] = [];
  const add = (a: string | null | undefined, b: string | null | undefined, weight: number) => {
    const f = ms(a);
    const l = ms(b);
    if (f === null && l === null) return;
    if (f === null || l === null || f === l) out.push({ t: (f ?? l)!, w: weight });
    else {
      out.push({ t: f, w: weight / 2 }, { t: l, w: weight / 2 });
    }
  };
  for (const n of doc.nodes) {
    if (n.kind === "finding") add(n.first_seen, n.last_seen, Math.max(1, n.count ?? 1));
    else if (n.kind === "entity") add(n.first_seen, n.last_seen, 1);
  }
  for (const e of doc.edges) add(e.first_seen, e.last_seen, Math.max(1, e.count ?? 1));
  return out;
}

/** The range of the points, or null for none. A single moment gets a width of a minute, so that the track has a width. */
export function rangeOf(points: readonly TimePoint[]): Span | null {
  if (points.length === 0) return null;
  let a = Infinity;
  let b = -Infinity;
  for (const p of points) {
    if (p.t < a) a = p.t;
    if (p.t > b) b = p.t;
  }
  return { from: a, to: b > a ? b : a + 60_000 };
}

/** `n` equal buckets over the range: the sum of the weights in each. The last moment of the range is in the last bucket. */
export function bucketTimes(points: readonly TimePoint[], range: Span, n: number): number[] {
  const out = new Array<number>(Math.max(1, n)).fill(0);
  const width = range.to - range.from;
  for (const p of points) {
    if (p.t < range.from || p.t > range.to) continue;
    const i = width <= 0 ? 0 : Math.min(out.length - 1, Math.floor(((p.t - range.from) / width) * out.length));
    out[i] += p.w ?? 1;
  }
  return out;
}

/** Whether the time of an item meets the range. An item with no time, or no range chosen, always does. */
export function intersects(item: Span | null | undefined, sel: Span | null): boolean {
  if (!item || !sel) return true;
  return item.to >= sel.from && item.from <= sel.to;
}

/** The ids of the nodes and the edges that the range does not meet. */
export function dimmedBy(
  nodes: readonly { id: string; seen?: Span | null }[],
  edges: readonly { id: string; seen?: Span | null }[],
  sel: Span | null,
): { nodes: Set<string>; edges: Set<string> } {
  const n = new Set<string>();
  const e = new Set<string>();
  if (!sel) return { nodes: n, edges: e };
  for (const x of nodes) if (!intersects(x.seen, sel)) n.add(x.id);
  for (const x of edges) if (!intersects(x.seen, sel)) e.add(x.id);
  return { nodes: n, edges: e };
}

/** The range moved by `delta` ms, with its width kept, inside the bounds. */
export function moveRange(sel: Span, bounds: Span, delta: number): Span {
  const w = sel.to - sel.from;
  const from = Math.min(bounds.to - w, Math.max(bounds.from, sel.from + delta));
  return { from, to: from + w };
}

/** The range that an arrow key makes when none is chosen: a quarter of the bounds at the left (dir 1) or at the right (dir -1). */
export function startRange(bounds: Span, dir: 1 | -1): Span {
  const w = (bounds.to - bounds.from) / 4;
  return dir === 1 ? { from: bounds.from, to: bounds.from + w } : { from: bounds.to - w, to: bounds.to };
}

/** The range with its end moved by `delta`, at least `min` wide, not beyond the bounds. */
export function resizeRange(sel: Span, bounds: Span, delta: number, min: number): Span {
  return { from: sel.from, to: Math.min(bounds.to, Math.max(sel.from + min, sel.to + delta)) };
}

/** The x (pixels) of a time on a track `width` wide. */
export function xAtTime(t: number, width: number, bounds: Span): number {
  const w = bounds.to - bounds.from;
  return w <= 0 ? 0 : ((t - bounds.from) / w) * width;
}

/** The time at an x on a track `width` wide, inside the bounds. */
export function timeAtX(x: number, width: number, bounds: Span): number {
  const k = width <= 0 ? 0 : Math.min(1, Math.max(0, x / width));
  return bounds.from + k * (bounds.to - bounds.from);
}

const two = (n: number) => String(n).padStart(2, "0");
const day = (d: Date) => `${d.getUTCFullYear()}-${two(d.getUTCMonth() + 1)}-${two(d.getUTCDate())}`;
const clock = (d: Date) => `${two(d.getUTCHours())}:${two(d.getUTCMinutes())}`;

/** A range as words, in UTC: "08:00 to 09:30 UTC", with the dates when the ends are on different days. */
export function formatSpan(s: Span): string {
  const a = new Date(s.from);
  const b = new Date(s.to);
  if (day(a) === day(b)) return `${clock(a)} to ${clock(b)} UTC`;
  return `${day(a)} ${clock(a)} to ${day(b)} ${clock(b)} UTC`;
}

/** What one arrow key moves the range by: a twentieth of the bounds, at least a second. */
export function stepOf(bounds: Span): number {
  return Math.max(1000, (bounds.to - bounds.from) / 20);
}
