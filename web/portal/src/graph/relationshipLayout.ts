import { visibleRect, worldToScreen, type P, type Size, type View } from "./camera";
import { visibleEdges, type GraphGeometry } from "./geometry";
import { labelBox, placeLabelsAt, type LabelBox, type LabelCandidate } from "./labels";
import { CARD_W, COL_W, GUTTER } from "./layout";
import { inRange, type Mode } from "./lod";
import { compactLevel } from "./route";

export const MIN_RELATIONSHIP_SCALE = 0.25;
const MAX_CANDIDATES = 160;
const MAX_LABELS = 36;
const LINE_HEIGHT = 13;

export function shapeEnds(geo: GraphGeometry, index: number): [P, P] {
  const { src, dst } = geo.edges[index];
  const a = geo.pts[src];
  const b = geo.pts[dst];
  return [{ x: a.x + CARD_W / 2, y: a.y }, { x: b.x + CARD_W / 2, y: b.y }];
}

/** Look for a line within six screen pixels. Work only on pointer input. */
export function shapeEdgeAt(geo: GraphGeometry, shown: (i: number) => boolean, point: P, scale: number): number {
  const r = 6 / scale;
  let nearest = -1;
  let best = r * r;
  const candidates = visibleEdges(geo, { x0: point.x - r, x1: point.x + r, y0: point.y - r, y1: point.y + r }, shown, Infinity);
  for (const i of candidates) {
    const [a, b] = shapeEnds(geo, i);
    const dx = b.x - a.x;
    const dy = b.y - a.y;
    const t = Math.max(0, Math.min(1, ((point.x - a.x) * dx + (point.y - a.y) * dy) / (dx * dx + dy * dy || 1)));
    const dist = (point.x - a.x - t * dx) ** 2 + (point.y - a.y - t * dy) ** 2;
    if (dist < best) {
      nearest = i;
      best = dist;
    }
  }
  return nearest;
}

export function relationshipAnchor(geo: GraphGeometry, index: number, view: View, size: Size, mode: Mode): P {
  if (mode !== "shapes") {
    const route = mode === "cards" ? geo.routes("edge")[index] : geo.routes("centre", compactLevel(view.s).bend)[index];
    const end = worldToScreen(view, size, route.label);
    if (route.labelFrom && (end.x < 35 || end.x > size.w - 35 || end.y < 28 || end.y > size.h - 12)) {
      return worldToScreen(view, size, route.labelFrom);
    }
    return end;
  }
  const [a, b] = shapeEnds(geo, index);
  return worldToScreen(view, size, { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });
}

/** Compact routes end under the cards, so put the direction on the label. */
export function relationshipText(geo: GraphGeometry, index: number, mode: Mode): string {
  const edge = geo.edges[index];
  if (mode !== "compact") return edge.label;
  const [a, b] = shapeEnds(geo, index);
  const arrow = a.x === b.x ? ((a.y < b.y) !== edge.reversed ? "↓" : "↑") : (edge.reversed ? "←" : "→");
  return `${arrow} ${edge.label}`;
}

export interface RelationshipLabelBox {
  index: number;
  lines: string[];
  box: LabelBox;
}

function wrap(label: string, width: number, measure: (text: string) => number): string[] {
  if (measure(label) <= width) return [label];
  const lines: string[] = [];
  let line = "";
  for (const word of label.split(" ")) {
    const next = line ? `${line} ${word}` : word;
    if (line && measure(next) > width) {
      lines.push(line);
      line = word;
    } else {
      line = next;
    }
  }
  lines.push(line);
  return lines;
}

export function relationshipLabels(o: {
  geo: GraphGeometry;
  shown: (i: number) => boolean;
  view: View;
  size: Size;
  mode: Mode;
  measure: (text: string) => number;
  occupied?: readonly LabelBox[];
  cardEdges: readonly number[];
  active: number | undefined;
  priority: (i: number) => number;
}): RelationshipLabelBox[] {
  const { geo, view, size, mode, measure } = o;
  if (view.s < MIN_RELATIONSHIP_SCALE) return [];
  const rect = visibleRect(view, size);
  // As in CardLayer, the previous view's card indices can outlive its geometry by one render.
  const indices = mode === "shapes" ? visibleEdges(geo, rect, o.shown, MAX_CANDIDATES) : inRange(o.cardEdges, geo.edges.length);
  const width = mode === "shapes" ? 220 : mode === "cards" ? GUTTER * view.s - 8 : COL_W * view.s - compactLevel(view.s).width - 8;
  if (width < 45) return [];
  const candidates: LabelCandidate[] = [];
  const words = new Map<string, { index: number; lines: string[] }>();
  for (const index of indices) {
    if (index === o.active || candidates.length >= MAX_CANDIDATES) continue;
    const point = relationshipAnchor(geo, index, view, size, mode);
    if (point.x < 12 || point.x > size.w - 12 || point.y < 38 || point.y > size.h - 12) continue;
    const edge = geo.edges[index];
    const lines = wrap(relationshipText(geo, index, mode), width, measure);
    const w = Math.max(...lines.map(measure));
    if (w > width || lines.length > 4) continue;
    words.set(edge.id, { index, lines });
    candidates.push({ id: edge.id, ...point, r: 0, w, centred: true, height: LINE_HEIGHT * lines.length + 4, priority: o.priority(index) });
  }
  return placeLabelsAt(candidates, size, { max: MAX_LABELS, occupied: o.occupied }).map(({ id, box }) => ({ ...words.get(id)!, box }));
}

/** Hover and keyboard focus can always show a label, including at the edges of the canvas. */
export function activeLabel(label: string, point: P, size: Size, measure: (text: string) => number): LabelBox {
  const w = measure(label);
  const x = Math.max(w / 2 + 4, Math.min(size.w - w / 2 - 4, point.x));
  const y = Math.max(24, Math.min(size.h - 12, point.y - 14));
  return labelBox({ id: "", x, y, r: 0, w, centred: true, priority: 0 });
}
