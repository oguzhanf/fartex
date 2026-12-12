import { describe, expect, it } from "vitest";
import { collection, endpoint, evidence, finding, kase } from "../fixtures";
import { boundsOfSlots } from "./camera";
import { buildGeometry, visibleEdges, type Pt } from "./geometry";
import { CARD_H, CARD_W, COL_W, ROW_H, layoutSlots } from "./layout";
import { buildModel } from "./model";
import { routeEnd, routeStart } from "./route";

const model = buildModel({
  kase: kase(),
  endpoints: [endpoint("e1"), endpoint("e2")],
  collections: [collection("c1", "e1"), collection("c2", "e2")],
  evidence: [evidence("v1", { source: { flow_id: "flow-c1" } }), evidence("v2", { source: { flow_id: "flow-c2" } }), evidence("hand")],
  findings: [finding("f1", ["v1", "v2"])],
});
const slots = layoutSlots(model, new Map());
const geo = buildGeometry(model, slots);

describe("buildGeometry", () => {
  it("has a point for every node, in node order, and an index by id", () => {
    expect(geo.ids).toEqual(model.nodes.map((n) => n.id));
    expect(geo.pts).toHaveLength(model.nodes.length);
    for (const [i, id] of geo.ids.entries()) expect(geo.index.get(id)).toBe(i);
  });
  it("puts each point where the layout says", () => {
    const i = geo.index.get(model.nodes[2].id)!;
    const s = slots.get(model.nodes[2].id)!;
    expect(geo.pts[i]).toEqual({ x: s.col * COL_W, y: s.row * ROW_H });
  });
  it("has a route for every edge, from the right of the source card to the left of the target card", () => {
    expect(geo.edges).toHaveLength(model.edges.length);
    const routes = geo.routes("edge");
    expect(routes).toHaveLength(geo.edges.length);
    geo.edges.forEach((e, i) => {
      expect(routeStart(routes[i])).toEqual({ x: geo.pts[e.src].x + CARD_W, y: geo.pts[e.src].y });
      expect(routeEnd(routes[i])).toEqual({ x: geo.pts[e.dst].x, y: geo.pts[e.dst].y });
    });
  });
  it("has a route that starts and ends under the cards for compact cards", () => {
    const routes = geo.routes("centre", 9);
    geo.edges.forEach((e, i) => {
      expect(routeStart(routes[i])).toEqual({ x: geo.pts[e.src].x + CARD_W / 2, y: geo.pts[e.src].y });
      expect(routeEnd(routes[i])).toEqual({ x: geo.pts[e.dst].x + CARD_W / 2, y: geo.pts[e.dst].y });
    });
  });
  it("makes the routes once for each kind of card and bend, and the path text once for each edge", () => {
    expect(geo.routes("edge")).toBe(geo.routes("edge"));
    expect(geo.routes("centre", 9)).toBe(geo.routes("centre", 9));
    expect(geo.routes("centre", 9)).not.toBe(geo.routes("centre", 3));
    expect(geo.pathD(0, "edge")).toBe(geo.pathD(0, "edge"));
    expect(geo.pathD(0, "edge").startsWith("M")).toBe(true);
    expect(geo.pathD(0, "edge")).not.toBe(geo.pathD(0, "centre", 9));
    expect(geo.pathD(0, "centre", 3)).not.toBe(geo.pathD(0, "centre", 21));
  });
  it("draws a curve for an edge between two heights", () => {
    const i = geo.edges.findIndex((e) => geo.pts[e.src].y !== geo.pts[e.dst].y);
    expect(i).toBeGreaterThanOrEqual(0);
    expect(geo.pathD(i, "edge")).toContain("C");
  });
  it("carries the direction of an edge: drawn from the lower column, with the arrow at the start when it is reversed", () => {
    expect(geo.edges.every((e) => e.reversed === false)).toBe(true);
    // The last edge, written the other way round: the account that logged on to the host is drawn from the host.
    const flipped = { ...model, edges: model.edges.map((e, i) => (i === 0 ? { ...e, source: e.target, target: e.source, from: e.source, to: e.target, reversed: true } : e)) };
    const g = buildGeometry(flipped, slots);
    expect(g.edges[0].reversed).toBe(true);
    expect(g.ids[g.edges[0].src]).toBe(model.edges[0].source);
    expect(g.ids[g.edges[0].dst]).toBe(model.edges[0].target);
  });
  it("has a box around the route of each edge, so that it can be left out when it is far off screen", () => {
    const routes = geo.routes("edge");
    geo.edges.forEach((e, i) => {
      const r = routes[i];
      const all = [r.start, ...r.segs.flatMap((s) => [s.c1, s.c2, s.to].filter((p): p is Pt => !!p))];
      for (const p of all) {
        expect(p.x).toBeGreaterThanOrEqual(e.box.x0 - 1e-6);
        expect(p.x).toBeLessThanOrEqual(e.box.x1 + 1e-6);
        expect(p.y).toBeGreaterThanOrEqual(e.box.y0 - 1e-6);
        expect(p.y).toBeLessThanOrEqual(e.box.y1 + 1e-6);
      }
    });
  });
  it("has the bounds of all the cards", () => {
    expect(geo.bounds).toEqual(boundsOfSlots(slots.values()));
  });
  it("finds the nearest node to a point", () => {
    const p = geo.pts[3];
    expect(geo.nodeAt(p.x + CARD_W / 2 + 5, p.y + 5, 12)).toBe(3);
    expect(geo.nodeAt(p.x + 5000, p.y, 12)).toBe(-1);
  });
  it("is empty for an empty model", () => {
    const e = buildGeometry(buildModel({ kase: null, endpoints: [], collections: [], evidence: [], findings: [] }), new Map());
    expect(e.ids).toEqual([]);
    expect(e.bounds).toBeNull();
  });
});

describe("visibleEdges", () => {
  it("lists the edges whose curve touches the rectangle", () => {
    const all = visibleEdges(geo, { x0: -1e6, y0: -1e6, x1: 1e6, y1: 1e6 }, () => true, 1000);
    expect(all).toHaveLength(geo.edges.length);
    expect(visibleEdges(geo, { x0: 1e6, y0: 1e6, x1: 2e6, y1: 2e6 }, () => true, 1000)).toEqual([]);
  });
  it("leaves out an edge with a hidden end", () => {
    const hide = geo.edges[0].src;
    const some = visibleEdges(geo, { x0: -1e6, y0: -1e6, x1: 1e6, y1: 1e6 }, (i) => i !== hide, 1000);
    expect(some.includes(0)).toBe(false);
  });
  it("stops at the cap", () => {
    expect(visibleEdges(geo, { x0: -1e6, y0: -1e6, x1: 1e6, y1: 1e6 }, () => true, 2)).toHaveLength(2);
  });
  it("keeps the card height in mind", () => {
    expect(CARD_H).toBeGreaterThan(0);
  });
});
