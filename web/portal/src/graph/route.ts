/**
 * Edge routing. An edge is drawn from the card in the lower column to the card in the higher one (the
 * model has already put its ends in that order, see `GEdge.from` and `GEdge.to`). It must not pass
 * under any other card, so it lives in the gutters between the columns and, where it crosses a column,
 * in the free space between two cards.
 *
 * The look is smooth: in every gutter the edge is one cubic curve whose four control points all lie
 * inside that gutter, so by the convex-hull property it never leaves it. It leaves the source and enters
 * the target horizontally, and where it joins a straight run across a column the tangent is horizontal
 * too. Edges that share a source run together on a straight trunk for the first part of the gutter and
 * then fan out; edges that share a target meet at its port.
 *
 * Three shapes:
 *  - forward: the target is in a later slot column (a lane is a column);
 *  - loop: both cards are in one column, so the edge leaves the right side of one, runs in the gutter
 *    on the right of the column, and enters the right side of the other;
 *  - a backward pair is drawn as the swapped forward pair.
 *
 * The routes depend on the layout and on where an edge starts and ends. A full card (`edge`) has its
 * ends at its sides. A compact card has a size in pixels, so its width in world units changes with the
 * scale: its edges end at its centre, under the card, which is opaque, and the curve is confined to
 * `bend` world units around the middle of the gutter. `compactLevel` says how wide that is for a scale.
 */
import { CARD_W, COL_W, GUTTER } from "./layout";

export interface Pt {
  x: number;
  y: number;
}
/** A card: its column, the left edge of it and the world y of its middle. */
export interface RouteNode {
  col: number;
  x: number;
  y: number;
}
export interface RouteEdge {
  src: number;
  dst: number;
}
export type Attach = "edge" | "centre";

/** One piece of a route: a straight line to `to`, or a cubic curve with the control points `c1` and `c2`. */
export interface Seg {
  to: Pt;
  c1?: Pt;
  c2?: Pt;
}
export interface Route {
  start: Pt;
  segs: Seg[];
  /** Where the name of the edge sits: in the last gutter, in the line of the card at the right end. */
  label: Pt;
  /** The other place for the name: in the first gutter, at the height of the card at the left end. Not for a loop. */
  labelFrom?: Pt;
}

export const routeStart = (r: Route): Pt => r.start;
export const routeEnd = (r: Route): Pt => (r.segs.length > 0 ? r.segs[r.segs.length - 1].to : r.start);

/**
 * The width of a compact card in pixels, and how far from the middle of a gutter its edges may bend, in world units.
 * The width steps up with the scale; the bend is what is free between two cards at the smallest scale of the step.
 */
export const COMPACT_LEVELS = [
  { level: 0, width: 132, bend: 3 },
  { level: 1, width: 144, bend: 9 },
  { level: 2, width: 156, bend: 15 },
  { level: 3, width: 168, bend: 21 },
] as const;
/** The scale where each level above 0 starts. */
const LEVEL_FROM = [0, 0.56, 0.64, 0.72] as const;

export function compactLevel(scale: number): { level: number; width: number; bend: number } {
  let i = 0;
  for (let k = 1; k < LEVEL_FROM.length; k++) if (scale >= LEVEL_FROM[k]) i = k;
  const { level, width, bend } = COMPACT_LEVELS[i];
  return { level, width, bend };
}

/**
 * Half the height that a card may take when an edge passes it, in world units, with a margin. A full card is 26.
 * A compact card (26 px) is 26.8 at the smallest scale where it is used.
 */
const CLEAR_HALF = 29;
/** Where the trunk of a bundle ends and the fan begins: this part of the gutter, from the source. */
const TRUNK = 0.4;

/** The middle of the gutter to the right of a column. */
export const gutterX = (col: number): number => col * COL_W + CARD_W + GUTTER / 2;

/** Where the label of an edge sits, for the end of the edge at the target card: in the gutter, at the height of the card. */
export const labelAt = (end: Pt): Pt => ({ x: end.x - GUTTER / 2, y: end.y });

/** The y in a column, nearest to `ideal`, where a line passes between two cards or beyond the column. `ys` is sorted. */
function freeY(ys: readonly number[], ideal: number): number {
  const n = ys.length;
  if (n === 0) return ideal;
  let lo = 0;
  let hi = n;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (ys[mid] < ideal) lo = mid + 1;
    else hi = mid;
  }
  let best = Infinity;
  let at = ideal;
  const consider = (from: number, to: number) => {
    if (from > to) return;
    const y = Math.min(to, Math.max(from, ideal));
    const d = Math.abs(y - ideal);
    if (d < best) {
      best = d;
      at = y;
    }
  };
  // Interval i is the space between card i and card i + 1 (i = -1: above the first, i = n - 1: below the last).
  for (let i = Math.max(-1, lo - 3); i <= Math.min(n - 1, lo + 1); i++) {
    consider(i < 0 ? -Infinity : ys[i] + CLEAR_HALF, i + 1 >= n ? Infinity : ys[i + 1] - CLEAR_HALF);
  }
  if (best === Infinity) {
    // Every space near by is too narrow: go round the block, above or below, whichever is nearer.
    const above = ys[0] - CLEAR_HALF;
    const below = ys[n - 1] + CLEAR_HALF;
    at = Math.abs(above - ideal) <= Math.abs(below - ideal) ? above : below;
  }
  return at;
}

/** The part of gutter `g` (the one to the right of slot column `g`) that a curve may use. */
function gutter(g: number, attach: Attach, bend: number): { lo: number; hi: number } {
  if (attach === "edge") return { lo: g * COL_W + CARD_W, hi: (g + 1) * COL_W };
  const m = gutterX(g);
  return { lo: m - bend, hi: m + bend };
}

/** A loop of an edge between two cards of one column, through the gutter on their right. */
function loop(s: RouteNode, d: RouteNode, attach: Attach, bend: number): Route {
  const { lo, hi } = gutter(s.col, attach, bend);
  const start: Pt = { x: attach === "edge" ? s.x + CARD_W : s.x + CARD_W / 2, y: s.y };
  const end: Pt = { x: attach === "edge" ? d.x + CARD_W : d.x + CARD_W / 2, y: d.y };
  const label = { x: gutterX(s.col), y: (s.y + d.y) / 2 };
  if (s.y === d.y) return { start, segs: [{ to: end }], label };
  if (attach === "edge") {
    // The loop reaches 3/4 of the way from the card to the control points.
    const k = Math.min(0.9 * GUTTER, 20 + 0.25 * Math.abs(d.y - s.y));
    return { start, segs: [{ c1: { x: lo + k, y: s.y }, c2: { x: lo + k, y: d.y }, to: end }], label };
  }
  return {
    start,
    segs: [{ to: { x: lo, y: s.y } }, { c1: { x: hi, y: s.y }, c2: { x: hi, y: d.y }, to: { x: lo, y: d.y } }, { to: end }],
    label,
  };
}

/**
 * The route of every edge, in the order of `edges`. Pure: the same layout gives the same routes.
 * `bend` is used with `centre` only: how far from the middle of a gutter the curves may go.
 */
export function routeEdges(nodes: readonly RouteNode[], edges: readonly RouteEdge[], attach: Attach, bend = 0): Route[] {
  const column = new Map<number, number[]>();
  for (const n of nodes) {
    const l = column.get(n.col);
    if (l) l.push(n.y);
    else column.set(n.col, [n.y]);
  }
  for (const l of column.values()) l.sort((a, b) => a - b);

  return edges.map((e) => {
    let s = nodes[e.src];
    let d = nodes[e.dst];
    // A pair that goes backwards is the forward pair, swapped.
    if (d.col < s.col) [s, d] = [d, s];
    if (d.col === s.col) return loop(s, d, attach, bend);

    const start: Pt = { x: attach === "edge" ? s.x + CARD_W : s.x + CARD_W / 2, y: s.y };
    const end: Pt = { x: attach === "edge" ? d.x : d.x + CARD_W / 2, y: d.y };
    // The heights at which the edge crosses the columns in between.
    const heights = [s.y];
    for (let c = s.col + 1; c < d.col; c++) {
      const ideal = s.y + ((d.y - s.y) * (c - s.col)) / (d.col - s.col);
      heights.push(freeY(column.get(c) ?? [], ideal));
    }
    heights.push(d.y);

    const segs: Seg[] = [];
    let last = start.x;
    for (let k = 0; k + 1 < heights.length; k++) {
      const { lo, hi } = gutter(s.col + k, attach, bend);
      const ya = heights[k];
      const yb = heights[k + 1];
      if (ya === yb) {
        segs.push({ to: { x: hi, y: yb } });
      } else {
        // The trunk, then one S curve to the far side of the gutter. Its control points are in the gutter.
        const tx = lo + TRUNK * (hi - lo);
        const m = (tx + hi) / 2;
        segs.push({ to: { x: tx, y: ya } }, { c1: { x: m, y: ya }, c2: { x: m, y: yb }, to: { x: hi, y: yb } });
      }
      last = hi;
    }
    if (end.x !== last) segs.push({ to: end });
    return { start, segs, label: { x: gutterX(d.col - 1), y: d.y }, labelFrom: { x: gutterX(s.col), y: s.y } };
  });
}

/** The height that a name needs in the gutter (two lines of 12 px text, and a little air). */
export const LABEL_GAP = 30;

/**
 * Where to put the names of a set of edges (the lines on the path of the selected card) so that no two names sit on top of each other.
 * Edges that end at one card (a finding that involves a host, an account, a file) have their names at the same point at the right
 * end, so such a name goes to the left end, where each card has its own row. If a place is still taken, the name moves down by
 * one step at a time. The result is in the order of `routes`.
 */
export function placeLabels(routes: readonly Route[]): Pt[] {
  const placed: Pt[] = [];
  const taken = (p: Pt) => placed.some((q) => Math.abs(q.x - p.x) < 1 && Math.abs(q.y - p.y) < LABEL_GAP);
  for (const r of routes) {
    let p = r.label;
    if (taken(p) && r.labelFrom && !taken(r.labelFrom)) p = r.labelFrom;
    // Still taken: step down until there is room.
    for (let k = 0; taken(p) && k < 12; k++) p = { x: p.x, y: p.y + LABEL_GAP };
    placed.push(p);
  }
  return placed;
}

const fmt = (n: number) => String(Math.round(n * 100) / 100);

/** An SVG path along a route. */
export function routePath(r: Route): string {
  let d = `M${fmt(r.start.x)} ${fmt(r.start.y)}`;
  for (const s of r.segs) {
    d += s.c1 && s.c2 ? `C${fmt(s.c1.x)} ${fmt(s.c1.y)} ${fmt(s.c2.x)} ${fmt(s.c2.y)} ${fmt(s.to.x)} ${fmt(s.to.y)}` : `L${fmt(s.to.x)} ${fmt(s.to.y)}`;
  }
  return d;
}

/** Points along the path that `routePath` draws, `per` for each curve, for a test and for a hit test. */
export function sampleRoute(r: Route, per = 12): Pt[] {
  const out: Pt[] = [r.start];
  let at = r.start;
  for (const s of r.segs) {
    if (s.c1 && s.c2) {
      for (let k = 1; k < per; k++) {
        const t = k / per;
        const u = 1 - t;
        const a = u * u * u;
        const b = 3 * u * u * t;
        const c = 3 * u * t * t;
        const dd = t * t * t;
        out.push({ x: a * at.x + b * s.c1.x + c * s.c2.x + dd * s.to.x, y: a * at.y + b * s.c1.y + c * s.c2.y + dd * s.to.y });
      }
    }
    out.push(s.to);
    at = s.to;
  }
  return out;
}
