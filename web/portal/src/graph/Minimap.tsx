/**
 * The map in the corner: a mark for each node in the colour of its kind, and a
 * rectangle for what the canvas shows. A click or a drag moves the camera. The
 * marks are drawn once for a layout; only the rectangle is drawn on each move.
 */
import { useEffect, useRef, useState } from "react";
import { useCommand } from "../commands";
import { Icon } from "../Icons";
import { showText } from "../text";
import { severityTone } from "../tone";
import type { P, Rect, Size, View } from "./camera";
import { viewportFits, visibleRect } from "./camera";
import type { GraphGeometry } from "./geometry";
import { CARD_H, CARD_W } from "./layout";
import { minimapFrame, minimapLook, minimapToWorld, worldToMinimap, type MinimapFrame } from "./minimapMath";
import type { GraphModel } from "./model";
import type { GraphTheme } from "./theme";

export const MINIMAP_W = 168;
export const MINIMAP_H = 34;
const PAD = 3;

export interface MinimapHandle {
  /** Draw the rectangle for this view. Hides the map when everything is on screen. */
  draw: (v: View, size: Size) => void;
  /** Where the map is on the canvas now, in pixels, or null while it is hidden or folded to a button. */
  box: () => Rect | null;
}

export function Minimap({
  geo,
  model,
  theme,
  shown,
  narrow,
  footprint,
  register,
  onMove,
}: {
  geo: GraphGeometry;
  model: GraphModel;
  theme: GraphTheme;
  /** Whether a node passes the filters. */
  shown: (i: number) => boolean;
  /** The canvas is narrow: the map is folded into a button until it is asked for. */
  narrow: boolean;
  /** Half the size of a card on the screen at this view, in pixels (it depends on the level of detail). */
  footprint: (v: View) => { w: number; h: number };
  register: (h: MinimapHandle | null) => void;
  /** Move the middle of the view to this world point. */
  onMove: (world: P) => void;
}) {
  const root = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const base = useRef<HTMLCanvasElement | null>(null);
  const frame = useRef<MinimapFrame | null>(null);
  const last = useRef<{ v: View; size: Size } | null>(null);
  const dragging = useRef(false);
  // The person's choice, or else the map is open on a wide canvas and folded on a narrow one.
  const [choice, setChoice] = useState<boolean | null>(null);
  const open = choice ?? !narrow;
  const openRef = useRef(open);
  openRef.current = open;
  const footRef = useRef(footprint);
  footRef.current = footprint;
  const shownBox = useRef<Rect | null>(null);
  // The m key shows or hides the map.
  useCommand("toggleMinimap", () => setChoice(!open));
  const dpr = typeof window === "undefined" ? 1 : Math.min(2, window.devicePixelRatio || 1);
  const onMoveRef = useRef(onMove);
  onMoveRef.current = onMove;

  // The marks.
  const bounds: Rect | null = geo.bounds;
  useEffect(() => {
    if (!bounds) return;
    const f = minimapFrame(bounds, MINIMAP_W, MINIMAP_H, PAD);
    frame.current = f;
    const off = document.createElement("canvas");
    off.width = MINIMAP_W * dpr;
    off.height = MINIMAP_H * dpr;
    const ctx = off.getContext("2d");
    if (ctx) {
      ctx.scale(dpr, dpr);
      for (let i = 0; i < geo.pts.length; i++) {
        if (!shown(i)) continue;
        const n = model.byId.get(geo.ids[i]);
        if (!n) continue;
        const p = worldToMinimap(f, geo.pts[i]);
        const sev = n.kind === "finding" ? severityTone(n.severity).tone : null;
        ctx.fillStyle = sev && sev !== "neutral" ? theme.tones[sev] : theme.kinds[n.kind];
        const w = Math.max(2, CARD_W * f.k);
        const h = Math.max(2, Math.min(CARD_H * f.k, 3.5));
        ctx.fillRect(p.x, p.y - h / 2, w, h);
      }
    }
    base.current = off;
    if (last.current) paint(last.current.v, last.current.size);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [geo, model, theme, shown, bounds, dpr]);

  const paint = (v: View, size: Size) => {
    last.current = { v, size };
    const el = canvas.current;
    const f = frame.current;
    if (!el || !f || !bounds) return;
    const fits = viewportFits(v, size, bounds);
    // A card under the map makes it faint until the pointer is on it, so that no card that is being read is covered.
    // The map has a dock of its own under the canvas: it is never over a card.
    const look = minimapLook({ fits, underBox: false, open: openRef.current });
    if (root.current) {
      root.current.hidden = look === "hidden";
      if (root.current.dataset.look !== look) root.current.dataset.look = look;
    }
    shownBox.current = null;
    if (fits) return;
    const ctx = el.getContext("2d");
    if (!ctx) return;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, MINIMAP_W, MINIMAP_H);
    if (base.current) ctx.drawImage(base.current, 0, 0, MINIMAP_W, MINIMAP_H);
    const r = visibleRect(v, size);
    const a = worldToMinimap(f, { x: r.x0, y: r.y0 });
    const b = worldToMinimap(f, { x: r.x1, y: r.y1 });
    ctx.fillStyle = theme.accent;
    ctx.globalAlpha = 0.12;
    ctx.fillRect(a.x, a.y, b.x - a.x, b.y - a.y);
    ctx.globalAlpha = 1;
    ctx.strokeStyle = theme.accent;
    ctx.lineWidth = 1.25;
    ctx.strokeRect(a.x + 0.5, a.y + 0.5, b.x - a.x - 1, b.y - a.y - 1);
  };
  const paintRef = useRef(paint);
  paintRef.current = paint;

  useEffect(() => {
    register({ draw: (v, size) => paintRef.current(v, size), box: () => shownBox.current });
    return () => register(null);
  }, [register]);

  // Folding or opening the map changes how it looks at once, without a move of the view.
  useEffect(() => {
    if (last.current) paintRef.current(last.current.v, last.current.size);
  }, [open]);

  const at = (e: React.PointerEvent): P | null => {
    const f = frame.current;
    const el = canvas.current;
    if (!f || !el) return null;
    const box = el.getBoundingClientRect();
    return minimapToWorld(f, { x: ((e.clientX - box.left) / box.width) * MINIMAP_W, y: ((e.clientY - box.top) / box.height) * MINIMAP_H });
  };

  return (
    <div ref={root} className={open ? "graph-minimap graph-ui" : "graph-minimap folded graph-ui"} hidden>
      <button
        type="button"
        className="icon-btn graph-minimap-btn"
        aria-label={showText(open ? "Hide the map" : "Show the map")}
        title={showText(open ? "Hide the map" : "Show the map")}
        aria-pressed={open}
        onClick={() => setChoice(!open)}
      >
        <Icon name="map" size={14} />
      </button>
      <canvas
        hidden={!open}
        aria-hidden="true"
        ref={canvas}
        width={MINIMAP_W * dpr}
        height={MINIMAP_H * dpr}
        onPointerDown={(e) => {
          e.currentTarget.setPointerCapture(e.pointerId);
          dragging.current = true;
          const w = at(e);
          if (w) onMoveRef.current(w);
        }}
        onPointerMove={(e) => {
          if (!dragging.current) return;
          const w = at(e);
          if (w) onMoveRef.current(w);
        }}
        onPointerUp={() => {
          dragging.current = false;
        }}
        onPointerCancel={() => {
          dragging.current = false;
        }}
      />
    </div>
  );
}
