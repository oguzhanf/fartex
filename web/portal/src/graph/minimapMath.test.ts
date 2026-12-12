import { describe, expect, it } from "vitest";
import { minimapFrame, minimapToWorld, worldToMinimap } from "./minimapMath";

describe("minimapFrame", () => {
  const bounds = { x0: 0, y0: 0, x1: 1000, y1: 500 };
  it("fits the content in the box with a margin, keeping the aspect", () => {
    const f = minimapFrame(bounds, 180, 120, 8);
    expect(f.k).toBeCloseTo((180 - 16) / 1000);
    const tl = worldToMinimap(f, { x: 0, y: 0 });
    const br = worldToMinimap(f, { x: 1000, y: 500 });
    expect(tl.x).toBeGreaterThanOrEqual(8 - 1e-9);
    expect(br.x).toBeLessThanOrEqual(172 + 1e-9);
    // Centred in the box.
    expect(tl.x + br.x).toBeCloseTo(180);
    expect(tl.y + br.y).toBeCloseTo(120);
  });
  it("maps a click back to the world point", () => {
    const f = minimapFrame(bounds, 180, 120, 8);
    const p = worldToMinimap(f, { x: 640, y: 120 });
    const w = minimapToWorld(f, p);
    expect(w.x).toBeCloseTo(640);
    expect(w.y).toBeCloseTo(120);
  });
  it("copes with content of no size", () => {
    const f = minimapFrame({ x0: 5, y0: 5, x1: 5, y1: 5 }, 180, 120, 8);
    expect(Number.isFinite(f.k)).toBe(true);
    expect(f.k).toBeGreaterThan(0);
  });
});

import { minimapLook, minimapScreenBox, MINIMAP_BOX } from "./minimapMath";

describe("minimapScreenBox", () => {
  it("sits in the bottom right corner of the canvas, with a margin", () => {
    const b = minimapScreenBox({ w: 1000, h: 600 });
    expect(b.x1).toBe(1000 - MINIMAP_BOX.margin);
    expect(b.y1).toBe(600 - MINIMAP_BOX.margin);
    expect(b.x1 - b.x0).toBe(MINIMAP_BOX.w);
    expect(b.y1 - b.y0).toBe(MINIMAP_BOX.h);
  });
});

describe("minimapLook", () => {
  it("is hidden when all of the graph is in view", () => {
    expect(minimapLook({ fits: true, underBox: false, open: true })).toBe("hidden");
  });
  it("is clear when no card is under it: it sits in room that is free", () => {
    expect(minimapLook({ fits: false, underBox: false, open: true })).toBe("clear");
  });
  it("is faint, until the pointer is on it, when a card is under it", () => {
    expect(minimapLook({ fits: false, underBox: true, open: true })).toBe("faint");
  });
  it("is a small button when the person closed it", () => {
    expect(minimapLook({ fits: false, underBox: true, open: false })).toBe("folded");
    expect(minimapLook({ fits: false, underBox: false, open: false })).toBe("folded");
  });
});

import { anyUnder } from "./minimapMath";

describe("anyUnder: is a card in the part of the canvas that the map covers", () => {
  const view = { cx: 500, cy: 300, s: 1 };
  const size = { w: 1000, h: 600 };
  const box = minimapScreenBox(size);
  // A card is drawn from its point (left edge, middle); the middle of a 190 px card is 95 px to the right.
  const pts = [
    { x: 100, y: 100 },
    { x: 880 - 95, y: 520 },
  ];
  it("finds a card whose middle is under the map", () => {
    expect(anyUnder(pts, () => true, view, size, box, { w: 95, h: 26 }, 190)).toBe(true);
  });
  it("finds nothing when the card under it is filtered out", () => {
    expect(anyUnder(pts, (i) => i === 0, view, size, box, { w: 95, h: 26 }, 190)).toBe(false);
  });
  it("counts the size of the card: one that reaches into the box is under it", () => {
    // A card whose right edge stops 10 px short of the box is clear of it; one that reaches 20 px into it is not.
    expect(anyUnder([{ x: box.x0 - 190 - 10, y: 520 }], () => true, view, size, box, { w: 95, h: 26 }, 190)).toBe(false);
    expect(anyUnder([{ x: box.x0 - 190 + 20, y: 520 }], () => true, view, size, box, { w: 95, h: 26 }, 190)).toBe(true);
  });
  it("is false for no nodes", () => {
    expect(anyUnder([], () => true, view, size, box, { w: 12, h: 12 }, 190)).toBe(false);
  });
});
