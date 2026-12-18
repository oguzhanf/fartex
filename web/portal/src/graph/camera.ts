/**
 * The camera, as plain numbers. A view is the world point at the middle of the
 * canvas and a scale in pixels per world unit. World units are CSS pixels at 1:1,
 * so a card is 190 by 52 at scale 1. The renderer's own camera is set from a
 * view, never the other way round, so everything that sits over it (the cards,
 * the headers, the minimap) uses the same numbers in the same frame.
 */
import { CARD_H, CARD_W, COL_W, ROW_H, GUTTER, slotToXY, type Slot } from "./layout";
import { LOD } from "./lod";

export interface View {
  /** The world point at the middle of the canvas. */
  cx: number;
  cy: number;
  /** Pixels per world unit. */
  s: number;
  /** A small Activity graph can open above the normal zoom limit. */
  maxScale?: number;
  /** Compact cards can use surplus width in Trail or height in Activity. */
  spread?: number;
}
export interface Size {
  w: number;
  h: number;
}
export interface P {
  x: number;
  y: number;
}
export interface Rect {
  x0: number;
  y0: number;
  x1: number;
  y1: number;
}
export interface Pad {
  /** Room at the right, and at the left too if `left` is not given. */
  x: number;
  /** Room at the left, for the zoom buttons. */
  left?: number;
  top: number;
  bottom: number;
}

/**
 * Room around the content at the default view: the sides, the header band, the bottom. The zoom buttons and the map are not
 * in the canvas: they stand in a dock under it (see GraphView), so no card is ever under them.
 */
export const PAD: Pad = { x: 24, left: 24, top: 46, bottom: 14 };

export const MIN_SCALE = 0.001;
/** Default limit for ordinary views. */
export const MAX_SCALE = 1;
const SMALL_ACTIVITY_MAX = 1.25;

/** The renderer is given a fixed square frame, so that adding nodes never moves the view. */
export const BBOX_HALF = 8192;
const R = 2 * BBOX_HALF;

const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v));

const ACTIVITY_ROW_SCALE = 52 / ROW_H;

export function horizontalScale(v: View) {
  if (v.spread !== undefined && v.spread < 1) {
    // Return to uniform scaling before a zoom can reveal full-size cards.
    const remaining = clamp((LOD.cardsLeaveScale - v.s) / (LOD.cardsLeaveScale - ACTIVITY_ROW_SCALE), 0, 1);
    return v.s * (1 - (1 - v.spread) * remaining);
  }
  return Math.max(v.s, Math.min(LOD.cardsLeaveScale, v.s * (v.spread ?? 1)));
}

/** Leave a channel above Activity for links that skip columns. Fit centres,
 * including half-row file offsets, since compact cards stay 26 CSS pixels high. */
export function spreadActivityRows(v: View, bounds: Rect, size: Size): View {
  // Full cards grow with the column pitch. Leave enough gutter for a
  // measured "logged on to" caption, arrow and padding, plus space above
  // the first row for the route that skips the middle column.
  if (bounds.x1 - bounds.x0 <= 2 * COL_W + CARD_W) {
    const full = fitView(bounds, size, { ...PAD, top: 80 }, SMALL_ACTIVITY_MAX);
    if (full.s * GUTTER >= 96) return { ...full, maxScale: SMALL_ACTIVITY_MAX };
  }
  const height = bounds.y1 - bounds.y0 - CARD_H;
  const top = Math.max(72, Math.min(151, size.h - 15 - height * (43 / ROW_H)));
  const s = Math.min(44 / ROW_H, (size.h - top - 15) / Math.max(ROW_H, height));
  if (s < LOD.compactEnterScale) return v;
  const first = Math.max(top, (size.h + 34 - height * s) / 2);
  return { ...v, s, spread: horizontalScale(v) / s, cy: bounds.y0 + CARD_H / 2 + (size.h / 2 - first) / s };
}

export function worldToScreen(v: View, size: Size, p: P): P {
  return { x: size.w / 2 + horizontalScale(v) * (p.x - v.cx), y: size.h / 2 + v.s * (p.y - v.cy) };
}

export function screenToWorld(v: View, size: Size, p: P): P {
  return { x: v.cx + (p.x - size.w / 2) / horizontalScale(v), y: v.cy + (p.y - size.h / 2) / v.s };
}

/** The world area that is on screen, grown by `margin` world units on every side. */
export function visibleRect(v: View, size: Size, margin = 0): Rect {
  const a = screenToWorld(v, size, { x: 0, y: 0 });
  const b = screenToWorld(v, size, { x: size.w, y: size.h });
  return { x0: a.x - margin, y0: a.y - margin, x1: b.x + margin, y1: b.y + margin };
}

/** Zoom by `factor` and keep the world point under `anchor` (a screen point) where it is. */
export function zoomAt(v: View, size: Size, factor: number, anchor: P): View {
  const s = clamp(v.s * factor, MIN_SCALE, v.maxScale ?? MAX_SCALE);
  const w = screenToWorld(v, size, anchor);
  const next = { ...v, s };
  return { ...next, cx: w.x - (anchor.x - size.w / 2) / horizontalScale(next), cy: w.y - (anchor.y - size.h / 2) / s };
}

/** A step cut short at the zoom limit must undo by the same amount. A pan, refit, wheel
 * or pinch produces a different view, so it cannot restore an old camera. */
export function createButtonZoom() {
  let capped: { before: View; after: View } | undefined;
  return (v: View, size: Size, direction: "in" | "out"): View => {
    const last = capped;
    capped = undefined;
    if (direction === "out" && v === last?.after) return last.before;
    const factor = direction === "in" ? 1.4 : 1 / 1.4;
    const next = zoomAt(v, size, factor, { x: size.w / 2, y: size.h / 2 });
    const limit = v.maxScale ?? MAX_SCALE;
    if (v.s < limit && v.s * factor > limit) capped = { before: v, after: next };
    return next;
  };
}

/** Move the content by (dx, dy) screen pixels. */
export function panBy(v: View, dx: number, dy: number): View {
  return { ...v, cx: v.cx - dx / horizontalScale(v), cy: v.cy - dy / v.s };
}

export function centerOn(v: View, p: P): View {
  return { ...v, cx: p.x, cy: p.y };
}

/** The box that holds every card of these slots. */
export function boundsOfSlots(slots: Iterable<Slot>): Rect | null {
  let r: Rect | null = null;
  for (const s of slots) {
    const { x, y } = slotToXY(s);
    if (!r) r = { x0: x, y0: y - CARD_H / 2, x1: x + CARD_W, y1: y + CARD_H / 2 };
    else {
      if (x < r.x0) r.x0 = x;
      if (x + CARD_W > r.x1) r.x1 = x + CARD_W;
      if (y - CARD_H / 2 < r.y0) r.y0 = y - CARD_H / 2;
      if (y + CARD_H / 2 > r.y1) r.y1 = y + CARD_H / 2;
    }
  }
  return r;
}

/** All of `bounds` on screen, centred in the canvas below the header band. */
export function fitView(bounds: Rect, size: Size, pad: Pad, maxScale = 1): View {
  const cw = Math.max(1, bounds.x1 - bounds.x0);
  const ch = Math.max(1, bounds.y1 - bounds.y0);
  const left = pad.left ?? pad.x;
  const availW = Math.max(1, size.w - left - pad.x);
  const availH = Math.max(1, size.h - pad.top - pad.bottom);
  const s = clamp(Math.min(availW / cw, availH / ch), MIN_SCALE, maxScale);
  const cx = (bounds.x0 + bounds.x1) / 2 - (left + availW / 2 - size.w / 2) / s;
  const cy = (bounds.y0 + bounds.y1) / 2 - (pad.top + availH / 2 - size.h / 2) / s;
  return { cx, cy, s };
}

/**
 * The view that a case opens with, and the one that a click on "fit" gives: all of the graph
 * in the canvas, whatever its size. The level of detail follows from the scale (see lod.ts).
 */
export function defaultView(bounds: Rect, size: Size, pad: Pad): View {
  return fitView(bounds, size, pad);
}

/** Counted captions need horizontal space. When height limits the Trail,
 * keep its normal vertical fit and widen only the gaps between columns. */
export function openSmallTrail(bounds: Rect, size: Size, selected: P | null, counted: boolean): View {
  const tall = (bounds.y1 - bounds.y0) * LOD.cardsEnterScale > size.h - PAD.top - PAD.bottom;
  const pad = { ...PAD, x: 16, left: 16 };
  const options = { bounds, size, selected, pad, cardable: true, anchor: "right" as const };
  if (tall) {
    const v = openingView({ ...options, floor: LOD.compactEnterScale });
    const spread = Math.max(1, (size.w - 2 * pad.x) / ((bounds.x1 - bounds.x0) * v.s));
    return { ...v, spread };
  }
  return counted ? openingView({ ...options, floor: 0.9, maxScale: 0.9 })
    : openingView({ ...options, floor: LOD.cardsEnterScale });
}

/**
 * The view that a graph opens with (a new case, a switch of view, a new focus). It is the fit, with one exception: a graph that
 * is for cards (`cardable`: few enough nodes) must not open as shapes only because it is wide. Then the scale is not below
 * `floor` (a little above the scale at which compact cards begin), and what does not fit is reached by a pan: the view starts at the
 * first column (or the last, with `anchor: "right"`) and the first row, or, when a card is selected, with that card in the middle of the canvas.
 */
export function openingView(o: { bounds: Rect; size: Size; pad: Pad; floor: number; cardable: boolean; selected: P | null; anchor?: "left" | "right"; maxScale?: number }): View {
  const fit = fitView(o.bounds, o.size, o.pad, o.maxScale);
  if (!o.cardable || fit.s >= o.floor) return fit;
  const s = o.floor;
  const r = safeRect(o.size, o.pad);
  const availW = r.x1 - r.x0;
  const availH = r.y1 - r.y0;
  if (o.selected) {
    const mid = { x: (r.x0 + r.x1) / 2, y: (r.y0 + r.y1) / 2 };
    return { cx: o.selected.x - (mid.x - o.size.w / 2) / s, cy: o.selected.y - (mid.y - o.size.h / 2) / s, s };
  }
  const bw = (o.bounds.x1 - o.bounds.x0) * s;
  const bh = (o.bounds.y1 - o.bounds.y0) * s;
  // Left edge of the content at the left of the safe area when it is wider; in the middle when it is not. The same for the top.
  // The Activity view anchors at the right: its last column is the findings, which is what a person reads first.
  let left = bw >= availW ? r.x0 : r.x0 + (availW - bw) / 2;
  if (bw >= availW && o.anchor === "right") {
    // Whole columns only: the first column in view starts at the left of the safe area, and the last column is in view.
    const step = COL_W * s;
    const columns = Math.max(1, Math.round((bw + GUTTER * s) / step));
    const inView = Math.max(1, Math.floor((availW + GUTTER * s) / step));
    left = r.x0 - Math.max(0, columns - inView) * step;
  }
  const top = bh >= availH ? r.y0 : r.y0 + (availH - bh) / 2;
  return { cx: o.bounds.x0 + (o.size.w / 2 - left) / s, cy: o.bounds.y0 + (o.size.h / 2 - top) / s, s };
}

/** The part of the canvas that content may use: what is left after the room kept for the buttons and the headers. */
export function safeRect(size: Size, pad: Pad): Rect {
  return { x0: pad.left ?? pad.x, y0: pad.top, x1: size.w - pad.x, y1: size.h - pad.bottom };
}

/**
 * The view that brings a card into the safe area with the smallest move, or null when all of it is already there.
 * `p` is the middle of the card in the world and `half` is half its size on the screen, in pixels, so it is right
 * for a full card (which scales with the view), a compact card and a shape. On an axis where the card is bigger
 * than the safe area, it is centred.
 */
export function panIntoView(v: View, size: Size, pad: Pad, p: P, half: { w: number; h: number }, margin = 16): View | null {
  const r = safeRect(size, pad);
  const at = worldToScreen(v, size, p);
  const axis = (c: number, h: number, lo: number, hi: number): number => {
    const l = lo + margin;
    const u = hi - margin;
    if (2 * h >= u - l) return (l + u) / 2 - c;
    if (c - h < l) return l - (c - h);
    if (c + h > u) return u - (c + h);
    return 0;
  };
  const dx = axis(at.x, half.w, r.x0, r.x1);
  const dy = axis(at.y, half.h, r.y0, r.y1);
  if (Math.abs(dx) < 1e-9 && Math.abs(dy) < 1e-9) return null;
  return panBy(v, dx, dy);
}

/** The smallest scale that a zoom may reach: 0.6 of the fit, so that the graph never shrinks to a speck. */
export function minScaleFor(bounds: Rect | null, size: Size, pad: Pad): number {
  if (!bounds) return MIN_SCALE;
  return Math.max(MIN_SCALE, fitView(bounds, size, pad).s * 0.6);
}

/** Whether all of `bounds` is on screen. The minimap is hidden then. */
export function viewportFits(v: View, size: Size, bounds: Rect): boolean {
  const r = visibleRect(v, size);
  return bounds.x0 >= r.x0 && bounds.x1 <= r.x1 && bounds.y0 >= r.y0 && bounds.y1 <= r.y1;
}

export interface CameraState {
  x: number;
  y: number;
  ratio: number;
}

/**
 * The renderer's camera for a view. The renderer is given a square frame from
 * -BBOX_HALF to BBOX_HALF on both axes and no padding, so a point at graph
 * position g is at (0.5 + g / R) in its own frame, and one camera ratio is
 * `min(w, h) / (s * R)`. The graph y axis points up, the world y axis points down.
 */
export function viewToCamera(v: View, size: Size): CameraState {
  return { x: 0.5 + v.cx / R, y: 0.5 - v.cy / R, ratio: Math.min(size.w, size.h) / (v.s * R) };
}

export function cameraToView(c: CameraState, size: Size): View {
  return { cx: (c.x - 0.5) * R, cy: -(c.y - 0.5) * R, s: Math.min(size.w, size.h) / (c.ratio * R) };
}


/**
 * The view for a canvas that changed size while the person has not moved the view (the inspector opened, the panel was
 * resized). A graph that showed cards keeps them: the scale does not fall below `floor`, and the view is centred on the
 * selected card, or else on the graph. A graph that showed shapes simply fits again.
 */
export function autoView(o: { fit: View; floor: number; wasCards: boolean; selected: P | null; size: Size; pad: Pad }): View {
  const { fit, floor, size, pad } = o;
  if (!o.wasCards || fit.s >= floor) return fit;
  const s = floor;
  const r = safeRect(size, pad);
  const mid = { x: (r.x0 + r.x1) / 2, y: (r.y0 + r.y1) / 2 };
  const at = o.selected ?? { x: fit.cx + (mid.x - size.w / 2) / fit.s, y: fit.cy + (mid.y - size.h / 2) / fit.s };
  return { cx: at.x - (mid.x - size.w / 2) / s, cy: at.y - (mid.y - size.h / 2) / s, s };
}

/**
 * How far a card (its middle `c` and half size `half`, in screen pixels) must move so that it does not lie under `box`
 * (the map). It goes the shorter way, left or up, and never out of `safe`. Zero when it is clear already.
 */
export function avoidShift(c: P, half: { w: number; h: number }, box: Rect, safe: Rect): { dx: number; dy: number } {
  const overlapX = c.x + half.w > box.x0 && c.x - half.w < box.x1;
  const overlapY = c.y + half.h > box.y0 && c.y - half.h < box.y1;
  if (!overlapX || !overlapY) return { dx: 0, dy: 0 };
  const left = box.x0 - (c.x + half.w);
  const up = box.y0 - (c.y + half.h);
  const maxLeft = safe.x0 - (c.x - half.w);
  const maxUp = safe.y0 - (c.y - half.h);
  const canLeft = left >= maxLeft;
  const canUp = up >= maxUp;
  if (canLeft && (!canUp || Math.abs(left) <= Math.abs(up))) return { dx: left, dy: 0 };
  if (canUp) return { dx: 0, dy: up };
  return { dx: Math.max(left, maxLeft), dy: 0 };
}
