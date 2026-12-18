import { expect, it } from "vitest";
import type { P } from "./camera";
import { paintLines } from "./cyRenderer";
import { ARROW, crossesBox, nearestRoute, type Pair } from "./gutter";
import type { LabelBox } from "./labels";
import { routePairs } from "./liveGraph";

const card = (x: number, y: number, width = 101) =>
  ({ x0: x, x1: x + width, y0: y - 13, y1: y + 13 });
const centre = (b: LabelBox) => ({ x: (b.x0 + b.x1) / 2, y: (b.y0 + b.y1) / 2 });
const size = { w: 1224, h: 600 };
const header = { x0: 0, x1: size.w, y0: 0, y1: 34 };

// Count positive-length shared runs and strict interior crossings. A branch
// ending on a trunk is a junction, not an interior crossing.
function geometry(paths: P[][]) {
  const segments = paths.flatMap((path, index) => path.slice(1).map((b, i) => {
    const a = path[i];
    expect(a.x === b.x || a.y === b.y).toBe(true);
    const axis = a.x === b.x ? "y" : "x";
    return { index, axis, lane: axis === "x" ? a.y : a.x,
      lo: Math.min(a[axis], b[axis]), hi: Math.max(a[axis], b[axis]) };
  }));
  let crossings = 0, overlaps = 0;
  for (const [i, a] of segments.entries()) {
    for (const b of segments.slice(i + 1)) {
      if (a.axis === b.axis) {
        if (a.lane === b.lane && Math.max(a.lo, b.lo) < Math.min(a.hi, b.hi)) overlaps++;
      } else if (a.index !== b.index && a.lo < b.lane && b.lane < a.hi && b.lo < a.lane && a.lane < b.hi) {
        crossings++;
      }
    }
  }
  return { overlaps, crossings };
}

// Capture the canvas commands so a full hit path repeated for every leaf
// cannot silently repaint a shared trunk. Keep subpaths separate at moveTo.
function paint(pairs: Pair[]) {
  const strokes: P[][][] = [], arrows: P[][] = [];
  let paths: P[][] = [];
  const ctx = {
    save() {}, restore() {}, setTransform() {}, setLineDash() {}, closePath() {},
    beginPath() { paths = []; },
    moveTo(x: number, y: number) { paths.push([{ x, y }]); },
    lineTo(x: number, y: number) { paths.at(-1)!.push({ x, y }); },
    stroke() { strokes.push(paths); },
    fill() { arrows.push(...paths); },
  };
  paintLines(ctx as unknown as CanvasRenderingContext2D, pairs.map(({ path, trunk, arrowHalfHeight }, i) => ({
    path, trunk, arrowHalfHeight, color: "#333", pattern: ["dotted", "solid", "dashed"][i % 3], width: 2,
  })), 1);
  return { strokes, arrows };
}

function checkRoutes(edges: Parameters<typeof routePairs>[0], cards: LabelBox[], view: "activity" | "trail") {
  const occupied = [header, ...cards];
  const pairs = routePairs(edges, size, occupied, true, view);
  expect(pairs.map(p => p.id).sort()).toEqual(edges.map(e => e.id).sort());
  expect(routePairs([...edges].reverse(), size, occupied, true, view)).toEqual(pairs);
  expect(routePairs(edges, size, occupied, false, view)).toEqual(pairs.map(p => ({ ...p, caption: null })));
  for (const pair of pairs) {
    const { id, path, box } = pair;
    const { source, target, label, w } = edges.find(e => e.id === id)!;
    const right = target.x0 > source.x0;
    expect(pair.caption).toBe(label);
    if (!pair.marker) expect(box.x1 - box.x0).toBeGreaterThanOrEqual(w);
    expect(path[0].x).toBe(right ? source.x1 : source.x0);
    expect(path[0].y).toBeGreaterThan(source.y0);
    expect(path[0].y).toBeLessThan(source.y1);
    const tip = path.at(-1)!;
    expect(tip.x).toBe(right ? target.x0 : target.x1);
    expect(tip.y).toBeGreaterThan(target.y0);
    expect(tip.y).toBeLessThan(target.y1);
    expect(path.at(-2)!.y).toBe(tip.y);
    expect((tip.x - path.at(-2)!.x) * (right ? 1 : -1)).toBeGreaterThanOrEqual(ARROW);
    expect(occupied.some(b => b !== source && b !== target && crossesBox(path, b)), id).toBe(false);
    const overlaps = (b: LabelBox) => box.x0 < b.x1 && b.x0 < box.x1 && box.y0 < b.y1 && b.y0 < box.y1;
    expect(occupied.some(overlaps), id).toBe(false);
    expect(pairs.some(p => p !== pair && (overlaps(p.box) || crossesBox(p.path, box))), id).toBe(false);
    const { x, y } = centre(box);
    expect(crossesBox(path, { x0: x, x1: x, y0: y, y1: y })).toBe(true);
    expect(nearestRoute(pairs, { x, y })).toBe(id);
  }
  return pairs;
}

// graph.browser.mjs projection, with the two supports assertions outside
// Activity. For sessions(), GraphView supplies adjacent edges and at most
// one expanded row of longer relationships.
function activity(rows: number, expanded?: number) {
  const columns = Array.from({ length: 6 }, (_, col) =>
    Array.from({ length: col === 0 ? Math.max(2, rows) : col === 5 && rows > 1 ? rows - 1 : rows },
      (_, row) => card(49 + col * 205, 151 + (row + (col === 3 ? 0.5 : 0)) * 44)));
  const edges: Parameters<typeof routePairs>[0] = [];
  let id = 3;
  for (let row = 0; row < rows; row++) {
    function add(from: number, to: number, label: string, w: number, targetRow = row) {
      const span = Math.abs(from - to);
      const edge = { id: "edge-" + id++, source: columns[from][row], target: columns[to][targetRow],
        label, w, priority: 0, span };
      if (span <= 1 || expanded === row) edges.push(edge);
    }
    add(1, 0, "logged on to", 76);
    if (columns[0][row + 1]) add(1, 0, "logged on to", 76, row + 1);
    add(2, 0, "ran on", 39);
    add(2, 1, "ran as", 38);
    add(2, 4, "connected to", 79);
    add(2, 3, "wrote", 34);
    if (columns[5][row]) {
      for (const to of row ? [0, 2, 3, 4] : [2, 0]) add(5, to, "involves", 50);
    }
  }
  const cards = columns.flat();
  const pairs = checkRoutes(edges, cards, "activity");
  const top = Math.min(...cards.map(c => c.y0));
  for (const { id, path } of pairs) {
    const { span, source, target } = edges.find(e => e.id === id)!;
    if (span! <= 1) continue;
    // Every skipped column must be traversed above the entire stack, even
    // when the staggered file row would allow a direct horizontal segment.
    const left = Math.min(source.x1, target.x1), right = Math.max(source.x0, target.x0);
    for (const c of columns.filter(([b]) => b.x0 > left && b.x1 < right)) {
      const x = centre(c[0]).x;
      const runs = path.slice(1).filter((p, i) => Math.min(p.x, path[i].x) < x && x < Math.max(p.x, path[i].x));
      expect(runs.length, id).toBeGreaterThan(0);
      expect(runs.every(p => p.y > header.y1 && p.y < top), id).toBe(true);
    }
  }
  const { strokes, arrows } = paint(pairs);
  expect(strokes.flat()).toEqual(pairs.map(p => p.path));
  expect(arrows.map(a => a[0])).toEqual(pairs.map(p => p.path.at(-1)));
  const counts = geometry(strokes.flat());
  expect(counts.overlaps).toBe(0);
  return { pairs, crossings: counts.crossings };
}

it.each(["both", "upper", "mixed"])("orders upper and lower arrivals with mixed Activity routes (%s)", mode => {
  const cardAt = (x: number, y: number) => ({ x0: x, x1: x + 200, y0: y - 32, y1: y + 32 });
  const target = cardAt(40, 300);
  const sources = [cardAt(400, 190)];
  if (mode !== "upper") sources.push(cardAt(400, 410));
  if (mode !== "both") sources.push(cardAt(400, 300), cardAt(760, 300));
  const edges = sources.map((source, i) => ({
    id: String(i), source, target, label: "ran on", w: 39, priority: 0, span: source.x0 > 400 ? 2 : 1,
  }));
  const pairs = checkRoutes(edges, [target, ...sources], "activity");
  expect(pairs.every(p => !p.marker)).toBe(true);
  const tips = pairs.map(p => p.path.at(-1)!.y).sort((a, b) => a - b);
  expect(tips.every((y, i) => !i || y - tips[i - 1] >= 18)).toBe(true);
});

it.each([false, true])("assigns distinct Activity ports to adjacent arrivals (parallel %s)", parallel => {
  const target = { x0: 50, x1: 250, y0: 274, y1: 326 };
  const sources = (parallel ? [300] : [90, 150, 210]).map(y => card(400, y));
  const edges = (parallel ? [sources[0], sources[0]] : sources).map((source, i) => ({
    id: String(i), source, target, label: i ? "logged on to" : "ran on", w: i ? 76 : 39, priority: 0, span: 1,
  }));
  const pairs = checkRoutes(edges, [target, ...sources], "activity");
  expect(pairs.every(p => !p.marker)).toBe(true);
  expect(geometry(pairs.map(p => p.path))).toEqual({ overlaps: 0, crossings: 0 });
  const tips = pairs.map(p => p.path.at(-1)!.y).sort((a, b) => a - b);
  expect(tips.every((y, i) => !i || y - tips[i - 1] >= 18)).toBe(true);
});

it.each([26, 65])("separates incoming Activity arrows and captions on a %i px host", height => {
  const cards = [0, 1, 2].map(i => ({
    x0: 45 + i * 410, x1: 355 + i * 410, y0: 190 - height / 2, y1: 190 + height / 2,
  }));
  const [host, account, task] = cards;
  const pairs = checkRoutes([
    { id: "1", source: account, target: host, label: "logged on to", w: 76, priority: 0, span: 1 },
    { id: "2", source: task, target: host, label: "ran on", w: 39, priority: 0, span: 2 },
    { id: "3", source: task, target: account, label: "ran as", w: 38, priority: 0, span: 1 },
  ], cards, "activity");
  expect(pairs.every(p => !p.marker)).toBe(true);
  const arrows = paint(pairs).arrows.filter(([tip]) => tip.x === host.x1);
  expect(arrows).toHaveLength(2);
  expect(arrows.flat().every(p => p.y >= host.y0 && p.y <= host.y1)).toBe(true);
  expect(Math.abs(arrows[0][0].y - arrows[1][0].y)).toBeGreaterThanOrEqual(height / 2);
});

it("routes all eight Activity lines with at most two strict crossings and full captions", () => {
  const { pairs, crossings } = activity(1, 0);
  const host = paint(pairs).arrows.filter(([tip]) => tip.x === 150 && Math.abs(tip.y - 151) < 13);
  expect(host).toHaveLength(3);
  const heights = host.map(([tip]) => tip.y).sort((a, b) => a - b);
  expect(Math.min(heights[1] - heights[0], heights[2] - heights[1])).toBeGreaterThan(8);
  expect(pairs).toHaveLength(8);
  expect(crossings).toBeLessThanOrEqual(2);
  expect(pairs.filter(p => p.marker)).toHaveLength(0);
});

it("keeps dense Activity adjacent lines and uses the outer channel for a lower expanded row", () => {
  const collapsed = activity(10);
  expect(collapsed.pairs).toHaveLength(47);
  const expanded = activity(10, 7);
  expect(expanded.pairs).toHaveLength(52);
  expect(expanded.pairs.filter(p => p.marker).length).toBeLessThanOrEqual(2);
});

it("paints four separated compact arrow bases and keeps ordinary arrows full size", () => {
  const { pairs } = activity(10, 7);
  const { arrows } = paint(pairs);
  const host = arrows.filter(([tip]) => tip.x === 150 && Math.abs(tip.y - (151 + 7 * 44)) < 13)
    .sort(([a], [b]) => a.y - b.y);
  expect(host).toHaveLength(4);
  for (const [i, [tip, top, bottom]] of host.entries()) {
    expect(top.y).toBeLessThan(tip.y);
    expect(bottom.y).toBeGreaterThan(tip.y);
    if (i) expect(top.y - host[i - 1][2].y).toBeGreaterThanOrEqual(1);
  }
  const ordinary = arrows.find(([tip]) => tip.x === 150 && Math.abs(tip.y - 151) < 13)!;
  expect(ordinary[2].y - ordinary[1].y).toBe(8);
});

it.each([false, true])("paints one Trail trunk and a labelled arrow per finding (reverse %s)", reverse => {
  const source = card(reverse ? 870 : 590, reverse ? 244 : 60, 176);
  const targets = Array.from({ length: 9 }, (_, i) => card(reverse ? 590 : 870, 60 + 46 * i, 176));
  const edges = targets.map((target, i) => ({
    id: "finding-" + i, source, target, label: i ? "supports" : "supports (2)", w: i ? 55 : 76, priority: 0,
  }));
  const pairs = checkRoutes(edges, [source, ...targets], "trail");
  const { strokes, arrows } = paint(pairs);
  expect(strokes).toHaveLength(10);
  expect(arrows).toHaveLength(9);
  expect(geometry(strokes.flat())).toEqual({ overlaps: 0, crossings: 0 });
  const ends = targets.map(t => ({ x: reverse ? t.x1 : t.x0, y: centre(t).y }));
  const trunks = strokes.filter(paths => !paths.some(p => ends.some(e => e.x === p.at(-1)!.x && e.y === p.at(-1)!.y)));
  expect(trunks).toHaveLength(1);
  const trunk = trunks[0];
  expect(trunk.flat()).toContainEqual({ x: reverse ? source.x0 : source.x1, y: centre(source).y });
  const rail = new Set<number>();
  for (const [i, end] of ends.entries()) {
    const pair = pairs.find(p => p.id === edges[i].id)!;
    expect(pair.marker).toBeUndefined();
    const branch = strokes.flat().find(p => p.at(-1)!.x === end.x && p.at(-1)!.y === end.y)!;
    expect(branch).toEqual([{ x: branch[0].x, y: end.y }, end]);
    const x = branch[0].x;
    rail.add(x);
    expect(trunk.some(p => crossesBox(p, { x0: x, x1: x, y0: end.y, y1: end.y }))).toBe(true);
    expect(centre(pair.box).y).toBe(end.y);
    expect(pair.box.x0).toBeGreaterThan(Math.min(x, end.x));
    expect(pair.box.x1).toBeLessThan(Math.max(x, end.x));
    expect(reverse ? pair.box.x0 - end.x : end.x - pair.box.x1).toBeGreaterThanOrEqual(ARROW);
    const arrow = arrows.find(([tip]) => tip.x === end.x && tip.y === end.y)!;
    expect(arrow).toHaveLength(3);
    expect(arrow.slice(1).every(p => reverse ? p.x > end.x : p.x < end.x)).toBe(true);
  }
  expect(rail.size).toBe(1);
});
