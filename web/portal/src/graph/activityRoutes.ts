import type { P, Size } from "./camera";
import { ARROW, ARROW_HALF_HEIGHT, type Branch, type Pair } from "./gutter";
import type { LabelBox } from "./labels";

const mid = (b: LabelBox) => (b.y0 + b.y1) / 2;
const long = (e: Branch) => (e.span ?? 0) > 1;
const side = (b: LabelBox, other: LabelBox) => b.x0 < other.x0 ? b.x1 : b.x0;
// Use the outer quarters for a pair, then as much of the face as possible
// for larger fans while leaving room for the 4 px half-height of an arrow.
const split = (b: LabelBox, count: number) => {
  const half = (b.y1 - b.y0) / 2;
  return count > 2 ? Math.max(0, half - ARROW_HALF_HEIGHT) : Math.max(7.5, half / 2);
};
const port = (b: LabelBox, other: LabelBox, offset: number) => {
  const limit = Math.max(0, (b.y1 - b.y0) / 2 - 2);
  return { x: side(b, other), y: mid(b) + Math.max(-limit, Math.min(limit, offset)) };
};

/** Reserve the outside runs first. A containing interval goes above its
 * children, and disjoint intervals can use the same height. The caller
 * supplies stable ID order to break ties between equal spans. */
export function activityRoutes(edges: Branch[], occupied: LabelBox[], size: Size) {
  type Face = { above: boolean; level: boolean; skips: number; used: number; arrivals: Branch[]; upper: number };
  const faces = new Map<string, Face>();
  function face(b: LabelBox, other: LabelBox) {
    const key = side(b, other) + ":" + mid(b);
    if (!faces.has(key)) faces.set(key, { above: false, level: false, skips: 0, used: 0, arrivals: [], upper: 0 });
    return faces.get(key)!;
  }
  const skips = edges.filter(long).sort((a, b) => b.span! - a.span!);
  for (const e of edges) {
    if (!long(e) && (e.span ?? 1) > 0) face(e.target, e.source).arrivals.push(e);
    for (const [b, other] of [[e.source, e.target], [e.target, e.source]]) {
      const f = face(b, other);
      if (long(e)) f.skips++;
      else if (mid(other) < mid(b)) f.above = true;
      else if (mid(other) === mid(b)) f.level = true;
    }
  }

  // Share one ordered set of ports across all approaches to a face.
  // Put skip stubs between upper and level arrivals so their longer
  // captions can occupy the full height of a compact card.
  function offsetAt(f: Face, b: LabelBox, index: number) {
    const count = f.skips + Math.max(f.arrivals.length, Number(f.level));
    if (count < 2) return -split(b, count);
    const reach = Math.max(1, (b.y1 - b.y0) / 2 - ARROW_HALF_HEIGHT);
    return reach * (2 * index / (count - 1) - 1);
  }
  const arrivals = new Map<Branch, { offset: number; bend: number }>();
  for (const f of faces.values()) {
    const rows = f.arrivals;
    if (rows.length + f.skips < 2) continue;
    rows.sort((a, b) => mid(a.source) - mid(b.source));
    f.upper = rows.filter(e => mid(e.source) < mid(e.target)).length;
    rows.forEach((edge, i) => {
      const offset = offsetAt(f, edge.target, i < f.upper ? i : i + f.skips);
      const bend = i < f.upper ? f.upper - 1 - i : i - f.upper;
      arrivals.set(edge, { offset, bend });
    });
  }

  // Higher runs turn closer to the card. Give every vertical in a column
  // a distinct x, even when several different rows are expanded.
  const columns = new Map<number, number>();
  function exit(b: LabelBox, other: LabelBox) {
    const f = face(b, other);
    const point = port(b, other, offsetAt(f, b, f.upper + f.used++));
    const i = columns.get(point.x) ?? 0;
    columns.set(point.x, i + 1);
    const x = point.x + Math.sign(other.x0 - b.x0) * (ARROW + 2 + 4 * i);
    return { point, turn: { x, y: point.y } };
  }
  const levels: { left: number; right: number; row: number }[] = [];
  const runs = skips.map(edge => {
    const a = exit(edge.source, edge.target), b = exit(edge.target, edge.source);
    const left = Math.min(a.turn.x, b.turn.x), right = Math.max(a.turn.x, b.turn.x);
    let row = 0;
    for (const level of levels) {
      if (left < level.right && level.left < right) row = Math.max(row, level.row + 1);
    }
    levels.push({ left, right, row });
    return { edge, a, b, row };
  });
  const header = occupied.find(b => b.x0 === 0 && b.y0 === 0 && b.x1 === size.w)?.y1 ?? 0;
  const top = occupied.reduce((y, b) => b.y0 > 0 && mid(b) >= header ? Math.min(y, b.y0) : y, size.h);
  const count = levels.reduce((n, l) => Math.max(n, l.row + 1), 0);
  // Compress lane spacing before consuming the margin for the captions.
  // When a pan removes the channel entirely, stay above the cards.
  const space = Math.max(1, top - header);
  const margin = Math.min(11, Math.max(space / (count + 1), (space - 3 * (count - 1)) / 2));
  const step = Math.min(20, (space - 2 * margin) / Math.max(1, count - 1));
  const bottom = top - margin;
  const outer = runs.map(({ edge, a, b, row }) => {
    const y = bottom - step * (count - 1 - row);
    return { edge, path: [a.point, a.turn, { x: a.turn.x, y }, { x: b.turn.x, y }, b.turn, b.point] };
  });

  // Split incoming captions above and below the centre (16 px of text
  // with 2 px of clearance). Keep a level relationship horizontal.
  function adjacent(edge: Branch): P[] {
    const { source, target } = edge;
    const a = face(source, target), b = face(target, source);
    const dy = mid(target) - mid(source);
    const arrival = arrivals.get(edge);
    if (!dy) {
      const count = 1 + Math.max(a.skips, b.skips);
      const shift = arrival?.offset ?? (a.above || b.above || count > 1 ? Math.min(split(source, count), split(target, count)) : 0);
      const start = port(source, target, shift);
      const end = port(target, source, start.y - mid(source));
      return [{ x: start.x, y: end.y }, end];
    }
    const start = port(source, target, a.level ? Math.sign(dy) * 11 : a.skips ? 7.5 : 0);
    const end = port(target, source, arrival?.offset ?? (b.level ? -Math.sign(dy) * 11 : b.skips ? 7.5 : 0));
    const n = columns.get(start.x) ?? 0;
    const x = start.x + Math.sign(end.x - start.x) * ((n ? ARROW + 2 + 4 * n : 5) + 4 * (arrival?.bend ?? 0));
    return [start, { x, y: start.y }, { x, y: end.y }, end];
  }
  const local = edges.filter(e => !long(e) && (e.span ?? 1) > 0)
    .map(edge => ({ edge, path: adjacent(edge) })).sort((a, b) => a.path.length - b.path.length);
  return { outer, local };
}

/** Size the final routes once per layout. Compare only neighbouring tips
 * on each vertical face and leave a pixel between their bases. */
export function spaceActivityArrows(pairs: Pair[]) {
  const tips = pairs.map(pair => ({ pair, tip: pair.path.at(-1)! }))
    .sort((a, b) => a.tip.x - b.tip.x || a.tip.y - b.tip.y);
  for (let i = 1; i < tips.length; i++) {
    const a = tips[i - 1], b = tips[i];
    if (a.tip.x !== b.tip.x) continue;
    const half = Math.max(0.5, (b.tip.y - a.tip.y - 1) / 2);
    if (half >= ARROW_HALF_HEIGHT) continue;
    a.pair.arrowHalfHeight = Math.min(a.pair.arrowHalfHeight ?? ARROW_HALF_HEIGHT, half);
    b.pair.arrowHalfHeight = half;
  }
}
