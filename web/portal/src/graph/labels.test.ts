import { describe, expect, it } from "vitest";
import { LABEL_FONT_PX, labelBox, labelPriority, placeLabels, placeLabelsAt, type LabelCandidate, type PriorityInput } from "./labels";

const cand = (id: string, x: number, y: number, priority = 0, w = 80): LabelCandidate => ({ id, x, y, r: 6, w, priority });
const view = { w: 1000, h: 600 };

const overlap = (a: ReturnType<typeof labelBox>, b: ReturnType<typeof labelBox>) => a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1;

describe("labelPriority", () => {
  const base: PriorityInput = { selected: false, hovered: false, matched: false, related: false, severity: null, pulse: false, degree: 0 };
  const p = (x: Partial<typeof base>) => labelPriority({ ...base, ...x });
  it("ranks the hovered node, the selected node, a search hit, the highlighted path, critical, high, running, then degree", () => {
    const order = [
      p({ hovered: true }),
      p({ selected: true }),
      p({ matched: true }),
      p({ related: true }),
      p({ severity: "critical" }),
      p({ severity: "high" }),
      p({ pulse: true }),
      p({ degree: 40 }),
      p({ degree: 3 }),
      p({}),
    ];
    for (let i = 1; i < order.length; i++) expect(order[i - 1], `rank ${i}`).toBeGreaterThan(order[i]);
  });
  it("puts a medium or low finding with no other claim below a running node, and with the plain nodes by degree", () => {
    expect(p({ severity: "medium" })).toBeLessThan(p({ pulse: true }));
    expect(p({ severity: "low", degree: 5 })).toBe(p({ degree: 5 }));
  });
  it("ranks a node on the highlighted path above a critical finding that is off the path", () => {
    expect(p({ related: true })).toBeGreaterThan(p({ severity: "critical" }));
  });
  it("does not let a big degree overtake a running node", () => {
    expect(p({ degree: 100000 })).toBeLessThan(p({ pulse: true }));
  });
});

describe("labelBox", () => {
  it("sits to the right of the node, with the text height and some padding", () => {
    const b = labelBox(cand("a", 100, 50));
    expect(b.x0).toBeGreaterThan(100 + 6);
    expect(b.x1 - b.x0).toBeGreaterThanOrEqual(80);
    expect(b.y1 - b.y0).toBeGreaterThanOrEqual(LABEL_FONT_PX);
    expect((b.y0 + b.y1) / 2).toBeCloseTo(50, 0);
  });
  it("uses a font of at least 11 px", () => {
    expect(LABEL_FONT_PX).toBeGreaterThanOrEqual(11);
  });
});

describe("placeLabels", () => {
  it("avoids existing node labels and thins colliding relationship labels", () => {
    const old = labelBox(cand("node", 170, 100));
    const relation = (id: string, x: number, y: number, priority: number) => ({ ...cand(id, x, y, priority), centred: true, height: 28 });
    const columns = [relation("blocked", 206, 100, 5), relation("preferred", 330, 100, 4), relation("overlap", 332, 103, 3), relation("free", 440, 100, 1)];
    expect(placeLabelsAt(columns, view, { occupied: [old] }).map((label) => label.id)).toEqual(["preferred", "free"]);
  });
  it("keeps every label when none overlaps", () => {
    const c = [cand("a", 100, 100), cand("b", 100, 200), cand("c", 400, 100)];
    expect(placeLabels(c, view).sort()).toEqual(["a", "b", "c"]);
  });
  it("hides the label of lower priority where two overlap", () => {
    const c = [cand("low", 100, 100, 1), cand("high", 110, 104, 9)];
    expect(placeLabels(c, view)).toEqual(["high"]);
    // The order of the input does not matter.
    expect(placeLabels([...c].reverse(), view)).toEqual(["high"]);
  });
  it("never returns two labels that overlap, for many random nodes", () => {
    let seed = 7;
    const rnd = () => ((seed = (seed * 1664525 + 1013904223) >>> 0) / 2 ** 32);
    const c = Array.from({ length: 600 }, (_, i) => cand(`n${i}`, rnd() * 1000, rnd() * 600, Math.floor(rnd() * 50), 40 + rnd() * 120));
    const ids = placeLabels(c, view);
    expect(ids.length).toBeGreaterThan(10);
    expect(ids.length).toBeLessThan(600);
    const boxes = ids.map((id) => labelBox(c.find((x) => x.id === id)!));
    for (let i = 0; i < boxes.length; i++) for (let j = i + 1; j < boxes.length; j++) expect(overlap(boxes[i], boxes[j]), `${ids[i]} and ${ids[j]}`).toBe(false);
  });
  it("always keeps the label of highest priority, and a high one is not displaced by a low one placed first", () => {
    const c = [cand("a", 100, 100, 5), cand("b", 105, 101, 50), cand("c", 110, 99, 20)];
    expect(placeLabels(c, view)).toEqual(["b"]);
  });
  it("gives the same result for the same input, and breaks a tie by the order of the input", () => {
    const c = [cand("a", 100, 100, 5), cand("b", 105, 101, 5)];
    expect(placeLabels(c, view)).toEqual(["a"]);
    expect(placeLabels(c, view)).toEqual(["a"]);
  });
  it("skips a label whose node is outside the canvas, and one that would be cut at the edge", () => {
    expect(placeLabels([cand("out", -50, 100), cand("far", 2000, 100)], view)).toEqual([]);
    // The node is inside, the text would run over the right edge by a few pixels: moved to the left of the node instead.
    const ids = placeLabels([cand("edge", 960, 100, 1, 120)], view);
    expect(ids).toEqual(["edge"]);
  });
  it("stops at the maximum", () => {
    const c = Array.from({ length: 50 }, (_, i) => cand(`n${i}`, 20 + (i % 10) * 90, 20 + Math.floor(i / 10) * 40, i));
    expect(placeLabels(c, view, { max: 7 })).toHaveLength(7);
    expect(placeLabels(c, view, { max: 7 })[0]).toBe("n49");
  });
  it("is fast for thousands of candidates", () => {
    const c = Array.from({ length: 6000 }, (_, i) => cand(`n${i}`, (i * 37) % 1000, (i * 91) % 600, i % 97));
    const t0 = performance.now();
    placeLabels(c, view, { max: 80 });
    expect(performance.now() - t0).toBeLessThan(80);
  });
});

describe("labelBox when moved to the left", () => {
  it("puts the text to the left of the node when the right side is outside the canvas", () => {
    const c = cand("edge", 960, 100, 1, 120);
    const b = labelBox(c, "left");
    expect(b.x1).toBeLessThan(960);
  });
});
