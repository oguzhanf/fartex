/** A grid of points, for the nearest point to a pointer. It is built once for a layout and answers in a few steps. */
export interface Grid {
  cell: number;
  xs: Float64Array;
  ys: Float64Array;
  cells: Map<number, number[]>;
}

const OFFSET = 100000;
const key = (cx: number, cy: number) => (cx + OFFSET) * 200003 + (cy + OFFSET);

export function buildGrid(points: readonly { x: number; y: number }[], cell: number): Grid {
  const xs = new Float64Array(points.length);
  const ys = new Float64Array(points.length);
  const cells = new Map<number, number[]>();
  points.forEach((p, i) => {
    xs[i] = p.x;
    ys[i] = p.y;
    const k = key(Math.floor(p.x / cell), Math.floor(p.y / cell));
    const l = cells.get(k);
    if (l) l.push(i);
    else cells.set(k, [i]);
  });
  return { cell, xs, ys, cells };
}

/** The index of the nearest point within `r` of (x, y), or -1. A tie goes to the lower index. */
export function nearest(g: Grid, x: number, y: number, r: number): number {
  const c0 = Math.floor((x - r) / g.cell);
  const c1 = Math.floor((x + r) / g.cell);
  const d0 = Math.floor((y - r) / g.cell);
  const d1 = Math.floor((y + r) / g.cell);
  let best = -1;
  let bestD = r * r;
  for (let cx = c0; cx <= c1; cx++) {
    for (let cy = d0; cy <= d1; cy++) {
      const list = g.cells.get(key(cx, cy));
      if (!list) continue;
      for (const i of list) {
        const d = (g.xs[i] - x) ** 2 + (g.ys[i] - y) ** 2;
        if (d < bestD || (d === bestD && (best === -1 || i < best))) {
          best = i;
          bestD = d;
        }
      }
    }
  }
  return best;
}
