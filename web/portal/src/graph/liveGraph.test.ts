import { expect, it } from "vitest";
import type { GraphAssertion, GraphProjection } from "../graphApi";
import { doc, entity, gedge, gnode, kase } from "../fixtures";
import { buildDocModel } from "./model";
import { bundleGraph } from "./bundles";
import { allFilters } from "./filter";
import { adaptProjection, admitPairs, projectModel, routePairs, viewSlots } from "./liveGraph";

it("draws every on-screen relationship after counting a bundle, including more than 60 on expansion", () => {
  const findings = Array.from({ length: 64 }, (_, i) => gnode(`finding:${i}`, { kind: "finding", label: `Rule ${i}` }));
  const graph = doc(findings, []);
  const full = projectModel(buildDocModel({ kase: kase(), doc: graph }, { view: "trail" }), graph);
  const slots = viewSlots(full, new Map());
  const folded = bundleGraph(full, slots, allFilters(), new Set());
  expect(folded.model.edges.map(e => e.label)).toEqual(["records (64)"]);
  const expanded = bundleGraph(full, slots, allFilters(), new Set(folded.bundles.keys()));
  expect(expanded.model.edges).toHaveLength(64);
  for (const { model } of [folded, expanded]) {
    const source = { x0: 10, x1: 120, y0: 20, y1: 1300 };
    const branches = model.edges.map(({ id, label }, i) => ({
      id, label, priority: 0, w: label.length * 7, source,
      target: { x0: 360, x1: 470, y0: 22 + 20 * i, y1: 38 + 20 * i },
    }));
    const size = { w: 480, h: 1320 };
    const boxes = [source, ...branches.map(b => b.target)];
    const pairs = routePairs(branches, size, boxes, true);
    expect(pairs.map(p => p.id).sort()).toEqual(model.edges.map(e => e.id).sort());
    expect(pairs.every(p => p.caption === model.edges.find(e => e.id === p.id)!.label)).toBe(true);
    expect(routePairs(branches, size, boxes, false)).toEqual(pairs.map(p => ({ ...p, caption: null })));
  }
});

it("leaves a passage through files for process to address lines without moving reserved cards", () => {
  const nodes = [entity("p", "process", "P"), entity("f", "file", "F"), entity("a", "address", "A")];
  const edges = [gedge("wrote", "entity:p", "entity:f"), gedge("connected_to", "entity:p", "entity:a")];
  const model = buildDocModel({ kase: null, doc: doc(nodes, edges) }, { view: "activity" });
  const slots = viewSlots(model, new Map());
  expect(slots.get("entity:f")?.row).toBe(0.5);
  expect(slots.get("entity:p")?.row).toBe(slots.get("entity:a")?.row);
  expect(viewSlots(model, slots)).toEqual(slots);
  const pin = { col: 3, row: 1.75 };
  expect(viewSlots(model, new Map([["entity:f", pin]])).get("entity:f")).toEqual(pin);
});

it("reserves hidden rows and fractional pins through overflow in independent live views", () => {
  const findings = Array.from({ length: 81 }, (_, i) => gnode(`finding:${i}`, { kind: "finding", label: `Rule ${i}` }));
  for (const view of ["activity", "trail"] as const) {
    const last = view === "activity" ? 5 : 3;
    const build = (rows: typeof findings) => buildDocModel({ kase: kase(), doc: doc(rows, []) }, { view });
    const pin = { col: last, row: 1.5 };
    const initial = viewSlots(build(findings.slice(0, 40)), new Map([["finding:0", pin]]));
    const clipped = viewSlots(build(findings.slice(40, 80)), initial);
    const full = viewSlots(build(findings.slice().reverse()), clipped);
    for (const [id, slot] of initial) expect(full.get(id)).toEqual(slot);
    expect(full.get("finding:0")).toEqual(pin);
    expect(full.get("finding:40")?.col).toBe(last + 1);
    expect(full.get("finding:80")?.col).toBe(last + 2);
    expect(new Set(Array.from(full.values(), s => s.col + ":" + s.row)).size).toBe(full.size);
  }
});

it("keeps parallel edge identity, source and possible certainty when drawing from a lower column", () => {
  const nodes = [entity("h", "host", "Host 01"), entity("p", "process", "Process 01")];
  const edge = { id: "1", sourceId: "entity:p", targetId: "entity:h", predicate: "ran_on", label: "ran on",
    certainty: "possible", evidence: [], reason: null };
  const graph = adaptProjection({ nodes, edges: [edge, { ...edge, id: "2" }] } as unknown as GraphProjection);
  const model = projectModel(buildDocModel({ kase: null, doc: graph }, { view: "activity" }), graph);
  expect(model.edges.map(e => e.id)).toEqual(["1", "2"]);
  for (const e of model.edges) {
    expect(e).toMatchObject({ source: "entity:p", target: "entity:h", from: "entity:h", to: "entity:p",
      reversed: true, label: "ran on", presentation: { style: "dotted", certaintyText: "Possible" } });
  }
});

it("maps directed assertions without collapsing parallel or possible relationships", () => {
  const edge = { id: "a", sourceId: "p", targetId: "u", predicate: "runs_as", label: "runs as",
    evidence: [], reason: null, certainty: "possible" } as unknown as GraphAssertion;
  const doc = adaptProjection({ nodes: [], edges: [edge, { ...edge, id: "b", certainty: "inferred" }] } as unknown as GraphProjection);
  expect(doc.edges).toMatchObject([
    { id: "a", source: "p", target: "u", certainty: "possible", presentation: { label: "runs as", style: "dotted", certaintyText: "Possible" } },
    { id: "b", presentation: { style: "dashed", certaintyText: "Inferred" } },
  ]);
});

it("admits only whole pairs and retains the same line mask when captions are hidden", () => {
  const point = { x: 80, y: 60, w: 54, priority: 0, label: "runs as" };
  const candidates = [point, point, { ...point, x: 0 }, { ...point, y: 100, label: " " }];
  for (const on of [true, false]) {
    const pairs = admitPairs(candidates, { w: 160, h: 120 }, [], on);
    expect(pairs.map(p => p.index)).toEqual([0]);
    expect(pairs[0].caption).toBe(on ? "runs as" : null);
    expect(admitPairs(candidates, { w: 160, h: 120 }, [pairs[0].box], on)).toEqual([]);
  }
});

it("keeps consecutive decimal revisions distinct past the safe integer range", () => {
  const revisions = ["9007199254740992", "9007199254740993", "9223372036854775807"];
  const versions = revisions.map(revision => adaptProjection({ revision, nodes: [], edges: [] } as unknown as GraphProjection).version);
  expect(versions).toEqual(revisions);
});
