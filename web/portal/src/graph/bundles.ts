import { severityTone } from "../tone";
import { ALL_SEVERITIES, isVisible, type Filters } from "./filter";
import { FOLD_THRESHOLD, type GEdge, type GNode, type GraphModel } from "./model";
import type { SlotMap } from "./stableLayout";
import type { P } from "./camera";
import type { LabelBox } from "./labels";
import { LOD } from "./lod";

// A large case can still have many non-groupable findings. Open at least
// at compact scale and let the viewport determine how many cards to mount.
export function openingCards(nodes: readonly GNode[], shown: (i: number) => boolean, bundles: ReadonlyMap<string, unknown>) {
  let count = 0;
  let needsCards = false;
  nodes.forEach((node, i) => {
    if (!shown(i)) return;
    count++;
    if (node.kind === "finding" || node.groupKind === "finding" || bundles.has(node.id)) needsCards = true;
  });
  return { count, cardable: needsCards || count <= LOD.compactEnterCount };
}

// Clip the segment to the card's x interval, then check the y range of the
// clipped segment. Only unrelated cards can obstruct an expanded connection.
export function crossesCard(a: P, b: P, box: LabelBox) {
  if (a.x > b.x) return crossesCard(b, a, box);
  if (a.x > box.x1 || b.x < box.x0) return false;
  const slope = (b.y - a.y) / (b.x - a.x || 1);
  const start = a.y + Math.max(0, box.x0 - a.x) * slope;
  const end = b.y - Math.max(0, b.x - box.x1) * slope;
  return Math.min(start, end) <= box.y1 && Math.max(start, end) >= box.y0;
}

interface Member {
  node: GNode;
  edges: GEdge[];
}

export interface Bundle {
  id: string;
  name: string;
  members: Member[];
  edges: GEdge[];
  severities: [string, number][];
}

const strength = { dotted: 0, dashed: 1, solid: 2 };

function counted(id: string, members: Member[], index: number): GEdge {
  const edge = members[0].edges[index];
  const label = edge.label + " (" + members.length + ")";
  let weakest = edge.presentation!;
  for (const member of members) {
    const p = member.edges[index].presentation!;
    if (strength[p.style] < strength[weakest.style]) weakest = p;
  }
  // Evidence and reasoning belong to each original assertion in the drawer.
  return {
    ...edge, id: id + ":" + index, label, target: id, seen: null,
    from: edge.reversed ? id : edge.source, to: edge.reversed ? edge.source : id,
    inferred: weakest.style === "dashed",
    presentation: { ...weakest, label, evidence: [], reason: null },
  };
}

function breakdown(members: Member[]): Bundle["severities"] {
  if (members[0].node.kind !== "finding") return [];
  const counts = new Map<string, number>();
  for (const { node } of members) {
    const key = ALL_SEVERITIES.find(s => s === node.severity) ?? "none";
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return ALL_SEVERITIES.filter(s => counts.has(s)).map(s => [s, counts.get(s)!]);
}

/**
 * A fan beyond the usual fold limit cannot keep its midpoint captions in a
 * single screen. Group identical incoming fans together so a second source
 * never implies a relationship to members it didn't actually name. Retain
 * bridges, parallel assertions and pre-counted groups as separate items.
 */
export function bundleGraph(full: GraphModel, prior: SlotMap, filters: Filters, expanded: ReadonlySet<string>) {
  const incoming = new Map<string, GEdge[]>();
  const sources = new Set<string>();
  for (const edge of full.edges) {
    sources.add(edge.source);
    const list = incoming.get(edge.target);
    if (list) list.push(edge);
    else incoming.set(edge.target, [edge]);
  }
  const fans = new Map<string, Member[]>();
  // The reservation map appends slots, even if a fresh projection reorders
  // rows. Thus neither pages nor the representative slot churn on append.
  for (const id of prior.keys()) {
    const node = full.byId.get(id);
    const edges = incoming.get(id);
    if (!node || !edges || sources.has(id) || !isVisible(node, filters)) continue;
    if (node.kind === "group" || node.kind === "case" || node.groupId) continue;
    if (edges.some(e => !e.presentation || / \(\d+\)$/.test(e.label))) continue;
    const key = (e: GEdge) => JSON.stringify([e.source, e.kind, e.label]);
    edges.sort((a, b) => key(a).localeCompare(key(b)));
    const keys = edges.map(key);
    if (new Set(keys).size !== keys.length) continue;
    const group = "bundle:" + JSON.stringify([full.view, node.column, node.kind, keys]);
    const list = fans.get(group);
    if (list) list.push({ node, edges });
    else fans.set(group, [{ node, edges }]);
  }

  const bundles = new Map<string, Bundle>();
  const ownerByMember = new Map<string, string>();
  const ownerByEdge = new Map<string, string>();
  const groups: GNode[] = [];
  const lines: GEdge[] = [];
  const slots = new Map(prior);
  for (const [id, members] of fans) {
    if (members.length <= FOLD_THRESHOLD) continue;
    const { node, edges } = members[0];
    const noun = node.kind === "evidence" ? "evidence items" : node.kind === "process" || node.kind === "address" ? node.kind + "es" : node.kind + "s";
    const name = members.length + " " + noun;
    const severities = breakdown(members);
    const countedEdges = edges.map((_, i) => counted(id, members, i));
    bundles.set(id, { id, name, members, edges: countedEdges, severities });
    if (expanded.has(id)) continue;
    for (const member of members) ownerByMember.set(member.node.id, id);
    for (const edge of countedEdges) ownerByEdge.set(edge.id, id);
    lines.push(...countedEdges);
    const worst = severities[0]?.[0];
    groups.push({
      id, entityId: id, kind: "group", label: name, raw: name, name, column: node.column,
      count: members.length, members: members.map(m => m.node.id), anchors: edges.map(e => e.source),
      pulse: false, ring: null, attention: members.some(m => m.node.attention),
      card: { tone: severityTone(worst).tone, fact: name },
    });
    // Borrow a covered card's slot. Leave two rows for counted text where
    // the horizontal gutter alone is too narrow. Never rewrite reservations.
    const representative = members.slice(0, FOLD_THRESHOLD).find(m =>
      edges.every(e => Math.abs(prior.get(m.node.id)!.row - (prior.get(e.source)?.row ?? 0)) >= 2));
    slots.set(id, prior.get(representative?.node.id ?? node.id)!);
  }
  if (!groups.length) return { model: full, slots: prior, bundles, ownerByMember, ownerByEdge };
  const nodes = [...full.nodes.filter(n => !ownerByMember.has(n.id)), ...groups];
  const edges = [...lines, ...full.edges.filter(e => !ownerByMember.has(e.target))];
  const model = { ...full, nodes, edges, byId: new Map(nodes.map(n => [n.id, n])) };
  return { model, slots, bundles, ownerByMember, ownerByEdge };
}
