import { describe, expect, it } from "vitest";
import { CARD_TEXT_PX, COMPACT_CARD, LOD, MIN_TEXT_PX, compactSlotFits, decideMode, halfFootprint, trackFresh, visibleIndices, type Mode } from "./lod";
import { CARD_H, CARD_W, COL_W, ROW_H } from "./layout";

describe("decideMode: the three levels", () => {
  it("shows full cards when the text on screen would be 11 px or more", () => {
    expect(decideMode({ scale: 1, count: 40 }, null)).toBe("cards");
    expect(decideMode({ scale: 1, count: 40 }, "compact")).toBe("cards");
    expect(decideMode({ scale: 1, count: 40 }, "shapes")).toBe("cards");
  });
  it("shows compact cards between the two, at a size that does not depend on the scale", () => {
    expect(decideMode({ scale: 0.53, count: 83 }, null)).toBe("compact");
    expect(decideMode({ scale: 0.7, count: 83 }, "cards")).toBe("compact");
    expect(decideMode({ scale: 0.7, count: 83 }, "shapes")).toBe("compact");
  });
  it("shows shapes when the slots are too small for a compact card", () => {
    expect(decideMode({ scale: 0.3, count: 40 }, null)).toBe("shapes");
    expect(decideMode({ scale: 0.3, count: 40 }, "compact")).toBe("shapes");
    expect(decideMode({ scale: 0.3, count: 40 }, "cards")).toBe("shapes");
  });
  it("falls back to compact cards, and then to shapes, as the number of nodes in view grows", () => {
    expect(decideMode({ scale: 1, count: LOD.cardsLeaveCount + 1 }, "cards")).toBe("compact");
    expect(decideMode({ scale: 1, count: LOD.cardsEnterCount + 1 }, null)).toBe("compact");
    expect(decideMode({ scale: 1, count: LOD.compactLeaveCount + 1 }, "cards")).toBe("shapes");
    expect(decideMode({ scale: 1, count: LOD.compactLeaveCount + 1 }, "compact")).toBe("shapes");
    expect(decideMode({ scale: 1, count: 5000 }, null)).toBe("shapes");
  });
});

describe("the rule for a compact card", () => {
  it("is about 132 x 26 px, and wants about 140 x 30 px for each slot", () => {
    expect(COMPACT_CARD).toEqual({ w: 132, h: 26 });
    expect(COL_W * LOD.compactEnterScale).toBeGreaterThanOrEqual(140);
    expect(ROW_H * LOD.compactEnterScale).toBeGreaterThanOrEqual(30);
    expect(compactSlotFits(LOD.compactEnterScale)).toBe(true);
    expect(compactSlotFits(LOD.compactEnterScale - 0.01)).toBe(false);
  });
  it("never lets two compact cards touch, even at the leave scale", () => {
    expect(COL_W * LOD.compactLeaveScale).toBeGreaterThan(COMPACT_CARD.w);
    expect(ROW_H * LOD.compactLeaveScale).toBeGreaterThan(COMPACT_CARD.h);
  });
  it("keeps the large demo case, which fits at about 0.53, in compact cards", () => {
    expect(decideMode({ scale: 0.53, count: 90 }, null)).toBe("compact");
  });
});

describe("no text in the graph is smaller than 11 px", () => {
  it("holds for every scale at which full cards stay, and the leave scale is where 12 px text is 11 px", () => {
    expect(MIN_TEXT_PX).toBe(11);
    expect(CARD_TEXT_PX).toBeGreaterThanOrEqual(12);
    expect(LOD.cardsLeaveScale * CARD_TEXT_PX).toBeGreaterThanOrEqual(MIN_TEXT_PX);
    expect(LOD.cardsEnterScale).toBeGreaterThan(LOD.cardsLeaveScale);
    expect(LOD.cardsEnterScale).toBeLessThanOrEqual(1);
  });
  it("never gives full cards at a scale where their text is under 11 px, from any previous mode", () => {
    const modes: (Mode | null)[] = [null, "cards", "compact", "shapes"];
    for (let s = 0.05; s <= 2.5; s += 0.005) {
      for (const prev of modes) {
        for (const count of [1, 60, 140, 200, 5000]) {
          if (decideMode({ scale: s, count }, prev) === "cards") expect(s * CARD_TEXT_PX, `scale ${s} from ${prev}`).toBeGreaterThanOrEqual(MIN_TEXT_PX);
        }
      }
    }
  });
  it("never gives compact cards at a scale where the slots are smaller than the cards", () => {
    const modes: (Mode | null)[] = [null, "cards", "compact", "shapes"];
    for (let s = 0.05; s <= 2.5; s += 0.005) {
      for (const prev of modes) {
        if (decideMode({ scale: s, count: 60 }, prev) === "compact") {
          expect(COL_W * s, `scale ${s} from ${prev}`).toBeGreaterThan(COMPACT_CARD.w);
          expect(ROW_H * s).toBeGreaterThan(COMPACT_CARD.h);
        }
      }
    }
  });
});

describe("decideMode: hysteresis", () => {
  it("keeps the mode inside each band between an enter and a leave threshold", () => {
    const midFull = (LOD.cardsLeaveScale + LOD.cardsEnterScale) / 2;
    expect(decideMode({ scale: midFull, count: 10 }, "cards")).toBe("cards");
    expect(decideMode({ scale: midFull, count: 10 }, "compact")).toBe("compact");
    const midCompact = (LOD.compactLeaveScale + LOD.compactEnterScale) / 2;
    expect(decideMode({ scale: midCompact, count: 10 }, "compact")).toBe("compact");
    expect(decideMode({ scale: midCompact, count: 10 }, "shapes")).toBe("shapes");
    const midCount = (LOD.cardsEnterCount + LOD.cardsLeaveCount) / 2;
    expect(decideMode({ scale: 1, count: midCount }, "cards")).toBe("cards");
    expect(decideMode({ scale: 1, count: midCount }, "compact")).toBe("compact");
    const midCompactCount = (LOD.compactEnterCount + LOD.compactLeaveCount) / 2;
    expect(decideMode({ scale: 0.7, count: midCompactCount }, "compact")).toBe("compact");
    expect(decideMode({ scale: 0.7, count: midCompactCount }, "shapes")).toBe("shapes");
  });
  it("does not flip when the inputs wobble inside the bands", () => {
    for (const centre of [(LOD.cardsLeaveScale + LOD.cardsEnterScale) / 2, (LOD.compactLeaveScale + LOD.compactEnterScale) / 2]) {
      let mode: Mode | null = decideMode({ scale: centre, count: 10 }, "compact");
      const half = 0.45 * (centre === (LOD.compactLeaveScale + LOD.compactEnterScale) / 2 ? LOD.compactEnterScale - LOD.compactLeaveScale : LOD.cardsEnterScale - LOD.cardsLeaveScale);
      const start: Mode | null = mode;
      const flips: number[] = [];
      for (let i = 0; i < 400; i++) {
        const next = decideMode({ scale: centre + half * Math.sin(i / 3), count: 100 + Math.round(10 * Math.sin(i / 5)) }, mode);
        if (next !== mode) flips.push(i);
        mode = next;
      }
      expect(flips, `around ${centre} from ${start}`).toEqual([]);
    }
  });
  it("flips once at each threshold for a slow zoom out and back in", () => {
    let mode: Mode | null = "cards";
    const seen: Mode[] = [];
    const walk = (s: number) => {
      const next = decideMode({ scale: s, count: 20 }, mode);
      if (next !== mode) seen.push(next);
      mode = next;
    };
    for (let s = 1.2; s > 0.2; s -= 0.005) walk(s);
    for (let s = 0.2; s < 1.2; s += 0.005) walk(s);
    expect(seen).toEqual(["compact", "shapes", "compact", "cards"]);
  });
});

describe("halfFootprint", () => {
  it("is half the card on screen: scaled for a full card, constant for a compact card", () => {
    expect(halfFootprint("cards", 0.5)).toEqual({ w: (CARD_W * 0.5) / 2, h: (CARD_H * 0.5) / 2 });
    expect(halfFootprint("compact", 0.5)).toEqual({ w: COMPACT_CARD.w / 2, h: COMPACT_CARD.h / 2 });
    // A compact card is wider where the gutter allows (see compactLevel), never taller.
    expect(halfFootprint("compact", 0.9)).toEqual({ w: 168 / 2, h: COMPACT_CARD.h / 2 });
    expect(halfFootprint("compact", 0.7).w).toBe(156 / 2);
  });
  it("is a small mark for a shape", () => {
    const h = halfFootprint("shapes", 0.1);
    expect(h.w).toBeGreaterThan(4);
    expect(h.w).toBeLessThan(20);
  });
});

describe("visibleIndices", () => {
  const pts = [
    { x: 0, y: 0 },
    { x: 1000, y: 0 },
    { x: -500, y: 40 },
    { x: 200, y: 900 },
  ];
  it("keeps the nodes whose card touches the rectangle", () => {
    expect(visibleIndices(pts, { x0: -10, y0: -30, x1: 100, y1: 100 }, 190, 52)).toEqual([0]);
  });
  it("counts a card that is partly inside", () => {
    // The card at x = -500 spans -500..-310; the rectangle starts at -320.
    expect(visibleIndices(pts, { x0: -320, y0: 0, x1: -300, y1: 50 }, 190, 52)).toEqual([2]);
  });
  it("is empty when nothing is in view", () => {
    expect(visibleIndices(pts, { x0: 5000, y0: 5000, x1: 6000, y1: 6000 }, 190, 52)).toEqual([]);
  });
  it("treats the point as the card's left edge and vertical centre", () => {
    // Card of the first point: x 0..190, y -26..26.
    expect(visibleIndices(pts, { x0: 189, y0: 25, x1: 300, y1: 40 }, 190, 52)).toEqual([0]);
    expect(visibleIndices(pts, { x0: 191, y0: 0, x1: 300, y1: 40 }, 190, 52)).toEqual([]);
    expect(visibleIndices(pts, { x0: 0, y0: 27, x1: 100, y1: 40 }, 190, 52)).toEqual([]);
  });
});

describe("trackFresh", () => {
  it("clears a marker after the node has been in view for the hold time", () => {
    const since = new Map<string, number>();
    const fresh = new Set(["a", "b"]);
    expect(trackFresh(since, fresh, new Set(["a"]), 1000, 5000)).toEqual([]);
    expect(trackFresh(since, fresh, new Set(["a"]), 5999, 5000)).toEqual([]);
    expect(trackFresh(since, fresh, new Set(["a"]), 6000, 5000)).toEqual(["a"]);
  });
  it("restarts the clock when a node leaves the view", () => {
    const since = new Map<string, number>();
    const fresh = new Set(["a"]);
    trackFresh(since, fresh, new Set(["a"]), 0, 5000);
    trackFresh(since, fresh, new Set(), 3000, 5000);
    expect(trackFresh(since, fresh, new Set(["a"]), 4000, 5000)).toEqual([]);
    expect(trackFresh(since, fresh, new Set(["a"]), 9000, 5000)).toEqual(["a"]);
  });
  it("forgets nodes that are no longer fresh", () => {
    const since = new Map<string, number>();
    trackFresh(since, new Set(["a"]), new Set(["a"]), 0, 5000);
    trackFresh(since, new Set(), new Set(["a"]), 100, 5000);
    expect(since.size).toBe(0);
  });
});

import { RAMP_FIRST, RAMP_STEP, rampNext, rampTake } from "./lod";

describe("the ramp that mounts cards a few at a time", () => {
  it("starts small and grows by a step each frame, up to the whole", () => {
    expect(rampNext(0, 400)).toBe(RAMP_FIRST);
    expect(rampNext(RAMP_FIRST, 400)).toBe(RAMP_FIRST + RAMP_STEP);
    expect(rampNext(390, 400)).toBe(400);
    expect(rampNext(400, 400)).toBe(400);
  });
  it("takes the cards nearest to the middle of the view first", () => {
    const pts = [{ x: -95, y: 0 }, { x: 5, y: 0 }, { x: -85, y: 5 }, { x: 405, y: 500 }];
    const all = [0, 1, 2, 3];
    expect(rampTake(all, pts, { x: 0, y: 0 }, 2)).toEqual([0, 2]);
    expect(rampTake(all, pts, { x: 0, y: 0 }, 9)).toEqual(all);
  });
  it("does not change the order of the indexes it takes when it takes all", () => {
    const pts = [{ x: -90, y: 0 }, { x: -94, y: 0 }];
    expect(rampTake([0, 1], pts, { x: 0, y: 0 }, 2)).toEqual([0, 1]);
  });
});

import { inRange } from "./lod";
describe("inRange: indexes from an older layout are dropped when the layout changed", () => {
  it("keeps the indexes below the length, in order", () => {
    expect(inRange([0, 3, 5, 9], 6)).toEqual([0, 3, 5]);
    expect(inRange([], 6)).toEqual([]);
    expect(inRange([7], 0)).toEqual([]);
  });
  it("returns the same array when nothing is dropped, so that a draw is not repeated", () => {
    const a = [0, 1, 2];
    expect(inRange(a, 3)).toBe(a);
  });
});
