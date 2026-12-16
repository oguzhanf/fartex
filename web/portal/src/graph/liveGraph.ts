import type { GraphDoc } from "../api";
import type { GraphProjection } from "../graphApi";
import { presentAssertion } from "./assertionPresentation";
import type { P, Size } from "./camera";
import { crossesBox, routeRelationship, type Pair } from "./gutter";
import { placeLabelsAt, type LabelBox } from "./labels";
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
  for (const { id, box } of placeLabelsAt(points, size, { occupied, max: 60 })) {
    const index = Number(id);
    const point = candidates[index];
    if (pairs.some(p => crossesBox(point.path ?? [], p.box) || crossesBox(candidates[p.index].path ?? [], box))) continue;
    pairs.push({ index, box, caption: on ? point.label : null });
  }
  return pairs;
}

interface Branch { id: string; source: LabelBox; target: LabelBox; w: number; priority: number; label: string }

/** Only admitted captions consume lanes. Resolve ties by stable assertion
 * ID, reserving straight paths before branches that can move their ports. */
export function routePairs(edges: Branch[], size: Size, occupied: LabelBox[], on: boolean) {
  const points = edges.flatMap(e => {
    if (!e.label.trim()) return [];
    const route = routeRelationship(e.source, e.target, occupied, e.w, size);
    return route ? [{ ...e, ...route }] : [];
  }).sort((a, b) => a.id.length - b.id.length || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const placed = admitPairs(points, size, occupied, on);
  placed.sort((a, b) => points[a.index].path.length - points[b.index].path.length);
  const pairs: Pair[] = [];
  for (const { index, box, caption } of placed) {
    const { source, target, id, w } = points[index];
    if (pairs.some(p => crossesBox(p.path, box))) continue;
    const route = routeRelationship(source, target, occupied, w, size, pairs);
    if (route) pairs.push({ id, box, path: route.path, caption });
  }
  return pairs;
}
