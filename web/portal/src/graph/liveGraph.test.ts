import { expect, it } from "vitest";
import type { GraphAssertion, GraphProjection } from "../graphApi";
import { adaptProjection, admitPairs } from "./liveGraph";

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
