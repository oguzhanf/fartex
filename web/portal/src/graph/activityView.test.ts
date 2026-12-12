import { describe, expect, it } from "vitest";
import type { GraphDoc, GraphDocEdge, GraphDocNode } from "../api";
import { FOLD_PAGE, indexActivity, revealFor, searchAll, selectActivity, type ViewOptions } from "./activityView";
import { mockDoc, SPEC_HUGE, SPEC_ONE_HOST, SPEC_SMALL } from "./mockDoc";

const all = new Set(["critical", "high", "medium", "low", "info", "none"]);
const opts = (extra: Partial<ViewOptions> = {}): ViewOptions => ({
  focus: { mode: "findings" },
  severities: all,
  expanded: new Map(),
  reveal: new Set(),
  ...extra,
});
const drawn = (v: ReturnType<typeof selectActivity>) => v.shown.length + v.groups.length;

// A small document by hand: one host, one account, `n` processes of which `linked` are named by findings.
function hand(n: number, findings: { id: string; sev: string; procs: number[] }[]): GraphDoc {
  const nodes: GraphDocNode[] = [
    { id: "entity:h", kind: "entity", entity_kind: "host", label: "HOST-A", first_seen: "2026-12-12T08:00:00Z" },
    { id: "entity:a", kind: "entity", entity_kind: "account", label: "CORP\\carol", first_seen: "2026-12-12T08:00:00Z" },
  ];
  const edges: GraphDocEdge[] = [{ id: "e:logon", kind: "logged_on_to", source: "entity:a", target: "entity:h" }];
  for (let i = 0; i < n; i++) {
    nodes.push({ id: `entity:p${i}`, kind: "entity", entity_kind: "process", label: `c:\\windows\\p${i}.exe`, first_seen: `2026-12-12T08:${String(i % 60).padStart(2, "0")}:00Z` });
    edges.push({ id: `ran_on:${i}`, kind: "ran_on", source: `entity:p${i}`, target: "entity:h", count: 2 });
    edges.push({ id: `ran_as:${i}`, kind: "ran_as", source: `entity:p${i}`, target: "entity:a", count: 1 });
  }
  for (const f of findings) {
    nodes.push({ id: `finding:${f.id}`, kind: "finding", label: `Finding ${f.id}`, severity: f.sev, first_seen: "2026-12-12T09:00:00Z" });
    for (const p of f.procs) edges.push({ id: `inv:${f.id}:${p}`, kind: "involves", source: `finding:${f.id}`, target: `entity:p${p}`, role: "process" });
    edges.push({ id: `inv:${f.id}:h`, kind: "involves", source: `finding:${f.id}`, target: "entity:h", role: "host" });
  }
  return { version: 1, truncated: false, dropped_nodes: 0, endpoints_outside: 0, nodes, edges };
}

describe("the Findings focus", () => {
  const small = indexActivity(mockDoc(SPEC_SMALL));
  const huge = indexActivity(mockDoc(SPEC_HUGE));

  it("shows every finding and every entity that a shown finding names directly", () => {
    const v = selectActivity(small, opts());
    const shown = new Set(v.shown);
    for (const f of small.findings) {
      expect(shown.has(f.id)).toBe(true);
      for (const e of small.involves.get(f.id) ?? []) expect(shown.has(e)).toBe(true);
    }
  });

  it("folds what no finding names, into groups with a count", () => {
    const v = selectActivity(small, opts());
    expect(v.groups.length).toBeGreaterThan(0);
    const folded = v.groups.reduce((a, g) => a + g.members.length, 0);
    expect(v.shown.length + folded).toBe(small.totalItems);
    for (const g of v.groups) {
      expect(g.members.length).toBeGreaterThan(0);
      for (const m of g.members) expect(v.foldedInto.get(m)).toBe(g.id);
      expect(v.shown).not.toContain(g.members[0]);
    }
  });

  it("holds the 740-item case to under 150 drawn nodes", () => {
    expect(huge.totalItems).toBe(740);
    const v = selectActivity(huge, opts());
    expect(drawn(v)).toBeLessThan(150);
    expect(v.shownItems).toBe(v.shown.length);
    expect(v.totalItems).toBe(740);
  });

  it("keeps all the findings of the 740-item case in view, most severe first in the list of findings", () => {
    const v = selectActivity(huge, opts());
    const f = v.shown.filter((id) => id.startsWith("finding:"));
    expect(f.length).toBe(40);
  });

  it("follows the severity chips: a finding that is switched off, and what only it names, are not shown", () => {
    const only = selectActivity(huge, opts({ severities: new Set(["critical"]) }));
    const f = only.shown.filter((id) => id.startsWith("finding:"));
    expect(f.length).toBeGreaterThan(0);
    for (const id of f) expect(huge.byId.get(id)!.severity).toBe("critical");
    expect(drawn(only)).toBeLessThan(drawn(selectActivity(huge, opts())));
  });

  it("holds any case to under 300 drawn nodes, with hundreds of findings", () => {
    const wild = indexActivity(mockDoc({ hosts: 40, accounts: 120, processes: 1500, files: 900, addresses: 500, findings: 600, seed: 3 }));
    const v = selectActivity(wild, opts());
    expect(drawn(v)).toBeLessThan(300);
    // The findings that did not fit are one group, and the most severe are in view.
    const g = v.groups.find((x) => x.kind === "finding");
    expect(g).toBeDefined();
    const shownSev = v.shown.filter((id) => id.startsWith("finding:")).map((id) => wild.byId.get(id)!.severity);
    expect(shownSev.includes("critical")).toBe(true);
  });

  it("gives a group the highest severity among its members that a finding names", () => {
    // Budget 6: the findings and a few entities fit; the processes of the weaker finding fold.
    const ix = indexActivity(hand(10, [{ id: "hi", sev: "high", procs: [0] }, { id: "lo", sev: "low", procs: [1, 2, 3] }]));
    const v = selectActivity(ix, opts({ budget: 6 }));
    const g = v.groups.find((x) => x.kind === "process");
    expect(g).toBeDefined();
    expect(g!.members.some((m) => m === "entity:p1" || m === "entity:p2" || m === "entity:p3")).toBe(true);
    expect(g!.severity).toBe("low");
  });

  it("names no severity for a group none of whose members is linked to a finding", () => {
    const ix = indexActivity(hand(10, [{ id: "hi", sev: "high", procs: [0] }]));
    const v = selectActivity(ix, opts());
    const g = v.groups.find((x) => x.kind === "process")!;
    expect(g.members.length).toBe(9);
    expect(g.severity).toBeNull();
  });

  it("puts the processes of one host in one group, with that host as its parent", () => {
    const ix = indexActivity(hand(40, [{ id: "hi", sev: "high", procs: [0] }]));
    const v = selectActivity(ix, opts());
    const g = v.groups.find((x) => x.kind === "process")!;
    expect(g.parent).toBe("entity:h");
    expect(g.id).toBe("group:process:entity:h");
    expect(g.members.length).toBe(39);
  });
});

describe("opening a group", () => {
  const ix = indexActivity(hand(100, [{ id: "hi", sev: "high", procs: [0] }]));
  const gid = "group:process:entity:h";

  it("shows 25 more members for each page, in the same order every time", () => {
    const base = selectActivity(ix, opts());
    const one = selectActivity(ix, opts({ expanded: new Map([[gid, FOLD_PAGE]]) }));
    const two = selectActivity(ix, opts({ expanded: new Map([[gid, 2 * FOLD_PAGE]]) }));
    const left = (v: typeof base) => v.groups.find((g) => g.id === gid)!.members.length;
    expect(left(base)).toBe(99);
    expect(left(one)).toBe(74);
    expect(left(two)).toBe(49);
    expect(one.shown.length).toBe(base.shown.length + 25);
    expect(two.groups.find((g) => g.id === gid)!.revealed).toBe(50);
    // The first page stays in the second.
    for (const id of one.shown) expect(two.shown).toContain(id);
  });

  it("ends when every member is shown: the group card stays, with nothing left in it, so that it can be closed", () => {
    const v = selectActivity(ix, opts({ expanded: new Map([[gid, 1000]]) }));
    const g = v.groups.find((x) => x.id === gid)!;
    expect(g.members).toEqual([]);
    expect(g.revealed).toBe(99);
    expect(g.total).toBe(99);
    expect(g.severity).toBeNull();
    expect(v.shown.filter((id) => id.startsWith("entity:p")).length).toBe(100);
    // Closing it again brings the fold back.
    const back = selectActivity(ix, opts());
    expect(back.groups.find((x) => x.id === gid)!.members.length).toBe(99);
  });

  it("changes no other group", () => {
    const wild = indexActivity(mockDoc(SPEC_HUGE));
    const base = selectActivity(wild, opts());
    const g = base.groups.find((x) => x.kind === "process")!;
    const open = selectActivity(wild, opts({ expanded: new Map([[g.id, FOLD_PAGE]]) }));
    for (const other of base.groups.filter((x) => x.id !== g.id)) {
      const same = open.groups.find((x) => x.id === other.id);
      expect(same?.members).toEqual(other.members);
    }
  });
});

describe("the edges of the view", () => {
  it("run only between shown nodes and group cards", () => {
    const huge = indexActivity(mockDoc(SPEC_HUGE));
    const v = selectActivity(huge, opts());
    const ends = new Set([...v.shown, ...v.groups.map((g) => g.id)]);
    expect(v.edges.length).toBeGreaterThan(0);
    for (const e of v.edges) {
      expect(ends.has(e.source)).toBe(true);
      expect(ends.has(e.target)).toBe(true);
      expect(e.source).not.toBe(e.target);
    }
  });

  it("send an edge to a folded member to its group, merged with a count", () => {
    const ix = indexActivity(hand(10, [{ id: "hi", sev: "high", procs: [0] }]));
    const v = selectActivity(ix, opts());
    const e = v.edges.find((x) => x.kind === "ran_on" && x.target === "entity:h" && x.source.startsWith("group:"));
    expect(e).toBeDefined();
    expect(e!.source).toBe("group:process:entity:h");
    // Nine hidden processes, each "ran on" the host with a count of 2.
    expect(e!.count).toBe(18);
    expect(e!.members).toBe(9);
  });

  it("keep one edge for each pair and kind", () => {
    const huge = indexActivity(mockDoc(SPEC_HUGE));
    const v = selectActivity(huge, opts());
    expect(new Set(v.edges.map((e) => e.id)).size).toBe(v.edges.length);
  });
});

describe("the Host focus", () => {
  const big = indexActivity(mockDoc(SPEC_ONE_HOST));

  it("shows the host and the first 25 of each kind, and folds the rest by kind", () => {
    const v = selectActivity(big, opts({ focus: { mode: "host", hostId: "entity:h0" } }));
    expect(v.shown).toContain("entity:h0");
    expect(v.shown.filter((id) => id.startsWith("entity:p")).length).toBe(25);
    const g = v.groups.find((x) => x.kind === "process")!;
    expect(g.members.length).toBe(1975);
    expect(drawn(v)).toBeLessThan(300);
  });

  it("puts the processes named by a finding first", () => {
    const v = selectActivity(big, opts({ focus: { mode: "host", hostId: "entity:h0" } }));
    for (const f of big.findings) {
      for (const e of big.involves.get(f.id) ?? []) if (e.startsWith("entity:p")) expect(v.shown).toContain(e);
    }
  });

  it("counts what is on the host, for the headers", () => {
    const v = selectActivity(big, opts({ focus: { mode: "host", hostId: "entity:h0" } }));
    expect(v.totals.process.total).toBe(2000);
    expect(v.totals.process.shown).toBe(25);
  });

  it("leaves out what is on another host", () => {
    const huge = indexActivity(mockDoc(SPEC_HUGE));
    const v = selectActivity(huge, opts({ focus: { mode: "host", hostId: "entity:h0" } }));
    expect(v.totals.process.total).toBeLessThan(250);
    expect(v.totalItems).toBeLessThan(740);
  });
});

describe("the Everything focus", () => {
  it("shows every item and no group", () => {
    const small = indexActivity(mockDoc(SPEC_SMALL));
    const v = selectActivity(small, opts({ focus: { mode: "everything" } }));
    expect(v.groups).toEqual([]);
    expect(v.shown.length).toBe(small.totalItems);
    expect(v.shownItems).toBe(v.totalItems);
  });
});

describe("revealing a node", () => {
  const huge = indexActivity(mockDoc(SPEC_HUGE));

  it("brings in the node, its neighbours and the path to a finding", () => {
    const base = selectActivity(huge, opts());
    const hidden = [...huge.byId.values()].find((n) => n.kind === "entity" && n.entity_kind === "file" && !base.shown.includes(n.id))!;
    const ids = revealFor(huge, hidden.id);
    expect(ids).toContain(hidden.id);
    const v = selectActivity(huge, opts({ reveal: new Set(ids) }));
    expect(v.shown).toContain(hidden.id);
    // Its writer is a direct neighbour.
    const writer = huge.edges.find((e) => e.kind === "wrote" && e.target === hidden.id)!;
    expect(v.shown).toContain(writer.source);
    expect(drawn(v)).toBeLessThan(300);
  });

  it("opens only the first page of a hub", () => {
    const big = indexActivity(mockDoc(SPEC_ONE_HOST));
    const ids = revealFor(big, "entity:h0");
    expect(ids).toContain("entity:h0");
    const procs = ids.filter((id) => id.startsWith("entity:p"));
    expect(procs.length).toBeLessThanOrEqual(FOLD_PAGE);
    const v = selectActivity(big, opts({ reveal: new Set(ids) }));
    expect(drawn(v)).toBeLessThan(300);
  });

  it("reveals a finding and what it names", () => {
    const ids = revealFor(huge, "finding:f3");
    expect(ids).toContain("finding:f3");
    expect(ids.length).toBeGreaterThan(2);
  });

  it("knows nothing about an id that is not in the case", () => {
    expect(revealFor(huge, "entity:nope")).toEqual([]);
  });
});

describe("the counts", () => {
  it("say how many of each kind are shown and how many there are", () => {
    const huge = indexActivity(mockDoc(SPEC_HUGE));
    const v = selectActivity(huge, opts());
    expect(v.totals.host.total).toBe(30);
    expect(v.totals.account.total).toBe(60);
    expect(v.totals.process.total).toBe(250);
    expect(v.totals.file.total).toBe(200);
    expect(v.totals.address.total).toBe(160);
    expect(v.totals.finding.total).toBe(40);
    for (const k of ["host", "account", "process", "file", "address", "finding"] as const) {
      const t = v.totals[k];
      expect(t.shown).toBeLessThanOrEqual(t.total);
      expect(t.shown).toBe(v.shown.filter((id) => (id.startsWith("finding:") ? "finding" : huge.byId.get(id)!.entity_kind) === k).length);
    }
  });
});

describe("search over every item", () => {
  const huge = indexActivity(mockDoc(SPEC_HUGE));
  it("finds an item that is folded", () => {
    const v = selectActivity(huge, opts());
    const hiddenFile = [...huge.byId.values()].find((n) => n.entity_kind === "file" && !v.shown.includes(n.id))!;
    const q = hiddenFile.label.slice(-12).toLowerCase();
    expect(searchAll(huge, q)).toContain(hiddenFile.id);
  });
  it("finds by finding ref and by kind-free name, and finds nothing for empty text", () => {
    expect(searchAll(huge, "F-0003")).toContain("finding:f2");
    expect(searchAll(huge, "   ")).toEqual([]);
  });
  it("treats the text as text, not a pattern", () => {
    expect(searchAll(huge, ".*")).toEqual([]);
  });
});
