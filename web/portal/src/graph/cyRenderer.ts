import cytoscape from "cytoscape";
import type { P } from "./camera";
import { ARROW, ARROW_HALF_HEIGHT } from "./gutter";

export interface Dot {
  id: string;
  position: P;
  width: number;
  height: number;
  color: string;
  shape: string;
  border: string;
  pattern: string;
}

interface Line {
  path: P[];
  arrowHalfHeight?: number;
  trunk?: P[][];
  color: string;
  pattern: string;
  width: number;
}

// Cytoscape's straight edges and automatic endpoint clipping don't follow
// the card gutters. Paint each admitted path once, on the caption canvas.
export function paintLines(ctx: CanvasRenderingContext2D, lines: Line[], ratio: number) {
  ctx.save();
  ctx.setTransform(ratio, 0, 0, ratio, 0, 0);
  ctx.lineJoin = "round";
  function stroke(paths: P[][], { color, pattern, width }: Line) {
    ctx.strokeStyle = ctx.fillStyle = color;
    ctx.lineWidth = width;
    ctx.lineCap = pattern === "dotted" ? "round" : "butt";
    ctx.setLineDash(pattern === "dotted" ? [1, 4] : pattern === "dashed" ? [6, 4] : []);
    ctx.beginPath();
    for (const path of paths) {
      ctx.moveTo(path[0].x, path[0].y);
      for (let i = 1; i < path.length; i++) ctx.lineTo(path[i].x, path[i].y);
    }
    ctx.stroke();
  }
  // Use the weakest certainty on a common run. Each arrow and its branch
  // still use that assertion's own pattern, colour and hover emphasis.
  const trunks = new Map<P[][], Line>();
  const rank = (line: Line) => line.pattern === "dotted" ? 2 : line.pattern === "dashed" ? 1 : 0;
  for (const line of lines) {
    if (!line.trunk) continue;
    const previous = trunks.get(line.trunk);
    if (!previous || rank(line) > rank(previous)) trunks.set(line.trunk, line);
  }
  for (const [paths, style] of trunks) stroke(paths, style);
  for (const line of lines) {
    const { path, trunk, arrowHalfHeight = ARROW_HALF_HEIGHT } = line;
    stroke([trunk ? path.slice(-2) : path], line);
    const { x, y } = path[path.length - 1];
    const base = x + (path[path.length - 2].x < x ? -ARROW : ARROW);
    ctx.beginPath();
    ctx.moveTo(x, y);
    ctx.lineTo(base, y - arrowHalfHeight);
    ctx.lineTo(base, y + arrowHalfHeight);
    ctx.closePath();
    ctx.fill();
  }
  ctx.restore();
}

// The pinned Canvas renderer exposes renderTo in src/core/renderer.mjs,
// but 3.35.1 omits it from Core's declarations. Keep that dependency here.
interface CanvasCore extends cytoscape.Core {
  renderTo(ctx: CanvasRenderingContext2D, zoom: number, pan: P, ratio: number): void;
}

export function createRenderer() {
  // Supply Cytoscape's single positioning rule in app.css. Register that
  // stylesheet before construction so the library never injects inline CSS.
  const sheet = document.querySelector<HTMLLinkElement>('link[rel="stylesheet"][href^="/assets/index-"]');
  if (sheet && !sheet.id) sheet.id = "__________cytoscape_stylesheet";
  const cy = cytoscape({
    container: document.createElement("div"), layout: { name: "preset", fit: false },
    userZoomingEnabled: false, userPanningEnabled: false, autoungrabify: true,
    style: [
      { selector: "node", style: {
        width: "data(width)", height: "data(height)", shape: n => n.data("shape"),
        "background-color": "data(color)", "border-width": 1,
        "border-style": e => e.data("pattern"), "border-color": "data(border)",
      } },
    ],
  }) as unknown as CanvasCore;
  return {
    destroy: () => cy.destroy(),
    paint(ctx: CanvasRenderingContext2D, dots: Dot[], lines: Line[], ratio: number) {
      // One synchronous paint into the caption canvas. A delayed internal
      // Cytoscape refresh cannot expose a different frame underneath it.
      cy.batch(() => {
        const keep = new Set(dots.map(item => item.id));
        cy.elements().filter(item => !keep.has(item.id())).remove();
        for (const { position, ...data } of dots) {
          const node = cy.getElementById(data.id);
          if (!node.length) cy.add({ data, position });
          else {
            const current = node.position();
            if (position.x !== current.x || position.y !== current.y) node.position(position);
            if (Object.entries(data).some(([key, value]) => node.data(key) !== value)) node.data(data);
          }
        }
      });
      cy.elements().boundingBox();
      ctx.save();
      cy.renderTo(ctx, ratio, { x: 0, y: 0 }, 1);
      ctx.restore();
      paintLines(ctx, lines, ratio);
    },
  };
}
