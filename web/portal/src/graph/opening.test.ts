import { describe, expect, it } from "vitest";
import { kase } from "../fixtures";
import { buildActivityModel } from "./activityModel";
import { layoutActivity } from "./activityLayout";
import { indexActivity, selectActivity } from "./activityView";
import { boundsOfSlots, defaultView, openingView, PAD, safeRect, type Size } from "./camera";
import { CARD_W, COL_W, ROW_H } from "./layout";
import { LOD, decideMode } from "./lod";
import { mockDoc, SPEC_HUGE, SPEC_SMALL } from "./mockDoc";

const all = new Set(["critical", "high", "medium", "low", "info", "none"]);
function activity(spec = SPEC_SMALL) {
  const doc = mockDoc(spec);
  const ix = indexActivity(doc);
  const model = buildActivityModel({ kase: kase(), doc }, ix, selectActivity(ix, { focus: { mode: "findings" }, severities: all, expanded: new Map(), reveal: new Set() }));
  const slots = layoutActivity(model, new Map());
  return { model, slots, bounds: boundsOfSlots(slots.values())! };
}
// The canvas of the workspace at 1440 x 900: with the inspector open it is about 804 wide; closed, about 1224. The graph is about 500 tall.
const WITH_INSPECTOR: Size = { w: 804, h: 500 };
const NO_INSPECTOR: Size = { w: 1224, h: 500 };

describe("why the small Activity case fell into shapes", () => {
  const { model, bounds } = activity();

  it("is a case of cards: a few dozen items, well inside the budget for cards", () => {
    expect(model.nodes.length).toBeLessThan(LOD.compactEnterCount);
  });

  it("had a fit scale below the one that compact cards need, when the inspector is open: six columns do not fit at that width", () => {
    const fit = defaultView(bounds, WITH_INSPECTOR, PAD);
    expect(fit.s).toBeLessThan(LOD.compactEnterScale);
    // So the level of detail chose shapes, though there was nothing to be afraid of in the count.
    expect(decideMode({ scale: fit.s, count: model.nodes.length }, null)).toBe("shapes");
  });
});

describe("openingView", () => {
  const { model, slots, bounds } = activity();
  const floor = LOD.compactEnterScale * 1.01;

  it("opens the small case as cards when the inspector is open", () => {
    const v = openingView({ bounds, size: WITH_INSPECTOR, pad: PAD, floor, cardable: true, selected: null });
    expect(v.s).toBeGreaterThanOrEqual(LOD.compactEnterScale);
    expect(decideMode({ scale: v.s, count: model.nodes.length }, null)).not.toBe("shapes");
  });

  it("opens it as cards without the inspector, with the whole graph in view", () => {
    const v = openingView({ bounds, size: NO_INSPECTOR, pad: PAD, floor, cardable: true, selected: null });
    expect(decideMode({ scale: v.s, count: model.nodes.length }, null)).not.toBe("shapes");
    expect(v).toEqual(defaultView(bounds, NO_INSPECTOR, PAD));
  });

  it("starts at the hosts and the first row when the graph is wider than the canvas", () => {
    const v = openingView({ bounds, size: WITH_INSPECTOR, pad: PAD, floor, cardable: true, selected: null });
    const r = safeRect(WITH_INSPECTOR, PAD);
    const left = WITH_INSPECTOR.w / 2 + v.s * (bounds.x0 - v.cx);
    const top = WITH_INSPECTOR.h / 2 + v.s * (bounds.y0 - v.cy);
    expect(left).toBeCloseTo(r.x0, 5);
    expect(top).toBeGreaterThanOrEqual(r.y0 - 1e-6);
  });

  it("starts at the last column, with the findings, when asked to anchor at the right", () => {
    const v = openingView({ bounds, size: WITH_INSPECTOR, pad: PAD, floor, cardable: true, selected: null, anchor: "right" });
    const r = safeRect(WITH_INSPECTOR, PAD);
    const right = WITH_INSPECTOR.w / 2 + v.s * (bounds.x1 - v.cx);
    // The last column is in view, whole, and the first column that is in view is not cut: a column starts at the left of the safe area.
    expect(right).toBeLessThanOrEqual(r.x1 + 1e-6);
    expect(right).toBeGreaterThan(r.x1 - COL_W * v.s);
    const x0 = WITH_INSPECTOR.w / 2 + v.s * (bounds.x0 - v.cx);
    const lane = (r.x0 - x0) / (COL_W * v.s);
    expect(Math.abs(lane - Math.round(lane))).toBeLessThan(1e-6);
    expect(v.s).toBeGreaterThanOrEqual(LOD.compactEnterScale);
  });

  it("centres on the selection when there is one", () => {
    const first = model.nodes.find((n) => n.kind === "finding")!;
    const s = slots.get(first.id)!;
    const p = { x: s.col * COL_W + CARD_W / 2, y: s.row * ROW_H };
    const v = openingView({ bounds, size: WITH_INSPECTOR, pad: PAD, floor, cardable: true, selected: p });
    const x = WITH_INSPECTOR.w / 2 + v.s * (p.x - v.cx);
    const r = safeRect(WITH_INSPECTOR, PAD);
    expect(x).toBeGreaterThanOrEqual(r.x0 - 1);
    expect(x).toBeLessThanOrEqual(r.x1 + 1);
  });

  it("still fits a graph that is not for cards, so a huge one opens as shapes", () => {
    const big = activity(SPEC_HUGE);
    const fit = defaultView(big.bounds, WITH_INSPECTOR, PAD);
    const v = openingView({ bounds: big.bounds, size: WITH_INSPECTOR, pad: PAD, floor, cardable: false, selected: null });
    expect(v).toEqual(fit);
  });
});
