import type { GraphView, GEdge } from "./model";
import type { SlotMap } from "./stableLayout";
import type { Size } from "./camera";
import type { LabelBox } from "./labels";

type Endpoint = Pick<GEdge, "id" | "source" | "target">;
const strength = { dotted: 0, dashed: 1, solid: 2 };

// Reuse a real assertion ID for selection across redraws. The workspace
// resolves that ID against the latest projection, including after withdrawal.
export function groupDuplicates(edges: readonly GEdge[], originals?: readonly Endpoint[]) {
  const endpoints = originals && new Map(originals.map(e => [e.id, e]));
  const groups = new Map<string, GEdge[]>();
  for (const e of edges) {
    const { source, target } = endpoints?.get(e.id) ?? e;
    const key = e.kind && e.presentation ? JSON.stringify([source, target, e.kind]) : JSON.stringify([e.id]);
    const group = groups.get(key);
    if (group) group.push(e);
    else groups.set(key, [e]);
  }
  const membersById = new Map<string, GEdge[]>();
  const lines: GEdge[] = [];
  for (const members of groups.values()) {
    if (members.length === 1) {
      lines.push(members[0]);
      continue;
    }
    members.sort((a, b) => a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
    const first = members[0];
    let weakest = first.presentation!;
    for (const e of members) {
      const p = e.presentation!;
      if (strength[p.style] < strength[weakest.style]) weakest = p;
    }
    const label = first.label + " (" + members.length + ")";
    membersById.set(first.id, members);
    lines.push({
      ...first, label, inferred: weakest.style === "dashed",
      presentation: { ...weakest, label, evidence: [], reason: null },
    });
  }
  return { edges: lines, membersById };
}

interface FoldRow { label: string; edgeIds: string[] }

// Prefer the lower edge, clear of the horizontal ports. Dots and tightly
// spaced cards can instead carry a count beside either corner.
export function foldControlBox(source: LabelBox, size: Size, occupied: readonly LabelBox[]) {
  const positions: LabelBox[] = [];
  const add = (x: number, y: number, width: number) => positions.push({ x0: x, x1: x + width, y0: y, y1: y + 16 });
  const centre = (source.x0 + source.x1) / 2;
  if (source.x1 - source.x0 >= 100) add(centre - 48, source.y1, 96);
  for (const y of [source.y1, source.y0 - 16]) {
    add(source.x1 + 1, y, 26);
    add(source.x0 - 27, y, 26);
  }
  return positions.find(b => b.x0 >= 0 && b.x1 <= size.w && b.y0 >= 0 && b.y1 <= size.h &&
    !occupied.some(o => o.x0 < b.x1 && b.x0 < o.x1 && o.y0 < b.y1 && b.y0 < o.y1));
}

// Only the routing candidates are folded. The complete ordered graph stays
// available for bracket traversal, path highlighting and the inspector.
export function foldActivityLinks(edges: readonly GEdge[], slots: SlotMap, view: GraphView,
  projectionNodeCount: number, expandedSource: string | null) {
  const rows = new Map<string, FoldRow>();
  const foldedIds = new Set<string>();
  if (view === "activity" && projectionNodeCount >= 60) {
    for (const e of edges) {
      const a = slots.get(e.source), b = slots.get(e.target);
      if (!a || !b || Math.abs(a.col - b.col) <= 1) continue;
      const word = e.label.replace(/ \(\d+\)$/, "");
      const row = rows.get(e.source);
      if (row) {
        row.edgeIds.push(e.id);
        if (row.label !== word) row.label = "links";
      } else rows.set(e.source, { label: word, edgeIds: [e.id] });
      if (expandedSource !== e.source) foldedIds.add(e.id);
    }
    for (const row of rows.values()) row.label = "+" + row.edgeIds.length + " " + row.label;
  }
  return { rows, foldedIds };
}
