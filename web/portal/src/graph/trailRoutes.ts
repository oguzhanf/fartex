import type { P, Size } from "./camera";
import { ARROW, crossesBox, type Branch } from "./gutter";
import type { LabelBox } from "./labels";

const mid = (b: LabelBox) => (b.y0 + b.y1) / 2;

/** Build the connector once, including a detour if an intervening card
 * blocks the source row. Only the final horizontal branches get arrows. */
function comb(edges: Branch[], boxes: LabelBox[], size: Size) {
  const { source, target } = edges[0];
  const right = source.x1 < target.x0;
  const dir = right ? 1 : -1;
  const start = { x: right ? source.x1 : source.x0, y: mid(source) };
  // Shapes sharing a column need not have the same radius. Measure the
  // rail from the closest edge but terminate each tooth on its own target.
  const tips = edges.map(({ target }) => ({ x: right ? target.x0 : target.x1, y: mid(target) }));
  const end = right ? Math.min(...tips.map(p => p.x)) : Math.max(...tips.map(p => p.x));
  const gap = (end - start.x) * dir;
  if (gap < ARROW + 8) return;
  const ys = tips.map(p => p.y);
  const low = Math.min(...ys), high = Math.max(...ys);
  // Include only obstacles between the two columns. Leave enough room
  // beside the rail for the widest counted caption when possible.
  const between = boxes.filter(b => b.x1 > Math.min(start.x, end) && b.x0 < Math.max(start.x, end));
  let room = gap;
  for (const b of between) {
    const distance = (end - (right ? b.x1 : b.x0)) * dir;
    if (distance > 0 && b.y0 <= high && b.y1 >= low) room = Math.min(room, distance);
  }
  if (room < ARROW + 8) return;
  const length = Math.min(room - 5, Math.max(...edges.map(e => e.w)) + ARROW + 12);
  const x = end - dir * length;
  const clear = (path: P[]) => !between.some(b => crossesBox(path, b));
  if (tips.some(tip => !clear([{ x, y: tip.y }, tip]))) return;
  const rows = new Set([start.y, source.y0 - 5, source.y1 + 5]);
  for (const b of between) rows.add(b.y0 - 4).add(b.y1 + 4);
  for (const y of [...rows].sort((a, b) => Math.abs(a - start.y) - Math.abs(b - start.y))) {
    if (y < 0 || y > size.h) continue;
    const stub = start.x + dir * 5;
    const connector = y === start.y ? [start, { x, y }] :
      [start, { x: stub, y: start.y }, { x: stub, y }, { x, y }];
    const rail = [{ x, y: Math.min(y, low) }, { x, y: Math.max(y, high) }];
    if (!clear(connector) || !clear(rail)) continue;
    const trunk = [connector, rail];
    return edges.map((edge, i) => {
      const path = connector.slice();
      if (ys[i] !== y) path.push({ x, y: ys[i] });
      path.push(tips[i]);
      return { edge, path, trunk };
    });
  }
}

export function trailFans(edges: Branch[], boxes: LabelBox[], size: Size) {
  const groups = new Map<string, Branch[]>();
  for (const e of edges) {
    const { source, target } = e;
    if (target.x0 <= source.x1 && source.x0 <= target.x1) continue;
    const key = [source.x0, source.x1, mid(source), (target.x0 + target.x1) / 2].join(":");
    const group = groups.get(key);
    if (group) group.push(e);
    else groups.set(key, [e]);
  }
  const fans = [];
  for (const group of groups.values()) {
    // Parallel assertions need separate arrows unless already counted by
    // the model. Never turn two assertions into one here.
    if (group.length < 2 || new Set(group.map(e => mid(e.target))).size !== group.length) continue;
    const fan = comb(group, boxes, size);
    if (fan) fans.push(fan);
  }
  return fans;
}
