import type { P, Size } from "./camera";
import type { LabelBox } from "./labels";

export const ARROW = 7;
export const ARROW_HALF_HEIGHT = 4;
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

export interface Branch {
  id: string;
  source: LabelBox;
  target: LabelBox;
  w: number;
  priority: number;
  label: string;
  /** Distance in world columns, independent of camera scale and hidden cards. */
  span?: number;
}

export interface Pair {
  id: string;
  /** Full directed path for hit testing, including the shared portion. */
  path: P[];
  box: LabelBox;
  caption: string | null;
  marker?: number;
  arrowHalfHeight?: number;
  /** One connector and rail shared by reference. Only the final leg is unique. */
  trunk?: P[][];
}

// Crossing a line is fine. Sharing even part of it makes its direction
// and certainty ambiguous. Test spans, not just coincident bends.
export function sharesLane(a: P, b: P, pairs: Pair[], spacing: number) {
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
    // In a single empty gutter there is no intervening row to detour
    // around. Try the near-source bends before relaxing the caption.
    const exits = Array.from({ length: 1 + Math.floor(SEARCH / step) }, (_, i) => start.x + dir * (PORT + i * step));
    for (let d = 2; gutter < gap && d <= SEARCH; d += step) {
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

// The alternative search tests many lengths on the same row or column.
// Cache the blocked spans for that coordinate for the life of one search.
function freeSegments(source: LabelBox, target: LabelBox, boxes: readonly LabelBox[], pairs: Pair[]) {
  const obstacles = boxes.filter(b => b !== source && b !== target);
  const lanes: { x: LabelBox[]; y: LabelBox[] } = { x: [], y: [] };
  for (const { path, box, marker } of pairs) {
    if (!marker) obstacles.push(box);
    for (let i = 1; i < path.length; i++) {
      const a = path[i - 1], b = path[i];
      lanes[a.x === b.x ? "x" : "y"].push({
        x0: Math.min(a.x, b.x), x1: Math.max(a.x, b.x),
        y0: Math.min(a.y, b.y), y1: Math.max(a.y, b.y),
      });
    }
  }
  function axis(vertical: boolean) {
    const cache = new Map<number, { low: number; high: number; lane: boolean }[]>();
    const runs = vertical ? lanes.x : lanes.y;
    return (at: number, a: number, b: number) => {
      let spans = cache.get(at);
      if (!spans) {
        spans = [];
        for (const box of obstacles) {
          if (vertical ? at >= box.x0 && at <= box.x1 : at >= box.y0 && at <= box.y1) {
            spans.push({ low: vertical ? box.y0 : box.x0, high: vertical ? box.y1 : box.x1, lane: false });
          }
        }
        for (const run of runs) {
          if (Math.abs(at - (vertical ? run.x0 : run.y0)) < 1) {
            spans.push({ low: vertical ? run.y0 : run.x0, high: vertical ? run.y1 : run.x1, lane: true });
          }
        }
        cache.set(at, spans);
      }
      const lo = Math.min(a, b), hi = Math.max(a, b);
      for (const { low, high, lane } of spans) {
        if (lane ? hi > low && lo < high : hi >= low && lo <= high) return false;
      }
      return true;
    };
  }
  const vertical = axis(true), horizontal = axis(false);
  return (a: P, b: P) => a.x === b.x ? vertical(a.x, a.y, b.y) : horizontal(a.y, a.x, b.x);
}

/** When the target-centred route is taken, move the ports too. Search
 * outwards from each card, keeping the arrow on a horizontal stub. */
export function* alternatePaths(source: LabelBox, target: LabelBox, boxes: readonly LabelBox[], size: Size, pairs: Pair[]) {
  const sameColumn = source.x1 >= target.x0 && target.x1 >= source.x0;
  const toward = sameColumn ? (source.x1 < size.w / 2 ? 1 : -1) : source.x1 < target.x0 ? 1 : -1;
  const free = freeSegments(source, target, boxes, pairs);
  function ports(card: LabelBox, dir: number, stub: number) {
    const x = dir > 0 ? card.x1 : card.x0;
    const y = (card.y0 + card.y1) / 2;
    const out: P[] = [];
    const bound = (card.y1 - card.y0) / 2 - 2;
    for (const d of new Set([0, 20, -20, bound, -bound, 10, -10, 5, -5, 8, -8, 3, -3, 9, -9, 7, -7])) {
      const p = { x, y: y + d };
      if (d && (p.y < card.y0 + 2 || p.y > card.y1 - 2)) continue;
      if (free(p, { x: x + stub * dir, y: p.y })) out.push(p);
    }
    return out;
  }
  const starts = ports(source, toward, PORT);
  const ends = ports(target, sameColumn ? toward : -toward, ARROW + 1);
  if (!starts.length || !ends.length) return;
  const gap = (ends[0].x - starts[0].x) * toward;
  const xs = new Set<number>();
  for (let d = 0; d < SEARCH; d += 2) {
    if (sameColumn || d + PORT + ARROW + 2 <= gap) {
      xs.add(ends[0].x + (sameColumn ? toward : -toward) * (ARROW + 2 + d));
      if (!sameColumn) xs.add(starts[0].x + toward * (PORT + d));
    }
  }
  if (!sameColumn) {
    for (const a of starts) {
      const b = ends.find(b => b.y === a.y);
      if (b && free(a, b)) yield [a, b];
    }
  }
  // Test each turn once per side. Multiple incoming assertions can still
  // reach one card when their arrowheads need different vertical positions.
  let elbows = 0;
  for (const x of xs) {
    if (x < 0 || x > size.w) continue;
    const a = starts.find(p => free(p, { x, y: p.y }));
    const b = ends.find(p => free(p, { x, y: p.y }));
    if (!a || !b || a.y === b.y) continue;
    const u = { x, y: a.y }, v = { x, y: b.y };
    if (free(u, v)) {
      yield [a, u, v, b];
      if (++elbows >= 4) break;
    }
  }
  if (sameColumn || gap < PORT + ARROW + 2) return;

  // Skipping a column may require going above or below several rows.
  // Find usable turns on each side separately instead of trying their
  // Cartesian product for every possible crossing.
  function exits(points: P[], dir: number, min: number) {
    const out: { port: P; turn: P }[] = [];
    for (let d = min; d <= Math.min(gap - PORT, min + 72); d += d < 30 ? 2 : 8) {
      const x = points[0].x + dir * d;
      const p = points[0];
      if (free(p, { x, y: p.y })) out.push({ port: p, turn: { x, y: p.y } });
      // Only the outermost available port on each side of the centre
      // can extend a turn beyond what its inner neighbours reach.
      for (const side of [-1, 1]) {
        const port = points.find(p => side * (p.y - points[0].y) > 0 && free(p, { x, y: p.y }));
        if (port) out.push({ port, turn: { x, y: port.y } });
      }
    }
    return out;
  }
  const left = exits(starts, toward, PORT), right = exits(ends, -toward, ARROW + 1);
  if (!left.length || !right.length) return;
  // A staggered column closes the passage between two otherwise clear
  // rows. Step into its own row gap and return in the following gutter.
  const between = boxes.filter(b => b.x0 > Math.min(starts[0].x, ends[0].x) &&
    b.x1 < Math.max(starts[0].x, ends[0].x));
  function bridge(x: number, dir: number, end: P, across: number) {
    for (let d = 3; d <= Math.min(90, Math.abs(x - end.x)); d += 2) {
      const a = { x: x + dir * d, y: end.y };
      const b = { x: a.x, y: across };
      if (free(a, end) && free(a, b) && free(b, { x, y: across })) return a.x;
    }
  }
  const rows = new Set<number>();
  if (!between.length && source.y0 !== target.y0) rows.add((source.y0 + source.y1 + target.y0 + target.y1) / 4);
  const top = Math.min(...boxes.filter(b => b.y0 > 0).map(b => b.y0));
  const bottom = Math.max(...boxes.filter(b => b.y1 < size.h).map(b => b.y1));
  for (const d of [6, 10, 2, 4, 8, 12, 14, 16]) {
    rows.add(source.y0 - d).add(source.y1 + d).add(target.y0 - d).add(target.y1 + d);
  }
  for (let d = 2; d <= SEARCH; d += 2) {
    rows.add(top - d).add(bottom + d);
  }
  for (const y of rows) {
    if (y <= 0 || y >= size.h) continue;
    const a = left.find(({ turn }) => free(turn, { x: turn.x, y }));
    if (!a) continue;
    const b = right.find(({ turn }) => (turn.x - a.turn.x) * toward > 0 && free(turn, { x: turn.x, y }));
    if (!a || !b) continue;
    const u = { x: a.turn.x, y }, v = { x: b.turn.x, y };
    if (free(u, v)) {
      yield [a.port, a.turn, u, v, b.turn, b.port];
      continue;
    }
    const block = between.find(r => y >= r.y0 && y <= r.y1);
    if (!block) continue;
    for (const across of [block.y0 - 2, block.y1 + 2, block.y0 - 4, block.y1 + 4]) {
      if (across <= 0 || across >= size.h) continue;
      const x1 = bridge(toward > 0 ? block.x0 : block.x1, -toward, u, across);
      if (x1 === undefined) continue;
      const x2 = bridge(toward > 0 ? block.x1 : block.x0, toward, v, across);
      if (x2 === undefined) continue;
      const c = { x: x1, y }, d = { x: x1, y: across }, e = { x: x2, y: across }, f = { x: x2, y };
      if (free(d, e)) {
        yield [a.port, a.turn, u, c, d, e, f, v, b.turn, b.port];
      }
    }
  }
}

/** A completely filled viewport has no free lane. Keep both endpoints
 * and their direction even if another object has to occlude the line. */
export function fallbackPath(source: LabelBox, target: LabelBox, size: Size) {
  const sameColumn = source.x1 >= target.x0 && target.x1 >= source.x0;
  const right = sameColumn ? source.x1 < size.w / 2 : source.x1 < target.x0;
  const a = { x: right ? source.x1 : source.x0, y: (source.y0 + source.y1) / 2 };
  const b = { x: right !== sameColumn ? target.x0 : target.x1, y: (target.y0 + target.y1) / 2 };
  if (a.y === b.y) return [a, b];
  const x = sameColumn ? a.x + (right ? 1 : -1) * SEARCH : (a.x + b.x) / 2;
  return [a, { x, y: a.y }, { x, y: b.y }, b];
}
