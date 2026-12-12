/**
 * The layout of the Activity view. Columns run left to right: hosts, accounts, processes, files, addresses, findings.
 * Inside a column the cards are in the order of their parent's position, then first seen; the findings are by severity, then time.
 * A column is one lane unless it holds more than `ACTIVITY_LANE_AT` cards; then it is split into lanes side by side, each about
 * `ACTIVITY_LANE_ROWS` tall, so that a big column grows to the right and the whole stays about as tall as the canvas.
 *
 * The first layout orders each column, then pulls each card toward the middle of what it connects to (three sweeps), never
 * changing the order and never closer than one row. A later layout keeps every card that was there: a column that did not change
 * stays as it was; in a column that did, the new cards are put in place (after the card before them) and the cards below move down.
 * Nothing in another column moves.
 */
import { rankOf } from "./activityView";
import { spread, type Slot } from "./layout";
import type { GNode, GraphModel } from "./model";

/** A column with more cards than this is split into lanes. */
export const ACTIVITY_LANE_AT = 20;
/** A lane is about this many cards tall. */
export const ACTIVITY_LANE_ROWS = 20;
const MAX_LANES = 32;
/** A layout is kept when this many cards or fewer went away. */
const MAX_HOLES = 4;

export function activityLanes(count: number, rows = ACTIVITY_LANE_ROWS): number {
  if (count <= ACTIVITY_LANE_AT) return 1;
  return Math.min(MAX_LANES, Math.ceil(count / rows));
}

/**
 * How tall a lane is for a graph of `total` cards. The usual graph uses the least; a large one has taller lanes, so that it is
 * about twice as wide as it is tall, like the canvas, and does not become a thin strip.
 */
export function laneRowsFor(total: number): number {
  return Math.min(200, Math.max(ACTIVITY_LANE_ROWS, Math.round(Math.sqrt(2.1 * total))));
}

const text = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

/** The kinds that a card hangs from, nearest first. */
const PARENT_KINDS: Record<string, readonly string[]> = {
  account: ["host"],
  process: ["host"],
  file: ["process", "host"],
  address: ["process", "host"],
};

/** For each card, the cards that it connects to in a lower column. */
function lowerNeighbours(model: GraphModel): Map<string, string[]> {
  const lower = new Map<string, string[]>();
  for (const e of model.edges) {
    const a = model.byId.get(e.from);
    const b = model.byId.get(e.to);
    if (!a || !b || a.column === b.column) continue;
    const [lo, hi] = a.column < b.column ? [a, b] : [b, a];
    const l = lower.get(hi.id);
    if (l) l.push(lo.id);
    else lower.set(hi.id, [lo.id]);
  }
  return lower;
}

/** The cards of the model by column, in no order yet. */
function columnsOf(model: GraphModel): Map<number, GNode[]> {
  const cols = new Map<number, GNode[]>();
  for (const n of model.nodes) {
    const l = cols.get(n.column);
    if (l) l.push(n);
    else cols.set(n.column, [n]);
  }
  return cols;
}

/** Sort one column: by the row of the parent, then first seen; the findings by severity, then time. A group goes after the cards of its parent. */
function sortColumn(model: GraphModel, list: GNode[], rowOf: (id: string) => number | undefined, lower: Map<string, string[]>): void {
  const kind = (n: GNode) => (n.kind === "group" ? n.groupKind : n.kind);
  const parentRow = (n: GNode): number => {
    const kinds = PARENT_KINDS[kind(n) ?? ""];
    if (!kinds) return Infinity;
    const nb = (n.parentId && model.byId.has(n.parentId) ? [n.parentId] : []).concat(lower.get(n.id) ?? []);
    const rowsOf = (pick: (id: string) => boolean): number | null => {
      let sum = 0;
      let k = 0;
      for (const id of nb) {
        if (!pick(id)) continue;
        const r = rowOf(id);
        if (r !== undefined) {
          sum += r;
          k += 1;
        }
      }
      return k === 0 ? null : sum / k;
    };
    for (const want of kinds) {
      const r = rowsOf((id) => model.byId.get(id)?.kind === want);
      if (r !== null) return r;
    }
    return rowsOf(() => true) ?? Infinity;
  };
  const pr = new Map(list.map((n) => [n.id, parentRow(n)]));
  const from = (n: GNode) => n.seen?.from ?? Infinity;
  const grp = (n: GNode) => (n.kind === "group" ? 1 : 0);
  if (list.every((n) => n.kind === "finding" || n.groupKind === "finding")) {
    list.sort((a, b) => grp(a) - grp(b) || rankOf(b.severity) - rankOf(a.severity) || from(a) - from(b) || text(a.id, b.id));
  } else {
    list.sort((a, b) => pr.get(a.id)! - pr.get(b.id)! || grp(a) - grp(b) || from(a) - from(b) || text(a.label, b.label) || text(a.id, b.id));
  }
}

function neighbours(model: GraphModel): Map<string, string[]> {
  const m = new Map<string, string[]>();
  const add = (a: string, b: string) => {
    const l = m.get(a);
    if (l) l.push(b);
    else m.set(a, [b]);
  };
  for (const e of model.edges) {
    add(e.source, e.target);
    add(e.target, e.source);
  }
  return m;
}

const mean = (ids: readonly string[] | undefined, at: (id: string) => number | undefined): number | null => {
  let s = 0;
  let k = 0;
  for (const id of ids ?? []) {
    const v = at(id);
    if (v !== undefined) {
      s += v;
      k += 1;
    }
  }
  return k === 0 ? null : s / k;
};

export function layoutActivity(model: GraphModel, prev: ReadonlyMap<string, Slot>): Map<string, Slot> {
  const out = new Map<string, Slot>();
  if (model.nodes.length === 0) return out;
  const keys = [...new Set(model.nodes.map((n) => n.column))].sort((a, b) => a - b);
  const cols = columnsOf(model);
  const lower = lowerNeighbours(model);

  // Where the previous layout put each column: its first lane and its last. Used when the model only changed a little.
  const prevCols = new Map<number, { first: number; last: number }>();
  for (const n of model.nodes) {
    const p = prev.get(n.id);
    if (!p) continue;
    const c = prevCols.get(n.column);
    if (c) {
      c.first = Math.min(c.first, p.col);
      c.last = Math.max(c.last, p.col);
    } else prevCols.set(n.column, { first: p.col, last: p.col });
  }
  // The previous plan holds when every column of the model was there, and the columns do not overlap.
  // Cards that went away leave holes: a few are kept; when a group is closed, 25 go, and the column is laid out again.
  let missing = 0;
  for (const id of prev.keys()) if (!model.byId.has(id)) missing += 1;
  let usable = prev.size > 0 && missing <= MAX_HOLES;
  let end = -1;
  for (const c of keys) {
    const r = prevCols.get(c);
    if (!usable || !r || r.first <= end) {
      usable = false;
      break;
    }
    end = r.last;
  }

  if (usable) {
    const rowOf = (id: string) => out.get(id)?.row;
    for (const c of keys) {
      const list = cols.get(c)!;
      const range = prevCols.get(c)!;
      sortColumn(model, list, rowOf, lower);
      // The cards that were here keep their slot. A card that is new goes right after the card before it, and what is below moves down.
      const lanes = new Map<number, { id: string; row: number }[]>();
      const inLane = (l: number) => lanes.get(l) ?? lanes.set(l, []).get(l)!;
      for (const n of list) {
        const p = prev.get(n.id);
        if (p && p.col >= range.first && p.col <= range.last) inLane(p.col).push({ id: n.id, row: p.row });
      }
      for (const l of lanes.values()) l.sort((a, b) => a.row - b.row);
      const where = (id: string): { lane: number; row: number } | null => {
        for (const [l, rows] of lanes) {
          const r = rows.find((x) => x.id === id);
          if (r) return { lane: l, row: r.row };
        }
        return null;
      };
      let before = null as { lane: number; row: number } | null;
      for (const n of list) {
        const p = prev.get(n.id);
        if (p && p.col >= range.first && p.col <= range.last) {
          before = { lane: p.col, row: p.row };
          continue;
        }
        // A card that came out of a group goes where the group is, above it: the group stays below the cards that it gave. When the
        // group is gone, it goes after the last card that came from it. Any other new card goes after the card before it in the order.
        let spot: { lane: number; row: number } | null = null;
        if (n.groupId) {
          const home = where(n.groupId);
          if (home) spot = { lane: home.lane, row: home.row };
          else {
            for (const x of list) {
              if (x.groupId !== n.groupId || x === n) continue;
              const w = where(x.id);
              if (w && (!spot || w.lane > spot.lane || (w.lane === spot.lane && w.row >= spot.row))) spot = { lane: w.lane, row: w.row + 1 };
            }
          }
        }
        const lane: number = spot ? spot.lane : before ? before.lane : range.first;
        const rows = inLane(lane);
        const at: number = spot ? spot.row : before ? before.row + 1 : rows.length > 0 ? rows[0].row : 0;
        for (const r of rows) if (r.row >= at) r.row += 1;
        rows.push({ id: n.id, row: at });
        rows.sort((a, b) => a.row - b.row);
        before = { lane, row: at };
      }
      for (const [l, rows] of lanes) for (const r of rows) out.set(r.id, { col: l, row: r.row });
    }
    return new Map(model.nodes.map((n) => [n.id, out.get(n.id)!]));
  }

  // A first layout: order each column, split it into lanes, then pull the cards toward the middle of what they connect to.
  const provisional = new Map<string, number>();
    for (const c of keys) {
    const list = cols.get(c)!;
    sortColumn(model, list, (id) => provisional.get(id), lower);
    list.forEach((n, i) => provisional.set(n.id, i));
  }
  const adj = neighbours(model);
  const laneRows = laneRowsFor(model.nodes.length);
  const rows = new Map<string, number>();
  const lane = new Map<string, number>();
  const lanesOf = new Map<number, number>();
  const offset = new Map<number, number>();
  let at = 0;
  for (const c of keys) {
    const list = cols.get(c)!;
    const k = activityLanes(list.length, laneRows);
    lanesOf.set(c, k);
    offset.set(c, at);
    const per = Math.ceil(list.length / k);
    list.forEach((n, i) => {
      lane.set(n.id, at + Math.floor(i / per));
      rows.set(n.id, i % per);
    });
    at += k;
  }
  const sweep = (c: number) => {
    const list = cols.get(c)!;
    const k = lanesOf.get(c)!;
    // A column of several lanes stays in its order from the top: pulling its cards toward their neighbours would stagger the lanes.
    if (k > 1) return;
    for (let l = 0; l < k; l++) {
      const mine = list.filter((n) => lane.get(n.id) === offset.get(c)! + l);
      const want = mine.map((n) => mean(adj.get(n.id), (id) => rows.get(id)) ?? rows.get(n.id)!);
      const placedRows = spread(want);
      mine.forEach((n, i) => rows.set(n.id, placedRows[i]));
    }
  };
  for (const c of keys) sweep(c);
  for (const c of [...keys].reverse()) sweep(c);
  for (const c of keys) sweep(c);
  let top = Infinity;
  for (const v of rows.values()) top = Math.min(top, v);
  for (const n of model.nodes) out.set(n.id, { col: lane.get(n.id)!, row: rows.get(n.id)! - top });
  return new Map(model.nodes.map((n) => [n.id, out.get(n.id)!]));
}
