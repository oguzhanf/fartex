import { expect, it } from "vitest";
import { crossesCard } from "./bundles";
import { routeRelationship, touchesRoute } from "./gutter";
import type { LabelBox } from "./labels";
import { admitPairs } from "./liveGraph";

const card = (x: number, y: number, w = 226, h = 46) =>
  ({ x0: x, x1: x + w, y0: y - h / 2, y1: y + h / 2 });
const size = { w: 1224, h: 465 };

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
