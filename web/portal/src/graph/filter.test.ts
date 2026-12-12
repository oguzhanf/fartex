import { describe, expect, it } from "vitest";
import { collection, endpoint, evidence, finding, kase } from "../fixtures";
import { ALL_KINDS, ALL_SEVERITIES, VIEW_KINDS, activeFilterCount, allFilters, collapseFilters, isVisible, matchNodes, type Filters } from "./filter";
import { buildModel, nodeId, type GraphInput } from "./model";

const input: GraphInput = {
  kase: kase({ ref: "C-0042", title: "Payroll fraud" }),
  endpoints: [endpoint("e1", { hostname: "FIN-WS-04" })],
  collections: [collection("c1", "e1", { profile: "triage-windows" })],
  evidence: [
    evidence("v1", { original_name: "Mail Headers.txt", sha256: "ab12cd34" + "0".repeat(56), source: { flow_id: "flow-c1" } }),
    evidence("v2", { original_name: "memory.dmp", sha256: "ff99" + "1".repeat(60), source: { flow_id: "flow-c1" } }),
  ],
  findings: [
    finding("f1", ["v1"], { title: "Forwarding rule created", severity: "high" }),
    finding("f2", ["v2"], { title: "Odd logon", severity: "low" }),
  ],
};
const model = buildModel(input);

describe("matchNodes", () => {
  it("returns nothing for an empty query", () => {
    expect(matchNodes(model, "")).toEqual([]);
    expect(matchNodes(model, "   ")).toEqual([]);
  });
  it("matches a name, ignoring case", () => {
    expect(matchNodes(model, "mail head")).toEqual([nodeId("evidence", "v1")]);
    expect(matchNodes(model, "FIN-WS")).toEqual([nodeId("endpoint", "e1")]);
    expect(matchNodes(model, "forwarding")).toEqual([nodeId("finding", "f1")]);
  });
  it("matches a hash by its start only", () => {
    expect(matchNodes(model, "ab12cd")).toEqual([nodeId("evidence", "v1")]);
    expect(matchNodes(model, "12cd34")).toEqual([]);
  });
  it("matches the case by its ref", () => {
    expect(matchNodes(model, "c-0042")).toEqual([nodeId("case", "case-1")]);
  });
  it("takes the query as text, not a pattern", () => {
    expect(matchNodes(model, ".*")).toEqual([]);
  });
  it("keeps the model order", () => {
    const ids = matchNodes(model, "e");
    const order = model.nodes.map((n) => n.id).filter((id) => ids.includes(id));
    expect(ids).toEqual(order);
  });
});

describe("isVisible", () => {
  const all: Filters = { kinds: new Set(ALL_KINDS), severities: new Set(ALL_SEVERITIES) };
  it("shows everything by default", () => {
    for (const n of model.nodes) expect(isVisible(n, all)).toBe(true);
  });
  it("hides a kind that is switched off", () => {
    const f: Filters = { ...all, kinds: new Set(ALL_KINDS.filter((k) => k !== "evidence")) };
    expect(isVisible(model.byId.get(nodeId("evidence", "v1"))!, f)).toBe(false);
    expect(isVisible(model.byId.get(nodeId("finding", "f1"))!, f)).toBe(true);
  });
  it("hides a finding whose severity is switched off, and nothing else", () => {
    const f: Filters = { ...all, severities: new Set(ALL_SEVERITIES.filter((s) => s !== "low")) };
    expect(isVisible(model.byId.get(nodeId("finding", "f2"))!, f)).toBe(false);
    expect(isVisible(model.byId.get(nodeId("finding", "f1"))!, f)).toBe(true);
    expect(isVisible(model.byId.get(nodeId("evidence", "v2"))!, f)).toBe(true);
  });
  it("shows a finding with no severity under Not rated", () => {
    const m = buildModel({ ...input, findings: [finding("f9", [], { severity: null })] });
    const node = m.byId.get(nodeId("finding", "f9"))!;
    expect(isVisible(node, all)).toBe(true);
    expect(isVisible(node, { ...all, severities: new Set(ALL_SEVERITIES.filter((s) => s !== "none")) })).toBe(false);
  });
  it("lists the kinds a person can switch", () => {
    expect(ALL_KINDS).toEqual(["case", "endpoint", "collection", "evidence", "finding", "host", "account", "process", "file", "address"]);
    expect(ALL_SEVERITIES).toEqual(["critical", "high", "medium", "low", "info", "none"]);
  });
});

describe("activeFilterCount", () => {
  it("is zero when everything is shown", () => {
    expect(activeFilterCount(allFilters(), VIEW_KINDS.trail)).toBe(0);
  });
  it("counts each kind and each severity that is switched off", () => {
    const f = allFilters();
    const kinds = new Set(f.kinds);
    kinds.delete("evidence");
    kinds.delete("endpoint");
    const severities = new Set(f.severities);
    severities.delete("info");
    expect(activeFilterCount({ kinds, severities }, VIEW_KINDS.trail)).toBe(3);
  });
  it("counts only the kinds of the view that is shown", () => {
    const kinds = new Set(allFilters().kinds);
    kinds.delete("host");
    expect(activeFilterCount({ kinds, severities: allFilters().severities }, VIEW_KINDS.trail)).toBe(0);
    expect(activeFilterCount({ kinds, severities: allFilters().severities }, VIEW_KINDS.activity)).toBe(1);
  });
  it("does not count the severities while findings are hidden, because they cannot be seen then", () => {
    const kinds = new Set(allFilters().kinds);
    kinds.delete("finding");
    const severities = new Set(allFilters().severities);
    severities.delete("low");
    severities.delete("info");
    expect(activeFilterCount({ kinds, severities }, VIEW_KINDS.trail)).toBe(1);
  });
});

describe("collapseFilters", () => {
  it("collapses the chips when they need more room than the toolbar has", () => {
    expect(collapseFilters({ available: 600, needed: 900, collapsed: false })).toBe(true);
    expect(collapseFilters({ available: 1000, needed: 900, collapsed: false })).toBe(false);
  });
  it("does not flip back and forth at the line: it opens again only with some room to spare", () => {
    expect(collapseFilters({ available: 905, needed: 900, collapsed: true })).toBe(true);
    expect(collapseFilters({ available: 940, needed: 900, collapsed: true })).toBe(false);
    expect(collapseFilters({ available: 899, needed: 900, collapsed: false })).toBe(true);
  });
});

import { allFilters as allF, isFiltered as isF, isVisible as vis } from "./filter";
import { buildDocModel } from "./model";
import { kase as caseOf, sampleDoc } from "../fixtures";

describe("filters for the two views", () => {
  it("lists the kinds that each view holds, in the order of its columns", () => {
    expect(VIEW_KINDS.trail).toEqual(["case", "endpoint", "collection", "evidence", "finding"]);
    expect(VIEW_KINDS.activity).toEqual(["host", "account", "process", "file", "address", "finding"]);
    for (const k of [...VIEW_KINDS.trail, ...VIEW_KINDS.activity]) expect(ALL_KINDS).toContain(k);
  });
  it("shows every kind of the Activity view at first, and hides one that is switched off", () => {
    const m = buildDocModel({ kase: caseOf(), doc: sampleDoc() }, { view: "activity" });
    const f = allF();
    expect(m.nodes.every((n) => vis(n, f))).toBe(true);
    const kinds = new Set(f.kinds);
    kinds.delete("process");
    const g = { ...f, kinds };
    expect(isF(g)).toBe(true);
    expect(m.nodes.filter((n) => !vis(n, g)).map((n) => n.kind)).toEqual(["process", "process"]);
  });
  it("filters findings by severity in the Activity view too", () => {
    const m = buildDocModel({ kase: caseOf(), doc: sampleDoc() }, { view: "activity" });
    const f = allF();
    const severities = new Set(f.severities);
    severities.delete("critical");
    const hidden = m.nodes.filter((n) => !vis(n, { ...f, severities }));
    expect(hidden.map((n) => n.id)).toEqual(["finding:f2"]);
  });
});

describe("a group card follows the kind that it holds", () => {
  const group = (groupKind: "process" | "file" | "evidence" | "finding") =>
    ({ ...model.nodes[0], kind: "group" as const, groupKind, severity: null }) as never;
  const without = (k: (typeof ALL_KINDS)[number]): Filters => ({ ...allFilters(), kinds: new Set(ALL_KINDS.filter((x) => x !== k)) });
  it("hides a group of processes with the processes, and not with the evidence", () => {
    expect(isVisible(group("process"), without("process"))).toBe(false);
    expect(isVisible(group("process"), without("evidence"))).toBe(true);
    expect(isVisible(group("process"), allFilters())).toBe(true);
  });
  it("still treats a group with no kind as evidence, as in the Trail", () => {
    const g = { ...model.nodes[0], kind: "group" as const } as never;
    expect(isVisible(g, without("evidence"))).toBe(false);
    expect(isVisible(g, without("process"))).toBe(true);
  });
  it("hides a group of files with the files", () => {
    expect(isVisible(group("file"), without("file"))).toBe(false);
  });
});
