import cytoscape from "cytoscape";

export function createRenderer(host, size, color = "#3498db") {
  const cy = cytoscape({
    container: host,
    renderer: { name: "canvas" },
    layout: { name: "preset", fit: false },
    userPanningEnabled: false, userZoomingEnabled: false, autoungrabify: true,
    style: [
      { selector: "node", style: { width: 24, height: 24, "background-color": "data(color)" } },
      { selector: "edge", style: { display: "none" } },
    ],
  });
  return {
    add(nodes, edges) {
      cy.add([
        ...nodes.map(n => ({ data: { id: n.id, color: n.color ?? color }, position: { x: n.x, y: n.y } })),
        ...edges.map(({ id, source, target }) => ({ data: { id, source, target } })),
      ]);
    },
    render({ cx, cy: y, s }) {
      return new Promise(resolve => {
        cy.one("render", () => resolve());
        cy.viewport({ zoom: s, pan: { x: size.w / 2 - cx * s, y: size.h / 2 - y * s } });
        cy.forceRender();
      });
    },
    camera: () => ({ ...cy.pan(), zoom: cy.zoom() }),
    project: n => cy.getElementById(n.id).renderedPosition(),
    position: id => ({ ...cy.getElementById(id).position() }),
    close: () => cy.destroy(),
  };
}
