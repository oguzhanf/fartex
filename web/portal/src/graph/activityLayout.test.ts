import { describe, expect, it } from "vitest";
import { kase } from "../fixtures";
import { indexActivity, rankOf, selectActivity, type ViewOptions } from "./activityView";
import { buildActivityModel } from "./activityModel";
import { ACTIVITY_LANE_AT, ACTIVITY_LANE_ROWS, activityLanes, laneRowsFor, layoutActivity } from "./activityLayout";
import { mockDoc, SPEC_HUGE, SPEC_ONE_HOST, SPEC_SMALL } from "./mockDoc";
import type { GraphModel } from "./model";
import type { Slot } from "./layout";

const all = new Set(["critical", "high", "medium", "low", "info", "none"]);
const opts = (extra: Partial<ViewOptions> = {}): ViewOptions => ({ focus: { mode: "findings" }, severities: all, expanded: new Map(), reveal: new Set(), ...extra });
function make(spec = SPEC_HUGE, o: Partial<ViewOptions> = {}) {
  const doc = mockDoc(spec);
  const ix = indexActivity(doc);
  const model = buildActivityModel({ kase: kase(), doc }, ix, selectActivity(ix, opts(o)));
  return { doc, ix, model };
}
const key = (s: Slot) => `${s.col}:${s.row}`;

describe("activityLanes", () => {
  it("is one lane up to the threshold, and more only above it", () => {
    expect(activityLanes(0)).toBe(1);
    expect(activityLanes(ACTIVITY_LANE_AT)).toBe(1);
    expect(activityLanes(ACTIVITY_LANE_AT + 1)).toBe(2);
    expect(activityLanes(40)).toBe(Math.ceil(40 / ACTIVITY_LANE_ROWS));
    expect(activityLanes(5000)).toBeLessThanOrEqual(32);
  });
});

describe("laneRowsFor", () => {
  it("is the least of a lane for a graph of the usual size, and taller lanes for a large one, so that the graph has the shape of the canvas", () => {
    expect(laneRowsFor(34)).toBe(ACTIVITY_LANE_ROWS);
    expect(laneRowsFor(141)).toBe(ACTIVITY_LANE_ROWS);
    expect(laneRowsFor(740)).toBeGreaterThan(35);
    expect(laneRowsFor(740)).toBeLessThan(45);
    expect(laneRowsFor(100000)).toBeLessThanOrEqual(200);
  });
  it("makes the 740-item Everything view about twice as wide as it is tall", () => {
    const { model } = make(SPEC_HUGE, { focus: { mode: "everything" } });
    const slots = layoutActivity(model, new Map());
    const cols = Math.max(...[...slots.values()].map((s) => s.col)) + 1;
    const rows = Math.max(...[...slots.values()].map((s) => s.row)) + 1;
    const aspect = (cols * 322) / (rows * 60);
    expect(aspect).toBeGreaterThan(1.4);
    expect(aspect).toBeLessThan(3.6); // a card is 250 wide since the two-line titles
  });
});

describe("layoutActivity", () => {
  it("gives every card a slot of its own", () => {
    const { model } = make();
    const slots = layoutActivity(model, new Map());
    expect(slots.size).toBe(model.nodes.length);
    expect(new Set([...slots.values()].map(key)).size).toBe(slots.size);
  });

  it("puts the columns in order: hosts, accounts, processes, files, addresses, findings", () => {
    const { model } = make();
    const slots = layoutActivity(model, new Map());
    const lastOf = new Map<number, number>();
    const firstOf = new Map<number, number>();
    for (const n of model.nodes) {
      const c = slots.get(n.id)!.col;
      lastOf.set(n.column, Math.max(lastOf.get(n.column) ?? -1, c));
      firstOf.set(n.column, Math.min(firstOf.get(n.column) ?? Infinity, c));
    }
    const cols = [...firstOf.keys()].sort((a, b) => a - b);
    for (let i = 1; i < cols.length; i++) expect(firstOf.get(cols[i])!).toBeGreaterThan(lastOf.get(cols[i - 1])!);
  });

  it("keeps a column in one lane unless it has more than about 20 cards", () => {
    for (const spec of [SPEC_SMALL, SPEC_HUGE, SPEC_ONE_HOST]) {
      const { model } = make(spec);
      const slots = layoutActivity(model, new Map());
      const byCol = new Map<number, Set<number>>();
      const count = new Map<number, number>();
      for (const n of model.nodes) {
        (byCol.get(n.column) ?? byCol.set(n.column, new Set()).get(n.column)!).add(slots.get(n.id)!.col);
        count.set(n.column, (count.get(n.column) ?? 0) + 1);
      }
      for (const [c, lanes] of byCol) {
        if (count.get(c)! <= ACTIVITY_LANE_AT) expect(lanes.size).toBe(1);
        else expect(lanes.size).toBe(activityLanes(count.get(c)!));
      }
    }
  });

  it("fits the default view of the 740-item case in about twenty rows", () => {
    const { model } = make();
    const slots = layoutActivity(model, new Map());
    const rows = [...slots.values()].map((s) => s.row);
    expect(Math.min(...rows)).toBe(0);
    expect(Math.max(...rows)).toBeLessThan(26);
  });

  it("orders the processes of a column by the row of their host, then by first seen", () => {
    const { model } = make(SPEC_SMALL, { focus: { mode: "everything" } });
    const slots = layoutActivity(model, new Map());
    const hostRow = (id: string) => slots.get(id)!.row;
    const procs = model.nodes.filter((n) => n.kind === "process");
    const withHost = procs
      .map((p) => {
        const e = model.edges.find((x) => x.kind === "ran_on" && x.source === p.id);
        return e ? { p, host: hostRow(e.target), row: slots.get(p.id)!.row } : null;
      })
      .filter((x): x is NonNullable<typeof x> => x !== null);
    const sorted = [...withHost].sort((a, b) => a.row - b.row);
    for (let i = 1; i < sorted.length; i++) expect(sorted[i].host).toBeGreaterThanOrEqual(sorted[i - 1].host);
  });

  it("sorts the findings by severity, then by time", () => {
    const { model } = make();
    const slots = layoutActivity(model, new Map());
    const f = model.nodes.filter((n) => n.kind === "finding");
    const ordered = [...f].sort((a, b) => slots.get(a.id)!.col - slots.get(b.id)!.col || slots.get(a.id)!.row - slots.get(b.id)!.row);
    for (let i = 1; i < ordered.length; i++) {
      const a = ordered[i - 1];
      const b = ordered[i];
      expect(rankOf(a.severity)).toBeGreaterThanOrEqual(rankOf(b.severity));
      if (a.severity === b.severity) expect(a.seen!.from).toBeLessThanOrEqual(b.seen!.from);
    }
  });

  it("is the same every time", () => {
    const { model } = make();
    expect([...layoutActivity(model, new Map())]).toEqual([...layoutActivity(model, new Map())]);
  });

  it("brings a layout back unchanged when nothing changed", () => {
    const { model } = make();
    const first = layoutActivity(model, new Map());
    expect([...layoutActivity(model, first)]).toEqual([...first]);
  });
});

describe("opening a group", () => {
  function pair() {
    const doc = mockDoc(SPEC_HUGE);
    const ix = indexActivity(doc);
    const before = selectActivity(ix, opts());
    const g = before.groups.find((x) => x.kind === "process" && x.parent)!;
    const after = selectActivity(ix, opts({ expanded: new Map([[g.id, 25]]) }));
    const a = buildActivityModel({ kase: kase(), doc }, ix, before);
    const b = buildActivityModel({ kase: kase(), doc }, ix, after);
    return { a, b, g };
  }

  it("leaves every other column where it was", () => {
    const { a, b, g } = pair();
    const s1 = layoutActivity(a, new Map());
    const s2 = layoutActivity(b, s1);
    const col = a.byId.get(g.id)!.column;
    for (const n of a.nodes) {
      if (n.column === col || !b.byId.has(n.id)) continue;
      expect(s2.get(n.id)).toEqual(s1.get(n.id));
    }
  });

  it("keeps the cards of its own column above the opened group where they were, and puts the new ones in place", () => {
    const { a, b, g } = pair();
    const s1 = layoutActivity(a, new Map());
    const s2 = layoutActivity(b, s1);
    const old = s1.get(g.id)!;
    for (const n of a.nodes) {
      const p = s1.get(n.id)!;
      if (n.id === g.id || n.column !== a.byId.get(g.id)!.column || !b.byId.has(n.id)) continue;
      if (p.col === old.col && p.row < old.row) expect(s2.get(n.id)).toEqual(p);
    }
    const added = b.nodes.filter((n) => !a.byId.has(n.id) && n.kind === "process");
    expect(added.length).toBe(25);
    const used = new Set([...s2.values()].map(key));
    expect(used.size).toBe(s2.size);
  });
});

describe("a model with nothing", () => {
  it("has no slots", () => {
    const m: GraphModel = { nodes: [], edges: [], byId: new Map(), foldedInto: new Map(), endpointsOutside: 0 };
    expect(layoutActivity(m, new Map()).size).toBe(0);
  });
});

describe("closing a group", () => {
  it("lays out again from the start when many cards went away, so that no hole is left", () => {
    const doc = mockDoc(SPEC_HUGE);
    const ix = indexActivity(doc);
    const before = selectActivity(ix, opts());
    const g = before.groups.find((x) => x.kind === "process" && x.parent)!;
    const open = buildActivityModel({ kase: kase(), doc }, ix, selectActivity(ix, opts({ expanded: new Map([[g.id, 25]]) })));
    const closed = buildActivityModel({ kase: kase(), doc }, ix, before);
    const s1 = layoutActivity(open, new Map());
    const s2 = layoutActivity(closed, s1);
    expect([...s2]).toEqual([...layoutActivity(closed, new Map())]);
  });
});
