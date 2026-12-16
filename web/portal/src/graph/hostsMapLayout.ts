/**
 * What is drawn under the rows of the Hosts overview, so that a small case does not leave the canvas empty.
 * With links between hosts: the hosts on a circle and a chord for each link. With none: a small timeline for each host,
 * one dot for each finding at the time it was first seen. Pure, so that it can be tested; the view draws the result.
 */
import { hostLinkLabel, RANK_OF, type HostLink, type HostRow, type SevKey } from "./hosts";

/** The most hosts on the circle: with more, labels would lie over each other. The most linked hosts are kept. */
export const MAP_MAX_HOSTS = 18;
/** The most hosts in the small timelines. They come in the order of the rows: the worst first. */
export const TIMELINE_MAX_HOSTS = 12;
/** Dots closer than this many pixels are drawn as one. */
const DOT_PX = 6;

export interface MapNode {
  id: string;
  entityId: string;
  label: string;
  x: number;
  y: number;
  /** Where its label goes, on the outside of the ring: beside the dot on the left and right, above or below it at the top and bottom. */
  side: "left" | "right" | "top" | "bottom";
  findings: number;
  worst: SevKey;
}
export interface MapChord {
  a: string;
  b: string;
  certainty: HostLink["certainty"];
  /** How many accounts and addresses make the link. */
  n: number;
  label: string;
  x: number;
  y: number;
  /** An SVG path. */
  d: string;
}
export interface LinkMap {
  nodes: MapNode[];
  chords: MapChord[];
  /** Hosts with links that are not on the circle. */
  hidden: number;
  centre: { x: number; y: number; rx: number; ry: number };
}

// Reserve angles in fractions of a turn. Each newcomer bisects the largest
// free arc. Reordering the severity table never rotates an existing host.
export function hostTurns(rows: readonly HostRow[], prior: ReadonlyMap<string, number>) {
  const turns = new Map(prior);
  for (const row of rows) {
    if (!row.links || turns.has(row.id) || turns.size >= MAP_MAX_HOSTS) continue;
    const occupied = [...turns.values()].sort((a, b) => a - b);
    let gap = 0, next = 0;
    occupied.forEach((start, i) => {
      const length = (occupied[i + 1] ?? 1) - start;
      if (length > gap) { gap = length; next = start + gap / 2; }
    });
    turns.set(row.id, next);
  }
  return turns;
}

export function linkMap(rows: readonly HostRow[], links: readonly HostLink[], size: { w: number; h: number }, turns?: ReadonlyMap<string, number>): LinkMap {
  const linked = rows.filter((r) => r.links > 0);
  const kept = new Set(
    (linked.length > MAP_MAX_HOSTS ? [...linked].sort((a, b) => b.links - a.links || rows.indexOf(a) - rows.indexOf(b)).slice(0, MAP_MAX_HOSTS) : linked).map((r) => r.id),
  );
  const shown = linked.filter((r) => turns ? turns.has(r.id) : kept.has(r.id));
  const cx = size.w / 2;
  const cy = size.h / 2;
  // A ring wider than it is high: the hosts at the top and bottom are far enough apart for their names to stand side by side.
  const ry = Math.max(20, size.h / 2 - 34);
  const rx = Math.max(20, Math.min(size.w / 2 - 150, ry * 2.6));
  const nodes: MapNode[] = shown.map((h, i) => {
    const angle = -Math.PI / 2 + 2 * Math.PI * (turns?.get(h.id) ?? i / shown.length);
    const x = cx + rx * Math.cos(angle);
    const y = cy + ry * Math.sin(angle);
    const side: MapNode["side"] = Math.abs(Math.cos(angle)) < 0.35 ? (Math.sin(angle) < 0 ? "top" : "bottom") : Math.cos(angle) < 0 ? "left" : "right";
    return { id: h.id, entityId: h.entityId, label: h.label, x, y, side, findings: h.findings, worst: h.worst?.severity ?? "unrated" };
  });
  const at = new Map(nodes.map((n) => [n.id, n]));
  const chords: MapChord[] = [];
  for (const l of links) {
    const a = at.get(l.a);
    const b = at.get(l.b);
    if (!a || !b) continue;
    // The curve bends towards the middle of the circle, so that two chords of different hosts do not run along each other.
    const qx = cx + ((a.x + b.x) / 2 - cx) * 0.25;
    const qy = cy + ((a.y + b.y) / 2 - cy) * 0.25;
    chords.push({ a: l.a, b: l.b, certainty: l.certainty, n: l.via.length, label: hostLinkLabel(l), x: (a.x + 2 * qx + b.x) / 4, y: (a.y + 2 * qy + b.y) / 4, d: `M${a.x.toFixed(1)} ${a.y.toFixed(1)} Q${qx.toFixed(1)} ${qy.toFixed(1)} ${b.x.toFixed(1)} ${b.y.toFixed(1)}` });
  }
  return { nodes, chords, hidden: linked.length - shown.length, centre: { x: cx, y: cy, rx, ry } };
}

export interface MiniDot {
  x: number;
  sev: SevKey;
  /** How many findings are in this dot. */
  n: number;
  /** The worst finding of the dot, `finding:<uuid>`. */
  id: string;
}
export interface MiniRow {
  id: string;
  entityId: string;
  label: string;
  dots: MiniDot[];
}
export interface MiniTimelines {
  rows: MiniRow[];
  /** Milliseconds since 1970 (UTC) at the left and right end of the line. */
  from: number;
  to: number;
  hidden: number;
}

export function miniTimelines(rows: readonly HostRow[], width: number): MiniTimelines {
  const timed = rows.filter((r) => r.marks.length > 0);
  const drawn = timed.slice(0, TIMELINE_MAX_HOSTS);
  let from = Infinity;
  let to = -Infinity;
  for (const r of drawn) {
    for (const m of r.marks) {
      if (m.t < from) from = m.t;
      if (m.t > to) to = m.t;
    }
  }
  if (drawn.length === 0) return { rows: [], from: 0, to: 0, hidden: 0 };
  const span = to - from;
  const out: MiniRow[] = drawn.map((r) => {
    const buckets = new Map<number, { xs: number; n: number; sev: SevKey; id: string }>();
    for (const m of r.marks) {
      const x = span === 0 ? width / 2 : ((m.t - from) / span) * width;
      const key = Math.round(x / DOT_PX);
      const b = buckets.get(key);
      if (!b) buckets.set(key, { xs: x, n: 1, sev: m.sev, id: m.id });
      else {
        b.xs += x;
        b.n += 1;
        if (RANK_OF[m.sev] > RANK_OF[b.sev]) {
          b.sev = m.sev;
          b.id = m.id;
        }
      }
    }
    const dots = [...buckets.values()].map((b) => ({ x: b.xs / b.n, sev: b.sev, n: b.n, id: b.id })).sort((p, q) => p.x - q.x);
    return { id: r.id, entityId: r.entityId, label: r.label, dots };
  });
  return { rows: out, from, to, hidden: timed.length - drawn.length };
}
