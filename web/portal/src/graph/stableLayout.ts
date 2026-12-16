import type { GraphDocNode } from "../api";
import type { GraphAssertion } from "../graphApi";
import type { Slot } from "./layout";

export type SlotMap = ReadonlyMap<string, Slot>;

// Each band owns one column and can overflow downwards without moving its neighbours.
const columns: Record<GraphDocNode["kind"], number> = {
  endpoint: 0, collection: 1, evidence: 2, finding: 3, entity: 4,
};

class Band {
  // Skip occupied runs in either direction. Compress paths on lookup so
  // thousands of children of one anchor don't repeatedly scan the same rows.
  private up = new Map<number, number>();
  private down = new Map<number, number>();

  reserve(row: number) {
    // Fractional pins exclude both adjacent integer card centres.
    for (const r of [Math.floor(row), Math.ceil(row)]) {
      if (!Number.isSafeInteger(r)) continue;
      this.up.set(r, r - 1);
      this.down.set(r, r + 1);
    }
  }

  private free(links: Map<number, number>, start: number) {
    let row = start;
    while (links.has(row)) row = links.get(row)!;
    while (start !== row) {
      const next = links.get(start)!;
      links.set(start, row);
      start = next;
    }
    return row;
  }

  take(anchor: number) {
    if (!Number.isSafeInteger(Math.ceil(anchor))) anchor = 0;
    const above = this.free(this.up, Math.floor(anchor));
    const below = this.free(this.down, Math.max(0, Math.ceil(anchor)));
    const row = above >= 0 && anchor - above < below - anchor ? above : below;
    this.reserve(row);
    return row;
  }
}

/** Retain hidden slots. The caller owns one map per authorized case and view
 * and discards it on access loss. A full read can reuse the same reservations. */
export function placeStableNodes(
  nodes: readonly (GraphDocNode | { id: string; column: number })[], edges: readonly Pick<GraphAssertion, "sourceId" | "targetId">[], prior: SlotMap,
  staggerColumn?: number,
): SlotMap {
  const slots = new Map(prior);
  const bands = new Map<number, Band>();
  function band(col: number) {
    if (!bands.has(col)) bands.set(col, new Band());
    return bands.get(col)!;
  }
  // Reserve pins in the column's local grid. Existing world coordinates
  // never change, even if they predate a staggered layout.
  const offset = (col: number) => col === staggerColumn ? 0.5 : 0;
  for (const { col, row } of prior.values()) band(col).reserve(row - offset(col));

  const neighbours = new Map<string, string[]>();
  function connect(id: string, other: string) {
    const list = neighbours.get(id);
    if (list) list.push(other);
    else neighbours.set(id, [other]);
  }
  for (const { sourceId, targetId } of edges) {
    connect(sourceId, targetId);
    connect(targetId, sourceId);
  }

  const byId = new Map(nodes.map(n => [n.id, n]));
  for (const id of [...byId.keys()].sort()) {
    if (slots.has(id)) continue;
    const node = byId.get(id)!;
    const col = "column" in node ? node.column : columns[node.kind];
    const anchor = neighbours.get(id)?.sort().find(other => slots.has(other));
    const row = band(col).take(anchor === undefined ? 0 : slots.get(anchor)!.row - offset(col)) + offset(col);
    slots.set(id, { col, row });
  }
  return slots;
}
