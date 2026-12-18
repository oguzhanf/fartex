import { describe, expect, it } from "vitest";
import {
  BBOX_HALF,
  MAX_SCALE,
  MIN_SCALE,
  boundsOfSlots,
  minScaleFor,
  cameraToView,
  centerOn,
  createButtonZoom,
  defaultView,
  fitView,
  openSmallTrail,
  spreadActivityRows,
  horizontalScale,
  panBy,
  panIntoView,
  safeRect,
  screenToWorld,
  viewToCamera,
  viewportFits,
  visibleRect,
  worldToScreen,
  zoomAt,
  type Rect,
  type Size,
  type View,
  autoView,
  avoidShift,
} from "./camera";
import { CARD_H, CARD_W, COL_W, ROW_H } from "./layout";

const size: Size = { w: 1000, h: 600 };
const near = (a: number, b: number, d = 1e-6) => expect(Math.abs(a - b)).toBeLessThan(d);

describe("worldToScreen and screenToWorld", () => {
  const v: View = { cx: 500, cy: 300, s: 0.5 };
  it("puts the centre of the view at the centre of the canvas", () => {
    expect(worldToScreen(v, size, { x: 500, y: 300 })).toEqual({ x: 500, y: 300 });
  });
  it("scales distances by s, with y down", () => {
    const p = worldToScreen(v, size, { x: 700, y: 400 });
    expect(p).toEqual({ x: 600, y: 350 });
  });
  it("is its own inverse", () => {
    const w = screenToWorld(v, size, worldToScreen(v, size, { x: 123, y: -77 }));
    near(w.x, 123);
    near(w.y, -77);
  });
});

describe("visibleRect", () => {
  it("is the world area on screen, plus a margin in world units", () => {
    const r = visibleRect({ cx: 0, cy: 0, s: 0.5 }, size, 10);
    expect(r).toEqual({ x0: -1010, y0: -610, x1: 1010, y1: 610 });
  });
});

describe("counted Trail openings", () => {
  const stage = { w: 1224, h: 465 };
  const bounds = { x0: 0, x1: 3 * COL_W + CARD_W, y0: -CARD_H / 2, y1: 8 * ROW_H + CARD_H / 2 };
  it("fits all nine findings without raising the row pitch for a counted caption", () => {
    const v = openSmallTrail(bounds, stage, null, true);
    expect(v).toEqual(openSmallTrail(bounds, stage, null, false));
    near(v.s * ROW_H, 405 * ROW_H / (8 * ROW_H + CARD_H));
    const last = worldToScreen(v, stage, { x: 3 * COL_W + CARD_W / 2, y: 8 * ROW_H });
    expect(last.y + 13).toBeLessThan(stage.h);
    expect(horizontalScale(v) * COL_W).toBeGreaterThanOrEqual(300);
    const step = createButtonZoom();
    expect(step(step(v, stage, "in"), stage, "out")).toEqual(v);
  });
  it("retains compact caption room in the single-finding case", () => {
    const short = { ...bounds, y1: CARD_H / 2 };
    const v = openSmallTrail(short, stage, null, true);
    near(v.s, 0.9);
    const step = createButtonZoom();
    expect(step(step(v, stage, "in"), stage, "out")).toEqual(v);
  });
  it("fits all nine findings below the live replay controls without narrowing the caption lane", () => {
    const shorter = { ...stage, h: 420 };
    const v = openSmallTrail(bounds, shorter, null, true);
    expect(horizontalScale(v) * COL_W).toBeGreaterThanOrEqual(300);
    expect(v.s * ROW_H).toBeGreaterThanOrEqual(30);
    for (let row = 0; row < 9; row++) {
      const { y } = worldToScreen(v, shorter, { x: 3 * COL_W, y: row * ROW_H });
      expect(y - 13).toBeGreaterThanOrEqual(34);
      expect(y + 13).toBeLessThanOrEqual(shorter.h);
    }
  });
});

describe("zoomAt", () => {
  it("undoes a capped button zoom exactly without changing other zoom gestures", () => {
    const step = createButtonZoom();
    const start = { cx: 920, cy: 300, s: 52 / ROW_H, spread: (205 / COL_W) / (52 / ROW_H) };
    const capped = step(start, size, "in");
    expect(capped.s).toBe(MAX_SCALE);
    const back = step(capped, size, "out");
    expect(back).toEqual(start);
    near(horizontalScale(back) * COL_W, 205);
    const moved = panBy(step(start, size, "in"), 20, -40);
    const ordinary = step(moved, size, "out");
    near(ordinary.s, MAX_SCALE / 1.4);
    near(ordinary.cx, moved.cx);
    near(ordinary.cy, moved.cy);
    near(step({ ...start, s: 0.5 }, size, "in").s, 0.7);
  });
  it("fills a short Activity stage with full cards while capping magnification", () => {
    const bounds = { x0: 0, x1: 2 * COL_W + CARD_W, y0: -26, y1: 26 };
    for (const w of [1224, 3000]) {
      const stage = { w, h: 353 };
      const fit = spreadActivityRows(defaultView(bounds, stage, { x: 24, top: 46, bottom: 14 }), bounds, stage);
      expect(fit.s).toBeGreaterThanOrEqual(1.2);
      expect(fit.s).toBeLessThanOrEqual(1.25);
      near(horizontalScale(fit), fit.s);
      const right = worldToScreen(fit, stage, { x: bounds.x1, y: 0 });
      expect(right.x).toBeLessThanOrEqual(w - 24);
      expect(zoomAt(fit, stage, 1.4, right).s).toBeGreaterThanOrEqual(fit.s);
    }
  });
  it("reserves the upper routing channel while fitting ten Activity rows including the staggered file", () => {
    const bounds = { x0: 0, x1: COL_W * 5 + CARD_W, y0: -26, y1: ROW_H * 9.5 + 26 };
    const size = { w: 1224, h: 577 };
    const v = spreadActivityRows({ cx: bounds.x1 / 2, cy: ROW_H * 4.75, s: 205 / COL_W }, bounds, size);
    expect(v.s * ROW_H).toBeGreaterThanOrEqual(42);
    near(horizontalScale(v) * COL_W, 205);
    const anchor = worldToScreen(v, size, { x: CARD_W / 2, y: 0 });
    near(anchor.y, 151);
    expect(worldToScreen(v, size, { x: 0, y: 9.5 * ROW_H }).y + 13).toBeLessThan(size.h);
    const z = zoomAt(v, size, 1.3, anchor);
    near(horizontalScale(z), z.s);
    const fixed = worldToScreen(z, size, { x: CARD_W / 2, y: 0 });
    near(fixed.x, anchor.x);
    near(fixed.y, anchor.y);
  });
  it("keeps the same anchor and drag distances when a compact trail uses spare horizontal space", () => {
    const v: View = { cx: 140, cy: 60, s: 0.75, spread: 1.2 };
    const p = { x: 240, y: 100 };
    const anchor = worldToScreen(v, size, p);
    near(anchor.x, 590);
    near(anchor.y, 330);
    const moved = worldToScreen(panBy(v, 87, -25), size, p);
    near(moved.x, anchor.x + 87);
    near(moved.y, anchor.y - 25);
    const zoomed = worldToScreen(zoomAt(v, size, 1.4, anchor), size, p);
    near(zoomed.x, anchor.x);
    near(zoomed.y, anchor.y);
  });
  it("keeps the world point under the pointer where it was", () => {
    const v: View = { cx: 100, cy: 50, s: 0.6 };
    const anchor = { x: 800, y: 100 };
    const before = screenToWorld(v, size, anchor);
    const z = zoomAt(v, size, 1.5, anchor);
    expect(z.s).toBeCloseTo(0.9);
    const after = screenToWorld(z, size, anchor);
    near(after.x, before.x, 1e-6);
    near(after.y, before.y, 1e-6);
  });
  it("stays inside the scale limits", () => {
    expect(zoomAt({ cx: 0, cy: 0, s: 0.9 }, size, 100, { x: 0, y: 0 }).s).toBe(MAX_SCALE);
    expect(zoomAt({ cx: 0, cy: 0, s: 0.01 }, size, 0.0001, { x: 0, y: 0 }).s).toBe(MIN_SCALE);
  });
});

describe("panBy", () => {
  it("moves the content with the pointer", () => {
    const v = panBy({ cx: 0, cy: 0, s: 0.5 }, 100, -40);
    expect(v).toEqual({ cx: -200, cy: 80, s: 0.5 });
  });
});

describe("centerOn", () => {
  it("puts a world point at the centre without changing the scale", () => {
    expect(centerOn({ cx: 0, cy: 0, s: 0.7 }, { x: 40, y: 50 })).toEqual({ cx: 40, cy: 50, s: 0.7 });
  });
});

const content = (cols: number, rows: number): Rect => ({
  x0: 0,
  y0: -CARD_H / 2,
  x1: (cols - 1) * COL_W + CARD_W,
  y1: (rows - 1) * ROW_H + CARD_H / 2,
});
const PAD = { x: 32, top: 56, bottom: 32 };

describe("fitView", () => {
  it("never zooms in beyond 1:1", () => {
    const v = fitView(content(2, 2), { w: 3000, h: 2000 }, PAD);
    expect(v.s).toBe(1);
  });
  it("fits wide content by width and centres it", () => {
    const b = content(4, 3);
    const v = fitView(b, { w: 700, h: 800 }, PAD);
    expect(v.s).toBeCloseTo((700 - 64) / (b.x1 - b.x0));
    const left = worldToScreen(v, { w: 700, h: 800 }, { x: b.x0, y: 0 }).x;
    const right = worldToScreen(v, { w: 700, h: 800 }, { x: b.x1, y: 0 }).x;
    near(left, 700 - right, 1e-6);
  });
  it("fits tall content by height, below the header band", () => {
    const b = content(4, 30);
    const v = fitView(b, { w: 2000, h: 600 }, PAD);
    expect(v.s).toBeCloseTo((600 - 56 - 32) / (b.y1 - b.y0));
    const top = worldToScreen(v, { w: 2000, h: 600 }, { x: 0, y: b.y0 }).y;
    near(top, 56, 1e-6);
  });
  it("never goes under the minimum scale", () => {
    expect(fitView(content(4, 200000), size, PAD).s).toBe(MIN_SCALE);
  });
});

describe("defaultView", () => {
  it("is always the plain fit, whatever the size of the graph, so that all of it is in view", () => {
    const sizes: Size[] = [
      { w: 1600, h: 800 },
      { w: 1400, h: 700 },
      { w: 500, h: 800 },
      { w: 800, h: 420 },
    ];
    for (const b of [content(4, 4), content(4, 22), content(4, 40), content(7, 16), content(4, 400)]) {
      for (const z of sizes) expect(defaultView(b, z, PAD)).toEqual(fitView(b, z, PAD));
    }
  });
  it("puts every card of a wide graph inside the canvas, also in a narrow canvas (the inspector is open)", () => {
    const b = content(4, 9);
    const z: Size = { w: 760, h: 480 };
    const pad = { x: 24, left: 24, top: 52, bottom: 24 };
    const v = defaultView(b, z, pad);
    const tl = worldToScreen(v, z, { x: b.x0, y: b.y0 });
    const br = worldToScreen(v, z, { x: b.x1, y: b.y1 });
    expect(tl.x).toBeGreaterThanOrEqual(pad.left - 1e-6);
    expect(tl.y).toBeGreaterThanOrEqual(pad.top - 1e-6);
    expect(br.x).toBeLessThanOrEqual(z.w - pad.x + 1e-6);
    expect(br.y).toBeLessThanOrEqual(z.h - pad.bottom + 1e-6);
  });
});

describe("safeRect", () => {
  it("is the canvas without the room kept for the zoom buttons, the headers and the bottom", () => {
    expect(safeRect({ w: 1000, h: 600 }, { x: 24, left: 48, top: 52, bottom: 20 })).toEqual({ x0: 48, y0: 52, x1: 976, y1: 580 });
    expect(safeRect({ w: 1000, h: 600 }, { x: 24, top: 52, bottom: 20 })).toEqual({ x0: 24, y0: 52, x1: 976, y1: 580 });
  });
});

describe("panIntoView", () => {
  const z: Size = { w: 1000, h: 600 };
  const pad = { x: 24, left: 24, top: 52, bottom: 24 };
  const v: View = { cx: 500, cy: 300, s: 1 };
  const card = { w: 95, h: 26 };
  it("does nothing for a card that is inside the safe area", () => {
    expect(panIntoView(v, z, pad, { x: 500, y: 300 }, card)).toBeNull();
  });
  it("moves a card that is off to the right just enough to bring it in, with a margin", () => {
    const out = panIntoView(v, z, pad, { x: 1400, y: 300 }, card, 16)!;
    const at = worldToScreen(out, z, { x: 1400, y: 300 });
    near(at.x + card.w, z.w - pad.x - 16, 1e-6);
    near(at.y, 300, 1e-6);
    expect(out.s).toBe(v.s);
  });
  it("moves a card that is off to the left, and one that is under the header band", () => {
    const left = panIntoView(v, z, pad, { x: -300, y: 300 }, card, 16)!;
    near(worldToScreen(left, z, { x: -300, y: 300 }).x - card.w, pad.left + 16, 1e-6);
    const top = panIntoView(v, z, pad, { x: 500, y: 20 }, card, 16)!;
    near(worldToScreen(top, z, { x: 500, y: 20 }).y - card.h, pad.top + 16, 1e-6);
  });
  it("moves a card below the canvas up", () => {
    const out = panIntoView(v, z, pad, { x: 500, y: 900 }, card, 16)!;
    near(worldToScreen(out, z, { x: 500, y: 900 }).y + card.h, z.h - pad.bottom - 16, 1e-6);
  });
  it("counts the whole card, not its middle: a card that is half out of the canvas is moved", () => {
    expect(panIntoView(v, z, pad, { x: z.w - pad.x - 20, y: 300 }, card, 8)).not.toBeNull();
  });
  it("moves both ways at once for a corner", () => {
    const out = panIntoView(v, z, pad, { x: 2000, y: 2000 }, card, 16)!;
    const at = worldToScreen(out, z, { x: 2000, y: 2000 });
    expect(at.x + card.w).toBeLessThanOrEqual(z.w - pad.x + 1e-6);
    expect(at.y + card.h).toBeLessThanOrEqual(z.h - pad.bottom + 1e-6);
  });
  it("centres a card that is bigger than the safe area on that axis", () => {
    const out = panIntoView(v, { w: 200, h: 600 }, pad, { x: 900, y: 300 }, { w: 300, h: 26 }, 16)!;
    near(worldToScreen(out, { w: 200, h: 600 }, { x: 900, y: 300 }).x, (24 + (200 - 24)) / 2, 1e-6);
  });
});

describe("boundsOfSlots", () => {
  it("is null for no slots", () => {
    expect(boundsOfSlots([])).toBeNull();
  });
  it("covers the cards, not only their anchor points", () => {
    const b = boundsOfSlots([
      { col: 0, row: 0 },
      { col: 3, row: 2 },
    ])!;
    expect(b).toEqual({ x0: 0, y0: -CARD_H / 2, x1: 3 * COL_W + CARD_W, y1: 2 * ROW_H + CARD_H / 2 });
  });
});

describe("viewToCamera and cameraToView", () => {
  it("round-trips", () => {
    const v: View = { cx: 1234.5, cy: -987.25, s: 0.37 };
    const back = cameraToView(viewToCamera(v, size), size);
    near(back.cx, v.cx, 1e-6);
    near(back.cy, v.cy, 1e-6);
    near(back.s, v.s, 1e-9);
  });
  it("agrees with the renderer's own matrix for a square pinned frame", () => {
    // The renderer, with padding 0 and a square custom frame: X = W/2 + (min(W,H)/ratio) * (fx - x), with y flipped.
    const R = 2 * BBOX_HALF;
    const v: View = { cx: 400, cy: 250, s: 0.8 };
    const c = viewToCamera(v, size);
    const world = { x: 900, y: 700 };
    const fx = 0.5 + world.x / R;
    const fy = 0.5 + -world.y / R;
    const k = Math.min(size.w, size.h) / c.ratio;
    const X = size.w / 2 + k * (fx - c.x);
    const Y = size.h / 2 - k * (fy - c.y);
    const p = worldToScreen(v, size, world);
    near(X, p.x, 1e-6);
    near(Y, p.y, 1e-6);
  });
});

describe("viewportFits", () => {
  const b = content(4, 4);
  it("is true when the whole content is on screen", () => {
    expect(viewportFits({ cx: (b.x0 + b.x1) / 2, cy: (b.y0 + b.y1) / 2, s: 1 }, { w: 3000, h: 2000 }, b)).toBe(true);
  });
  it("is false when part of it is off screen", () => {
    expect(viewportFits({ cx: 0, cy: 0, s: 1 }, { w: 400, h: 300 }, b)).toBe(false);
  });
});

describe("a pad with more room at the left", () => {
  const s: Size = { w: 1400, h: 700 };
  it("centres the content between the left room and the right room", () => {
    const b = content(2, 2);
    const v = fitView(b, s, { x: 20, left: 60, top: 56, bottom: 32 });
    const l = worldToScreen(v, s, { x: b.x0, y: 0 }).x;
    const r = worldToScreen(v, s, { x: b.x1, y: 0 }).x;
    near(l - 60, 1400 - 20 - r, 1e-6);
  });
});

describe("minScaleFor", () => {
  const s: Size = { w: 1400, h: 700 };
  it("is 0.6 of the fit", () => {
    const b = content(4, 40);
    near(minScaleFor(b, s, PAD), fitView(b, s, PAD).s * 0.6, 1e-12);
  });
  it("never goes below the lowest scale", () => {
    expect(minScaleFor(content(4, 4000000), s, PAD)).toBe(MIN_SCALE);
    expect(minScaleFor(null, s, PAD)).toBe(MIN_SCALE);
  });
});

describe("zoom is capped at 1:1, so that a card never grows past its size", () => {
  it("has a largest scale of one", () => {
    expect(MAX_SCALE).toBe(1);
    expect(zoomAt({ cx: 0, cy: 0, s: 1 }, size, 1.4, { x: 10, y: 10 }).s).toBe(1);
  });
});

describe("autoView: the view after the canvas changed size while the person has not moved it", () => {
  const pad = { x: 24, left: 56, top: 52, bottom: 32 };
  const bounds = { x0: 0, y0: 0, x1: 4000, y1: 3000 };
  const small: Size = { w: 700, h: 500 };
  const fit = fitView(bounds, small, pad);
  it("is the fit when the graph was shapes before (nothing to keep)", () => {
    expect(autoView({ fit, floor: 0.5, wasCards: false, selected: null, size: small, pad })).toEqual(fit);
  });
  it("is the fit when the fit is large enough to keep the cards", () => {
    const big = fitView({ x0: 0, y0: 0, x1: 600, y1: 400 }, size, pad);
    expect(big.s).toBeGreaterThan(0.5);
    expect(autoView({ fit: big, floor: 0.5, wasCards: true, selected: null, size, pad })).toEqual(big);
  });
  it("keeps the floor scale, and so the cards, when the fit would be smaller", () => {
    const v = autoView({ fit, floor: 0.5, wasCards: true, selected: null, size: small, pad });
    expect(v.s).toBe(0.5);
  });
  it("puts the selected card in the middle of the room that is left", () => {
    const sel = { x: 1234, y: 777 };
    const v = autoView({ fit, floor: 0.5, wasCards: true, selected: sel, size: small, pad });
    const at = worldToScreen(v, small, sel);
    const mid = { x: (pad.left + small.w - pad.x) / 2, y: (pad.top + small.h - pad.bottom) / 2 };
    near(at.x, mid.x, 1e-6);
    near(at.y, mid.y, 1e-6);
  });
});

describe("avoidShift: a card must not stay under the map", () => {
  const box = { x0: 700, y0: 380, x1: 888, y1: 508 };
  it("is zero when the card is clear of the box", () => {
    expect(avoidShift({ x: 300, y: 200 }, { w: 84, h: 13 }, box, { x0: 56, y0: 52, x1: 1000, y1: 560 })).toEqual({ dx: 0, dy: 0 });
  });
  it("moves the card by the shorter way, up or left, until it is clear", () => {
    const s = avoidShift({ x: 720, y: 400 }, { w: 84, h: 13 }, box, { x0: 56, y0: 52, x1: 1000, y1: 560 });
    const x = 720 + s.dx;
    const y = 400 + s.dy;
    const clearX = x + 84 <= box.x0 || x - 84 >= box.x1;
    const clearY = y + 13 <= box.y0 || y - 13 >= box.y1;
    expect(clearX || clearY).toBe(true);
    expect(Math.abs(s.dx) + Math.abs(s.dy)).toBeLessThan(120);
  });
  it("does not push a card out of the safe area", () => {
    const s = avoidShift({ x: 150, y: 400 }, { w: 84, h: 13 }, { x0: 60, y0: 380, x1: 888, y1: 508 }, { x0: 56, y0: 52, x1: 1000, y1: 560 });
    expect(150 + s.dx - 84).toBeGreaterThanOrEqual(56 - 1e-9);
  });
});
