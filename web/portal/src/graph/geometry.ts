/** Positions, routes and a point index for one layout of the graph, built once per layout. */
import { boundsOfSlots, type Rect } from "./camera";
import { CARD_W, GUTTER, ROW_H, slotToXY, type Slot } from "./layout";
import type { Box } from "./lod";
import type { GraphModel } from "./model";
import { routeEdges, routePath, type Attach, type Pt, type Route } from "./route";
import { buildGrid, nearest, type Grid } from "./spatial";

export type { Pt, Route };

export interface EdgeGeo {
  id: string;
  /** The ends in drawing order: `src` is in the lower column. */
  src: number;
  dst: number;
  label: string;
  /** Drawn dashed: the evidence does not prove it as a fact. */
  inferred?: boolean;
  /** The meaning points at `src`, not at `dst`: the arrow goes at the start of the route. */
  reversed: boolean;
  /** A box that holds the route, whichever kind of card it is drawn for. */
  box: Box;
}

export interface GraphGeometry {
  /** Node ids, in model order. */
  ids: string[];
  /** The left edge and the vertical middle of each card. */
  pts: Pt[];
  index: Map<string, number>;
  edges: EdgeGeo[];
  bounds: Rect | null;
  grid: Grid;
  /** The index of the node whose card centre is nearest to a world point, within `r` world units, or -1. */
  nodeAt: (x: number, y: number, r: number) => number;
  /**
   * The route of every edge, in the order of `edges`: for full cards (ends at the sides) or compact ones (ends at the centres,
   * curves confined to `bend` world units around the middle of a gutter: see `compactLevel`). Made on first use, once for each pair.
   */
  routes: (attach: Attach, bend?: number) => Route[];
  /** The SVG path of an edge: smooth curves in the gutters. Made on first use, once for each edge and pair. */
  pathD: (edge: number, attach: Attach, bend?: number) => string;
}

/** Hit cell, in world units: about the size of a card's height. */
const CELL = 64;

export function buildGeometry(model: GraphModel, slots: ReadonlyMap<string, Slot>): GraphGeometry {
  const ids: string[] = [];
  const pts: Pt[] = [];
  const cols: number[] = [];
  const index = new Map<string, number>();
  const used: Slot[] = [];
  for (const n of model.nodes) {
    const s = slots.get(n.id);
    if (!s) continue;
    index.set(n.id, ids.length);
    ids.push(n.id);
    pts.push(slotToXY(s));
    cols.push(s.col);
    used.push(s);
  }
  const edges: EdgeGeo[] = [];
  for (const e of model.edges) {
    const si = index.get(e.from);
    const ti = index.get(e.to);
    if (si === undefined || ti === undefined) continue;
    const a = pts[si];
    const b = pts[ti];
    edges.push({
      id: e.id,
      src: si,
      dst: ti,
      label: e.label,
      inferred: e.inferred,
      reversed: e.reversed,
      // The route curves in the gutters and crosses a column between two cards: not more than a row away from the straight line.
      // A loop between two cards of one column bulges into the gutter on their right.
      box: { x0: Math.min(a.x, b.x), x1: Math.max(a.x, b.x) + CARD_W + GUTTER, y0: Math.min(a.y, b.y) - ROW_H, y1: Math.max(a.y, b.y) + ROW_H },
    });
  }
  // A shape stands at the middle of its card, so a card and its shape are in the same place.
  const grid = buildGrid(pts.map((p) => ({ x: p.x + CARD_W / 2, y: p.y })), CELL);

  // A full card has no bend: its curves use the whole gutter.
  const keyOf = (attach: Attach, bend: number) => (attach === "edge" ? "edge" : `centre:${bend}`);
  const made = new Map<string, Route[]>();
  const routes = (attach: Attach, bend = 0): Route[] => {
    const key = keyOf(attach, bend);
    let r = made.get(key);
    if (!r) {
      r = routeEdges(
        pts.map((p, i) => ({ col: cols[i], x: p.x, y: p.y })),
        edges,
        attach,
        bend,
      );
      made.set(key, r);
    }
    return r;
  };
  const paths = new Map<string, string>();
  const pathD = (i: number, attach: Attach, bend = 0): string => {
    const k = `${keyOf(attach, bend)}:${i}`;
    let d = paths.get(k);
    if (d === undefined) {
      d = routePath(routes(attach, bend)[i]);
      paths.set(k, d);
    }
    return d;
  };
  return { ids, pts, index, edges, bounds: boundsOfSlots(used), grid, nodeAt: (x, y, r) => nearest(grid, x, y, r), routes, pathD };
}

/** The edges whose route may touch `rect` and whose ends are both shown, up to `cap` of them. */
export function visibleEdges(geo: GraphGeometry, rect: Box, shown: (i: number) => boolean, cap: number): number[] {
  const out: number[] = [];
  for (let i = 0; i < geo.edges.length && out.length < cap; i++) {
    const e = geo.edges[i];
    const b = e.box;
    if (b.x1 < rect.x0 || b.x0 > rect.x1 || b.y1 < rect.y0 || b.y0 > rect.y1) continue;
    if (shown(e.src) && shown(e.dst)) out.push(i);
  }
  return out;
}
