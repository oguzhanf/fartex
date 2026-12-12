import { describe, expect, it } from "vitest";
import { collection, endpoint, evidence, finding, kase } from "../fixtures";
import { FOLD_THRESHOLD, ONLY_CASE_ENDPOINTS_ABOVE, buildModel, defaultOnlyCaseEndpoints, nodeId, type GraphInput } from "./model";

const input = (extra: Partial<GraphInput> = {}): GraphInput => ({
  kase: kase(),
  endpoints: [],
  collections: [],
  evidence: [],
  findings: [],
  ...extra,
});

const ids = (m: ReturnType<typeof buildModel>, kind?: string) =>
  m.nodes.filter((n) => !kind || n.kind === kind).map((n) => n.id);
const edge = (m: ReturnType<typeof buildModel>, a: string, b: string) =>
  m.edges.find((e) => e.source === a && e.target === b);

describe("buildModel: nodes", () => {
  it("makes an empty case a single case node", () => {
    const m = buildModel(input());
    expect(ids(m)).toEqual([nodeId("case", "case-1")]);
    expect(m.edges).toEqual([]);
    expect(m.nodes[0]).toMatchObject({ kind: "case", column: 0, label: "Phishing on finance" });
  });
  it("makes an empty model when the case is not loaded yet", () => {
    expect(buildModel(input({ kase: null })).nodes).toEqual([]);
  });
  it("puts each kind in its column", () => {
    const m = buildModel(
      input({
        endpoints: [endpoint("e1")],
        collections: [collection("c1", "e1")],
        evidence: [evidence("v1", { source: { flow_id: "flow-c1" } })],
        findings: [finding("f1", ["v1"])],
      }),
    );
    const col = (k: string) => m.nodes.find((n) => n.kind === k)!.column;
    expect([col("endpoint"), col("collection"), col("case"), col("evidence"), col("finding")]).toEqual([0, 1, 0, 2, 3]);
  });
  it("lists the endpoints that this case's collections use, then the others", () => {
    const m = buildModel(
      input({
        endpoints: [endpoint("e1"), endpoint("e2"), endpoint("e3")],
        collections: [collection("c1", "e1"), collection("c2", "e1"), collection("c3", "e3")],
      }),
    );
    // e2 has no collection in this case. It is still in the Endpoints column, after the ones that are used.
    expect(ids(m, "endpoint")).toEqual([nodeId("endpoint", "e1"), nodeId("endpoint", "e3"), nodeId("endpoint", "e2")]);
    expect(m.byId.get(nodeId("endpoint", "e1"))!.inCase).toBe(true);
    expect(m.byId.get(nodeId("endpoint", "e2"))!.inCase).toBe(false);
    expect(m.edges.filter((e) => e.source === nodeId("endpoint", "e2"))).toEqual([]);
    expect(m.endpointsOutside).toBe(1);
  });
  it("draws an endpoint with no collection in the neutral tone, with its connection", () => {
    const m = buildModel(
      input({
        endpoints: [endpoint("e1", { connected: true }), endpoint("e2", { connected: true }), endpoint("e3", { connected: false })],
        collections: [collection("c1", "e1")],
      }),
    );
    expect(m.byId.get(nodeId("endpoint", "e1"))!.card.tone).toBe("ok");
    expect(m.byId.get(nodeId("endpoint", "e2"))!.card).toMatchObject({ tone: "neutral", pill: { label: "Connected", tone: "ok" } });
    expect(m.byId.get(nodeId("endpoint", "e3"))!.card).toMatchObject({ tone: "neutral", pill: { label: "Not connected" } });
  });
  it("leaves out the endpoints that this case does not use when asked to", () => {
    const m = buildModel(
      input({ endpoints: [endpoint("e1"), endpoint("e2"), endpoint("e3")], collections: [collection("c1", "e1")] }),
      { onlyCaseEndpoints: true },
    );
    expect(ids(m, "endpoint")).toEqual([nodeId("endpoint", "e1")]);
    // The count stays, so that the chip can say how many are left out.
    expect(m.endpointsOutside).toBe(2);
  });
  it("keeps the order and the ids of the case's endpoints the same with or without the others", () => {
    const i = input({ endpoints: [endpoint("e9"), endpoint("e2"), endpoint("e5")], collections: [collection("c1", "e5"), collection("c2", "e2")] });
    const some = ids(buildModel(i, { onlyCaseEndpoints: true }), "endpoint");
    const all = ids(buildModel(i), "endpoint");
    expect(all.slice(0, some.length)).toEqual(some);
  });
  it("makes a placeholder for an endpoint that is not in the list", () => {
    const m = buildModel(input({ collections: [collection("c1", "gone", { endpoint_hostname: "OLD-PC" })] }));
    expect(m.byId.get(nodeId("endpoint", "gone"))!.label).toBe("OLD-PC");
  });
});

describe("buildModel: edges", () => {
  const full = buildModel(
    input({
      endpoints: [endpoint("e1")],
      collections: [collection("c1", "e1")],
      evidence: [
        evidence("v1", { source: { flow_id: "flow-c1" } }),
        evidence("v2", { source: { flow_id: "flow-c1" } }),
        evidence("hand"),
      ],
      findings: [finding("f1", ["v1", "v2"]), finding("f2", [])],
    }),
  );
  it("links an endpoint to its collection", () => {
    expect(edge(full, nodeId("endpoint", "e1"), nodeId("collection", "c1"))!.label).toBe("collected from");
  });
  it("links evidence to the collection with the same flow id", () => {
    expect(edge(full, nodeId("collection", "c1"), nodeId("evidence", "v1"))!.label).toBe("produced");
    expect(edge(full, nodeId("collection", "c1"), nodeId("evidence", "v2"))).toBeDefined();
  });
  it("hangs evidence added by hand off the case node", () => {
    expect(edge(full, nodeId("case", "case-1"), nodeId("evidence", "hand"))).toBeDefined();
    expect(edge(full, nodeId("collection", "c1"), nodeId("evidence", "hand"))).toBeUndefined();
  });
  it("links findings to the evidence they list", () => {
    expect(edge(full, nodeId("evidence", "v1"), nodeId("finding", "f1"))!.label).toBe("supports");
    expect(edge(full, nodeId("evidence", "v2"), nodeId("finding", "f1"))).toBeDefined();
  });
  it("hangs a finding with no evidence off the case node", () => {
    expect(edge(full, nodeId("case", "case-1"), nodeId("finding", "f2"))).toBeDefined();
  });
  it("ignores a finding link to evidence that is not in the list", () => {
    const m = buildModel(input({ evidence: [evidence("v1")], findings: [finding("f1", ["v1", "missing"])] }));
    expect(m.edges.filter((e) => e.target === nodeId("finding", "f1"))).toHaveLength(1);
  });
  it("has unique edge ids and no edge to a missing node", () => {
    expect(new Set(full.edges.map((e) => e.id)).size).toBe(full.edges.length);
    for (const e of full.edges) {
      expect(full.byId.has(e.source)).toBe(true);
      expect(full.byId.has(e.target)).toBe(true);
    }
  });
});

describe("buildModel: state", () => {
  it("rings a running collection with a pulse, and a failed one without", () => {
    const m = buildModel(
      input({
        collections: [
          collection("c1", "e1", { status: "running" }),
          collection("c2", "e1", { status: "failed" }),
          collection("c3", "e1", { status: "waiting_endpoint" }),
          collection("c4", "e1", { status: "done" }),
        ],
      }),
    );
    const n = (id: string) => m.byId.get(nodeId("collection", id))!;
    expect(n("c1")).toMatchObject({ ring: "active", pulse: true, attention: true });
    expect(n("c2")).toMatchObject({ ring: "bad", pulse: false, attention: true });
    expect(n("c3")).toMatchObject({ ring: "wait", pulse: false });
    expect(n("c4")).toMatchObject({ ring: null, pulse: false, attention: false });
  });
  it("carries severity and certainty on a finding, and tolerates null", () => {
    const m = buildModel(
      input({
        findings: [
          finding("f1", [], { severity: "critical", certainty: "inferred" }),
          finding("f2", [], { severity: null, certainty: null }),
        ],
      }),
    );
    expect(m.byId.get(nodeId("finding", "f1"))).toMatchObject({ severity: "critical", certainty: "inferred", attention: true });
    expect(m.byId.get(nodeId("finding", "f2"))).toMatchObject({ severity: null, certainty: null, attention: false });
  });
});

describe("buildModel: text from evidence", () => {
  it("passes every label through showText", () => {
    const m = buildModel(
      input({
        kase: kase({ ref: "C-1‮" }),
        endpoints: [endpoint("e1", { hostname: "ho\nst" })],
        collections: [collection("c1", "e1", { profile: "pro​file" })],
        evidence: [evidence("v1", { original_name: "evil‮txt.exe", source: { flow_id: "flow-c1" } })],
        findings: [finding("f1", ["v1"], { title: "bad\u0007title" })],
      }),
    );
    expect(m.byId.get(nodeId("evidence", "v1"))!.label).toBe("evil[U+202E]txt.exe");
    expect(m.byId.get(nodeId("endpoint", "e1"))!.label).toBe("ho[U+000A]st");
    expect(m.byId.get(nodeId("collection", "c1"))!.label).toBe("pro[U+200B]file");
    expect(m.byId.get(nodeId("finding", "f1"))!.label).toBe("bad[U+0007]title");
    expect(m.byId.get(nodeId("case", "case-1"))!.card.fact).toBe("C-1[U+202E]");
    for (const n of m.nodes) {
      expect(/[\u0000-\u001f‪-‮​-‏⁠-⁯]/.test(n.label), n.id).toBe(false);
    }
  });
  it("cuts a long name", () => {
    const m = buildModel(input({ evidence: [evidence("v1", { original_name: "x".repeat(300) })] }));
    expect(m.byId.get(nodeId("evidence", "v1"))!.label.length).toBeLessThan(80);
  });
});

describe("buildModel: folding", () => {
  const many = (n: number) =>
    Array.from({ length: n }, (_, i) => evidence(`v${String(i).padStart(3, "0")}`, { source: { flow_id: "flow-c1" } }));
  const base = (n: number, extra: Partial<GraphInput> = {}) =>
    input({ endpoints: [endpoint("e1")], collections: [collection("c1", "e1")], evidence: many(n), ...extra });

  it("folds at more than 12 siblings", () => {
    expect(FOLD_THRESHOLD).toBe(12);
    expect(ids(buildModel(base(12)), "evidence")).toHaveLength(12);
    expect(ids(buildModel(base(12)), "group")).toHaveLength(0);
    const m = buildModel(base(13));
    expect(ids(m, "evidence")).toHaveLength(0);
    const g = m.nodes.find((n) => n.kind === "group")!;
    expect(g).toMatchObject({ count: 13, column: 2, label: "13 evidence items" });
    expect(g.members).toHaveLength(13);
    expect(edge(m, nodeId("collection", "c1"), g.id)).toBeDefined();
  });
  it("sends the findings of folded evidence from the group, once", () => {
    const m = buildModel(base(14, { findings: [finding("f1", ["v001", "v002", "v003"])] }));
    const g = m.nodes.find((n) => n.kind === "group")!;
    const into = m.edges.filter((e) => e.target === nodeId("finding", "f1"));
    expect(into).toHaveLength(1);
    expect(into[0].source).toBe(g.id);
  });
  it("tells which group holds a folded item", () => {
    const m = buildModel(base(13));
    const g = m.nodes.find((n) => n.kind === "group")!;
    expect(m.foldedInto.get(nodeId("evidence", "v005"))).toBe(g.id);
  });
  it("shows the members of a group that is expanded", () => {
    const folded = buildModel(base(13));
    const g = folded.nodes.find((n) => n.kind === "group")!;
    const open = buildModel(base(13), { expanded: new Set([g.id]) });
    expect(ids(open, "group")).toHaveLength(0);
    expect(ids(open, "evidence")).toHaveLength(13);
    expect(open.byId.get(nodeId("evidence", "v000"))!.groupId).toBe(g.id);
    expect(open.foldedInto.size).toBe(0);
  });
  it("folds the case node's hand-added evidence too", () => {
    const hand = Array.from({ length: 13 }, (_, i) => evidence(`h${i}`));
    const m = buildModel(input({ evidence: hand }));
    expect(ids(m, "group")).toEqual([`group:${nodeId("case", "case-1")}`]);
  });
  it("does not fold when the threshold is lifted", () => {
    const m = buildModel(base(40), { foldThreshold: Infinity });
    expect(ids(m, "evidence")).toHaveLength(40);
  });
});

describe("buildModel: order", () => {
  it("gives the same model for the same input in any list order", () => {
    const e = [evidence("a"), evidence("b", { added_at: "2026-12-12T08:31:00Z" }), evidence("c")];
    const a = buildModel(input({ evidence: e }));
    const b = buildModel(input({ evidence: [...e].reverse() }));
    expect(ids(a)).toEqual(ids(b));
  });
});

describe("buildModel: labels", () => {
  it("cuts a long label with a plain ellipsis, and never inside an escape", () => {
    const long = "a".repeat(38) + "\u202e" + "tail";
    const m = buildModel(input({ evidence: [evidence("x", { original_name: long }), evidence("y", { original_name: "b".repeat(80) })] }));
    const labels = m.nodes.filter((n) => n.kind === "evidence").map((n) => n.label);
    for (const l of labels) {
      // The cut is on the raw text (an escape counts as one character); the escape is written after the cut.
      expect(Array.from(l.replace(/\[U\+[0-9A-F]+\]/g, "#")).length).toBeLessThanOrEqual(40);
      expect(l.endsWith("…")).toBe(true);
      expect(l).not.toContain("more)");
      expect(l).not.toMatch(/\[U\+[0-9A-F]{0,3}…$/);
    }
  });
});

describe("buildModel: card facts", () => {
  const rich = buildModel(
    input({
      kase: kase({ status: "open" }),
      endpoints: [endpoint("e1", { os: "linux", connected: true }), endpoint("e2", { os: "windows", connected: false })],
      collections: [
        collection("c1", "e1", { status: "transferring", stats: { files_done: 4, files_total: 9, bytes_done: 5200000 } }),
        collection("c2", "e2", { status: "done", stats: { files_done: 20, files_total: 20, bytes_done: 1 } }),
        collection("c3", "e2", { status: "queued" }),
      ],
      evidence: [evidence("v1", { size_bytes: 120000, sha256: "ab12cd34" + "0".repeat(56), source: { flow_id: "flow-c1" } })],
      findings: [finding("f1", ["v1"], { severity: "critical", certainty: "observed" })],
    }),
  );
  const card = (k: Parameters<typeof nodeId>[0], id: string) => rich.byId.get(nodeId(k, id))!.card;

  it("shows an endpoint's connection and its system", () => {
    expect(card("endpoint", "e1")).toMatchObject({ pill: { label: "Connected", tone: "ok" }, fact: "linux", tone: "ok" });
    expect(card("endpoint", "e2")).toMatchObject({ pill: { label: "Not connected", tone: "neutral" }, fact: "windows" });
  });
  it("gives an endpoint that is not in the list a card without a pill", () => {
    const m = buildModel(input({ collections: [collection("c1", "gone", { endpoint_hostname: "OLD-PC" })] }));
    const c = m.byId.get(nodeId("endpoint", "gone"))!.card;
    expect(c.pill).toBeUndefined();
    expect(c.fact).toBe("");
  });
  it("shows a collection's short state and its progress", () => {
    expect(card("collection", "c1")).toMatchObject({ pill: { label: "Transferring", tone: "active", pulse: true }, fact: "4 of 9 files", tone: "active" });
    expect(card("collection", "c2")).toMatchObject({ pill: { label: "Done", tone: "ok" }, fact: "20 files", tone: "ok" });
    expect(card("collection", "c3")).toMatchObject({ pill: { label: "Queued" }, fact: "" });
  });
  it("shows an evidence item's size and the start of its hash, in mono", () => {
    expect(card("evidence", "v1")).toMatchObject({ fact: "117.2 KiB · ab12cd34", mono: true, tone: "neutral" });
    expect(card("evidence", "v1").pill).toBeUndefined();
  });
  it("shows a finding's severity and certainty", () => {
    expect(card("finding", "f1")).toMatchObject({ pill: { label: "Critical", tone: "critical" }, fact: "Observed", tone: "critical" });
  });
  it("shows the case's state and ref", () => {
    expect(card("case", "case-1")).toMatchObject({ pill: { label: "Open" }, fact: "C-0001", mono: true });
  });
  it("tells how many items a group holds", () => {
    const many = Array.from({ length: 20 }, (_, i) => evidence(`m${String(i).padStart(2, "0")}`, { source: { flow_id: "flow-c1" } }));
    const m = buildModel(input({ endpoints: [endpoint("e1")], collections: [collection("c1", "e1")], evidence: many }));
    const g = m.nodes.find((n) => n.kind === "group")!;
    expect(g.label).toBe("20 evidence items");
    expect(g.card.fact).toBe("Click to open");
  });
  it("passes every fact through showText", () => {
    const m = buildModel(
      input({
        endpoints: [endpoint("e1", { os: "li‮nux" })],
        collections: [collection("c1", "e1", { status: "wei\nrd" })],
      }),
    );
    expect(m.byId.get(nodeId("endpoint", "e1"))!.card.fact).toBe("li[U+202E]nux");
    expect(m.byId.get(nodeId("collection", "c1"))!.card.pill!.label).toBe("wei[U+000A]rd");
  });
});

describe("buildModel: endpoints with one host name", () => {
  it("tells them apart: the cards would be the same otherwise", () => {
    const m = buildModel(
      input({
        endpoints: [endpoint("aaaa1111-0000", { hostname: "dev-linux-01" }), endpoint("bbbb2222-0000", { hostname: "dev-linux-01" }), endpoint("cccc3333-0000", { hostname: "other" })],
        collections: [collection("c1", "aaaa1111-0000"), collection("c2", "bbbb2222-0000")],
      }),
    );
    const a = m.byId.get(nodeId("endpoint", "aaaa1111-0000"))!;
    const b = m.byId.get(nodeId("endpoint", "bbbb2222-0000"))!;
    expect(a.label).not.toBe(b.label);
    expect(a.label).toContain("aaaa");
    expect(b.label).toContain("bbbb");
    // A name that is alone stays as it is.
    expect(m.byId.get(nodeId("endpoint", "cccc3333-0000"))?.label ?? "other").toBe("other");
  });
});

describe("defaultOnlyCaseEndpoints", () => {
  it("is on for a fleet of more than 20 endpoints, and off for 20 or fewer", () => {
    expect(ONLY_CASE_ENDPOINTS_ABOVE).toBe(20);
    expect(defaultOnlyCaseEndpoints(0)).toBe(false);
    expect(defaultOnlyCaseEndpoints(20)).toBe(false);
    expect(defaultOnlyCaseEndpoints(21)).toBe(true);
    expect(defaultOnlyCaseEndpoints(40)).toBe(true);
  });
});
