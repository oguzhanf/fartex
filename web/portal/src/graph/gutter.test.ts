import { expect, it } from "vitest";
import { crossesCard } from "./bundles";
import { nearestRoute, routeRelationship, touchesRoute } from "./gutter";
import type { LabelBox } from "./labels";
import { admitPairs, routePairs } from "./liveGraph";

const card = (x: number, y: number, w = 226, h = 46) =>
  ({ x0: x, x1: x + w, y0: y - h / 2, y1: y + h / 2 });
const size = { w: 1224, h: 465 };

it("hits the closest lane even inside the first lane's pointer tolerance", () => {
  const hits = [10, 12].map(x => ({ id: String(x), path: [{ x, y: 20 }, { x, y: 90 }] }));
  expect(nearestRoute(hits, { x: 11.9, y: 50 })).toBe("12");
  expect(nearestRoute(hits, { x: 12, y: 99 })).toBeNull();
});

it("leaves visible space between a straight connection and the adjacent file branch", () => {
  const source = card(32, 80, 100, 26);
  const file = card(236, 99, 100, 26), address = card(440, 80, 100, 26);
  const pairs = routePairs([
    { id: "a", source, target: address, label: "connected to", w: 76, priority: 0 },
    { id: "b", source, target: file, label: "wrote", w: 32, priority: 0 },
  ], size, [source, file, address], true);
  expect(pairs).toHaveLength(2);
  expect(Math.abs(pairs[0].path[0].y - pairs[1].path[0].y)).toBeGreaterThanOrEqual(5);
});

it("alternates consecutive doglegs instead of forming a continuous vertical rail", () => {
  const sources = [60, 98, 136].map(y => card(235, y, 100, 26));
  const targets = [98, 136, 174].map(y => card(32, y, 100, 26));
  const edges = sources.map((source, i) => ({
    id: String(i), source, target: targets[i], label: "logged on to", w: 74, priority: 0,
  }));
  const pairs = routePairs(edges, size, [...sources, ...targets], true);
  expect(pairs).toHaveLength(3);
  for (let i = 1; i < pairs.length; i++) {
    expect(Math.abs(pairs[i].path[1].x - pairs[i - 1].path[1].x)).toBeGreaterThanOrEqual(4);
  }
});

function check(source: LabelBox, target: LabelBox, boxes: LabelBox[], w: number) {
  const route = routeRelationship(source, target, boxes, w, size);
  expect(route).toBeDefined();
  const { path, x, y } = route!;
  const forward = source.x0 < target.x0;
  expect(path[0]).toEqual({ x: forward ? source.x1 : source.x0, y: (source.y0 + source.y1) / 2 });
  expect(path.at(-1)).toEqual({ x: forward ? target.x0 : target.x1, y: (target.y0 + target.y1) / 2 });
  expect(path[1].y).toBe(path[0].y);
  expect(path.at(-2)!.y).toBe(y);
  expect(path.at(-1)!.y).toBe(y);
  expect(Math.abs(path.at(-1)!.x - x)).toBeGreaterThanOrEqual(w / 2 + 10);
  expect(Math.abs(path.at(-2)!.x - x)).toBeGreaterThanOrEqual(w / 2 + 3);
  for (let i = 1; i < path.length; i++) {
    const a = path[i - 1], b = path[i];
    expect(a.x === b.x || a.y === b.y).toBe(true);
    for (const box of boxes) {
      if (box !== source && box !== target) expect(crossesCard(a, b, box)).toBe(false);
    }
  }
  return route!;
}

it("fans from a shared port to all nine finding rows, pairing each caption with just its own final segment", () => {
  const source = card(590, 60, 168, 26);
  const findings = Array.from({ length: 9 }, (_, i) => card(850, 60 + i * 46, 168, 26));
  const boxes = [source, ...findings];
  const routes = findings.map(target => ({ ...check(source, target, boxes, 55), w: 55, label: "supports", priority: 0 }));
  const pairs = admitPairs(routes, size, boxes, true);
  expect(pairs).toHaveLength(9);
  for (const { index, box } of pairs) {
    expect((box.y0 + box.y1) / 2).toBe(routes[index].y);
    expect(box.x1).toBeLessThan(findings[index].x0);
  }
  const last = routes.at(-1)!.path;
  expect(touchesRoute(last, { x: last[1].x, y: 220 })).toBe(true);
  expect(touchesRoute(last, { x: 804, y: 220 })).toBe(false);
});

it("routes expanded case records past evidence, even to a finding in the evidence row", () => {
  const source = card(20, 70);
  const evidence = card(630, 70);
  const findings = Array.from({ length: 7 }, (_, i) => card(945, 70 + i * 56));
  for (const target of findings) check(source, target, [source, evidence, ...findings], 48);
});

it("routes both directions across a crowded Activity column without changing the assertion direction", () => {
  const rows = [72, 110, 148];
  const cards = [32, 235, 438].flatMap(x => rows.map(y => card(x, y, 100, 26)));
  check(cards[1], cards[7], cards, 80);
  check(cards[7], cards[1], cards, 73);
  check(cards[4], cards[0], cards, 74);
});

it("does not admit a route through another caption, even with labels off", () => {
  const direct = { x: 200, y: 120, label: "holds", w: 36, priority: 1,
    path: [{ x: 40, y: 120 }, { x: 240, y: 120 }] };
  const crossing = { x: 310, y: 185, label: "supports", w: 55, priority: 0,
    path: [{ x: 50, y: 80 }, { x: 195, y: 80 }, { x: 195, y: 185 }, { x: 370, y: 185 }] };
  for (const on of [true, false]) {
    expect(admitPairs([crossing, direct], size, [], on).map(p => p.index)).toEqual([1]);
  }
});

it("suppresses obstructed or too short branches and branches whose arrow is outside the canvas", () => {
  const a = card(30, 80), b = card(340, 150);
  expect(routeRelationship(a, b, [a, b], 100, size)).toBeUndefined();
  expect(routeRelationship(a, b, [a, b, card(275, 200, 12, 600)], 46, size)).toBeUndefined();
  expect(routeRelationship(a, card(340, 500), [a], 46, size)).toBeUndefined();
});

it("separates fan segments in both directions and keeps the same-row branch straight", () => {
  for (const reverse of [false, true]) {
    const source = card(reverse ? 850 : 590, 60, 168, 26);
    const targets = Array.from({ length: 9 }, (_, i) => card(reverse ? 590 : 850, 60 + 46 * i, 168, 26));
    const edges = targets.map((target, i) => ({ id: String(i), source, target, label: "supports", w: 55, priority: 0 }));
    const boxes = [source, ...targets];
    const pairs = routePairs(edges, size, boxes, true);
    expect(pairs).toHaveLength(9);
    expect(routePairs(edges.reverse(), size, boxes, true)).toEqual(pairs);
    expect(pairs.find(p => p.id === "0")?.path).toHaveLength(2);
    expect(new Set(pairs.map(p => p.path[0].y)).size).toBe(9);
    expect(new Set(pairs.filter(p => p.path.length > 2).map(p => p.path[1].x)).size).toBe(8);
    for (const { path, id } of pairs) {
      expect(path.at(-1)?.y).toBe(60 + 46 * Number(id));
      expect(path[0].y).toBeGreaterThan(source.y0);
      expect(path[0].y).toBeLessThan(source.y1);
    }
  }
});

it("allocates separate crossings around blocked rows and never paints an uncaptionable route", () => {
  const source = card(20, 70), evidence = card(630, 70);
  const targets = Array.from({ length: 5 }, (_, i) => card(945, 70 + i * 56));
  const boxes = [source, evidence, ...targets];
  const edges = targets.map((target, i) => ({ id: String(i), source, target, label: "records", w: 48, priority: 0 }));
  for (const on of [true, false]) {
    const pairs = routePairs([...edges, { ...edges[0], id: "blank", label: " ", priority: 2 }], size, boxes, on);
    expect(pairs).toHaveLength(5);
    const segments = pairs.flatMap(({ path }) => path.slice(1).map((b, i) => [path[i], b]));
    for (const [i, [a, b]] of segments.entries()) {
      const axis = a.x === b.x ? "x" : "y", span = axis === "x" ? "y" : "x";
      for (const [c, d] of segments.slice(i + 1)) {
        if (a[axis] !== c[axis] || c[axis] !== d[axis]) continue;
        expect(Math.min(Math.max(a[span], b[span]), Math.max(c[span], d[span])))
          .toBeLessThanOrEqual(Math.max(Math.min(a[span], b[span]), Math.min(c[span], d[span])));
      }
    }
    for (const pair of pairs) {
      expect(pair.id).not.toBe("blank");
      expect(pair.caption).toBe(on ? "records" : null);
    }
  }
});
