import Graph from "graphology";
import { BBOX_HALF, viewToCamera } from "../camera";

// Keep the portal's square normalization even when the fixture is only partially
// loaded. The independent reference rectangle controls the view, never the data.
export function sigmaRenderer(Sigma, options, version) {
  return (host, size, color = "#3498db", theme) => {
    const graph = new Graph({ type: "directed", multi: true });
    const draws = new Map();
    const renderer = new Sigma(graph, host, options({
      stagePadding: 0,
      renderLabels: !!theme,
      renderEdgeLabels: !!theme,
      zoomToSizeRatioFunction: ratio => ratio * 2 * BBOX_HALF / Math.min(size.w, size.h),
    }, theme, draws));
    renderer.setCustomBBox({ x: [-BBOX_HALF, BBOX_HALF], y: [-BBOX_HALF, BBOX_HALF] });
    let dirty = false, labels;
    return {
      add(nodes, edges, initialLabels = true) {
        // Sigma 3 cannot repaint a bulk update until its first refresh has
        // assigned program indices. Seed the button state on insertion.
        labels ??= initialLabels;
        for (const n of nodes) graph.addNode(n.id, {
          x: n.x, y: -n.y, size: 12, color: n.color ?? color,
          ...(theme ? { label:n.label, forceLabel:true } : {}),
        });
        // Sigma 4 does not map Graphology's hidden flag to its visibility state.
        if (theme || version === 3) for (const e of edges)
          graph.addDirectedEdgeWithKey(e.id, e.source, e.target, theme ? {
            label:labels ? e.label : "", caption:e.label,
            ...(version === 4 ? { captionPolicy:e.path ? "visible" : "auto" } : { forceLabel:true }),
            size:e.path ? 3 : 1.8, color:e.path ? theme.accent : theme.edge,
          } : { hidden:true });
        dirty = true;
      },
      render(view, labelsOn) {
        return new Promise(resolve => {
          if (theme && labels !== labelsOn) {
            labels = labelsOn;
            graph.updateEachEdgeAttributes((_, a) => ({ ...a, label:labels ? a.caption : "" }));
            dirty = true;
          }
          draws.clear();
          renderer.once("afterRender", () => resolve());
          renderer.getCamera().setState(viewToCamera(view, size));
          if (dirty) renderer.refresh();
          else renderer.scheduleRender();
          dirty = false;
        });
      },
      evidence() {
        const names = renderer.getNodeDisplayedLabels();
        const captions = renderer.getEdgeDisplayedLabels();
        return {
          source:version === 3 ? "Sigma 3 displayed IDs + Canvas fillText" : "Sigma 4 displayed IDs before WebGL clipping",
          names,
          edge(id, x, y) {
            const data = renderer.getEdgeDisplayData(id);
            if (!data || data.hidden || data.visibility === "hidden") return null;
            const text = captions.has(id) && data.label;
            const draw = !text ? null : version === 3 ? draws.get(id)
              : { x, y, text, height:12 };
            return { draw };
          },
        };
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
