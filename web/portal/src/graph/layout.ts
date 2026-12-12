/**
 * Deterministic, stable layout in columns, left to right: the case and its
 * endpoints, collections, evidence, findings. A node is a slot (column, row).
 * Rows may be fractions, so that a parent sits at the middle of its children.
 *
 * The first layout of a case is made in three sweeps (down, up, down): each
 * column is ordered and placed at the barycentre of its neighbours, then spread
 * so that no two cards touch, with the least movement. After that a node keeps
 * its slot when nodes are added. A new node takes the free slot nearest to
 * what it connects to. The same input always gives the same slots.
 */
import type { IconName } from "../Icons";
import type { GNode, GraphModel } from "./model";

/** From the left edge of one column to the left edge of the next. */
export const COL_W = 322;
/**
 * From the middle of one row to the middle of the next. A card is 52 tall, so 8 units stay free between two:
 * an edge passes there, and a compact card (26 px) has a slot of 30 px at half scale.
 */
export const ROW_H = 60;
/** Wide enough for a rule title on two lines (about 27 letters a line): a title is cut at the end only past 60 letters. */
export const CARD_W = 250;
export const CARD_H = 52;
/** The free space between two columns, where an edge turns and its label sits. */
export const GUTTER = COL_W - CARD_W;

export interface Slot {
  col: number;
  /** In rows. A fraction is allowed. */
  row: number;
}

/**
 * A column with more nodes than this is laid out in several lanes side by side,
 * so that a large case grows to the right and stays about this tall. Each lane
 * is a column of its own for the slots, and the later columns move to the right.
 */
export const LANE_ROWS = 16;
export const MAX_LANES = 32;

/**
 * Lanes for a column of `count` nodes: as many as it takes to be `LANE_ROWS` tall, but for a very
 * large column no more than the block needs to be about as wide as it is tall.
 */
export function lanesFor(count: number): number {
  return Math.min(MAX_LANES, Math.max(1, Math.min(Math.ceil(count / LANE_ROWS), Math.ceil(Math.sqrt(count / 4)))));
}

/** World coordinates, y down: the left edge of the card, and the middle of its height. */
export function slotToXY(s: Slot): { x: number; y: number } {
  return { x: s.col * COL_W, y: s.row * ROW_H };
}

const EPS = 1e-9;

interface Adjacency {
  into: Map<string, string[]>;
  out: Map<string, string[]>;
}

function adjacency(model: GraphModel): Adjacency {
  const into = new Map<string, string[]>();
  const out = new Map<string, string[]>();
  const push = (m: Map<string, string[]>, k: string, v: string) => {
    const l = m.get(k);
    if (l) l.push(v);
    else m.set(k, [v]);
  };
  // In drawing order: an edge runs from the lower column to the higher one, whatever it means.
  for (const e of model.edges) {
    push(into, e.to, e.from);
    push(out, e.from, e.to);
  }
  return { into, out };
}

/** Rows used in one column, sorted, with a search for the nearest free row. */
class Rows {
  private a: number[] = [];

  private lower(x: number): number {
    let lo = 0;
    let hi = this.a.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (this.a[mid] < x) lo = mid + 1;
      else hi = mid;
    }
    return lo;
  }

  free(row: number): boolean {
    const i = this.lower(row);
    if (i < this.a.length && this.a[i] - row < 1 - EPS) return false;
    if (i > 0 && row - this.a[i - 1] < 1 - EPS) return false;
    return true;
  }

  add(row: number): void {
    this.a.splice(this.lower(row), 0, row);
  }

  max(): number {
    return this.a.length === 0 ? -1 : this.a[this.a.length - 1];
  }

  /** The free row nearest to `pref`. A tie goes to the upper one. */
  nearestFree(pref: number): number {
    if (this.free(pref)) return pref;
    let right = pref;
    for (let k = this.lower(pref - 1 + EPS); k < this.a.length; k++) {
      const x = Math.max(pref, this.a[k] + 1);
      if (this.free(x)) {
        right = x;
        break;
      }
      right = x;
    }
    let left = pref;
    for (let k = this.lower(pref + 1 - EPS) - 1; k >= 0; k--) {
      const x = Math.min(pref, this.a[k] - 1);
      if (this.free(x)) {
        left = x;
        break;
      }
      left = x;
    }
    if (!this.free(left)) left = Number.NEGATIVE_INFINITY;
    if (!this.free(right)) right = Number.POSITIVE_INFINITY;
    return pref - left <= right - pref ? left : right;
  }
}

/**
 * The positions closest to `want` (sorted ascending) that are at least one
 * apart. This is isotonic regression on `want[i] - i`, by pooling adjacent blocks.
 */
export function spread(want: readonly number[]): number[] {
  const blocks: { sum: number; n: number }[] = [];
  want.forEach((p, i) => {
    blocks.push({ sum: p - i, n: 1 });
    while (blocks.length > 1) {
      const b = blocks[blocks.length - 1];
      const a = blocks[blocks.length - 2];
      if (a.sum / a.n <= b.sum / b.n) break;
      blocks.pop();
      a.sum += b.sum;
      a.n += b.n;
    }
  });
  const out: number[] = [];
  let i = 0;
  for (const b of blocks) {
    const z = b.sum / b.n;
    for (let k = 0; k < b.n; k++) out.push(z + i++);
  }
  return out;
}

function mean(ids: readonly string[] | undefined, at: (id: string) => number | undefined): number | null {
  let sum = 0;
  let n = 0;
  for (const id of ids ?? []) {
    const v = at(id);
    if (v !== undefined) {
      sum += v;
      n += 1;
    }
  }
  return n === 0 ? null : sum / n;
}

interface Plan {
  /** Lanes of each model column. */
  lanes: Map<number, number>;
  /** The slot column of the first lane of each model column. */
  offset: Map<number, number>;
  /** The slot column of each node, in the first layout of a case. */
  vcol: Map<string, number>;
  /** The nodes of each slot column, in model order. */
  byCol: Map<number, GNode[]>;
  cols: number[];
}

/** How many lanes each column gets, from how many nodes it holds, and where each column starts. */
function plan(model: GraphModel): Plan {
  const counts = new Map<number, number>();
  for (const n of model.nodes) counts.set(n.column, (counts.get(n.column) ?? 0) + 1);
  const lanes = new Map<number, number>();
  const offset = new Map<number, number>();
  let at = 0;
  for (const col of [...counts.keys()].sort((a, b) => a - b)) {
    const k = lanesFor(counts.get(col)!);
    lanes.set(col, k);
    offset.set(col, at);
    at += k;
  }
  const seen = new Map<number, number>();
  const vcol = new Map<string, number>();
  const byCol = new Map<number, GNode[]>();
  for (const n of model.nodes) {
    const i = seen.get(n.column) ?? 0;
    seen.set(n.column, i + 1);
    // Neighbours in the list go to different lanes, so the children of one parent spread over all of them.
    const v = offset.get(n.column)! + (i % lanes.get(n.column)!);
    vcol.set(n.id, v);
    const l = byCol.get(v);
    if (l) l.push(n);
    else byCol.set(v, [n]);
  }
  return { lanes, offset, vcol, byCol, cols: [...byCol.keys()].sort((a, b) => a - b) };
}

/** The first layout of a case: three sweeps, each column placed at the middle of its neighbours. */
function freshLayout(model: GraphModel, adj: Adjacency, slots: Map<string, Slot>, pl: Plan): void {
  const { cols, byCol } = pl;
  const y = new Map<string, number>();
  for (const col of cols) byCol.get(col)!.forEach((n, i) => y.set(n.id, i));
  const at = (id: string) => y.get(id);

  const sweep = (col: number, neighbours: Map<string, string[]>) => {
    const items = byCol.get(col)!.map((n, i) => ({ n, i, p: mean(neighbours.get(n.id), at) ?? y.get(n.id)! }));
    items.sort((a, b) => a.p - b.p || a.i - b.i);
    const placed = spread(items.map((x) => x.p));
    items.forEach((it, k) => y.set(it.n.id, placed[k]));
  };
  for (const col of cols.slice(1)) sweep(col, adj.into);
  for (const col of cols.slice(0, -1).reverse()) sweep(col, adj.out);
  for (const col of cols.slice(1)) sweep(col, adj.into);

  let top = Infinity;
  for (const v of y.values()) top = Math.min(top, v);
  for (const n of model.nodes) slots.set(n.id, { col: pl.vcol.get(n.id)!, row: y.get(n.id)! - top });
}

/** Later layouts: the nodes that had a slot keep it, and new nodes take the free slot nearest to what they connect to. */
function incrementalLayout(model: GraphModel, adj: Adjacency, prev: ReadonlyMap<string, Slot>, slots: Map<string, Slot>, pl: Plan): void {
  const used = new Map<number, Rows>();
  const rowsOf = (col: number) => {
    let r = used.get(col);
    if (!r) used.set(col, (r = new Rows()));
    return r;
  };
  const take = (id: string, col: number, row: number) => {
    slots.set(id, { col, row });
    rowsOf(col).add(row);
  };

  // 1. Nodes that had a slot keep it. Two that would touch: the lower one is placed again.
  const keep: { id: string; col: number; row: number }[] = [];
  for (const n of model.nodes) {
    const p = prev.get(n.id);
    if (p) keep.push({ id: n.id, col: p.col, row: p.row });
  }
  keep.sort((a, b) => a.col - b.col || a.row - b.row);
  const lastKept = new Map<number, number>();
  for (const k of keep) {
    const last = lastKept.get(k.col);
    if (last !== undefined && k.row - last < 1 - EPS) continue;
    lastKept.set(k.col, k.row);
    take(k.id, k.col, k.row);
  }

  // 2. A node with no slot may take the slot of a node that it replaces: a new group takes its
  //    first member's slot, and the first member of an opened group takes the group's slot.
  const lastUnder = new Map<string, number>();
  for (const n of model.nodes) {
    if (slots.has(n.id)) continue;
    for (const a of n.anchors) {
      const p = prev.get(a);
      if (p && p.col >= pl.offset.get(n.column)! && p.col < pl.offset.get(n.column)! + pl.lanes.get(n.column)! && rowsOf(p.col).free(p.row)) {
        take(n.id, p.col, p.row);
        const parent = adj.into.get(n.id)?.[0];
        if (parent !== undefined) lastUnder.set(parent, p.row);
        break;
      }
    }
  }

  // 3. The rest, column by column. Several new children of one parent line up in order, one row apart.
  const at = (id: string) => slots.get(id)?.row;
  for (const mc of [...pl.lanes.keys()].sort((a, b) => a - b)) {
    const first = pl.offset.get(mc)!;
    const k = pl.lanes.get(mc)!;
    for (const n of model.nodes) {
      if (n.column !== mc || slots.has(n.id)) continue;
      const parents = adj.into.get(n.id);
      const parent = parents?.[0];
      let pref = mean(parents, at) ?? mean(adj.out.get(n.id), at);
      if (parent !== undefined && lastUnder.has(parent)) pref = lastUnder.get(parent)! + 1;
      // The lane that has a free row nearest to what the node connects to.
      let best = { col: first, row: 0, d: Infinity };
      for (let lane = 0; lane < k; lane++) {
        const rows = rowsOf(first + lane);
        const row = rows.nearestFree(pref ?? rows.max() + 1);
        const d = pref === null ? row : Math.abs(row - pref);
        if (d < best.d - EPS) best = { col: first + lane, row, d };
      }
      take(n.id, best.col, best.row);
      if (parent !== undefined) lastUnder.set(parent, best.row);
    }
  }
}

export function layoutSlots(model: GraphModel, prev: ReadonlyMap<string, Slot>): Map<string, Slot> {
  const slots = new Map<string, Slot>();
  const adj = adjacency(model);
  const pl = plan(model);
  let hadSlot = false;
  let fits = true;
  for (const n of model.nodes) {
    const p = prev.get(n.id);
    if (!p) continue;
    hadSlot = true;
    // A slot outside the lanes of its column: the lanes changed, so the columns moved.
    if (p.col < pl.offset.get(n.column)! || p.col >= pl.offset.get(n.column)! + pl.lanes.get(n.column)!) fits = false;
  }
  const anchored = model.nodes.some((n) => n.anchors.some((a) => prev.has(a)));
  if ((hadSlot || anchored) && fits) incrementalLayout(model, adj, prev, slots, pl);
  else freshLayout(model, adj, slots, pl);
  // Return the slots in node order, so the result does not depend on how it was made.
  return new Map(model.nodes.map((n) => [n.id, slots.get(n.id)!]));
}

const COLUMN_TITLE: Record<number, string> = { 0: "Endpoints", 1: "Collections", 2: "Evidence", 3: "Findings" };

const COLUMN_ICON: Record<number, IconName> = { 0: "endpoint", 1: "collection", 2: "evidence", 3: "finding" };

export interface ColumnHeader {
  col: number;
  title: string;
  /** The icon of the kind that the column holds. */
  icon: IconName;
  /** The items in the column. A group counts for every item that it holds. In the Activity view: the items drawn one by one. */
  count: number;
  /** The Activity view: how many items of the kind there are in the scope of the focus. The header reads "18 of 250". */
  total?: number;
  /** The left edge of the column, in world units. */
  x: number;
  /** How many lanes (slot columns) the column spans: the header is as wide as all of them. */
  lanes: number;
}

/** The headers pinned above the columns, each over its column, from its first lane to its last. A column that holds nothing but the case has none. */
export function columnHeaders(model: GraphModel, slots?: ReadonlyMap<string, Slot>): ColumnHeader[] {
  const counts = new Map<number, number>();
  const left = new Map<number, number>();
  const right = new Map<number, number>();
  for (const n of model.nodes) {
    if (n.kind === "case") continue;
    counts.set(n.column, (counts.get(n.column) ?? 0) + (n.kind === "group" ? (n.count ?? 1) : 1));
    const s = slots?.get(n.id);
    if (s) {
      left.set(n.column, Math.min(left.get(n.column) ?? Infinity, s.col));
      right.set(n.column, Math.max(right.get(n.column) ?? -Infinity, s.col));
    }
  }
  return [...counts.entries()]
    .sort(([a], [b]) => a - b)
    .map(([col, count]) => {
      const info = model.columns?.find((c) => c.col === col);
      const t = info?.kind ? model.activity?.totals[info.kind] : undefined;
      return { col, total: t?.total, title: info?.title ?? COLUMN_TITLE[col] ?? `Column ${col + 1}`, icon: info?.icon ?? COLUMN_ICON[col] ?? "list", count: t ? t.shown : count, x: (left.get(col) ?? col) * COL_W, lanes: (right.get(col) ?? col) - (left.get(col) ?? col) + 1 };
    });
}
