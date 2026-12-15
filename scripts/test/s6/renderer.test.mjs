import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// Exercise the browser probe's pure checks without importing React or loading
// a specific renderer into the controller image.
const source = readFileSync(new URL("./adapter.js", import.meta.url), "utf8");
const checks = source.slice(source.indexOf("function crossesViewport("), source.indexOf("function nativeMetrics("));
const { crossesViewport, auditCaption } = await import("data:text/javascript," +
  encodeURIComponent(checks + "\nexport { crossesViewport, auditCaption };"));
const size = { w: 100, h: 80 };

test("Cytoscape applies the label mapping only while the edge class is active", async () => {
  const source = readFileSync(new URL("./cytoscape.js", import.meta.url), "utf8");
  const { createRenderer, classes, styles } = await import("data:text/javascript," + encodeURIComponent(`
    export const classes = new Set(), styles = [];
    function cytoscape({style}) {
      styles.push(...style);
      const collection = { style() {}, removeStyle() {},
        toggleClass(name,on) { if (on) classes.add(name); else classes.delete(name); } };
      return { nodes:() => collection, edges:() => collection, viewport() {},
        one(_, fn) { this.done = fn; }, forceRender() { this.done(); } };
    }
    ${source.slice(source.indexOf("export function createRenderer"))}
  `));
  const renderer = createRenderer(null, size, undefined, {});
  for (const on of [false, true, false]) {
    await renderer.render({cx:0,cy:0,s:1}, on);
    const active = styles.filter(({selector}) => selector === "edge" ||
      (selector.startsWith("edge.") && classes.has(selector.slice(5))));
    assert.equal(Object.assign({}, ...active.map(s => s.style)).label, on ? "data(label)" : undefined);
  }
});

test("Sigma seeds labels off before indexing and restores captions on toggle", async () => {
  const sigma = readFileSync(new URL("./sigma.js", import.meta.url), "utf8");
  const { sigmaRenderer } = await import("data:text/javascript," + encodeURIComponent(`
    const BBOX_HALF = 8192, viewToCamera = v => v;
    class Graph extends Map {
      constructor() { super(); }
      addDirectedEdgeWithKey(id, a, b, attrs) { this.set(id, attrs); }
      updateEachEdgeAttributes(fn) {
        if (!this.indexed) throw Error("unindexed repaint");
        for (const [id, attrs] of this) this.set(id, fn(id, attrs));
      }
    }
    ${sigma.slice(sigma.indexOf("export function sigmaRenderer"))}
  `));
  let graph;
  class Sigma {
    constructor(g) { graph = g; }
    setCustomBBox() {}
    once(_, fn) { this.after = fn; }
    getCamera() { return { setState() {} }; }
    refresh() { graph.indexed = true; this.after(); }
  }
  const renderer = sigmaRenderer(Sigma, x => x, 3)(null, size, undefined, {});
  const edge = { id:"e-0", label:"runs as" };
  renderer.add([], [edge], false);
  renderer.add([], [{...edge,id:"e-1"}], false);
  await renderer.render({}, false);
  assert.deepEqual([...graph.values()].map(e => e.label), ["", ""]);
  await renderer.render({}, true);
  assert.deepEqual([...graph.values()].map(e => e.label), ["runs as", "runs as"]);
});

test("visible segment includes through lines and excludes corner misses", () => {
  assert.ok(crossesViewport({x:-10,y:20}, {x:120,y:40}, size));
  assert.ok(!crossesViewport({x:-100,y:10}, {x:10,y:-100}, size));
  assert.ok(!crossesViewport({x:10,y:90}, {x:50,y:90}, size));
});

test("native checks reject missing, elided, clipped and tiny captions", () => {
  const label = "runs as";
  const draw = { text:label, x:50, y:40, width:45, height:12 };
  assert.equal(auditCaption(label, draw, size), "full");
  assert.equal(auditCaption(label, null, size), "culled");
  assert.equal(auditCaption(label, {...draw,text:" "}, size), "culled");
  assert.equal(auditCaption(label, {...draw,text:"run…"}, size), "truncated");
  assert.equal(auditCaption(label, {...draw,x:10}, size), "clipped");
  assert.equal(auditCaption(label, {...draw,height:1}, size), "small");
});
