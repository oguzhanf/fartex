import { describe, expect, it } from "vitest";
import { DEMO_LARGE_ENDPOINTS, DEMO_SMALL_ENDPOINTS, demoCases, demoFleet } from "../fixtures";
import { CARD_H, CARD_W, COL_W, GUTTER, ROW_H, layoutSlots, slotToXY, type Slot } from "./layout";
import { buildModel, groupId, nodeId, type GraphModel, type ModelOptions } from "./model";
import {
  COMPACT_LEVELS,
  compactLevel,
  gutterX,
  labelAt,
  LABEL_GAP,
  placeLabels,
  routeEnd,
  routeEdges,
  routePath,
  routeStart,
  sampleRoute,
  type Attach,
  type Pt,
  type Route,
  type RouteNode,
} from "./route";

interface Rect {
  x0: number;
  y0: number;
  x1: number;
  y1: number;
}

/** Whether the segment p-q touches the open rectangle (a touch on the border does not count). */
function hits(p: Pt, q: Pt, r: Rect): boolean {
  const eps = 1e-6;
  const lo = { x: Math.min(p.x, q.x), y: Math.min(p.y, q.y) };
  const hi = { x: Math.max(p.x, q.x), y: Math.max(p.y, q.y) };
  if (hi.x <= r.x0 + eps || lo.x >= r.x1 - eps || hi.y <= r.y0 + eps || lo.y >= r.y1 - eps) return false;
  // The box test above is exact for a horizontal or a vertical segment and a safe overestimate for the rest, so check the diagonal.
  if (Math.abs(p.x - q.x) < eps || Math.abs(p.y - q.y) < eps) return true;
  const dx = q.x - p.x;
  const dy = q.y - p.y;
  // Liang-Barsky.
  let a = 0;
  let b = 1;
  const clip = (pp: number, qq: number) => {
    if (Math.abs(pp) < 1e-12) return qq >= 0;
    const t = qq / pp;
    if (pp < 0) {
      if (t > b) return false;
      if (t > a) a = t;
    } else {
      if (t < a) return false;
      if (t < b) b = t;
    }
    return true;
  };
  const inside = clip(-dx, p.x - r.x0 - eps) && clip(dx, r.x1 - eps - p.x) && clip(-dy, p.y - r.y0 - eps) && clip(dy, r.y1 - eps - p.y);
  return inside && a < b;
}

interface World {
  names: string[];
  nodes: RouteNode[];
  edges: { src: number; dst: number }[];
}

function world(name: string, opts: ModelOptions = {}, endpoints = [...DEMO_SMALL_ENDPOINTS, ...DEMO_LARGE_ENDPOINTS]): World {
  const d = demoCases()[name];
  const model: GraphModel = buildModel({ kase: d.kase, endpoints, collections: d.collections, evidence: d.evidence, findings: d.findings }, opts);
  const slots: Map<string, Slot> = layoutSlots(model, new Map());
  const nodes = model.nodes.map((n) => {
    const s = slots.get(n.id)!;
    return { col: s.col, x: slotToXY(s).x, y: slotToXY(s).y };
  });
  const index = new Map(model.nodes.map((n, i) => [n.id, i]));
  const edges = model.edges.map((e) => ({ src: index.get(e.from)!, dst: index.get(e.to)! }));
  return { names: model.nodes.map((n) => n.id), nodes, edges };
}

/** The scale where each compact level is widest in world units: its smallest. */
const LEVEL_MIN_SCALE = [0.486, 0.56, 0.64, 0.72];

/** The card of a node, as the biggest one it is ever drawn: a full card, or a compact card at the narrowest scale of a level. */
const footprint = (n: RouteNode, attach: Attach, level: number): Rect => {
  if (attach === "edge") return { x0: n.x, x1: n.x + CARD_W, y0: n.y - CARD_H / 2, y1: n.y + CARD_H / 2 };
  const { width } = COMPACT_LEVELS[level];
  const s = LEVEL_MIN_SCALE[level];
  const cx = n.x + CARD_W / 2;
  const hw = width / 2 / s;
  const hh = 26 / 2 / s;
  return { x0: cx - hw, x1: cx + hw, y0: n.y - hh, y1: n.y + hh };
};

/** Every edge must stay away from every card but its own two. */
function clear(w: World, attach: Attach, level: number): string[] {
  const bend = attach === "edge" ? 0 : COMPACT_LEVELS[level].bend;
  const routes = routeEdges(w.nodes, w.edges, attach, bend);
  expect(routes).toHaveLength(w.edges.length);
  const rects = w.nodes.map((n) => footprint(n, attach, level));
  const bad: string[] = [];
  routes.forEach((route, ei) => {
    const e = w.edges[ei];
    const line = sampleRoute(route, 16);
    for (let i = 1; i < line.length; i++) {
      for (let k = 0; k < rects.length; k++) {
        if (k === e.src || k === e.dst) continue;
        if (hits(line[i - 1], line[i], rects[k])) bad.push(`edge ${ei} (${e.src}>${e.dst}) runs under card ${k}`);
      }
    }
  });
  return bad.slice(0, 5);
}

const ys = (r: Route) => [routeStart(r).y, ...r.segs.map((s) => s.to.y)];

describe("gutterX", () => {
  it("is the middle of the space between two columns", () => {
    expect(gutterX(0)).toBe(CARD_W + GUTTER / 2);
    expect(gutterX(2)).toBe(2 * COL_W + CARD_W + GUTTER / 2);
  });
});

describe("compactLevel", () => {
  it("steps by scale with exactly these thresholds", () => {
    expect(compactLevel(0.486)).toEqual({ level: 0, width: 132, bend: 3 });
    expect(compactLevel(0.559)).toEqual({ level: 0, width: 132, bend: 3 });
    expect(compactLevel(0.56)).toEqual({ level: 1, width: 144, bend: 9 });
    expect(compactLevel(0.639)).toEqual({ level: 1, width: 144, bend: 9 });
    expect(compactLevel(0.64)).toEqual({ level: 2, width: 156, bend: 15 });
    expect(compactLevel(0.719)).toEqual({ level: 2, width: 156, bend: 15 });
    expect(compactLevel(0.72)).toEqual({ level: 3, width: 168, bend: 21 });
    expect(compactLevel(1)).toEqual({ level: 3, width: 168, bend: 21 });
  });
  it("is level 0 below the compact range", () => {
    expect(compactLevel(0.1).level).toBe(0);
  });
  it("leaves the bend of every level inside the free gutter, even where the card is widest in world units", () => {
    for (const lv of COMPACT_LEVELS) {
      const s = LEVEL_MIN_SCALE[lv.level];
      const half = lv.width / 2 / s;
      // The card of one column ends at its middle plus `half`; the card of the next starts at its middle minus `half`.
      const gx = gutterX(0) - CARD_W / 2;
      expect(gx - lv.bend).toBeGreaterThanOrEqual(half - 1e-9);
      expect(COL_W - half - gx).toBeGreaterThanOrEqual(lv.bend - 1e-9);
    }
  });
});

describe("routeEdges: a plain case", () => {
  // Four columns of cards; every other column has a card at every row.
  const nodes: RouteNode[] = [
    { col: 0, x: 0, y: 0 },
    { col: 0, x: 0, y: ROW_H },
    { col: 1, x: COL_W, y: 0 },
    { col: 1, x: COL_W, y: ROW_H },
    { col: 1, x: COL_W, y: 2 * ROW_H },
    { col: 2, x: 2 * COL_W, y: 0 },
    { col: 2, x: 2 * COL_W, y: ROW_H },
    { col: 3, x: 3 * COL_W, y: ROW_H },
  ];
  it("runs from the right of the source card to the left of the target card inside the gutter", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 4 }], "edge");
    expect(routeStart(r)).toEqual({ x: CARD_W, y: 0 });
    expect(routeEnd(r)).toEqual({ x: COL_W, y: 2 * ROW_H });
    for (const p of sampleRoute(r, 16)) {
      expect(p.x).toBeGreaterThanOrEqual(CARD_W - 1e-9);
      expect(p.x).toBeLessThanOrEqual(COL_W + 1e-9);
    }
  });
  it("starts and ends at the card centres when asked, so the card hides the end", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 4 }], "centre", 9);
    expect(routeStart(r)).toEqual({ x: CARD_W / 2, y: 0 });
    expect(routeEnd(r)).toEqual({ x: COL_W + CARD_W / 2, y: 2 * ROW_H });
  });
  it("leaves the source and enters the target horizontally, with every control point inside the gutter", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 4 }], "edge");
    let at = routeStart(r);
    let curves = 0;
    for (const s of r.segs) {
      if (s.c1 && s.c2) {
        curves += 1;
        expect(s.c1.y).toBe(at.y);
        expect(s.c2.y).toBe(s.to.y);
        for (const p of [at, s.c1, s.c2, s.to]) {
          expect(p.x).toBeGreaterThanOrEqual(CARD_W);
          expect(p.x).toBeLessThanOrEqual(COL_W);
        }
      }
      at = s.to;
    }
    expect(curves).toBe(1);
  });
  it("is one straight line when both ends are at the same height", () => {
    const [r] = routeEdges(nodes, [{ src: 1, dst: 3 }], "edge");
    expect(r.segs).toHaveLength(1);
    expect(r.segs[0].c1).toBeUndefined();
    expect(routePath(r)).toBe(`M${CARD_W} ${ROW_H}L${COL_W} ${ROW_H}`);
  });
  it("crosses a column in the space between two cards, not through one", () => {
    // Column 1 has cards at 0, 60 and 120: the edge from (col 0, y 0) to (col 2, y 60) must cross it at 30 or 90 (a gap) or outside.
    const [r] = routeEdges(nodes, [{ src: 0, dst: 6 }], "edge");
    const crossing: Pt[] = [];
    let at = routeStart(r);
    for (const s of r.segs) {
      if (!s.c1 && at.y === s.to.y && Math.min(at.x, s.to.x) < COL_W + CARD_W && Math.max(at.x, s.to.x) > COL_W) crossing.push(s.to);
      at = s.to;
    }
    expect(crossing.length).toBeGreaterThan(0);
    for (const p of crossing) {
      for (const y of [0, ROW_H, 2 * ROW_H]) expect(Math.abs(p.y - y)).toBeGreaterThanOrEqual(CARD_H / 2 + 2);
    }
  });
  it("leaves every curve by a horizontal tangent: a straight run before and after it is at the height of its end", () => {
    for (const attach of ["edge", "centre"] as const) {
      for (const [s, d] of [[0, 4], [0, 7], [1, 5], [1, 7]]) {
        const [r] = routeEdges(nodes, [{ src: s, dst: d }], attach, 9);
        let at = routeStart(r);
        for (const seg of r.segs) {
          if (seg.c1 && seg.c2) {
            expect(seg.c1.y).toBe(at.y);
            expect(seg.c2.y).toBe(seg.to.y);
          } else expect(seg.to.y).toBe(at.y);
          at = seg.to;
        }
      }
    }
  });
  it("is the same for the same input", () => {
    const e = [{ src: 0, dst: 7 }, { src: 1, dst: 4 }, { src: 1, dst: 7 }];
    expect(routeEdges(nodes, e, "edge")).toEqual(routeEdges(nodes, e, "edge"));
  });
  it("turns an edge that goes backwards into the same route as the swapped pair, and never draws it as a straight line through cards", () => {
    const back = routeEdges(nodes, [{ src: 7, dst: 1 }], "edge")[0];
    const fwd = routeEdges(nodes, [{ src: 1, dst: 7 }], "edge")[0];
    expect(back).toEqual(fwd);
  });
});

describe("routeEdges: bundles", () => {
  const nodes: RouteNode[] = [
    { col: 0, x: 0, y: 0 },
    { col: 0, x: 0, y: 3 * ROW_H },
    { col: 1, x: COL_W, y: -ROW_H },
    { col: 1, x: COL_W, y: ROW_H },
    { col: 1, x: COL_W, y: 4 * ROW_H },
  ];
  it("sends the edges that share a source along one straight trunk, then fans them out", () => {
    const r = routeEdges(nodes, [{ src: 0, dst: 2 }, { src: 0, dst: 3 }], "edge");
    expect(r[0].segs[0]).toEqual(r[1].segs[0]);
    expect(r[0].segs[0].c1).toBeUndefined();
    expect(r[0].segs[0].to.y).toBe(0);
    // The trunk is a good part of the gutter, and the fan-out is the rest.
    const trunk = r[0].segs[0].to.x - CARD_W;
    expect(trunk).toBeGreaterThan(GUTTER * 0.3);
    expect(trunk).toBeLessThan(GUTTER * 0.5);
    expect(r[0].segs[1].to).not.toEqual(r[1].segs[1].to);
  });
  it("lets the edges that share a target arrive at one point, horizontally", () => {
    const r = routeEdges(nodes, [{ src: 0, dst: 3 }, { src: 1, dst: 3 }], "edge");
    expect(routeEnd(r[0])).toEqual(routeEnd(r[1]));
    for (const route of r) {
      const last = route.segs[route.segs.length - 1];
      expect(last.c2!.y).toBe(last.to.y);
    }
  });
  it("keeps every control point of a centre route inside the bend, around the middle of the gutter", () => {
    for (const lv of COMPACT_LEVELS) {
      const r = routeEdges(nodes, [{ src: 0, dst: 4 }, { src: 1, dst: 2 }], "centre", lv.bend);
      const mid = gutterX(0);
      for (const route of r) {
        let at = routeStart(route);
        for (const s of route.segs) {
          if (s.c1 && s.c2) for (const p of [at, s.c1, s.c2, s.to]) expect(Math.abs(p.x - mid)).toBeLessThanOrEqual(lv.bend + 1e-9);
          at = s.to;
        }
      }
    }
  });
});

describe("routeEdges: two cards of one column", () => {
  const nodes: RouteNode[] = [
    { col: 0, x: 0, y: 0 },
    { col: 0, x: 0, y: 3 * ROW_H },
    { col: 0, x: 0, y: 6 * ROW_H },
  ];
  it("loops out of the right side of one card, through the gutter on its right, and into the right side of the other", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 2 }], "edge");
    expect(routeStart(r)).toEqual({ x: CARD_W, y: 0 });
    expect(routeEnd(r)).toEqual({ x: CARD_W, y: 6 * ROW_H });
    for (const p of sampleRoute(r, 24)) {
      expect(p.x).toBeGreaterThanOrEqual(CARD_W - 1e-9);
      expect(p.x).toBeLessThanOrEqual(COL_W + 1e-9);
    }
    // It really goes out into the gutter.
    expect(Math.max(...sampleRoute(r, 24).map((p) => p.x))).toBeGreaterThan(CARD_W + 10);
  });
  it("loops for a pair that is drawn upwards as well", () => {
    const [r] = routeEdges(nodes, [{ src: 2, dst: 0 }], "edge");
    expect(routeStart(r)).toEqual({ x: CARD_W, y: 6 * ROW_H });
    expect(routeEnd(r)).toEqual({ x: CARD_W, y: 0 });
  });
  it("loops in the centre mode, inside the bend around the gutter on the right", () => {
    for (const lv of COMPACT_LEVELS) {
      const [r] = routeEdges(nodes, [{ src: 0, dst: 1 }], "centre", lv.bend);
      expect(routeStart(r)).toEqual({ x: CARD_W / 2, y: 0 });
      expect(routeEnd(r)).toEqual({ x: CARD_W / 2, y: 3 * ROW_H });
      const mid = gutterX(0);
      const line = sampleRoute(r, 24);
      for (const p of line) {
        expect(p.x).toBeGreaterThanOrEqual(CARD_W / 2 - 1e-9);
        expect(p.x).toBeLessThanOrEqual(mid + lv.bend + 1e-9);
      }
      // It goes out into the gutter, past the card of the worst case.
      expect(Math.max(...line.map((p) => p.x))).toBeGreaterThan(mid - lv.bend);
    }
  });
  it("does not pass under the card between the two", () => {
    expect(clear({ names: [], nodes, edges: [{ src: 0, dst: 2 }] }, "edge", 0)).toEqual([]);
  });
});

describe("labelAt and the label of a route", () => {
  it("labelAt sits in the gutter, on the line into the target, at the height of the target", () => {
    const p = labelAt({ x: COL_W, y: 3 * ROW_H });
    expect(p).toEqual({ x: COL_W - GUTTER / 2, y: 3 * ROW_H });
  });
  it("is in the last gutter at the height of the right-hand card", () => {
    const nodes: RouteNode[] = [
      { col: 0, x: 0, y: 0 },
      { col: 2, x: 2 * COL_W, y: 2 * ROW_H },
    ];
    const [r] = routeEdges(nodes, [{ src: 0, dst: 1 }], "edge");
    expect(r.label).toEqual({ x: gutterX(1), y: 2 * ROW_H });
  });
  it("sits in the gutter on the right of a column for a loop, between the two cards", () => {
    const nodes: RouteNode[] = [
      { col: 1, x: COL_W, y: 0 },
      { col: 1, x: COL_W, y: 4 * ROW_H },
    ];
    const [r] = routeEdges(nodes, [{ src: 0, dst: 1 }], "edge");
    expect(r.label).toEqual({ x: gutterX(1), y: 2 * ROW_H });
  });
});

describe("routePath and sampleRoute", () => {
  const nodes: RouteNode[] = [
    { col: 0, x: 0, y: 0 },
    { col: 1, x: COL_W, y: 2 * ROW_H },
  ];
  it("writes M, L and C commands, and ends at the end of the route", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 1 }], "edge");
    const d = routePath(r);
    expect(d.startsWith(`M${CARD_W} 0`)).toBe(true);
    expect(d).toContain("C");
    expect(d.endsWith(`${COL_W} ${2 * ROW_H}`)).toBe(true);
  });
  it("samples the ends and points on the way, all inside the box of the control points", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 1 }], "edge");
    const pts = sampleRoute(r, 10);
    expect(pts[0]).toEqual(routeStart(r));
    expect(pts[pts.length - 1]).toEqual(routeEnd(r));
    expect(pts.length).toBeGreaterThan(10);
    for (const p of pts) {
      expect(p.y).toBeGreaterThanOrEqual(-1e-9);
      expect(p.y).toBeLessThanOrEqual(2 * ROW_H + 1e-9);
    }
  });
  it("is smooth: a sampled S curve never turns back in x or y", () => {
    const [r] = routeEdges(nodes, [{ src: 0, dst: 1 }], "edge");
    const pts = sampleRoute(r, 30);
    for (let i = 1; i < pts.length; i++) {
      expect(pts[i].x).toBeGreaterThanOrEqual(pts[i - 1].x - 1e-9);
      expect(pts[i].y).toBeGreaterThanOrEqual(pts[i - 1].y - 1e-9);
    }
  });
});

describe("the demo cases: no edge runs under a card that it does not connect", () => {
  const cases: [string, () => World][] = [
    ["small case (C-0001), groups folded", () => world("case-1")],
    [
      "small case, groups open",
      () => {
        return world("case-1", { expanded: new Set([groupId(nodeId("collection", "co1"))]) });
      },
    ],
    ["large case (C-0003), groups folded", () => world("case-3")],
    [
      "large case, every group open",
      () => {
        const probe = demoCases()["case-3"];
        const m = buildModel({ kase: probe.kase, endpoints: [...DEMO_SMALL_ENDPOINTS, ...DEMO_LARGE_ENDPOINTS], collections: probe.collections, evidence: probe.evidence, findings: probe.findings });
        const open = new Set(m.nodes.filter((n) => n.kind === "group").map((n) => n.id));
        return world("case-3", { expanded: open });
      },
    ],
    ["case on a fleet of 40, only its own endpoints", () => world("case-5", { onlyCaseEndpoints: true }, demoFleet(40))],
    ["case on a fleet of 40, every endpoint", () => world("case-5", {}, demoFleet(40))],
  ];
  for (const [name, make] of cases) {
    it(`${name}, full cards`, () => {
      expect(clear(make(), "edge", 0)).toEqual([]);
    });
    for (const lv of COMPACT_LEVELS) {
      it(`${name}, compact cards, level ${lv.level}`, () => {
        expect(clear(make(), "centre", lv.level)).toEqual([]);
      });
    }
  }
  it("has edges to route in the large case, some of them across several columns", () => {
    const w = world("case-3");
    expect(w.edges.length).toBeGreaterThan(60);
    expect(w.edges.some((e) => w.nodes[e.dst].col - w.nodes[e.src].col > 1)).toBe(true);
  });
  it("makes the hit test itself work: a segment through a card is found", () => {
    expect(hits({ x: -10, y: 0 }, { x: 300, y: 0 }, { x0: 0, y0: -26, x1: 190, y1: 26 })).toBe(true);
    expect(hits({ x: -10, y: 40 }, { x: 300, y: 40 }, { x0: 0, y0: -26, x1: 190, y1: 26 })).toBe(false);
    expect(hits({ x: 0, y: -100 }, { x: 0, y: 100 }, { x0: 0, y0: -26, x1: 190, y1: 26 })).toBe(false);
    expect(hits({ x: -50, y: -50 }, { x: 60, y: 60 }, { x0: 0, y0: -26, x1: 190, y1: 26 })).toBe(true);
  });
});

describe("an Activity-shaped graph: edges that go back and edges inside one column", () => {
  /**
   * Columns left to right: hosts (0), accounts (1), processes (2, in two lanes: slot columns 2 and 3), files (4),
   * addresses (5), findings (6). The edges are written as the model writes them: `from` is in the lower slot column.
   * `logged_on_to` is account to host, so it is drawn from the host; `started` is process to process in one lane.
   */
  function activity(rows: (n: number) => number = (i) => i): World {
    const nodes: RouteNode[] = [];
    const add = (col: number, r: number) => {
      nodes.push({ col, x: col * COL_W, y: rows(r) * ROW_H });
      return nodes.length - 1;
    };
    const h = [add(0, 0), add(0, 1), add(0, 2)];
    const a = [add(1, 0), add(1, 1), add(1, 2), add(1, 3)];
    const p1 = [add(2, 0), add(2, 1), add(2, 2), add(2, 3), add(2, 4)];
    const p2 = [add(3, 0), add(3, 1), add(3, 2)];
    const f = [add(4, 1), add(4, 2)];
    const ad = [add(5, 0), add(5, 2)];
    const fi = [add(6, 0), add(6, 1), add(6, 3)];
    const edges: { src: number; dst: number }[] = [];
    // account logged on to host: drawn from the host.
    edges.push({ src: h[0], dst: a[0] }, { src: h[0], dst: a[1] }, { src: h[1], dst: a[1] }, { src: h[2], dst: a[3] });
    // process ran on host: drawn from the host, across the accounts.
    edges.push({ src: h[0], dst: p1[0] }, { src: h[1], dst: p1[2] }, { src: h[2], dst: p1[4] }, { src: h[0], dst: p2[1] });
    // process ran as account: drawn from the account.
    edges.push({ src: a[0], dst: p1[0] }, { src: a[1], dst: p1[1] }, { src: a[3], dst: p1[4] }, { src: a[2], dst: p2[0] });
    // process started process: inside one lane, and from one lane to the other.
    edges.push({ src: p1[0], dst: p1[2] }, { src: p1[1], dst: p1[3] }, { src: p1[3], dst: p1[2] }, { src: p1[0], dst: p2[2] }, { src: p1[4], dst: p2[0] });
    // process wrote file, connected to address.
    edges.push({ src: p2[0], dst: f[0] }, { src: p2[1], dst: f[1] }, { src: p1[2], dst: f[0] }, { src: p2[2], dst: ad[1] }, { src: p1[1], dst: ad[0] });
    // address connected from host: drawn from the host, across everything.
    edges.push({ src: h[0], dst: ad[0] }, { src: h[2], dst: ad[1] });
    // finding involves entities: drawn from the entity.
    edges.push({ src: p1[2], dst: fi[0] }, { src: f[0], dst: fi[1] }, { src: h[1], dst: fi[2] }, { src: ad[1], dst: fi[1] });
    return { names: [], nodes, edges };
  }
  it("keeps every edge away from the cards it does not connect, in the full and in every compact level", () => {
    const w = activity();
    expect(clear(w, "edge", 0)).toEqual([]);
    for (const lv of COMPACT_LEVELS) expect(clear(w, "centre", lv.level)).toEqual([]);
  });
  it("does the same where the rows are far apart, so that edges have room", () => {
    const w = activity((i) => i * 3);
    expect(clear(w, "edge", 0)).toEqual([]);
    for (const lv of COMPACT_LEVELS) expect(clear(w, "centre", lv.level)).toEqual([]);
  });
  it("does the same where a column is full to the brim and the rows are shared", () => {
    const w = activity((i) => i);
    // Make the files column full too.
    for (const r of [0, 3, 4, 5]) w.nodes.push({ col: 4, x: 4 * COL_W, y: r * ROW_H });
    expect(clear(w, "edge", 0)).toEqual([]);
    for (const lv of COMPACT_LEVELS) expect(clear(w, "centre", lv.level)).toEqual([]);
  });
  it("starts at the right side of the card in the lower column and ends at the left side of the card in the higher one", () => {
    const w = activity();
    const routes = routeEdges(w.nodes, w.edges, "edge");
    routes.forEach((r, i) => {
      const e = w.edges[i];
      const s = w.nodes[e.src];
      const d = w.nodes[e.dst];
      expect(routeStart(r)).toEqual({ x: s.x + CARD_W, y: s.y });
      expect(routeEnd(r)).toEqual(d.col === s.col ? { x: d.x + CARD_W, y: d.y } : { x: d.x, y: d.y });
    });
  });
});

describe("routeEdges: a column that is full to the brim", () => {
  it("goes round the block when no gap in an intermediate column is free", () => {
    // Column 1 holds cards at every row from 0 to 4 and the only edge runs from row 2 to row 2 across it:
    // the gap between rows is free, so it goes between. With the rows 1 apart there is always one.
    const nodes: RouteNode[] = [
      { col: 0, x: 0, y: 2 * ROW_H },
      ...[0, 1, 2, 3, 4].map((r) => ({ col: 1, x: COL_W, y: r * ROW_H })),
      { col: 2, x: 2 * COL_W, y: 2 * ROW_H },
    ];
    const [r] = routeEdges(nodes, [{ src: 0, dst: 6 }], "edge");
    const rects = nodes.slice(1, 6).map((n) => ({ x0: n.x, x1: n.x + CARD_W, y0: n.y - CARD_H / 2, y1: n.y + CARD_H / 2 }));
    const line = sampleRoute(r, 16);
    for (let i = 1; i < line.length; i++) for (const q of rects) expect(hits(line[i - 1], line[i], q)).toBe(false);
    expect(ys(r).length).toBeGreaterThan(1);
  });
});

describe("placeLabels", () => {
  it("puts the names of edges that end at one card at their own cards", () => {
    // Three entities in three columns, one finding in the fourth column: all three names would be at the finding.
    const nodes: RouteNode[] = [
      { col: 0, x: 0, y: 0 },
      { col: 1, x: COL_W, y: 2 * ROW_H },
      { col: 2, x: 2 * COL_W, y: 4 * ROW_H },
      { col: 3, x: 3 * COL_W, y: 2 * ROW_H },
    ];
    const rs = routeEdges(nodes, [{ src: 3, dst: 0 }, { src: 3, dst: 1 }, { src: 3, dst: 2 }], "edge");
    const at = placeLabels(rs);
    expect(at).toHaveLength(3);
    for (let i = 0; i < at.length; i++) for (let j = i + 1; j < at.length; j++) {
      expect(at[i].x !== at[j].x || Math.abs(at[i].y - at[j].y) >= LABEL_GAP).toBe(true);
    }
  });
  it("moves a name down when both ends are taken", () => {
    const nodes: RouteNode[] = [
      { col: 0, x: 0, y: 0 },
      { col: 1, x: COL_W, y: 0 },
    ];
    const r = routeEdges(nodes, [{ src: 0, dst: 1 }], "edge")[0];
    const at = placeLabels([r, r, r]);
    expect(at[0]).toEqual(r.label);
    const ys = at.map((p) => p.y);
    expect(new Set(ys).size).toBe(3);
    for (let i = 1; i < at.length; i++) expect(at[i].y - at[i - 1].y).toBeGreaterThanOrEqual(0);
  });
  it("is empty for no edges", () => {
    expect(placeLabels([])).toEqual([]);
  });
});
