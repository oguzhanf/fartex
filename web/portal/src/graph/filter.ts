/** Graph search and the kind and severity filters. Pure, so it can be tested. */
import type { GNode, GraphModel, GraphView, NodeKind } from "./model";

/** The kinds a person can switch. A group follows its evidence. */
export const ALL_KINDS: Exclude<NodeKind, "group">[] = ["case", "endpoint", "collection", "evidence", "finding", "host", "account", "process", "file", "address"];

/** The kinds of each view, in the order of its columns: these are the chips of the toolbar. */
export const VIEW_KINDS: Record<GraphView, Exclude<NodeKind, "group">[]> = {
  trail: ["case", "endpoint", "collection", "evidence", "finding"],
  activity: ["host", "account", "process", "file", "address", "finding"],
};
export const ALL_SEVERITIES = ["critical", "high", "medium", "low", "info", "none"] as const;

export interface Filters {
  kinds: ReadonlySet<NodeKind>;
  severities: ReadonlySet<string>;
}

export const allFilters = (): Filters => ({ kinds: new Set(ALL_KINDS), severities: new Set(ALL_SEVERITIES) });

/** Whether any filter is off. */
export function isFiltered(f: Filters): boolean {
  return ALL_KINDS.some((k) => !f.kinds.has(k)) || ALL_SEVERITIES.some((s) => !f.severities.has(s));
}

export function isVisible(n: GNode, f: Filters): boolean {
  const kind: NodeKind = n.kind === "group" ? (n.groupKind ?? "evidence") : n.kind;
  if (!f.kinds.has(kind)) return false;
  if (n.kind === "finding") {
    const s = n.severity ?? "none";
    const known = (ALL_SEVERITIES as readonly string[]).includes(s) ? s : "none";
    return f.severities.has(known);
  }
  return true;
}

/**
 * The nodes that match a search: a name or title (anywhere in it), a hash
 * (from its start) or a ref. The text is not a pattern. Nothing for an empty query.
 */
export function matchNodes(model: GraphModel, query: string): string[] {
  const q = query.trim().toLowerCase();
  if (q === "") return [];
  const out: string[] = [];
  for (const n of model.nodes) {
    if (n.name.includes(q) || (n.hash !== undefined && n.hash.startsWith(q)) || (n.ref !== undefined && n.ref.startsWith(q))) {
      out.push(n.id);
    }
  }
  return out;
}

/**
 * How many filters are active, for the count on the "Filters" button: each kind that is switched off,
 * each severity that is switched off (when findings are shown, so that the severities can be seen at all),
 * counting only the kinds of the view that is shown.
 */
export function activeFilterCount(f: Filters, kinds: readonly string[] = ALL_KINDS): number {
  let n = kinds.filter((k) => !f.kinds.has(k as never)).length;
  if (f.kinds.has("finding")) n += ALL_SEVERITIES.filter((s) => !f.severities.has(s)).length;
  return n;
}

/** Room that the chips must have to spare before they come back after they were collapsed, in pixels. */
const EXPAND_SLACK = 24;

/** Whether the filter chips go into the "Filters" button: when they need more room than the toolbar has. */
export function collapseFilters({ available, needed, collapsed }: { available: number; needed: number; collapsed: boolean }): boolean {
  return collapsed ? needed + EXPAND_SLACK > available : needed > available;
}
