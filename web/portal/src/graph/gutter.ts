import type { P, Size } from "./camera";
import type { LabelBox } from "./labels";

export const ARROW = 7;
const PORT = 5;
const SEARCH = 30;

/** All dimensions here are screen pixels, including compact card bounds. */
export function crossesBox(path: readonly P[], box: LabelBox) {
  return path.some((p, i) => {
    if (!i) return false;
    const a = path[i - 1];
    return Math.max(a.x, p.x) >= box.x0 && Math.min(a.x, p.x) <= box.x1 &&
      Math.max(a.y, p.y) >= box.y0 && Math.min(a.y, p.y) <= box.y1;
  });
}

export function nearestRoute(routes: readonly { id: string; path: readonly P[] }[], point: P) {
  let nearest: string | null = null;
  let best = Infinity;
  for (const { id, path } of routes) {
    for (let i = 1; i < path.length; i++) {
      const a = path[i - 1], b = path[i];
      const dx = Math.max(0, Math.min(a.x, b.x) - point.x, point.x - Math.max(a.x, b.x));
      const dy = Math.max(0, Math.min(a.y, b.y) - point.y, point.y - Math.max(a.y, b.y));
      const d = dx * dx + dy * dy;
      if (d <= 25 && d < best) {
        nearest = id;
        best = d;
      }
    }
  }
  return nearest;
}

export function touchesRoute(path: readonly P[], point: P) {
  return nearestRoute([{ id: "", path }], point) !== null;
}

export interface Pair { id: string; path: P[]; box: LabelBox; caption: string | null }

// Crossing a line is fine. Sharing even part of it makes its direction
// and certainty ambiguous. Test spans, not just coincident bends.
function sharesLane(a: P, b: P, pairs: Pair[], spacing: number) {
  const axis = a.x === b.x ? "x" : "y", span = axis === "x" ? "y" : "x";
  return pairs.some(({ path }) => path.some((d, i) => {
    const c = path[i - 1];
    if (!i || c[axis] !== d[axis]) return false;
    const distance = Math.abs(a[axis] - c[axis]);
    const gap = Math.max(Math.min(a[span], b[span]), Math.min(c[span], d[span])) -
      Math.min(Math.max(a[span], b[span]), Math.max(c[span], d[span]));
    // Consecutive verticals can read as one long line even across a
    // small break. Alternate their bends until a clear row gap opens.
    if (axis === "x" && gap >= 0 && gap < 8) return distance < 4;
    return gap < 0 && distance < (-gap > PORT + 4 ? 2 : spacing);
  }));
}

/**
 * Leave the facing port, turn in the gutter, enter horizontally. Mirror
 * the ports for right-to-left assertions, keeping source and target intact.
 * A skipped column may block the source row. Cross it between rows instead.
 */
export function routeRelationship(source: LabelBox, target: LabelBox, boxes: readonly LabelBox[], w: number, size: Size, pairs: Pair[] = []) {
  const dir = source.x0 < target.x0 ? 1 : -1;
  const start = { x: dir > 0 ? source.x1 : source.x0, y: (source.y0 + source.y1) / 2 };
  const end = { x: dir > 0 ? target.x0 : target.x1, y: (target.y0 + target.y1) / 2 };
  const gap = (end.x - start.x) * dir;
  // Leave three pixels of padding on either side of the measured text
  // and room for the arrow and a visible stroke before the caption.
  const tail = w + 6 + ARROW + 3;
  if (gap < tail + PORT || end.x < 0 || end.x > size.w || end.y < 0 || end.y > size.h) return;
  const x = end.x - dir * (ARROW + 6 + w / 2);
  // The final bend shares a gutter with the nearest intervening column,
  // even if the source itself is several columns away.
  let gutter = gap;
  for (const box of boxes) {
    const distance = (end.x - (dir > 0 ? box.x1 : box.x0)) * dir;
    if (distance > 0) gutter = Math.min(gutter, distance);
  }
  const clear = (path: P[]) => !boxes.some(b => b !== source && b !== target && crossesBox(path, b)) &&
    !pairs.some(p => crossesBox(path, p.box));
  const finish = (path: P[]) => ({ x, y: end.y, path });
  if (start.y === end.y && clear([start, end])) {
    if (!sharesLane(start, end, pairs, 2)) return finish([start, end]);
    return;
  }

  // Bound the search to the first 30 pixels beside each port. Prefer
  // wider spacing, then pack the remaining lanes in a narrow gutter.
  const center = start.y;
  const side = center > end.y ? -1 : 1;
  const depth = Math.max(tail, Math.min(gutter - PORT, tail + SEARCH));
  // The initial caption pass needs only the default lane.
  for (const step of pairs.length ? [2, 1] : [SEARCH + 1]) {
    const free = (a: P, b: P) => !sharesLane(a, b, pairs, step);
    const usable = (path: P[]) => path.every((p, i) => !i || free(path[i - 1], p)) && clear(path);
    const offsets = [0];
    for (const stride of [5, 3, step]) {
      for (let d = stride; d <= Math.min(SEARCH, center - source.y0 - 2); d += stride) offsets.push(d * side, -d * side);
    }
    // Reserve the full stub for an alternating bend. Otherwise moving a
    // bend four pixels inward can retrace the previous arrow's last leg.
    const stub = Math.min(gap - tail, PORT + 4);
    const offset = offsets.find(d => free({ x: start.x, y: center + d }, { x: start.x + dir * stub, y: center + d }));
    if (offset === undefined) continue;
    start.y = center + offset;
    const turns: number[] = [];
    for (let d = depth; d >= tail; d -= step) turns.push(end.x - dir * d);
    for (const x of turns) {
      const path = [start, { x, y: start.y }, { x, y: end.y }, end];
      if (usable(path)) return finish(path);
    }
    // A blocked source row needs a free passage above or below it.
    const exits = Array.from({ length: 1 + Math.floor(SEARCH / step) }, (_, i) => start.x + dir * (PORT + i * step));
    for (let d = 2; d <= SEARCH; d += step) {
      for (const sign of [side, -side]) {
        const y = sign > 0 ? source.y1 + d : source.y0 - d;
        if (y <= 0 || y >= size.h || y === end.y) continue;
        const exit = exits.find(x => usable([start, { x, y: start.y }, { x, y }]));
        if (exit === undefined) continue;
        for (const x of turns) {
          if ((x - exit) * dir <= 0) continue;
          const path = [start, { x: exit, y: start.y }, { x: exit, y }, { x, y }, { x, y: end.y }, end];
          if (usable(path)) return finish(path);
        }
      }
    }
    for (const x of exits) {
      if ((end.x - x) * dir < tail) continue;
      const path = [start, { x, y: start.y }, { x, y: end.y }, end];
      if (usable(path)) return finish(path);
    }
  }
}
