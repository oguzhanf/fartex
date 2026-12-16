import type { GraphDoc } from "../api";
import type { GraphProjection } from "../graphApi";
import { presentAssertion } from "./assertionPresentation";
import type { P, Size } from "./camera";
import { alternatePaths, ARROW, crossesBox, fallbackPath, routeRelationship, type Pair } from "./gutter";
import { labelBox, placeLabelsAt, type LabelBox } from "./labels";
import { activityColumn, type GraphModel } from "./model";
import { placeStableNodes, type SlotMap } from "./stableLayout";

export function adaptProjection(graph: GraphProjection): GraphDoc {
  return {
    version: graph.revision, truncated: false, dropped_nodes: 0, endpoints_outside: 0,
    nodes: [...graph.nodes],
    edges: graph.edges.map(e => ({
      id: e.id, source: e.sourceId, target: e.targetId, kind: e.predicate, certainty: e.certainty,
      first_seen: e.time?.earliestUtc ?? e.time?.bestUtc, last_seen: e.time?.latestUtc ?? e.time?.bestUtc,
      presentation: presentAssertion(e),
    })),
  };
}

// Preserve the view's cards and folds, but never collapse distinct assertions
// between the same endpoints or infer their direction from the column order.
export function projectModel(model: GraphModel, doc: GraphDoc): GraphModel {
  const projected = new Set(doc.edges.map(e => e.kind + ":" + e.target));
  const context = model.edges.filter(e => e.source.startsWith("case:") && !projected.has(e.kind + ":" + e.target));
  const edges: GraphModel["edges"] = [];
  for (const e of doc.edges) {
    const source = model.foldedInto.get(e.source) ?? e.source;
    const target = model.foldedInto.get(e.target) ?? e.target;
    const a = model.byId.get(source), b = model.byId.get(target);
    if (!a || !b || source === target || !e.presentation) continue;
    const reversed = a.column > b.column;
    const from = Date.parse(e.first_seen ?? "");
    edges.push({ id: e.id, source, target, reversed, kind: e.kind, presentation: e.presentation,
      label: e.presentation.label, inferred: e.certainty === "inferred",
      from: reversed ? target : source, to: reversed ? source : target,
      seen: Number.isFinite(from) ? { from, to: Date.parse(e.last_seen ?? "") || from } : null });
  }
  // The workspace case is a local root, outside the projection's node types.
  for (const e of context) {
    const presentation = presentAssertion({ predicate: e.kind ?? "holds", label: e.label, certainty: "observed",
      evidence: [], reason: null });
    edges.push({ ...e, label: presentation.label, presentation });
  }
  return { ...model, edges };
}

export function viewSlots(model: GraphModel, prior: SlotMap) {
  // Only the rightmost band can grow sideways. Give each full lane
  // 40 rows, keeping existing lane boundaries independent of graph size.
  const last = model.view === "activity" ? 5 : 3;
  const lanes = new Map<number, number>();
  for (const { col } of prior.values()) lanes.set(col, (lanes.get(col) ?? 0) + 1);
  let col = last;
  const nodes = model.nodes.map(n => {
    if (n.column !== last || prior.has(n.id)) return n;
    while ((lanes.get(col) ?? 0) >= 40) col++;
    lanes.set(col, (lanes.get(col) ?? 0) + 1);
    return { id: n.id, column: col };
  });
  // Files sit between processes and addresses. Leave the process row
  // clear for the direct connection when both kinds of target exist.
  const stagger = model.view === "activity" && model.edges.some(e => e.kind === "connected_to");
  return placeStableNodes(nodes, model.edges.map(e => ({ sourceId: e.source, targetId: e.target })), prior,
    stagger ? activityColumn("file") : undefined);
}

interface Candidate { x: number; y: number; label: string; w: number; priority: number; height?: number; path?: P[] }

export function admitPairs(candidates: Candidate[], size: { w: number; h: number }, occupied: LabelBox[], on: boolean) {
  const points = candidates.map((c, i) => ({ ...c, id: String(i), centred: true, r: 0 })).filter(c => c.label.trim());
  const pairs: { index: number; box: LabelBox; caption: string | null }[] = [];
  for (const { id, box } of placeLabelsAt(points, size, { occupied, max: points.length })) {
    const index = Number(id);
    const point = candidates[index];
    if (pairs.some(p => crossesBox(point.path ?? [], p.box) || crossesBox(candidates[p.index].path ?? [], box))) continue;
    pairs.push({ index, box, caption: on ? point.label : null });
  }
  return pairs;
}

interface Branch { id: string; source: LabelBox; target: LabelBox; w: number; priority: number; label: string }

const MARKER_HEIGHT = 13;

const overlaps = (a: LabelBox, b: LabelBox) => a.x0 < b.x1 + 2 && b.x0 < a.x1 + 2 &&
  a.y0 < b.y1 + 2 && b.y0 < a.y1 + 2;

// Start beside the arrow. Slide back toward the source, then try earlier
// segments. Captions stay horizontal even on a vertical stretch of path.
function along(path: P[], w: number, h: number, size: Size, occupied: LabelBox[], pairs: Pair[], allowCrossing = false) {
  for (let i = path.length - 1; i > 0; i--) {
    const a = path[i - 1], b = path[i];
    const vertical = a.x === b.x;
    const delta = vertical ? a.y - b.y : a.x - b.x;
    const half = (vertical ? h : w) / 2;
    const first = half + (i === path.length - 1 ? ARROW + 3 : 2);
    const last = Math.abs(delta) - half - 2;
    for (let d = first; d <= last; d += 4) {
      const offset = Math.sign(delta) * d;
      const x = b.x + (vertical ? 0 : offset), y = b.y + (vertical ? offset : 0);
      const box = { x0: x - w / 2, x1: x + w / 2, y0: y - h / 2, y1: y + h / 2 };
      if (box.x0 < 0 || box.x1 > size.w || box.y0 < 0 || box.y1 > size.h) continue;
      if (!occupied.some(b => overlaps(b, box)) && !pairs.some(p => overlaps(p.box, box) ||
        (!allowCrossing && crossesBox(p.path, box)))) return box;
    }
  }
}

/** The first pass reserves the preferred target captions and straight
 * routes. A missed placement enters the alternate lane search, never a
 * visibility filter. Number markers in stable assertion order. */
export function routePairs(edges: Branch[], size: Size, occupied: LabelBox[], on: boolean) {
  const ordered = edges.filter(e => e.label.trim()).sort((a, b) =>
    a.id.length - b.id.length || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const points = ordered.flatMap(e => {
    const route = routeRelationship(e.source, e.target, occupied, e.w, size);
    return route ? [{ ...e, ...route }] : [];
  }).sort((a, b) => a.path.length - b.path.length);
  const placed = admitPairs(points, size, occupied, on);
  placed.sort((a, b) => points[a.index].path.length - points[b.index].path.length);
  const pairs: Pair[] = [];
  const reserved = new Set<string>();
  for (const { index, box, caption } of placed) {
    const { source, target, id, w } = points[index];
    if (pairs.some(p => crossesBox(p.path, box))) continue;
    const route = routeRelationship(source, target, occupied, w, size, pairs);
    if (route) {
      pairs.push({ id, box, path: route.path, caption });
      reserved.add(id);
    }
  }
  let number = 0;
  // The longest skips have the fewest free corridors. Short branches can
  // still fit beside them in one gutter.
  const span = (e: Branch) => Math.abs(e.target.x0 - e.source.x0);
  const pending = ordered.filter(e => !reserved.has(e.id)).sort((a, b) => span(b) - span(a));
  for (const { id, source, target, w, label } of pending) {
    const caption = on ? label : null;
    const marker = number + 1;
    const width = Math.max(16, String(marker).length * 8);
    let best: Pair | undefined;
    let first: P[] | undefined;
    let tries = 0;
    for (const path of alternatePaths(source, target, occupied, size, pairs)) {
      first ??= path;
      const full = along(path, w + 6, 16, size, occupied, pairs);
      if (full) {
        best = { id, path, box: full, caption };
        break;
      }
      if (!best) {
        const box = along(path, width, MARKER_HEIGHT, size, occupied, pairs);
        if (box) best = { id, path, box, caption, marker };
      }
      if (++tries >= 10 || (best && w + 6 > size.w)) break;
    }
    if (!best) {
      const path = first ?? alternatePaths(source, target, occupied, size, []).next().value ?? fallbackPath(source, target, size);
      const a = path.at(-2)!, b = path.at(-1)!;
      const x = (a.x + b.x) / 2;
      const box = along(path, width, MARKER_HEIGHT, size, occupied, pairs, true) ??
        labelBox({ x, y: b.y, id, w: width - 6, height: MARKER_HEIGHT, r: 0, centred: true, priority: 0 });
      best = { id, path, box, caption, marker };
    }
    if (best.marker) number++;
    pairs.push(best);
  }
  // Markers can move along their route once all the lanes are known.
  for (const pair of pairs) {
    if (!pair.marker) continue;
    const others = pairs.filter(p => p !== pair);
    const w = pair.box.x1 - pair.box.x0;
    pair.box = along(pair.path, w, MARKER_HEIGHT, size, occupied, others) ??
      along(pair.path, w, MARKER_HEIGHT, size, occupied, others, true) ?? pair.box;
  }
  return pairs;
}
