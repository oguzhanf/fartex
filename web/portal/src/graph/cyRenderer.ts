import cytoscape from "cytoscape";
import type { P } from "./camera";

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

export interface Line {
  id: string;
  source: string;
  target: string;
  color: string;
  pattern: string;
  width: number;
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
      { selector: "edge", style: {
        "curve-style": "straight", "line-color": "data(color)", width: "data(width)",
        "target-arrow-shape": "triangle", "target-arrow-color": "data(color)",
        "line-style": e => e.data("pattern"), "arrow-scale": 0.7,
      } },
    ],
  }) as unknown as CanvasCore;
  return {
    destroy: () => cy.destroy(),
    paint(ctx: CanvasRenderingContext2D, dots: Dot[], lines: Line[], ratio: number) {
      // One synchronous paint into the caption canvas. A delayed internal
      // Cytoscape refresh cannot expose a different frame underneath it.
      cy.batch(() => {
        const keep = new Set([...dots, ...lines].map(item => item.id));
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
        for (const data of lines) {
          const edge = cy.getElementById(data.id);
          if (edge.length && (edge.data("source") !== data.source || edge.data("target") !== data.target)) edge.remove();
          if (!edge.length || edge.removed()) cy.add({ data });
          else edge.data(data);
        }
      });
      cy.elements().boundingBox();
      ctx.save();
      cy.renderTo(ctx, ratio, { x: 0, y: 0 }, 1);
      ctx.restore();
    },
  };
}
