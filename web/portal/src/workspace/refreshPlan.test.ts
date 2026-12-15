import { describe, expect, it } from "vitest";
import { ALL_REFRESH, planFor } from "./refreshPlan";

describe("planFor: what a stream event makes the workspace load again", () => {
  it("refreshes the graph after a brokered collection changes the graph revision", () => {
    expect(planFor("graph.changed")).toEqual(planFor("graph.updated"));
  });
  it("loads the graph on the four events of the contract", () => {
    for (const t of ["graph.updated", "evidence.added", "finding.recorded", "detection.updated"]) {
      expect(planFor(t).graph, t).toBe(true);
    }
  });
  it("loads only the graph for graph.updated", () => {
    expect(planFor("graph.updated")).toEqual({ evidence: false, collections: false, findings: false, endpoints: false, graph: true, timeline: false, investigations: false, reach: false });
  });
  it("loads the investigations, and nothing else, for the three agent events", () => {
    for (const t of ["agent.run", "agent.step", "agent.note"]) {
      expect(planFor(t), t).toEqual({ evidence: false, collections: false, findings: false, endpoints: false, graph: false, timeline: false, investigations: true, reach: false });
    }
  });
  it("does not load the investigations for another event", () => {
    expect(planFor("finding.recorded").investigations).toBe(false);
    expect(planFor("something.new").investigations).toBe(false);
  });
  it("loads findings, the timeline and the graph for a recorded finding", () => {
    const p = planFor("finding.recorded");
    expect(p.findings).toBe(true);
    expect(p.timeline).toBe(true);
    expect(p.graph).toBe(true);
    expect(p.evidence).toBe(false);
    expect(p.collections).toBe(false);
  });
  it("loads findings and the timeline, not the graph, for a changed finding", () => {
    const p = planFor("finding.updated");
    expect(p.findings).toBe(true);
    expect(p.timeline).toBe(true);
    expect(p.graph).toBe(false);
  });
  it("loads evidence for detection.updated: the analysis pill lives on the evidence item", () => {
    const p = planFor("detection.updated");
    expect(p.evidence).toBe(true);
    expect(p.findings).toBe(true);
    expect(p.graph).toBe(true);
    expect(p.timeline).toBe(true);
    expect(p.collections).toBe(false);
  });
  it("loads evidence, collections and the graph for evidence.added", () => {
    const p = planFor("evidence.added");
    expect(p.evidence).toBe(true);
    expect(p.collections).toBe(true);
    expect(p.findings).toBe(false);
  });
  it("loads collections and endpoints for a collection event", () => {
    for (const t of ["collection.updated", "collection.requested", "collection.flow_attached"]) {
      const p = planFor(t);
      expect(p.collections, t).toBe(true);
      expect(p.endpoints, t).toBe(true);
      expect(p.findings, t).toBe(false);
    }
  });
  it("loads evidence and collections, and nothing heavy, for an unknown event", () => {
    const p = planFor("something.new");
    expect(p.evidence).toBe(true);
    expect(p.collections).toBe(true);
    expect(p.findings).toBe(false);
    expect(p.timeline).toBe(false);
  });
  it("loads everything after a reconnect", () => {
    expect(Object.values(ALL_REFRESH).every((v) => v === true)).toBe(true);
  });
  it("reloads guided requests on an update and all scoped case records on an access change", () => {
    expect(planFor("reach.updated")).toEqual({ evidence: false, collections: false, findings: false, endpoints: false, graph: false, timeline: false, investigations: false, reach: true });
    expect(planFor("reach.access_changed")).toEqual(ALL_REFRESH);
  });
});
