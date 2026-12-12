/**
 * What the inspector says about one thing that evidence names (host, account, process, file, address).
 * It comes from the graph document only: there is no entity API. Names are raw here and are passed through
 * showText where they are shown.
 */
import type { Selection } from "../activity";
import type { GraphDoc, GraphDocNode } from "../api";
import { edgeWord } from "../detect";
import { isEntityKind, type EntityKind } from "../graph/model";

export interface EntityFinding {
  selection: Selection;
  title: string;
  severity: string | null;
  ref: string | null;
  role: string | null;
}

export interface EntityNeighbour {
  /** The id of the edge. */
  id: string;
  selection: Selection;
  kind: EntityKind;
  display: string;
  /** `out`: this entity did it to the other one. `in`: the other one did it to this entity. */
  dir: "out" | "in";
  word: string;
  count: number | null;
  firstSeen: string | null;
  lastSeen: string | null;
  certainty: string | null;
}

export interface EntityFacts {
  kind: EntityKind;
  display: string;
  selection: Selection;
  firstSeen: string | null;
  lastSeen: string | null;
  notes: string[];
  findings: EntityFinding[];
  neighbours: EntityNeighbour[];
}

const ACTIVITY = new Set(["logged_on_to", "ran_on", "started", "ran_as", "wrote", "connected_to", "connected_from"]);
const RANK: Record<string, number> = { critical: 5, high: 4, medium: 3, low: 2, info: 1 };
const idOf = (nodeId: string) => nodeId.slice(nodeId.indexOf(":") + 1);

const notesOf = (attrs: Record<string, unknown> | null | undefined): string[] => {
  const out: string[] = [];
  if (attrs?.builtin === true) out.push("built-in");
  if (attrs?.domain_unknown === true) out.push("domain unknown");
  return out;
};

const entityKindOf = (n: GraphDocNode | undefined): EntityKind | null =>
  n && n.kind === "entity" && n.entity_kind !== undefined && isEntityKind(n.entity_kind) ? n.entity_kind : null;

export function entityFacts(doc: GraphDoc | null, nodeId: string): EntityFacts | null {
  if (!doc) return null;
  const byId = new Map(doc.nodes.map((n) => [n.id, n]));
  const node = byId.get(nodeId);
  const kind = entityKindOf(node);
  if (!node || !kind) return null;

  const findings: EntityFinding[] = [];
  const neighbours: EntityNeighbour[] = [];
  for (const e of doc.edges) {
    if (e.kind === "involves") {
      const f = byId.get(e.source);
      if (e.target !== nodeId || !f || f.kind !== "finding") continue;
      findings.push({ selection: { kind: "finding", id: idOf(f.id) }, title: f.label, severity: f.severity ?? null, ref: f.ref ?? null, role: e.role ?? null });
      continue;
    }
    if (!ACTIVITY.has(e.kind)) continue;
    const out = e.source === nodeId;
    if (!out && e.target !== nodeId) continue;
    const other = byId.get(out ? e.target : e.source);
    const ok = entityKindOf(other);
    if (!other || !ok) continue;
    neighbours.push({
      id: e.id,
      selection: { kind: ok, id: idOf(other.id) },
      kind: ok,
      display: other.label,
      dir: out ? "out" : "in",
      word: edgeWord(e.kind),
      count: typeof e.count === "number" ? e.count : null,
      firstSeen: e.first_seen ?? null,
      lastSeen: e.last_seen ?? null,
      certainty: e.certainty ?? null,
    });
  }
  findings.sort((a, b) => (RANK[b.severity ?? ""] ?? 0) - (RANK[a.severity ?? ""] ?? 0) || (a.title < b.title ? -1 : a.title > b.title ? 1 : 0));
  neighbours.sort((a, b) => (a.display < b.display ? -1 : a.display > b.display ? 1 : a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  return {
    kind,
    display: node.label,
    selection: { kind, id: idOf(node.id) },
    firstSeen: node.first_seen ?? null,
    lastSeen: node.last_seen ?? null,
    notes: notesOf(node.attrs),
    findings,
    neighbours,
  };
}
