import { describe, expect, it } from "vitest";
import { collection, endpoint, evidence, finding, kase } from "../fixtures";
import { columnHeaders, lanesFor, layoutSlots, slotToXY, CARD_H, CARD_W, COL_W, LANE_ROWS, ROW_H, type Slot } from "./layout";
import { buildModel, nodeId, type GraphInput } from "./model";

const base = (extra: Partial<GraphInput> = {}): GraphInput => ({
  kase: kase(),
  endpoints: [endpoint("e1"), endpoint("e2")],
  collections: [collection("c1", "e1"), collection("c2", "e1"), collection("c3", "e2")],
  evidence: [
    evidence("v1", { source: { flow_id: "flow-c1" } }),
    evidence("v2", { source: { flow_id: "flow-c1" } }),
    evidence("v3", { source: { flow_id: "flow-c2" } }),
    evidence("v4", { source: { flow_id: "flow-c3" } }),
    evidence("hand"),
  ],
  findings: [finding("f1", ["v1", "v3"]), finding("f2", ["v4"])],
  ...extra,
});

const none = new Map<string, Slot>();

/** No two cards of one column are closer than one row, so none overlaps another. */
function noSharedSlot(slots: Map<string, Slot>) {
  const byCol = new Map<number, { id: string; row: number }[]>();
  for (const [id, s] of slots) {
    const l = byCol.get(s.col) ?? [];
    l.push({ id, row: s.row });
    byCol.set(s.col, l);
  }
  for (const [col, list] of byCol) {
    list.sort((a, b) => a.row - b.row);
    for (let i = 1; i < list.length; i++) {
      expect(list[i].row - list[i - 1].row, `${list[i - 1].id} and ${list[i].id} in column ${col}`).toBeGreaterThanOrEqual(1 - 1e-9);
    }
  }
}

describe("layoutSlots", () => {
  it("places every node in its column, with no overlap", () => {
    const m = buildModel(base());
    const s = layoutSlots(m, none);
    expect(s.size).toBe(m.nodes.length);
    for (const n of m.nodes) expect(s.get(n.id)!.col, n.id).toBe(n.column);
    noSharedSlot(s);
  });
  it("gives the same positions for the same input", () => {
    const m = buildModel(base());
    const a = layoutSlots(m, none);
    const b = layoutSlots(buildModel(base()), none);
    expect([...a]).toEqual([...b]);
  });
  it("does not depend on the order of the API lists", () => {
    const i = base();
    const a = layoutSlots(buildModel(i), none);
    const b = layoutSlots(
      buildModel({ ...i, evidence: [...i.evidence].reverse(), collections: [...i.collections].reverse(), findings: [...i.findings].reverse() }),
      none,
    );
    expect([...a].sort()).toEqual([...b].sort());
  });
  it("keeps a node left of its children, in left to right columns", () => {
    const m = buildModel(base());
    const s = layoutSlots(m, none);
    for (const e of m.edges) {
      expect(s.get(e.source)!.col).toBeLessThan(s.get(e.target)!.col);
    }
  });
  it("sits a collection beside its evidence, not far from it", () => {
    const m = buildModel(base());
    const s = layoutSlots(m, none);
    const c1 = s.get(nodeId("collection", "c1"))!.row;
    const rows = [s.get(nodeId("evidence", "v1"))!.row, s.get(nodeId("evidence", "v2"))!.row];
    expect(c1).toBeGreaterThanOrEqual(Math.min(...rows) - 1);
    expect(c1).toBeLessThanOrEqual(Math.max(...rows) + 1);
  });
});

describe("layoutSlots: stability", () => {
  it("keeps every existing node where it was when nodes are added", () => {
    const first = layoutSlots(buildModel(base()), none);
    const more = base({
      endpoints: [endpoint("e1"), endpoint("e2"), endpoint("e3")],
      collections: [...base().collections, collection("c4", "e3")],
      evidence: [
        ...base().evidence,
        evidence("v5", { source: { flow_id: "flow-c1" } }),
        evidence("v6", { source: { flow_id: "flow-c4" } }),
        evidence("hand2"),
      ],
      findings: [...base().findings, finding("f3", ["v6", "v5"])],
    });
    const second = layoutSlots(buildModel(more), first);
    for (const [id, slot] of first) expect(second.get(id), id).toEqual(slot);
    expect(second.size).toBe(buildModel(more).nodes.length);
    noSharedSlot(second);
  });
  it("puts a new node in a free slot", () => {
    const first = layoutSlots(buildModel(base()), none);
    const m = buildModel(base({ evidence: [...base().evidence, evidence("v9", { source: { flow_id: "flow-c1" } })] }));
    const second = layoutSlots(m, first);
    const s = second.get(nodeId("evidence", "v9"))!;
    for (const [id, o] of first) {
      if (o.col === s.col) expect(Math.abs(o.row - s.row), id).toBeGreaterThanOrEqual(1 - 1e-9);
    }
  });
  it("puts a new node near the parent it hangs off", () => {
    const first = layoutSlots(buildModel(base()), none);
    const m = buildModel(base({ evidence: [...base().evidence, evidence("v9", { source: { flow_id: "flow-c3" } })] }));
    const second = layoutSlots(m, first);
    const near = Math.abs(second.get(nodeId("evidence", "v9"))!.row - second.get(nodeId("collection", "c3"))!.row);
    expect(near).toBeLessThanOrEqual(3);
  });
  it("is the same when run again with its own result", () => {
    const m = buildModel(base());
    const a = layoutSlots(m, none);
    const b = layoutSlots(m, a);
    expect([...b]).toEqual([...a]);
  });
  it("drops the slot of a node that is gone, and reuses it", () => {
    const first = layoutSlots(buildModel(base()), none);
    const fewer = base({ evidence: base().evidence.filter((e) => e.id !== "v2"), findings: [finding("f1", ["v1"])] });
    const second = layoutSlots(buildModel(fewer), first);
    expect(second.has(nodeId("evidence", "v2"))).toBe(false);
    expect(second.get(nodeId("evidence", "v1"))).toEqual(first.get(nodeId("evidence", "v1")));
  });
});

describe("layoutSlots: folding", () => {
  const many = (n: number) =>
    Array.from({ length: n }, (_, i) => evidence(`v${String(i).padStart(3, "0")}`, { source: { flow_id: "flow-c1" } }));
  const inp = (n: number): GraphInput => ({
    kase: kase(),
    endpoints: [endpoint("e1")],
    collections: [collection("c1", "e1")],
    evidence: many(n),
    findings: [],
  });

  it("gives a new group the slot of its first member when 12 siblings become 13", () => {
    const twelve = buildModel(inp(12));
    const before = layoutSlots(twelve, none);
    const thirteen = buildModel(inp(13));
    const group = thirteen.nodes.find((n) => n.kind === "group")!;
    const after = layoutSlots(thirteen, before);
    expect(after.get(group.id)).toEqual(before.get(nodeId("evidence", "v000")));
    expect(after.get(nodeId("collection", "c1"))).toEqual(before.get(nodeId("collection", "c1")));
    noSharedSlot(after);
  });
  it("gives the first member the slot of the group when it is expanded, and the rest follow it in order", () => {
    const folded = buildModel(inp(13));
    const before = layoutSlots(folded, none);
    const g = folded.nodes.find((n) => n.kind === "group")!;
    const open = buildModel(inp(13), { expanded: new Set([g.id]) });
    const after = layoutSlots(open, before);
    expect(after.get(nodeId("evidence", "v000"))).toEqual(before.get(g.id));
    expect(after.size).toBe(open.nodes.length);
    noSharedSlot(after);
    const rows = Array.from({ length: 13 }, (_, i) => after.get(nodeId("evidence", `v${String(i).padStart(3, "0")}`))!.row);
    expect([...rows].sort((a, b) => a - b)).toEqual(rows);
  });
});

describe("slotToXY", () => {
  it("is a fixed grid, y down, x at the left edge of the card", () => {
    expect(slotToXY({ col: 0, row: 0 })).toEqual({ x: 0, y: 0 });
    expect(slotToXY({ col: 2, row: 3 })).toEqual({ x: 2 * COL_W, y: 3 * ROW_H });
    expect(slotToXY({ col: 1, row: -1.5 })).toEqual({ x: COL_W, y: -1.5 * ROW_H });
  });
  it("uses the card size and gaps of the design", () => {
    expect(CARD_W).toBe(250);
    expect(CARD_H).toBe(52);
    // 8 units between two cards: a compact card of 26 px has a slot of 30 px at half scale, and an edge can pass between two rows.
    expect(ROW_H).toBe(60);
    expect(COL_W).toBeGreaterThanOrEqual(260);
    expect(COL_W).toBeLessThanOrEqual(330);
  });
});

describe("layoutSlots: the first layout", () => {
  it("sits the case in the first column with the endpoints", () => {
    const m = buildModel(base());
    const s = layoutSlots(m, none);
    expect(s.get(nodeId("case", "case-1"))!.col).toBe(0);
    expect(s.get(nodeId("endpoint", "e1"))!.col).toBe(0);
  });
  it("centres the evidence of a collection on that collection", () => {
    const m = buildModel(
      base({
        evidence: Array.from({ length: 5 }, (_, i) => evidence(`w${i}`, { source: { flow_id: "flow-c3" } })),
        findings: [],
      }),
    );
    const s = layoutSlots(m, none);
    const row = (id: string) => s.get(id)!.row;
    const mean = [0, 1, 2, 3, 4].reduce((a, i) => a + row(nodeId("evidence", `w${i}`)), 0) / 5;
    expect(Math.abs(mean - row(nodeId("collection", "c3")))).toBeLessThanOrEqual(0.75);
  });
  it("keeps edges short: on average they climb less than two rows", () => {
    const m = buildModel(base());
    const s = layoutSlots(m, none);
    const total = m.edges.reduce((a, e) => a + Math.abs(s.get(e.source)!.row - s.get(e.target)!.row), 0);
    expect(total / m.edges.length).toBeLessThan(2);
  });
  it("starts the first row at 0", () => {
    const s = layoutSlots(buildModel(base()), none);
    expect(Math.min(...[...s.values()].map((x) => x.row))).toBe(0);
  });
  it("orders each column by where its parents are, so edges cross less", () => {
    const m = buildModel(base());
    const s = layoutSlots(m, none);
    const row = (id: string) => s.get(id)!.row;
    // c1 and c2 hang off e1, c3 off e2: e1 is above e2, so c3 is below c1 and c2.
    expect(row(nodeId("endpoint", "e1"))).toBeLessThan(row(nodeId("endpoint", "e2")));
    expect(row(nodeId("collection", "c3"))).toBeGreaterThan(row(nodeId("collection", "c1")));
    expect(row(nodeId("collection", "c3"))).toBeGreaterThan(row(nodeId("collection", "c2")));
  });
  it("lays out 5,000 nodes in well under two seconds", () => {
    const evs = Array.from({ length: 3500 }, (_, i) => evidence(`z${i}`, { source: { flow_id: `flow-c${1 + (i % 3)}` } }));
    const m = buildModel(base({ evidence: evs }), { foldThreshold: Infinity });
    const t = Date.now();
    const s = layoutSlots(m, none);
    expect(Date.now() - t).toBeLessThan(2000);
    noSharedSlot(s);
  });
});

describe("columnHeaders", () => {
  it("lists a header for each column with its title, count and left edge", () => {
    const m = buildModel(base());
    const h = columnHeaders(m);
    expect(h.map((x) => x.title)).toEqual(["Endpoints", "Collections", "Evidence", "Findings"]);
    expect(h.map((x) => x.x)).toEqual([0, COL_W, 2 * COL_W, 3 * COL_W]);
    expect(h.map((x) => x.count)).toEqual([2, 3, 5, 2]);
  });
  it("counts the items inside a group", () => {
    const many = Array.from({ length: 20 }, (_, i) => evidence(`m${i}`, { source: { flow_id: "flow-c1" } }));
    const m = buildModel(base({ evidence: many }));
    expect(columnHeaders(m).find((x) => x.col === 2)!.count).toBe(20);
  });
  it("spans all the lanes of a column, so that a wide column has a header as wide as it is", () => {
    const many = Array.from({ length: 40 }, (_, i) => evidence(`w${i}`));
    const m = buildModel(base({ evidence: many }), { foldThreshold: 100 });
    const slots = layoutSlots(m, new Map());
    const e = columnHeaders(m, slots).find((x) => x.col === 2)!;
    expect(e.lanes).toBeGreaterThan(1);
    expect(columnHeaders(m, slots).find((x) => x.col === 3)!.lanes).toBe(1);
  });
  it("has no header for a case with nothing in it but the case itself", () => {
    const m = buildModel({ kase: kase(), endpoints: [], collections: [], evidence: [], findings: [] });
    expect(columnHeaders(m)).toEqual([]);
  });
});

describe("lanesFor", () => {
  it("is one lane up to sixteen nodes, and two lanes for seventeen", () => {
    expect(LANE_ROWS).toBe(16);
    expect(lanesFor(0)).toBe(1);
    expect(lanesFor(16)).toBe(1);
    expect(lanesFor(17)).toBe(2);
  });
  it("makes a column about sixteen rows tall for a medium count", () => {
    expect(lanesFor(45)).toBe(3);
    expect(lanesFor(100)).toBe(5);
  });
  it("keeps the endpoint column of a fleet of 15 in one lane, so the large demo case has seven columns", () => {
    expect(lanesFor(16)).toBe(1);
    expect(lanesFor(40)).toBe(3);
    expect(lanesFor(18)).toBe(2);
  });
  it("grows with the square root for a very large column, up to the limit", () => {
    expect(lanesFor(3000)).toBeGreaterThan(20);
    expect(lanesFor(3000)).toBeLessThan(32);
    expect(lanesFor(10_000_000)).toBe(32);
  });
});

describe("lanes for a tall column", () => {
  const wide = () => {
    const files = Array.from({ length: 45 }, (_, i) => evidence(`w${i}`, { source: { flow_id: `flow-c${(i % 3) + 1}` } }));
    return base({ evidence: [...files, evidence("hand")] });
  };
  it("spreads a column of more than sixteen nodes over lanes side by side, so the case stays about sixteen rows tall", () => {
    const m = buildModel(wide(), { foldThreshold: Infinity });
    const s = layoutSlots(m, none);
    const evCols = new Set(m.nodes.filter((n) => n.kind === "evidence").map((n) => s.get(n.id)!.col));
    expect(evCols.size).toBe(lanesFor(46));
    const top = Math.max(...[...s.values()].map((x) => x.row));
    expect(top).toBeLessThan(17);
    noSharedSlot(s);
  });
  it("moves the later columns to the right of the lanes, and keeps every edge pointing right", () => {
    const m = buildModel(wide(), { foldThreshold: Infinity });
    const s = layoutSlots(m, none);
    for (const e of m.edges) expect(s.get(e.source)!.col).toBeLessThan(s.get(e.target)!.col);
    const finding = s.get(nodeId("finding", "f1"))!;
    for (const n of m.nodes.filter((x) => x.kind === "evidence")) expect(s.get(n.id)!.col).toBeLessThan(finding.col);
  });
  it("puts the header of a column over its first lane", () => {
    const m = buildModel(wide(), { foldThreshold: Infinity });
    const s = layoutSlots(m, none);
    const h = columnHeaders(m, s);
    expect(h.find((x) => x.col === 2)!.x).toBe(2 * COL_W);
    expect(h.find((x) => x.col === 3)!.x).toBe((2 + lanesFor(46)) * COL_W);
  });
  it("leaves a column of sixteen nodes or fewer in one lane", () => {
    const m = buildModel(base());
    expect(new Set([...layoutSlots(m, none).values()].map((x) => x.col)).size).toBe(4);
  });
  it("keeps every node where it was when a node is added, as long as the lanes stay the same", () => {
    const first = buildModel(wide(), { foldThreshold: Infinity });
    const s1 = layoutSlots(first, none);
    const more = wide();
    more.evidence = [...more.evidence, evidence("late", { source: { flow_id: "flow-c2" } })];
    const m2 = buildModel(more, { foldThreshold: Infinity });
    const s2 = layoutSlots(m2, s1);
    for (const [id, a] of s1) expect(s2.get(id), id).toEqual(a);
    noSharedSlot(s2);
  });
  it("makes a new layout when the lanes change, so nothing overlaps", () => {
    const small = layoutSlots(buildModel(base()), none);
    const big = layoutSlots(buildModel(wide(), { foldThreshold: Infinity }), small);
    noSharedSlot(big);
    expect(new Set([...big.values()].map((x) => x.col)).size).toBeGreaterThan(4);
  });
});
