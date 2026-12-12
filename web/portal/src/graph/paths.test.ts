import { describe, expect, it } from "vitest";
import { collection, endpoint, evidence, finding, kase } from "../fixtures";
import { layoutSlots } from "./layout";
import { buildModel, nodeId, type GraphInput } from "./model";
import { neighbor, pathSets, relatedSet } from "./paths";

const input: GraphInput = {
  kase: kase(),
  endpoints: [endpoint("e1"), endpoint("e2")],
  collections: [collection("c1", "e1"), collection("c2", "e2")],
  evidence: [
    evidence("v1", { source: { flow_id: "flow-c1" } }),
    evidence("v2", { source: { flow_id: "flow-c1" } }),
    evidence("v3", { source: { flow_id: "flow-c2" } }),
  ],
  findings: [finding("f1", ["v1", "v3"])],
};
const model = buildModel(input);
const slots = layoutSlots(model, new Map());
const n = (kind: Parameters<typeof nodeId>[0], id: string) => nodeId(kind, id);

describe("pathSets", () => {
  it("finds everything upstream and downstream of a node, and not the node", () => {
    const { up, down } = pathSets(model, n("evidence", "v1"));
    expect([...up].sort()).toEqual([n("collection", "c1"), n("endpoint", "e1")].sort());
    expect([...down]).toEqual([n("finding", "f1")]);
  });
  it("follows several parents of a finding", () => {
    const { up } = pathSets(model, n("finding", "f1"));
    expect(up.has(n("endpoint", "e1"))).toBe(true);
    expect(up.has(n("endpoint", "e2"))).toBe(true);
    expect(up.has(n("evidence", "v2"))).toBe(false);
  });
  it("gives empty sets for an unknown id", () => {
    const { up, down } = pathSets(model, "nope");
    expect(up.size + down.size).toBe(0);
  });
  it("does not loop on a cycle", () => {
    const cyc = { ...model, edges: [...model.edges, { id: "x", source: n("finding", "f1"), target: n("endpoint", "e1"), label: "", from: n("finding", "f1"), to: n("endpoint", "e1"), reversed: false }] };
    const { up, down } = pathSets(cyc, n("evidence", "v1"));
    expect(up.size).toBeGreaterThan(0);
    expect(down.size).toBeGreaterThan(0);
  });
});

describe("relatedSet", () => {
  it("is the node with its whole path", () => {
    const r = relatedSet(model, n("evidence", "v1"));
    expect(r.has(n("evidence", "v1"))).toBe(true);
    expect(r.has(n("endpoint", "e1"))).toBe(true);
    expect(r.has(n("finding", "f1"))).toBe(true);
    expect(r.has(n("evidence", "v2"))).toBe(false);
  });
});

describe("neighbor", () => {
  it("moves right to a downstream node and left to an upstream node", () => {
    expect(neighbor(model, slots, n("collection", "c1"), "right")).toMatch(/^evidence:/);
    expect(neighbor(model, slots, n("evidence", "v1"), "left")).toBe(n("collection", "c1"));
    expect(neighbor(model, slots, n("evidence", "v1"), "right")).toBe(n("finding", "f1"));
  });
  it("moves up and down inside a column, by row", () => {
    const ev = model.nodes.filter((x) => x.kind === "evidence").sort((a, b) => slots.get(a.id)!.row - slots.get(b.id)!.row);
    expect(neighbor(model, slots, ev[0].id, "down")).toBe(ev[1].id);
    expect(neighbor(model, slots, ev[1].id, "up")).toBe(ev[0].id);
    expect(neighbor(model, slots, ev[0].id, "up")).toBeNull();
    expect(neighbor(model, slots, ev[ev.length - 1].id, "down")).toBeNull();
  });
  it("returns null where there is no edge", () => {
    expect(neighbor(model, slots, n("finding", "f1"), "right")).toBeNull();
    expect(neighbor(model, slots, n("endpoint", "e1"), "left")).toBeNull();
  });
  it("skips nodes that are not visible", () => {
    const ev = model.nodes.filter((x) => x.kind === "evidence").sort((a, b) => slots.get(a.id)!.row - slots.get(b.id)!.row);
    const hidden = new Set([ev[1].id]);
    expect(neighbor(model, slots, ev[0].id, "down", (id) => !hidden.has(id))).toBe(ev[2].id);
  });
});

import { indexActivity, selectActivity } from "./activityView";
import { buildActivityModel } from "./activityModel";
import { pathHighlight } from "./paths";
import { mockDoc, SPEC_HUGE } from "./mockDoc";

describe("pathHighlight in the Activity view", () => {
  const doc = mockDoc(SPEC_HUGE);
  const ix = indexActivity(doc);
  const v = selectActivity(ix, { focus: { mode: "findings" }, severities: new Set(["critical", "high", "medium", "low", "info", "none"]), expanded: new Map(), reveal: new Set() });
  const m = buildActivityModel({ kase: kase(), doc }, ix, v);

  it("is the node, its direct neighbours and the paths to the findings, and not the whole reach", () => {
    const p = m.nodes.find((x) => x.kind === "process")!;
    const h = pathHighlight(m, p.id);
    expect(h.nodes.has(p.id)).toBe(true);
    const neigh = new Set(m.edges.filter((e) => e.source === p.id || e.target === p.id).flatMap((e) => [e.source, e.target]));
    for (const id of neigh) expect(h.nodes.has(id)).toBe(true);
    // The full reach of a host would be most of the graph; the highlight is a small part of it.
    expect(h.nodes.size).toBeLessThan(m.nodes.length / 3);
    expect(relatedSet(m, p.id).size).toBeGreaterThan(h.nodes.size);
  });

  it("lights the edges of the node and of the paths, and only edges between lit nodes", () => {
    const p = m.nodes.find((x) => x.kind === "process")!;
    const h = pathHighlight(m, p.id);
    for (const id of h.edges) {
      const e = m.edges.find((x) => x.id === id)!;
      expect(h.nodes.has(e.source) && h.nodes.has(e.target)).toBe(true);
    }
    for (const e of m.edges) if (e.source === p.id || e.target === p.id) expect(h.edges.has(e.id)).toBe(true);
  });

  it("reaches a finding from a file that only its process links to", () => {
    const f = m.nodes.find((x) => x.kind === "file");
    if (!f) return;
    const h = pathHighlight(m, f.id);
    expect([...h.nodes].some((id) => m.byId.get(id)!.kind === "finding")).toBe(true);
  });

  it("is empty for an id that is not in the model", () => {
    const h = pathHighlight(m, "nope");
    expect(h.nodes.size + h.edges.size).toBe(0);
  });
});
