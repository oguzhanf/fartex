import type { P, Size } from "./camera";
import type { LabelBox } from "./labels";

export const ARROW = 7;
const PORT = 5;

/** All dimensions here are screen pixels, including compact card bounds. */
export function crossesBox(path: readonly P[], box: LabelBox) {
  return path.some((p, i) => {
    if (!i) return false;
    const a = path[i - 1];
    return Math.max(a.x, p.x) >= box.x0 && Math.min(a.x, p.x) <= box.x1 &&
      Math.max(a.y, p.y) >= box.y0 && Math.min(a.y, p.y) <= box.y1;
  });
}

export function touchesRoute(path: readonly P[], point: P) {
  const { x, y } = point;
  return crossesBox(path, { x0: x - 5, y0: y - 5, x1: x + 5, y1: y + 5 });
}

/**
 * Leave the facing port, turn in the gutter, enter horizontally. Mirror
 * the ports for right-to-left assertions, keeping source and target intact.
 * A skipped column may block the source row. Cross it between rows instead.
 */
export function routeRelationship(source: LabelBox, target: LabelBox, boxes: readonly LabelBox[], w: number, size: Size) {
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
  const turn = end.x - dir * Math.max(tail, Math.min(gutter - PORT, tail + 30));
  const exit = start.x + dir * PORT;
  const clear = (path: P[]) => !boxes.some(b => b !== source && b !== target && crossesBox(path, b));
  const finish = (path: P[]) => ({ x, y: end.y, path });
  const direct = start.y === end.y ? [start, end] :
    [start, { x: turn, y: start.y }, { x: turn, y: end.y }, end];
  if (clear(direct)) return finish(direct);

  // Try a shared passage immediately below or above the source. If a
  // fractional pin blocks both passages, try the destination row itself.
  const lanes = [source.y1 + 2, source.y0 - 2];
  if (start.y > end.y) lanes.reverse();
  for (const y of lanes) {
    if (y <= 0 || y >= size.h || y === end.y) continue;
    const path = [start, { x: exit, y: start.y }, { x: exit, y }, { x: turn, y }, { x: turn, y: end.y }, end];
    if (clear(path)) return finish(path);
  }
  const fallback = [start, { x: exit, y: start.y }, { x: exit, y: end.y }, end];
  if (clear(fallback)) return finish(fallback);
}
