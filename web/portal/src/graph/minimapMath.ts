/** The map of the whole graph: world to minimap pixels, and back. */
import { worldToScreen, type P, type Rect, type Size, type View } from "./camera";

export interface MinimapFrame {
  /** Minimap pixels per world unit. */
  k: number;
  ox: number;
  oy: number;
}

export function minimapFrame(bounds: Rect, w: number, h: number, pad: number): MinimapFrame {
  const cw = Math.max(1, bounds.x1 - bounds.x0);
  const ch = Math.max(1, bounds.y1 - bounds.y0);
  const k = Math.max(1e-6, Math.min((w - 2 * pad) / cw, (h - 2 * pad) / ch));
  return { k, ox: (w - cw * k) / 2 - bounds.x0 * k, oy: (h - ch * k) / 2 - bounds.y0 * k };
}

export function worldToMinimap(f: MinimapFrame, p: P): P {
  return { x: p.x * f.k + f.ox, y: p.y * f.k + f.oy };
}

export function minimapToWorld(f: MinimapFrame, p: P): P {
  return { x: (p.x - f.ox) / f.k, y: (p.y - f.oy) / f.k };
}

/** The map, in screen pixels of the canvas. */
export const MINIMAP_BOX = { w: 180, h: 152, margin: 12 } as const;

/** Where the map is in the canvas: the bottom right corner. */
export function minimapScreenBox(size: { w: number; h: number }): Rect {
  return { x0: size.w - MINIMAP_BOX.margin - MINIMAP_BOX.w, y0: size.h - MINIMAP_BOX.margin - MINIMAP_BOX.h, x1: size.w - MINIMAP_BOX.margin, y1: size.h - MINIMAP_BOX.margin };
}

export type MinimapLook = "hidden" | "clear" | "faint" | "folded";

/**
 * How the map looks. Nothing when the whole graph is in view. When a card lies under it, it is faint until the pointer
 * is on it, so it never hides a card that the person may be reading. When the room under it is free, it is clear.
 */
export function minimapLook(o: { fits: boolean; underBox: boolean; open: boolean }): MinimapLook {
  if (o.fits) return "hidden";
  if (!o.open) return "folded";
  return o.underBox ? "faint" : "clear";
}

/**
 * Whether the middle of some shown card, with its half size on the screen (`half`), is under `box` (screen pixels).
 * `points` are the left edge and the middle height of each card in the world; `cardW` is the width of a full card in the world.
 */
export function anyUnder(
  points: readonly P[],
  shown: (i: number) => boolean,
  v: View,
  size: Size,
  box: Rect,
  half: { w: number; h: number },
  cardW: number,
): boolean {
  for (let i = 0; i < points.length; i++) {
    const c = worldToScreen(v, size, { x: points[i].x + cardW / 2, y: points[i].y });
    if (c.x + half.w <= box.x0 || c.x - half.w >= box.x1 || c.y + half.h <= box.y0 || c.y - half.h >= box.y1) continue;
    if (shown(i)) return true;
  }
  return false;
}
