import { describe, expect, it } from "vitest";
import { kase } from "../fixtures";
import { indexActivity, selectActivity, type ViewOptions } from "./activityView";
import { buildActivityModel, groupWords } from "./activityModel";
import { mockDoc, SPEC_HUGE, SPEC_SMALL } from "./mockDoc";
import { partsToText } from "../text";

const all = new Set(["critical", "high", "medium", "low", "info", "none"]);
const opts = (extra: Partial<ViewOptions> = {}): ViewOptions => ({ focus: { mode: "findings" }, severities: all, expanded: new Map(), reveal: new Set(), ...extra });

describe("buildActivityModel", () => {
  const doc = mockDoc(SPEC_HUGE);
  const ix = indexActivity(doc);
  const v = selectActivity(ix, opts());
  const m = buildActivityModel({ kase: kase(), doc }, ix, v);

  it("has a card for each shown item and each group, and nothing else", () => {
    expect(m.nodes.length).toBe(v.shown.length + v.groups.length);
    expect(m.nodes.filter((n) => n.kind === "group").length).toBe(v.groups.length);
  });

  it("puts each kind in its column and each group in the column of the items that it holds", () => {
    for (const n of m.nodes) {
      if (n.kind === "group") expect(n.column).toBe({ host: 0, account: 1, process: 2, file: 3, address: 4, finding: 5 }[n.groupKind!]);
      else if (n.kind === "finding") expect(n.column).toBe(5);
      else expect(n.column).toBe({ host: 0, account: 1, process: 2, file: 3, address: 4 }[n.kind as "host"]);
    }
  });

  it("says in words what a group holds, how many, under whom, and the severity of its members", () => {
    const g = m.nodes.find((n) => n.kind === "group" && n.groupKind === "process" && n.parentId)!;
    const text = partsToText(g.parts!);
    expect(text).toMatch(/^\d+ more processes on /);
    expect(g.count).toBe(g.members!.length);
    const withSev = m.nodes.find((n) => n.kind === "group" && n.severity);
    expect(withSev!.card.pill).toBeDefined();
  });

  it("draws only edges between cards, and gives a merged edge its count in its words", () => {
    const ids = new Set(m.nodes.map((n) => n.id));
    for (const e of m.edges) {
      expect(ids.has(e.source)).toBe(true);
      expect(ids.has(e.target)).toBe(true);
    }
    const merged = m.edges.find((e) => /×\d+/.test(e.label));
    expect(merged).toBeDefined();
  });

  it("says what is shown of how much, and which hosts there are", () => {
    expect(m.activity!.totalItems).toBe(740);
    expect(m.activity!.shownItems).toBe(v.shown.length);
    expect(m.activity!.hosts.length).toBe(30);
    expect(m.view).toBe("activity");
  });

  it("maps a folded item to its group, so that a selection finds a card", () => {
    const [first] = [...v.foldedInto.keys()];
    expect(m.foldedInto.get(first)).toBe(v.foldedInto.get(first));
    expect(m.byId.has(m.foldedInto.get(first)!)).toBe(true);
  });

  it("is empty with no document, and the findings only with no entity", () => {
    const e = buildActivityModel({ kase: kase(), doc: null }, null, null);
    expect(e.nodes).toEqual([]);
    expect(e.view).toBe("activity");
  });

  it("keeps the times of a thing and of a group, for the time brush", () => {
    const small = indexActivity(mockDoc(SPEC_SMALL));
    const sm = buildActivityModel({ kase: kase(), doc: mockDoc(SPEC_SMALL) }, small, selectActivity(small, opts()));
    expect(sm.nodes.filter((n) => n.seen).length).toBeGreaterThan(sm.nodes.length / 2);
    for (const g of sm.nodes.filter((n) => n.kind === "group")) expect(g.seen == null || g.seen.from <= g.seen.to).toBe(true);
  });
});

describe("groupWords", () => {
  it("makes each escape in a host name a token of its own", () => {
    const doc = mockDoc(SPEC_SMALL);
    doc.nodes.find((n) => n.id === "entity:h0")!.label = "WKS‮-011";
    const ix = indexActivity(doc);
    const v = selectActivity(ix, opts());
    const g = v.groups.find((x) => x.kind === "process" && x.parent === "entity:h0")!;
    const parts = groupWords(g, ix);
    expect(parts.some((p) => "esc" in p && p.esc === "U+202E")).toBe(true);
  });
});

import { columnHeaders } from "./layout";
import { layoutActivity } from "./activityLayout";
import { headerForm } from "./header";

describe("the column headers of the Activity view", () => {
  const doc = mockDoc(SPEC_HUGE);
  const ix = indexActivity(doc);
  const m = buildActivityModel({ kase: kase(), doc }, ix, selectActivity(ix, { focus: { mode: "findings" }, severities: new Set(["critical", "high", "medium", "low", "info", "none"]), expanded: new Map(), reveal: new Set() }));
  const heads = columnHeaders(m, layoutActivity(m, new Map()));

  it("say how many of the kind are drawn, and how many there are", () => {
    const procs = heads.find((h) => h.title === "Processes")!;
    expect(procs.total).toBe(250);
    expect(procs.count).toBe(m.activity!.totals.process.shown);
    expect(procs.count).toBeLessThan(250);
    const hosts = heads.find((h) => h.title === "Hosts")!;
    expect(hosts.total).toBe(30);
  });
  it("keep the form 'N of M' when it fits, and the count alone when it does not", () => {
    expect(headerForm("Processes", 18, 230, 250)).toBe("full");
    expect(headerForm("Processes", 18, 120, 250)).toBe("short");
    // Without a total the form is the one of the Trail.
    expect(headerForm("Processes", 18, 230)).toBe("full");
  });
});
