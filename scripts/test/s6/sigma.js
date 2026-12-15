import Graph from "graphology";
import { BBOX_HALF, viewToCamera } from "../camera";

// Keep the portal's square normalization even when the fixture is only partially
// loaded. The independent reference rectangle controls the view, never the data.
export function sigmaRenderer(Sigma, options) {
  return (host, size, color = "#3498db") => {
    const graph = new Graph({ type: "directed", multi: true });
    const renderer = new Sigma(graph, host, options({
      stagePadding: 0,
      renderLabels: false,
      renderEdgeLabels: false,
      zoomToSizeRatioFunction: ratio => ratio * 2 * BBOX_HALF / Math.min(size.w, size.h),
    }));
    renderer.setCustomBBox({ x: [-BBOX_HALF, BBOX_HALF], y: [-BBOX_HALF, BBOX_HALF] });
    let dirty = false;
    return {
      add(nodes, edges) {
        for (const n of nodes) graph.addNode(n.id, {
          x: n.x, y: -n.y, size: 12, color: n.color ?? color,
        });
        // Keep the directed multigraph, but only the shared layer paints edges.
        for (const e of edges) graph.addDirectedEdgeWithKey(e.id, e.source, e.target, { hidden: true });
        dirty = true;
      },
      render(view) {
        return new Promise(resolve => {
          renderer.once("afterRender", () => resolve());
          renderer.getCamera().setState(viewToCamera(view, size));
          if (dirty) renderer.refresh();
          else renderer.scheduleRender();
          dirty = false;
        });
      },
      camera: () => renderer.getCamera().getState(),
      project: n => renderer.graphToViewport({ x: n.x, y: -n.y }),
      position(id) {
        const n = graph.getNodeAttributes(id);
        return { x: n.x, y: -n.y };
      },
      close: () => renderer.kill(),
    };
  };
}
