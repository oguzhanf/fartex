import { expect, it } from "vitest";
import type { Certainty } from "../graphApi";
import { presentAssertion } from "./assertionPresentation";
import { lineStatus } from "./RelationshipFeedback";
import type { GEdge } from "./model";
import { foldActivityLinks, foldControlBox, groupDuplicates } from "./relationshipFolding";

// Match the Activity bands in graph.browser.mjs. Multiple source cards can
// share a row number, and drawing order can be opposite to assertion direction.
const slots = new Map([
  ["host", { col: 0, row: 0 }],
  ["account", { col: 1, row: 0 }],
  ["process", { col: 2, row: 0 }],
  ["file", { col: 3, row: 0.5 }],
  ["address", { col: 4, row: 8 }],
  ["finding", { col: 5, row: 0 }],
  ["other", { col: 5, row: 1 }],
]);

function edge(id: string, source: string, target: string, kind: string, certainty: Certainty = "observed"): GEdge {
  const evidence = [{ kind: "event", objectId: id, evidenceId: "e-" + id, locator: null }];
  const reason = certainty === "observed" ? null :
    { ruleId: "rule-" + id, version: "1", explanation: "Shared session", premises: evidence };
  const presentation = presentAssertion({ predicate: kind, label: kind, certainty, evidence, reason });
  const reversed = slots.get(source)!.col > slots.get(target)!.col;
  return {
    id, source, target, kind, label: presentation.label, presentation, inferred: certainty === "inferred",
    reversed, from: reversed ? target : source, to: reversed ? source : target,
  };
}

it("draws parallel supports once at the weakest certainty and retains each assertion for inspection", () => {
  const possible = edge("a", "file", "finding", "supports", "possible");
  const observed = edge("b", "file", "finding", "supports");
  const { edges, membersById } = groupDuplicates([possible, observed]);
  expect(edges).toMatchObject([{
    source: "file", target: "finding", label: "supports (2)",
    presentation: { label: "supports (2)", style: "dotted", certaintyText: "Possible", evidence: [], reason: null },
  }]);
  const members = membersById.get(edges[0].id)!;
  expect(members).toHaveLength(2);
  expect(members.find(e => e.id === "a")).toBe(possible);
  expect(members.find(e => e.id === "b")).toBe(observed);
  expect(possible.presentation).toMatchObject({
    label: "supports", certaintyText: "Possible", evidence: [{ evidenceId: "e-a" }], reason: { ruleId: "rule-a" },
  });
  expect(observed.presentation).toMatchObject({
    label: "supports", certaintyText: "Observed", evidence: [{ evidenceId: "e-b" }], reason: null,
  });
  expect(groupDuplicates([observed, possible]).edges).toEqual(edges);
  const refreshed = groupDuplicates([observed]);
  expect(refreshed.edges).toEqual([observed]);
  expect(refreshed.membersById.size).toBe(0);
});

it("groups by directed endpoints and predicate, keeping reverse arrows and distinct relationships", () => {
  const a = edge("a", "finding", "process", "involves");
  const b = edge("b", "finding", "process", "involves", "inferred");
  const distinct = [
    edge("reverse", "process", "finding", "involves"),
    edge("predicate", "finding", "process", "supports"),
    edge("source", "other", "process", "involves"),
    edge("target", "finding", "host", "involves"),
  ];
  const { edges, membersById } = groupDuplicates([a, ...distinct, b]);
  expect(membersById.size).toBe(1);
  expect(edges).toHaveLength(5);
  expect(edges).toEqual(expect.arrayContaining(distinct));
  expect(edges.find(e => membersById.has(e.id))).toMatchObject({
    source: "finding", target: "process", from: "process", to: "finding", reversed: true,
    label: "involves (2)", inferred: true, presentation: { style: "dashed", certaintyText: "Inferred" },
  });
});

const activity = [
  edge("near", "finding", "address", "involves"),
  edge("same", "finding", "other", "possible_alias"),
  edge("left", "finding", "host", "involves"),
  edge("two", "finding", "file", "involves"),
  edge("right", "process", "address", "connected_to"),
  edge("adjacent", "process", "account", "ran_as"),
  edge("next", "other", "process", "involves"),
];

it("keeps a full fold control below a compact card and a count beside a crowded dot", () => {
  const size = { w: 200, h: 160 };
  const card = { x0: 20, x1: 120, y0: 50, y1: 76 };
  const next = { ...card, y0: 94, y1: 120 };
  expect(foldControlBox(card, size, [card, next])).toEqual({ x0: 22, x1: 118, y0: 76, y1: 92 });
  const dot = { x0: 180, x1: 194, y0: 50, y1: 64 };
  const tab = foldControlBox(dot, size, [dot])!;
  expect(tab.x1).toBeLessThan(dot.x0);
  expect(tab.x1 - tab.x0).toBe(26);
  expect(foldControlBox(dot, size, [dot, { x0: 0, x1: 180, y0: 0, y1: 160 }])).toBeUndefined();
});

it("folds only Activity links spanning more than one column starting at 60 projection nodes", () => {
  for (const [view, count] of [["trail", 60], ["activity", 59]] as const) {
    const result = foldActivityLinks(activity, slots, view, count, null);
    expect(result.rows.size).toBe(0);
    expect(result.foldedIds.size).toBe(0);
  }
  const { rows, foldedIds } = foldActivityLinks(activity, slots, "activity", 60, null);
  expect(foldedIds).toEqual(new Set(["left", "two", "right", "next"]));
  expect(rows.size).toBe(3);
  expect(rows.get("finding")).toMatchObject({ label: "+2 involves", edgeIds: ["left", "two"] });
  expect(rows.get("process")).toMatchObject({ label: "+1 connected to", edgeIds: ["right"] });
  expect(rows.get("other")?.edgeIds).toEqual(["next"]);
});

it("expands one source at a time, keeps its collapse control and retains the full bracket order", () => {
  const fold = (source: string | null) => foldActivityLinks(activity, slots, "activity", 61, source);
  const before = fold(null);
  const first = fold("finding");
  expect(first.foldedIds).toEqual(new Set(["right", "next"]));
  expect(first.rows.get("finding")?.edgeIds).toEqual(["left", "two"]);
  expect(fold("process").foldedIds).toEqual(new Set(["left", "two", "next"]));
  expect(fold(null)).toEqual(before);
  expect(activity.map(e => e.id)).toEqual(["near", "same", "left", "two", "right", "adjacent", "next"]);
});

it("names a mixed row without attributing all its links to one predicate", () => {
  const edges = [...activity, edge("host-run", "process", "host", "ran_on")];
  const { rows } = foldActivityLinks(edges, slots, "activity", 60, null);
  expect(rows.get("process")).toEqual({ label: "+2 links", edgeIds: ["right", "host-run"] });
});

it("reports folded lines separately from numbered captions and omits the count when all are visible", () => {
  expect(lineStatus(47, 0, 46)).toBe("47 lines visible · 46 folded");
  expect(lineStatus(49, 1, 44)).toBe("49 lines visible · 44 folded · 1 caption on hover");
  expect(lineStatus(1, 0, 0)).toBe("1 line visible");
});

it("keeps distinct original targets when both have been projected onto one group card", () => {
  const edges = ["a", "b"].map(id => edge(id, "process", "host", "ran_on"));
  const original = edges.map(e => ({ id: e.id, source: e.source, target: "host-" + e.id }));
  expect(groupDuplicates(edges, original).edges).toEqual(edges);
});

it("counts folded lines after grouping and drops removed targets from the row", () => {
  const { edges } = groupDuplicates([
    edge("one", "finding", "host", "involves"),
    edge("two", "finding", "host", "involves", "possible"),
    edge("three", "finding", "process", "involves"),
  ]);
  const folded = foldActivityLinks(edges, slots, "activity", 60, null);
  expect(folded.foldedIds.size).toBe(2);
  expect(folded.rows.get("finding")?.label).toBe("+2 involves");
  const remaining = edges.filter(e => e.target === "process");
  const updated = foldActivityLinks(remaining, slots, "activity", 60, null);
  expect(updated.foldedIds).toEqual(new Set(["three"]));
  expect(updated.rows.get("finding")).toMatchObject({ label: "+1 involves", edgeIds: ["three"] });
});
