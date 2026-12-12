import { describe, expect, it } from "vitest";
import { layoutSlots } from "./layout";
import { buildModel } from "./model";
import { syntheticCase } from "./synthetic";

const build = (n: number, open = false) => {
  const s = syntheticCase(n, { open });
  return { s, m: buildModel(s.input, { expanded: s.expanded }) };
};

describe("syntheticCase", () => {
  it("gives exactly the number of nodes asked for, after folding", () => {
    for (const n of [20, 300, 5000]) {
      const { m } = build(n);
      expect(m.nodes.length, String(n)).toBe(n);
    }
  });
  it("looks like a real large case: groups that are folded, and loose evidence", () => {
    const { m } = build(1500);
    expect(m.nodes.filter((x) => x.kind === "group").length).toBeGreaterThan(5);
    expect(m.nodes.filter((x) => x.kind === "evidence").length).toBeGreaterThan(20);
    expect(m.nodes.filter((x) => x.kind === "endpoint").length).toBeGreaterThan(5);
    expect(m.nodes.filter((x) => x.kind === "collection").length).toBeGreaterThan(10);
  });
  it("holds far more items than nodes, because the groups hold the rest", () => {
    const { s, m } = build(5000);
    expect(s.input.evidence.length).toBeGreaterThan(m.nodes.length * 0.5);
  });
  it("opens every group on request, for the stress test", () => {
    const { m } = build(800, true);
    expect(m.nodes.filter((x) => x.kind === "group").length).toBe(0);
    expect(m.nodes.length).toBeGreaterThan(800);
  });
  it("is the same every time", () => {
    const a = build(500);
    const b = build(500);
    expect(a.m.nodes.map((x) => x.id)).toEqual(b.m.nodes.map((x) => x.id));
    expect(a.m.edges.length).toBe(b.m.edges.length);
  });
  it("lays out 5,000 nodes quickly, with no overlap in any column", () => {
    const { m } = build(5000);
    const t = Date.now();
    const s = layoutSlots(m, new Map());
    expect(Date.now() - t).toBeLessThan(2000);
    const byCol = new Map<number, number[]>();
    for (const x of s.values()) byCol.set(x.col, [...(byCol.get(x.col) ?? []), x.row]);
    for (const rows of byCol.values()) {
      rows.sort((a, b) => a - b);
      for (let i = 1; i < rows.length; i++) expect(rows[i] - rows[i - 1]).toBeGreaterThanOrEqual(1 - 1e-9);
    }
  });
  it("uses every state and severity, so the demo shows them", () => {
    const { m } = build(1000);
    const rings = new Set(m.nodes.map((x) => x.ring));
    expect(rings.has("active") && rings.has("wait") && rings.has("bad")).toBe(true);
    const sev = new Set(m.nodes.filter((x) => x.kind === "finding").map((x) => x.severity));
    expect(sev.size).toBeGreaterThanOrEqual(4);
  });
});
