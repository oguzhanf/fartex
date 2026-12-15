import cytoscape from "cytoscape";

export function createRenderer(host, size, color = "#3498db", theme) {
  let zoom, labels;
  const cy = cytoscape({
    container: host,
    renderer: { name: "canvas" },
    layout: { name: "preset", fit: false },
    userPanningEnabled: false, userZoomingEnabled: false, autoungrabify: true,
    style: theme ? [
      { selector:"node", style:{
        width:24, height:24, "background-color":"data(color)", color:theme.text,
        label:"data(label)", "text-valign":"bottom", "min-zoomed-font-size":0,
      } },
      { selector:"edge", style:{
        "curve-style":"bezier", "target-arrow-shape":"triangle", width:2,
        "line-color":"data(color)", "target-arrow-color":"data(color)", "line-style":"data(pattern)",
        color:theme.text, "min-zoomed-font-size":0, "text-rotation":"autorotate",
        "text-background-color":theme.bg, "text-background-opacity":1, "text-background-padding":1,
        "z-index":1,
      } },
      // Empty-string style overrides delete the bypass in Cytoscape 3.35.1.
      // Keep the data intact and apply the mapping only in the on state.
      { selector:"edge.captions", style:{ label:"data(label)" } },
    ] : [
      { selector: "node", style: { width: 24, height: 24, "background-color": "data(color)" } },
      { selector: "edge", style: { display: "none" } },
    ],
  });
  return {
    add(nodes, edges) {
      zoom = undefined;
      cy.add([
        ...nodes.map(n => ({ data: { id: n.id, color: n.color ?? color, ...(theme ? {label:n.label} : {}) }, position: { x: n.x, y: n.y } })),
        ...edges.map(({ id, source, target, label, path, certainty }) => ({ data: { id, source, target,
          ...(theme ? { label, color:path ? theme.accent : theme.edge,
            pattern:{observed:"solid", inferred:"dashed", possible:"dotted"}[certainty] } : {}) } })),
      ]);
    },
    render({ cx, cy: y, s }, labelsOn) {
      return new Promise(resolve => {
        if (theme && (zoom !== s || labels !== labelsOn)) {
          // Cytoscape font sizes are in model coordinates.
          if (zoom !== s) cy.nodes().style("font-size", 14/s);
          const edges = cy.edges();
          if (zoom !== s) edges.style("font-size", 12/s);
          if (zoom === undefined || labels !== labelsOn) edges.toggleClass("captions", labelsOn);
          zoom = s;
          labels = labelsOn;
        }
        cy.one("render", () => resolve());
        cy.viewport({ zoom: s, pan: { x: size.w / 2 - cx * s, y: size.h / 2 - y * s } });
        cy.forceRender();
      });
    },
    evidence() {
      const pan = cy.pan(), s = cy.zoom(), renderer = cy.renderer();
      // 3.35.1 Canvas has no public per-frame glyph ID list. Read its
      // post-render text geometry and the same size gate used by drawText.
      function geometry(el) {
        const rs = el._private.rscratch;
        if (!rs.labelWidth || !renderer.eleTextBiggerThanMin(el)) return null;
        const text = el.pstyle("label").value;
        return text ? { text, x:pan.x+s*rs.labelX, y:pan.y+s*rs.labelY,
          width:s*rs.labelWidth, height:s*el.pstyle("font-size").pfValue } : null;
      }
      return {
        source:"Cytoscape Canvas rendered label geometry and style, no glyph ID API",
        names:{ has:id => !!geometry(cy.getElementById(id)) },
        edge(id) {
          const edge = cy.getElementById(id);
          if (edge.empty() || !edge.visible() || edge._private.rscratch.badLine) return null;
          return { draw:geometry(edge) };
        },
      };
    },
    camera: () => ({ ...cy.pan(), zoom: cy.zoom() }),
    project: n => cy.getElementById(n.id).renderedPosition(),
    position: id => ({ ...cy.getElementById(id).position() }),
    close: () => cy.destroy(),
  };
}
