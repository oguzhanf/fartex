/**
 * Labels of the shapes, zoomed out. There is room for few of them, so they compete:
 * the labels are taken in order of priority, and a label that would cover one that is
 * already placed is left out. Pure, so that it can be tested; the graph draws the result.
 */

/** The font of a label, in pixels: no text in the graph is smaller than 11. */
export const LABEL_FONT_PX = 12;
const PAD = 3;
const GAP = 5;
const HEIGHT = LABEL_FONT_PX + 4;
/** Two boxes closer than this do not count as apart. */
const SEPARATION = 2;
const CELL = 64;

export interface LabelCandidate {
  id: string;
  /** The centre of the node on the screen. */
  x: number;
  y: number;
  /** The radius of the node on the screen. */
  r: number;
  /** The width of the text, measured. */
  w: number;
  /** Relationship labels are centred on their line and can wrap in a narrow gutter. */
  centred?: boolean;
  height?: number;
  priority: number;
}

export interface LabelBox {
  x0: number;
  y0: number;
  x1: number;
  y1: number;
}

export interface PriorityInput {
  selected: boolean;
  hovered: boolean;
  /** A hit of the graph search. */
  matched: boolean;
  /** On the path of the selected node. */
  related: boolean;
  severity: string | null;
  /** A collection that is running. */
  pulse: boolean;
  /** How many edges the node has. */
  degree: number;
}

/** Hovered, selected, found, on the path, critical, high, running; then the rest by how many edges they have. */
export function labelPriority(n: PriorityInput): number {
  if (n.hovered) return 10000;
  if (n.selected) return 9000;
  if (n.matched) return 8000;
  if (n.related) return 7000;
  if (n.severity === "critical") return 6000;
  if (n.severity === "high") return 5500;
  if (n.pulse) return 5000;
  return Math.min(Math.max(0, n.degree), 4000);
}

export function labelBox(c: LabelCandidate, side: "right" | "left" = "right"): LabelBox {
  const h = c.height ?? HEIGHT;
  const y0 = c.y - h / 2;
  if (c.centred) return { x0: c.x - c.w / 2 - PAD, y0, x1: c.x + c.w / 2 + PAD, y1: y0 + h };
  if (side === "right") {
    const x0 = c.x + c.r + GAP - PAD;
    return { x0, y0, x1: x0 + c.w + 2 * PAD, y1: y0 + HEIGHT };
  }
  const x1 = c.x - c.r - GAP + PAD;
  return { x0: x1 - c.w - 2 * PAD, y0, x1, y1: y0 + HEIGHT };
}

const inside = (b: LabelBox, w: number, h: number) => b.x0 >= 0 && b.y0 >= 0 && b.x1 <= w && b.y1 <= h;

export interface Placed {
  id: string;
  side: "right" | "left";
  box: LabelBox;
}

/**
 * The labels to draw, in order of priority, and where. A label is on the right of its node, or on
 * the left when the right is outside the canvas. A tie goes to the candidate that comes first.
 */
export function placeLabelsAt(cands: readonly LabelCandidate[], view: { w: number; h: number }, opts: { max?: number; occupied?: readonly LabelBox[] } = {}): Placed[] {
  const max = opts.max ?? 120;
  const order = cands.map((c, i) => ({ c, i })).sort((a, b) => b.c.priority - a.c.priority || a.i - b.i);
  const cells = new Map<number, LabelBox[]>();
  const key = (cx: number, cy: number) => cx * 100003 + cy;
  const free = (b: LabelBox): boolean => {
    for (let cx = Math.floor((b.x0 - SEPARATION) / CELL); cx <= Math.floor((b.x1 + SEPARATION) / CELL); cx++) {
      for (let cy = Math.floor((b.y0 - SEPARATION) / CELL); cy <= Math.floor((b.y1 + SEPARATION) / CELL); cy++) {
        for (const o of cells.get(key(cx, cy)) ?? []) {
          if (b.x0 < o.x1 + SEPARATION && o.x0 < b.x1 + SEPARATION && b.y0 < o.y1 + SEPARATION && o.y0 < b.y1 + SEPARATION) return false;
        }
      }
    }
    return true;
  };
  const add = (b: LabelBox) => {
    for (let cx = Math.floor(b.x0 / CELL); cx <= Math.floor(b.x1 / CELL); cx++) {
      for (let cy = Math.floor(b.y0 / CELL); cy <= Math.floor(b.y1 / CELL); cy++) {
        const k = key(cx, cy);
        const l = cells.get(k);
        if (l) l.push(b);
        else cells.set(k, [b]);
      }
    }
  };
  for (const box of opts.occupied ?? []) add(box);
  const out: Placed[] = [];
  for (const { c } of order) {
    if (out.length >= max) break;
    // On the right of the node; on the left only when the right is outside the canvas. Never on top of another label.
    let side: "right" | "left" = "right";
    let box = labelBox(c, side);
    if (!inside(box, view.w, view.h)) {
      side = "left";
      box = labelBox(c, side);
      if (!inside(box, view.w, view.h)) continue;
    }
    if (!free(box)) continue;
    add(box);
    out.push({ id: c.id, side, box });
  }
  return out;
}

export function placeLabels(cands: readonly LabelCandidate[], view: { w: number; h: number }, opts: { max?: number } = {}): string[] {
  return placeLabelsAt(cands, view, opts).map((p) => p.id);
}
