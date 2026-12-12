/**
 * Level of detail, in three levels.
 *
 * - Full cards (190 x 52 world units, scaled with the view) when the text in them
 *   would be at least 11 px on screen.
 * - Compact cards (about 132 x 26 px, the same size at every scale) when the grid at the
 *   current scale leaves at least about 140 x 30 px for each node slot.
 * - Shapes (drawn by the renderer) when the slots are smaller than that, or when
 *   there are more nodes in view than the page can hold as elements.
 *
 * Each level has an enter threshold and a leave threshold, so a view that sits on a
 * line does not flip back and forth. No text in the graph is ever smaller than 11 px.
 */
import { CARD_H, CARD_W, COL_W, ROW_H } from "./layout";
import { compactLevel } from "./route";

export type Mode = "cards" | "compact" | "shapes";

/** The smallest text that the graph shows, in pixels on the screen. */
export const MIN_TEXT_PX = 11;
/** The smallest font inside a full card, in world pixels (the style sheet holds the same number). */
export const CARD_TEXT_PX = 12;
/** A compact card, in screen pixels at every scale. */
export const COMPACT_CARD = { w: 132, h: 26 } as const;
/** What a compact card wants for each slot, in screen pixels. */
export const COMPACT_SLOT = { w: 140, h: 30 } as const;
/** The room that must stay between two compact cards before they would touch, in pixels. */
const COMPACT_GAP = { w: 4, h: 3 } as const;

export const LOD = {
  /** Scale at or above which compact cards turn into full cards. */
  cardsEnterScale: 0.96,
  /** Scale below which full cards turn into compact ones: the text is 11 px here. */
  cardsLeaveScale: MIN_TEXT_PX / CARD_TEXT_PX,
  /** Scale at or above which shapes turn into compact cards: 140 x 30 px for a slot. */
  compactEnterScale: Math.max(COMPACT_SLOT.w / COL_W, COMPACT_SLOT.h / ROW_H),
  /** Scale below which compact cards turn into shapes: the cards would almost touch. */
  compactLeaveScale: Math.max((COMPACT_CARD.w + COMPACT_GAP.w) / COL_W, (COMPACT_CARD.h + COMPACT_GAP.h) / ROW_H),
  /** Nodes in view at or below which compact cards turn into full cards, and above which full cards turn into compact ones. */
  cardsEnterCount: 120,
  cardsLeaveCount: 150,
  /** The same for compact cards and shapes: a compact card is three elements. */
  compactEnterCount: 320,
  compactLeaveCount: 400,
} as const;

export interface LodInput {
  /** Pixels per world unit. */
  scale: number;
  /** Cards that would be in view. */
  count: number;
}

/** Half the size of a node on the screen, in pixels, for the move that brings it into view. */
export function halfFootprint(mode: Mode, scale: number): { w: number; h: number } {
  if (mode === "cards") return { w: (CARD_W * scale) / 2, h: (CARD_H * scale) / 2 };
  if (mode === "compact") return { w: compactLevel(scale).width / 2, h: COMPACT_CARD.h / 2 };
  return { w: 12, h: 12 };
}

/** Whether a compact card has its room (about 140 x 30 px) in each slot at this scale. */
export const compactSlotFits = (scale: number): boolean => COL_W * scale >= COMPACT_SLOT.w && ROW_H * scale >= COMPACT_SLOT.h;

export function decideMode({ scale, count }: LodInput, prev: Mode | null): Mode {
  const full = prev === "cards" ? scale >= LOD.cardsLeaveScale && count <= LOD.cardsLeaveCount : scale >= LOD.cardsEnterScale && count <= LOD.cardsEnterCount;
  if (full) return "cards";
  const compact =
    prev === "compact" || prev === "cards"
      ? scale >= LOD.compactLeaveScale && count <= LOD.compactLeaveCount
      : scale >= LOD.compactEnterScale && count <= LOD.compactEnterCount;
  return compact ? "compact" : "shapes";
}

export interface Box {
  x0: number;
  y0: number;
  x1: number;
  y1: number;
}

/**
 * The indexes of the cards that touch `rect`. A point is the left edge and the
 * vertical middle of its card, which is `w` wide and `h` tall.
 */
export function visibleIndices(points: readonly { x: number; y: number }[], rect: Box, w: number, h: number): number[] {
  const out: number[] = [];
  const hh = h / 2;
  for (let i = 0; i < points.length; i++) {
    const p = points[i];
    if (p.x + w >= rect.x0 && p.x <= rect.x1 && p.y + hh >= rect.y0 && p.y - hh <= rect.y1) out.push(i);
  }
  return out;
}

/**
 * Keep the clock of each new node that is in view. A node that stays in view for
 * `holdMs` is returned, and the caller marks it as seen. A node that leaves the
 * view, or is no longer new, starts again.
 */
export function trackFresh(since: Map<string, number>, fresh: ReadonlySet<string>, inView: ReadonlySet<string>, now: number, holdMs: number): string[] {
  for (const id of [...since.keys()]) if (!fresh.has(id) || !inView.has(id)) since.delete(id);
  const done: string[] = [];
  for (const id of fresh) {
    if (!inView.has(id)) continue;
    const t = since.get(id);
    if (t === undefined) since.set(id, now);
    else if (now - t >= holdMs) done.push(id);
  }
  return done;
}

/** The first frame after the cards appear mounts this many, and each later frame this many more: no frame does all of the work. */
export const RAMP_FIRST = 40;
export const RAMP_STEP = 50;

/** How many cards to mount in the next frame, when `have` are mounted and `want` are needed. */
export const rampNext = (have: number, want: number): number => Math.min(want, have === 0 ? RAMP_FIRST : have + RAMP_STEP);

/** The `count` indexes whose cards are nearest to `centre` (a world point); all of them, in their order, when `count` covers them. */
export function rampTake(indexes: readonly number[], pts: readonly { x: number; y: number }[], centre: { x: number; y: number }, count: number): number[] {
  if (count >= indexes.length) return [...indexes];
  const d = (i: number) => (pts[i].x + CARD_W / 2 - centre.x) ** 2 + (pts[i].y - centre.y) ** 2;
  return [...indexes].sort((a, b) => d(a) - d(b)).slice(0, count);
}

/**
 * The indexes that still exist in a layout of `length` items. A new model (the other view, a refresh) can arrive one render
 * before the list of cards in view is made again from it: the old indexes must not be used on the new layout.
 */
export function inRange(indexes: readonly number[], length: number): readonly number[] {
  return indexes.every((i) => i < length) ? indexes : indexes.filter((i) => i < length);
}
