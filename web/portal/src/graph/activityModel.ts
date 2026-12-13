/**
 * The model of the Activity view: the cards of an `ActivityView` (what is shown, what is folded), with the words of each
 * card and edge. It holds no positions: see `activityLayout.ts`. Every string that comes from evidence goes through the text module.
 */
import type { CaseItem, GraphDoc } from "../api";
import { relationshipLabel, UNKNOWN_RELATION } from "../detect";
import { concatParts, showParts, showText, type TextPart } from "../text";
import { severityTone } from "../tone";
import { ITEM_KINDS, rankOf, FOLD_PAGE, type ActivityIndex, type ActivityView, type ItemKind, type ViewGroup } from "./activityView";
import { baseName, activityColumn, entityGNode, findingGNode, type ColumnInfo, type EntityKind, type GEdge, type GNode, type GraphModel } from "./model";

const COLUMNS: ColumnInfo[] = [
  { col: 0, title: "Hosts", icon: "host", kind: "host" },
  { col: 1, title: "Accounts", icon: "account", kind: "account" },
  { col: 2, title: "Processes", icon: "process", kind: "process" },
  { col: 3, title: "Files", icon: "file", kind: "file" },
  { col: 4, title: "Addresses", icon: "address", kind: "address" },
  { col: 5, title: "Findings", icon: "finding", kind: "finding" },
];

const PLURAL: Record<ItemKind, [string, string]> = {
  host: ["host", "hosts"],
  account: ["account", "accounts"],
  process: ["process", "processes"],
  file: ["file", "files"],
  address: ["address", "addresses"],
  finding: ["finding", "findings"],
};

/** The words on a group card, as parts: "214 more processes on WKS-011". The name of the parent is evidence text. */
export function groupWords(g: ViewGroup, ix: ActivityIndex): TextPart[] {
  const [one, many] = PLURAL[g.kind];
  const n = g.members.length;
  // A group that was opened to the end says so; its card is there to close it.
  const head = n === 0 ? `All ${g.total} ${g.total === 1 ? one : many} shown` : `${n} more ${n === 1 ? one : many}`;
  const parent = g.parent ? ix.byId.get(g.parent) : undefined;
  if (!parent) return concatParts(head, g.kind === "process" || g.kind === "account" ? (g.kind === "process" ? " on other hosts" : "") : "");
  const name = showParts(parent.entity_kind === "process" || parent.entity_kind === "file" ? baseName(parent.label) : parent.label, 40);
  if (g.kind === "file" && parent.entity_kind === "process") return concatParts(head, " written by ", name);
  if (g.kind === "address") return concatParts(head, " contacted by ", name);
  return concatParts(head, " on ", name);
}

/** The next page: "Show 25 more", or fewer when that is all that is left. */
const nextPage = (n: number): string => `Show ${Math.min(FOLD_PAGE, n)} more`;

function groupNode(g: ViewGroup, ix: ActivityIndex): GNode {
  const parts = groupWords(g, ix);
  const text = parts.map((p) => ("esc" in p ? `[${p.esc}]` : p.text)).join("");
  const pill = g.severity ? severityTone(g.severity) : undefined;
  const members = g.members;
  const column = activityColumn(g.kind);
  return {
    id: g.id,
    kind: "group",
    entityId: g.id,
    label: text,
    raw: text,
    parts,
    column,
    ring: null,
    pulse: false,
    attention: rankOf(g.severity) >= 4,
    severity: g.severity,
    count: members.length,
    members,
    parentId: g.parent ?? undefined,
    groupKind: g.kind,
    entityKind: g.kind === "finding" ? undefined : (g.kind as EntityKind),
    revealed: g.revealed,
    card: { pill, fact: members.length === 0 ? "Collapse" : nextPage(members.length), tone: pill ? pill.tone : "neutral" },
    anchors: g.parent ? [g.parent] : [],
    name: `${text} ${g.severity ?? ""}`.toLowerCase(),
    seen: g.from === null ? null : { from: g.from, to: g.to ?? g.from },
  };
}

export function buildActivityModel(input: { kase: CaseItem | null; doc: GraphDoc | null }, ix: ActivityIndex | null, view: ActivityView | null): GraphModel {
  const byId = new Map<string, GNode>();
  const base: GraphModel = { nodes: [], edges: [], byId, foldedInto: new Map(), endpointsOutside: input.doc?.endpoints_outside ?? 0, view: "activity", columns: COLUMNS, notice: null };
  if (!ix || !view) return base;
  const nodes: GNode[] = [];
  for (const id of view.shown) {
    const n = ix.byId.get(id)!;
    const node = n.kind === "finding" ? findingGNode(n, 5) : entityGNode(n, n.entity_kind as EntityKind);
    const from = view.openedFrom.get(id);
    if (from) node.groupId = from;
    nodes.push(node);
  }
  for (const g of view.groups) nodes.push(groupNode(g, ix));
  for (const n of nodes) byId.set(n.id, n);
  const edges: GEdge[] = [];
  for (const e of view.edges) {
    const a = byId.get(e.source);
    const b = byId.get(e.target);
    if (!a || !b) continue;
    const inferred = e.certainty === "inferred";
    const word = relationshipLabel(e.kind, e.role, e.certainty);
    const back = b.column < a.column;
    edges.push({
      id: e.id,
      source: e.source,
      target: e.target,
      label: e.members > 1 && word !== UNKNOWN_RELATION ? `${word} ×${e.members}` : word,
      kind: e.kind,
      inferred: inferred || undefined,
      from: back ? e.target : e.source,
      to: back ? e.source : e.target,
      reversed: back,
      seen: e.from === null ? null : { from: e.from, to: e.to ?? e.from },
    });
  }
  const notice = input.doc && input.doc.truncated ? `Showing the ${input.doc.nodes.length} most connected items of ${input.doc.nodes.length + input.doc.dropped_nodes}` : null;
  return {
    nodes,
    edges,
    byId,
    foldedInto: view.foldedInto,
    endpointsOutside: input.doc?.endpoints_outside ?? 0,
    view: "activity",
    columns: COLUMNS,
    notice,
    activity: { focus: view.focus, shownItems: view.shownItems, totalItems: view.totalItems, totals: view.totals, hosts: ix.hosts.map((h) => ({ id: h.id, label: showText(h.label) })) },
  };
}

export { ITEM_KINDS };
