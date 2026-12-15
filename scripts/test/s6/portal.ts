// In-image replacement for the Sigma 3 shape layer only. GraphView retains its
// camera, overlays, interaction controller, cards, filters and relationship tools.
import type Graph from "graphology";
import { worldToScreen, type View } from "../camera";
import { createRenderer } from "./renderer.js";

export type Display = { hidden?: boolean; color?: string; size?: number; type?: string; zIndex?: number };

export class PortalRenderer {
  private graph?: Graph;
  private renderer?: ReturnType<typeof createRenderer>;
  private lines = document.createElement("canvas");
  private view: View = { cx: 0, cy: 0, s: 1 };
  private readonly el: HTMLElement;
  private readonly node: (id: string) => Display;
  private readonly edge: (attr: Record<string, unknown>) => Display;

  constructor(el: HTMLElement, node: (id: string) => Display, edge: (attr: Record<string, unknown>) => Display) {
    this.el = el;
    this.node = node;
    this.edge = edge;
    this.lines.style.cssText = "position:absolute;inset:0;pointer-events:none";
  }

  setGraph(graph: Graph) { this.graph = graph; this.refresh(); }
  resize() { this.refresh(); }
  scheduleRender() { this.paint(this.view); }
  kill() { this.renderer?.close(); this.lines.remove(); }

  refresh() {
    const graph = this.graph;
    const w = this.el.clientWidth, h = this.el.clientHeight;
    if (!graph || !w || !h) return;
    this.kill();
    const nodes = graph.nodes().filter(id => !this.node(id).hidden).map(id => ({
      id, x: graph.getNodeAttribute(id, "x"), y: -graph.getNodeAttribute(id, "y"), color: this.node(id).color,
    }));
    this.renderer = createRenderer(this.el, {w,h}, "#3498db");
    this.renderer.add(nodes, []);
    this.lines.width = w;
    this.lines.height = h;
    this.el.prepend(this.lines);
    this.paint(this.view);
  }

  paint(view: View) {
    this.view = view;
    const graph = this.graph;
    const ctx = this.lines.getContext("2d");
    if (!graph || !ctx || !this.renderer) return;
    const size = { w: this.lines.width, h: this.lines.height };
    ctx.clearRect(0, 0, size.w, size.h);
    graph.forEachEdge((_, attr, src, dst, a, b) => {
      const style = this.edge(attr);
      if (style.hidden || this.node(src).hidden || this.node(dst).hidden) return;
      const p = worldToScreen(view, size, {x:a.x, y:-a.y});
      const q = worldToScreen(view, size, {x:b.x, y:-b.y});
      ctx.strokeStyle = style.color ?? "#888";
      ctx.lineWidth = style.size ?? 1;
      ctx.beginPath();
      ctx.moveTo(p.x,p.y);
      ctx.lineTo(q.x,q.y);
      ctx.stroke();
    });
    void this.renderer.render(view);
  }
}
