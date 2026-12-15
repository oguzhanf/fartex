import { describe, expect, it } from "vitest";
import { doc, entity, gedge, gnode, kase, sampleDoc } from "../fixtures";
import { buildDocModel, nodeId, viewOfKind, type DocInput } from "./model";

const input = (extra: Partial<DocInput> = {}): DocInput => ({ kase: kase(), doc: sampleDoc(), ...extra });
const ids = (m: ReturnType<typeof buildDocModel>, kind?: string) => m.nodes.filter((n) => !kind || n.kind === kind).map((n) => n.id);
const edge = (m: ReturnType<typeof buildDocModel>, a: string, b: string) => m.edges.find((e) => e.source === a && e.target === b);

describe("buildDocModel: the Evidence trail", () => {
  const m = buildDocModel(input(), { view: "trail" });
  it("holds the case, the endpoints, the collections, the evidence and the findings, and no entity", () => {
    expect(new Set(m.nodes.map((n) => n.kind))).toEqual(new Set(["case", "endpoint", "collection", "evidence", "finding"]));
    expect(m.byId.has("entity:h1")).toBe(false);
  });
  it("puts each kind in its column", () => {
    const col = (k: string) => m.nodes.find((n) => n.kind === k)!.column;
    expect([col("endpoint"), col("case"), col("collection"), col("evidence"), col("finding")]).toEqual([0, 0, 1, 2, 3]);
  });
  it("links with the words of the contract", () => {
    expect(edge(m, "endpoint:e1", "collection:c1")!.label).toBe("is source for");
    expect(edge(m, "collection:c1", "evidence:v1")!.label).toBe("produced");
    expect(edge(m, "evidence:v1", "finding:f1")!.label).toBe("supports");
  });
  it("hangs evidence that no collection made, and a finding that no evidence supports, off the case node", () => {
    const c = nodeId("case", "case-1");
    expect(edge(m, c, "evidence:v2")!.label).toBe("holds");
    expect(edge(m, c, "finding:f1")).toBeUndefined();
    const lone = buildDocModel(input({ doc: doc([gnode("finding:z", { kind: "finding", label: "Z", severity: "low" })], []) }), { view: "trail" });
    expect(edge(lone, c, "finding:z")!.label).toBe("records");
  });
  it("ignores an edge to a node that is not in the document, and keeps edge ids unique", () => {
    const d = sampleDoc();
    d.edges.push(gedge("supports", "evidence:gone", "finding:f1"));
    const x = buildDocModel(input({ doc: d }), { view: "trail" });
    expect(x.edges.some((e) => e.source === "evidence:gone")).toBe(false);
    expect(new Set(x.edges.map((e) => e.id)).size).toBe(x.edges.length);
  });
  it("makes only the case node for an empty document, and nothing before the case has loaded", () => {
    expect(ids(buildDocModel(input({ doc: doc([], []) }), { view: "trail" }))).toEqual([nodeId("case", "case-1")]);
    expect(buildDocModel(input({ kase: null }), { view: "trail" }).nodes).toEqual([]);
    expect(buildDocModel(input({ doc: null }), { view: "trail" }).nodes.map((n) => n.kind)).toEqual(["case"]);
  });
  it("shows the state of the analysis on an evidence card: a ring while it runs or fails, a pill when it is done", () => {
    const d = sampleDoc();
    d.nodes.push(
      gnode("evidence:r", { kind: "evidence", label: "run.evtx", status: "running", event_log: true, size_bytes: 1, sha256: "cc".repeat(32) }),
      gnode("evidence:x", { kind: "evidence", label: "bad.evtx", status: "failed", event_log: true, size_bytes: 1, sha256: "dd".repeat(32) }),
    );
    const x = buildDocModel(input({ doc: d }), { view: "trail" });
    expect(x.byId.get("evidence:r")).toMatchObject({ ring: "active", pulse: true });
    expect(x.byId.get("evidence:x")).toMatchObject({ ring: "bad", pulse: false, attention: true });
    expect(x.byId.get("evidence:v1")!.card.pill).toMatchObject({ label: "Analysed", tone: "ok" });
    expect(x.byId.get("evidence:v1")!.ring).toBeNull();
    // A file that is not an event log carries no pill: it would be noise on every file.
    expect(x.byId.get("evidence:v2")!.card.pill).toBeUndefined();
  });
  it("pulses only while a run is really going", () => {
    const x = buildDocModel(input(), { view: "trail" });
    expect(x.nodes.filter((n) => n.pulse)).toEqual([]);
  });
  it("folds many evidence items of one parent into one group, as before", () => {
    const nodes = [gnode("collection:c1", { kind: "collection", label: "c", status: "done" })];
    const edges = [];
    for (let i = 0; i < 13; i++) {
      nodes.push(gnode(`evidence:v${i}`, { kind: "evidence", label: `f${i}`, status: "not_event_log", size_bytes: 1, sha256: String(i).padStart(64, "0") }));
      edges.push(gedge("produced", "collection:c1", `evidence:v${i}`));
    }
    nodes.push(gnode("finding:f", { kind: "finding", label: "F", severity: "low" }));
    edges.push(gedge("supports", "evidence:v3", "finding:f"));
    const m = buildDocModel(input({ doc: doc(nodes, edges) }), { view: "trail" });
    const g = m.nodes.find((n) => n.kind === "group")!;
    expect(g.count).toBe(13);
    expect(m.foldedInto.get("evidence:v3")).toBe(g.id);
    expect(edge(m, g.id, "finding:f")).toBeDefined();
    const open = buildDocModel(input({ doc: doc(nodes, edges) }), { view: "trail", expanded: new Set([g.id]) });
    expect(ids(open, "group")).toEqual([]);
    expect(ids(open, "evidence")).toHaveLength(13);
  });
  it("takes the progress of a collection and the connection of an endpoint from the lists when it has them", () => {
    const x = buildDocModel(
      input({
        collections: [{ id: "c1", case_id: "c", endpoint_id: "e1", profile: "p", status: "done", requested_at: "x", stats: { files_done: 3, files_total: 3 } }],
        endpoints: [{ id: "e1", hostname: "FS03", os: "windows", last_seen_at: null, connected: true }],
      }),
      { view: "trail" },
    );
    expect(x.byId.get("collection:c1")!.card.fact).toMatch(/3/);
    expect(x.byId.get("endpoint:e1")!.card.pill).toMatchObject({ label: "Connected" });
    expect(m.byId.get("endpoint:e1")!.card.pill).toBeUndefined();
  });
});

describe("buildDocModel: the Activity view", () => {
  const m = buildDocModel(input(), { view: "activity" });
  it("holds hosts, accounts, processes, files, addresses and findings, and nothing of the trail", () => {
    expect(new Set(m.nodes.map((n) => n.kind))).toEqual(new Set(["host", "account", "process", "file", "address", "finding"]));
  });
  it("lays the columns out left to right in the order of the plan", () => {
    const col = (k: string) => m.nodes.find((n) => n.kind === k)!.column;
    expect(["host", "account", "process", "file", "address", "finding"].map(col)).toEqual([0, 1, 2, 3, 4, 5]);
    expect(m.columns!.map((c) => c.title)).toEqual(["Hosts", "Accounts", "Processes", "Files", "Addresses", "Findings"]);
  });
  it("gives an entity the id of the document, its own kind, and the id of the thing in the API", () => {
    const h = m.byId.get("entity:h1")!;
    expect(h).toMatchObject({ kind: "host", entityId: "h1", label: "FS03.offsec.lan" });
    expect(nodeId("host", "h1")).toBe("entity:h1");
    expect(nodeId("process", "p1")).toBe("entity:p1");
  });
  it("shows the file name and not the whole path on a process or a file, and keeps the path for the inspector", () => {
    expect(m.byId.get("entity:p1")!.label).toBe("cmd.exe");
    expect(m.byId.get("entity:p1")!.raw).toBe("c:\\windows\\system32\\cmd.exe");
    expect(m.byId.get("entity:x1")!.label).toBe("mimilsa.log");
    expect(m.byId.get("entity:a2")!.label).toBe("OFFSEC\\alice");
  });
  it("labels every edge in plain words", () => {
    const word = (a: string, b: string) => edge(m, a, b)!.label;
    expect(word("entity:a2", "entity:h1")).toBe("logged on to (log)");
    expect(word("entity:p1", "entity:p2")).toBe("started (log)");
    expect(word("entity:p2", "entity:a1")).toBe("ran as (log)");
    expect(word("entity:p2", "entity:x1")).toBe("wrote (log)");
    expect(word("entity:p2", "entity:d1")).toBe("connected to (log)");
    expect(word("entity:p1", "entity:h1")).toBe("ran on (log)");
    expect(word("finding:f1", "entity:h1")).toBe("involves the host");
  });
  it("draws every edge from the lower column to the higher one, and marks the ones that point back", () => {
    const logon = edge(m, "entity:a2", "entity:h1")!;
    expect(logon).toMatchObject({ from: "entity:h1", to: "entity:a2", reversed: true });
    const wrote = edge(m, "entity:p2", "entity:x1")!;
    expect(wrote).toMatchObject({ from: "entity:p2", to: "entity:x1", reversed: false });
    const started = edge(m, "entity:p1", "entity:p2")!;
    expect(started).toMatchObject({ from: "entity:p1", to: "entity:p2", reversed: false });
    for (const e of m.edges) expect(m.byId.get(e.from)!.column).toBeLessThanOrEqual(m.byId.get(e.to)!.column);
  });
  it("makes a finding that involves things point back at the entity, and keeps its id", () => {
    expect(m.byId.has("finding:f1")).toBe(true);
    expect(edge(m, "finding:f1", "entity:h1")).toMatchObject({ from: "entity:h1", reversed: true });
  });
  it("makes the same finding node in both views", () => {
    const t = buildDocModel(input(), { view: "trail" });
    expect(t.byId.get("finding:f1")!.entityId).toBe(m.byId.get("finding:f1")!.entityId);
    expect(t.byId.get("finding:f1")!.label).toBe(m.byId.get("finding:f1")!.label);
  });
  it("says what an entity is on its card, with its attributes in words", () => {
    expect(m.byId.get("entity:a1")!.card.fact).toMatch(/built-in/i);
    expect(m.byId.get("entity:a1")!.card.fact).toMatch(/domain unknown/i);
    expect(m.byId.get("entity:h1")!.card.fact).toMatch(/Host/);
  });
  it("is empty when the document has no entity, apart from the findings", () => {
    const x = buildDocModel(input({ doc: doc([gnode("endpoint:e1", { kind: "endpoint", label: "FS03" })], []) }), { view: "activity" });
    expect(x.nodes).toEqual([]);
  });
  it("makes searchable names that include the kind, the full path and the ref", () => {
    expect(m.byId.get("entity:p1")!.name).toContain("windows\\system32\\cmd.exe");
    expect(m.byId.get("finding:f1")!.ref).toBe("f-0001");
  });
});

describe("buildDocModel: text from evidence", () => {
  it("shows a hostile name inert, and keeps the raw text for the title and the screen reader", () => {
    const evil = "evil\u202egpj.exe";
    const d = doc([entity("p", "process", `c:\\x\\${evil}`), gnode("finding:f", { kind: "finding", label: `T${"\u0007"}`, severity: "high" })], []);
    const m = buildDocModel(input({ doc: d }), { view: "activity" });
    const p = m.byId.get("entity:p")!;
    expect(p.label).toBe("evil[U+202E]gpj.exe");
    expect(p.raw).toBe(`c:\\x\\${evil}`);
    expect(m.byId.get("finding:f")!.label).toBe("T[U+0007]");
  });
  it("cuts a very long name with a plain ellipsis and never inside an escape", () => {
    const long = "a".repeat(60) + "\u202e" + "b".repeat(10);
    const m = buildDocModel(input({ doc: doc([entity("f", "file", long)], []) }), { view: "activity" });
    const l = m.byId.get("entity:f")!.label;
    expect(l.length).toBeLessThanOrEqual(41);
    expect(l).not.toMatch(/\\u?\{?[0-9A-F]{0,3}…$/);
  });
});

describe("the notice for a graph that was cut", () => {
  it("says how many items are shown and how many there are", () => {
    const d = sampleDoc();
    d.truncated = true;
    d.dropped_nodes = 40;
    const m = buildDocModel(input({ doc: d }), { view: "activity" });
    expect(m.notice).toBe(`Showing the ${d.nodes.length} most connected items of ${d.nodes.length + 40}`);
    expect(buildDocModel(input(), { view: "activity" }).notice).toBeNull();
  });
});

describe("viewOfKind", () => {
  it("tells the view that a kind belongs to", () => {
    expect(viewOfKind("host")).toBe("activity");
    expect(viewOfKind("address")).toBe("activity");
    expect(viewOfKind("evidence")).toBe("trail");
    expect(viewOfKind("endpoint")).toBe("trail");
    expect(viewOfKind("case")).toBe("trail");
    expect(viewOfKind("finding")).toBe("both");
  });
});

import { columnHeaders, layoutSlots } from "./layout";
import { neighbor, pathSets, relatedSet } from "./paths";

describe("layout and paths of the Activity view", () => {
  const m = buildDocModel(input(), { view: "activity" });
  const slots = layoutSlots(m, new Map());
  it("gives every node a slot in the column of its kind, and no two cards touch", () => {
    expect(slots.size).toBe(m.nodes.length);
    const seen = new Set<string>();
    for (const n of m.nodes) {
      const s = slots.get(n.id)!;
      expect(s.col).toBe(n.column);
      const k = `${s.col}:${s.row}`;
      expect(seen.has(k)).toBe(false);
      seen.add(k);
    }
  });
  it("is the same every time", () => {
    expect([...layoutSlots(buildDocModel(input(), { view: "activity" }), new Map())]).toEqual([...slots]);
  });
  it("puts the words of the view over the columns", () => {
    expect(columnHeaders(m, slots).map((h) => h.title)).toEqual(["Hosts", "Accounts", "Processes", "Files", "Addresses", "Findings"]);
    const t = buildDocModel(input(), { view: "trail" });
    expect(columnHeaders(t, layoutSlots(t, new Map())).map((h) => h.title)).toEqual(["Endpoints", "Collections", "Evidence", "Findings in graph"]);
  });
  it("follows the drawing order for the path of a node: left is the lower column", () => {
    const { up, down } = pathSets(m, "entity:p2");
    // p2 ran as a1 (account, column 1), wrote x1, connected to d1; it was started by p1 (same column): p1 is on its way in.
    expect(up.has("entity:a1")).toBe(true);
    expect(down.has("entity:x1")).toBe(true);
    expect(down.has("entity:d1")).toBe(true);
    expect(relatedSet(m, "entity:p2").has("entity:h2")).toBe(false);
  });
  it("does not light a whole connected component", () => {
    const set = relatedSet(m, "entity:a2");
    expect(set.has("entity:h1")).toBe(true);
    // From a2 the path goes left to the host it logged on to, and on to the right: not to a1 or h2.
    expect(set.has("entity:h2")).toBe(false);
  });
  it("moves with the arrow keys along the connections, left to the lower column", () => {
    expect(neighbor(m, slots, "entity:a2", "left")).toBe("entity:h1");
    expect(neighbor(m, slots, "entity:p2", "right")).toBeDefined();
  });
});
