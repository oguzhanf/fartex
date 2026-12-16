import { expect, it } from "vitest";
import { doc, kase } from "../fixtures";
import { bundleGraph, crossesCard, openingCards } from "./bundles";
import { allFilters } from "./filter";
import { viewSlots } from "./liveGraph";
import { buildDocModel, findingGNode, type GraphModel, type GNode, type GEdge } from "./model";
import { presentAssertion } from "./assertionPresentation";

function fixture(count: number): GraphModel {
  const findings = Array.from({ length: count }, (_, i) => findingGNode({
    id: "finding:" + i, kind: "finding", label: "Signal", ref: "F-" + i,
    severity: i % 2 ? "high" : "low",
  }, 3));
  const root: GNode = { ...findings[0], id: "case:1", kind: "case", column: 0 };
  const nodes = [root, ...findings];
  const edges: GEdge[] = findings.map((n, i) => ({
    id: "record:" + i, source: root.id, target: n.id, from: root.id, to: n.id,
    kind: "records", label: "records", seen: null, reversed: false,
    presentation: presentAssertion({ predicate: "records", label: "records", certainty: "observed", evidence: [], reason: null }),
  }));
  return { nodes, edges, byId: new Map(nodes.map(n => [n.id, n])), foldedInto: new Map(), endpointsOutside: 0 };
}

it("replaces a dense fan with one counted relationship, preserving each distinct member and its evidence", () => {
  const full = fixture(493);
  const result = bundleGraph(full, viewSlots(full, new Map()), allFilters(), new Set());
  const [bundle] = [...result.bundles.values()];
  expect(result.model.nodes.map(n => n.raw)).toEqual(["Signal", "493 findings"]);
  expect(result.model.edges).toMatchObject([{ source: "case:1", target: bundle.id, label: "records (493)" }]);
  expect(bundle.severities).toEqual([["high", 246], ["low", 247]]);
  expect(new Set(bundle.members.map(m => m.node.id))).toEqual(new Set(full.nodes.slice(1).map(n => n.id)));
  for (const member of bundle.members) expect(member.edges[0]).toBe(full.edges[Number(member.node.id.split(":")[1])]);
});

it("keeps a folded fan and individual coordinates stable across append, expand and collapse", () => {
  const full = fixture(500);
  const slots = viewSlots(full, new Map());
  const folded = bundleGraph(full, slots, allFilters(), new Set());
  const [id] = folded.bundles.keys();
  const more = fixture(501);
  more.nodes.reverse();
  more.edges.reverse();
  const next = viewSlots(more, slots);
  const updated = bundleGraph(more, next, allFilters(), new Set());
  expect(updated.model.edges.map(e => e.label)).toEqual(["records (501)"]);
  expect(updated.slots.get(id)).toEqual(folded.slots.get(id));
  expect(updated.ownerByMember.get("finding:500")).toBe(id);
  const open = bundleGraph(more, next, allFilters(), new Set([id]));
  expect(open.model).toBe(more);
  for (const [key, slot] of slots) expect(open.slots.get(key)).toEqual(slot);
  expect(bundleGraph(more, next, allFilters(), new Set()).model).toEqual(updated.model);
});

it("uses the weakest certainty and keeps parallel assertions and other predicates out of the bundle", () => {
  const full = fixture(50);
  full.edges[1].presentation = presentAssertion({ predicate: "records", label: "records", certainty: "possible", evidence: [], reason: null });
  full.edges.push({ ...full.edges[2], id: "parallel" });
  full.edges[3] = { ...full.edges[3], kind: "supports", label: "supports" };
  const { model, ownerByMember } = bundleGraph(full, viewSlots(full, new Map()), allFilters(), new Set());
  expect(model.edges).toHaveLength(4);
  expect(model.edges.find(e => e.label === "records (48)")?.presentation).toMatchObject({
    certaintyText: "Possible", style: "dotted", evidence: [], reason: null,
  });
  expect(ownerByMember.has("finding:2")).toBe(false);
  expect(ownerByMember.has("finding:3")).toBe(false);
});

it("counts only visible members and leaves a sparse fan alone", () => {
  const full = fixture(40);
  const slots = viewSlots(full, new Map());
  const filtered = bundleGraph(full, slots, { ...allFilters(), severities: new Set(["high"]) }, new Set());
  expect([...filtered.bundles.values()][0].severities).toEqual([["high", 20]]);
  const sparse = fixture(3);
  expect(bundleGraph(sparse, slots, allFilters(), new Set()).model).toBe(sparse);
});

it("keeps distinct shared sources directed at one group card", () => {
  const full = fixture(40);
  const source = { ...full.nodes[0], id: "evidence:1", kind: "evidence" as const, column: 2 };
  full.nodes.push(source);
  full.byId.set(source.id, source);
  full.edges.push(...full.edges.map(e => ({
    ...e, source: source.id, from: source.id, id: "support:" + e.id, label: "supports", kind: "supports",
  })));
  const { model, bundles } = bundleGraph(full, viewSlots(full, new Map()), allFilters(), new Set());
  expect(bundles.size).toBe(1);
  expect(model.edges.map(e => e.label).sort()).toEqual(["records (40)", "supports (40)"]);
  expect(new Set(model.edges.map(e => e.target))).toEqual(new Set(bundles.keys()));
});

it("omits the evidence separator when the projection has no hash", () => {
  const item = { kind: "evidence" as const, id: "evidence:1", label: "Record 01", size_bytes: 69632 };
  const model = buildDocModel({ kase: kase(), doc: doc([item], []) }, { view: "trail" });
  expect(model.byId.get(item.id)?.card.fact).toBe("68.0 KiB");
});

it("distinguishes a line behind an unrelated card from a clear diagonal", () => {
  const box = { x0: 645, x1: 895, y0: 10, y1: 62 };
  const root = { x: 125, y: 36 };
  expect(crossesCard(root, { x: 1091, y: 36 }, box)).toBe(true);
  expect(crossesCard(root, { x: 1091, y: 96 }, box)).toBe(false);
  expect(crossesCard({ x: 710, y: 105 }, { x: 710, y: 0 }, box)).toBe(true);
  expect(crossesCard({ x: 710, y: 105 }, { x: 710, y: 200 }, box)).toBe(false);
});

it("opens dense findings and bundles as cards, counting only visible nodes", () => {
  const { nodes } = fixture(500);
  expect(openingCards(nodes, () => true, new Map())).toEqual({ count: 501, cardable: true });
  expect(openingCards(nodes, i => i < 6, new Map())).toEqual({ count: 6, cardable: true });
  const other = nodes.map(n => ({ ...n, kind: "account" as const }));
  expect(openingCards(other, () => true, new Map()).cardable).toBe(false);
  expect(openingCards(other, () => true, new Map([[other[5].id, true]])).cardable).toBe(true);
});
