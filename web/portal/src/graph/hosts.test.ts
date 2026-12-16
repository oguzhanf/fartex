import { describe, expect, it } from "vitest";
import { doc, entity, gedge, gnode, sampleDoc } from "../fixtures";
import { buildHostOverview, defaultViewFor, MAX_PAIR_HOSTS } from "./hosts";
import { mockDoc, SPEC_HUGE, SPEC_SMALL } from "./mockDoc";
import { hostDetail, hostRelationshipId } from "./RelationshipTools";
import { presentAssertion } from "./assertionPresentation";

const finding = (id: string, sev: string, hostId: string | null, extra: Record<string, unknown> = {}) =>
  gnode(`finding:${id}`, {
    kind: "finding",
    label: `Rule ${id}`,
    severity: sev,
    certainty: "observed",
    ref: `F-${id}`,
    count: 2,
    ...(hostId ? { host: { id: hostId, display: hostId.toUpperCase() }, host_display: hostId.toUpperCase() } : {}),
    first_seen: "2021-01-01T10:00:00Z",
    last_seen: "2021-01-01T11:00:00Z",
    ...extra,
  });

describe("buildHostOverview: rows", () => {
  const d = () =>
    doc(
      [
        entity("h1", "host", "H1", { first_seen: "2021-01-01T09:00:00Z", last_seen: "2021-01-01T12:00:00Z" }),
        entity("h2", "host", "H2", { first_seen: null, last_seen: null }),
        entity("h3", "host", "H3", { first_seen: null, last_seen: null }),
        finding("a", "high", "h1"),
        finding("b", "critical", "h2"),
        finding("c", "medium", "h2", { first_seen: "2021-01-02T10:00:00Z", last_seen: "2021-01-02T11:00:00Z" }),
        finding("d", "low", null),
      ],
      [],
    );

  it("has one row for each host, the worst first, and counts by severity", () => {
    const o = buildHostOverview(d());
    expect(o.rows.map((r) => r.label)).toEqual(["H2", "H1", "H3"]);
    const h2 = o.rows[0];
    expect(h2.counts).toMatchObject({ critical: 1, medium: 1, high: 0 });
    expect(h2.findings).toBe(2);
    expect(h2.events).toBe(4);
    expect(h2.worst).toMatchObject({ severity: "critical", ref: "F-b", title: "Rule b" });
  });

  it("gives the first and last time over the host and its findings", () => {
    const o = buildHostOverview(d());
    const h1 = o.rows.find((r) => r.label === "H1")!;
    expect(h1.firstSeen).toBe("2021-01-01T09:00:00Z");
    expect(h1.lastSeen).toBe("2021-01-01T12:00:00Z");
    const h2 = o.rows.find((r) => r.label === "H2")!;
    expect(h2.firstSeen).toBe("2021-01-01T10:00:00Z");
    expect(h2.lastSeen).toBe("2021-01-02T11:00:00Z");
  });

  it("puts a host without findings last and says so", () => {
    const o = buildHostOverview(d());
    const h3 = o.rows[2];
    expect(h3.findings).toBe(0);
    expect(h3.worst).toBeNull();
  });

  it("keeps the findings that name no host in a row of their own, so that the counts add up", () => {
    const o = buildHostOverview(d());
    expect(o.noHost).toMatchObject({ findings: 1, counts: { low: 1 } });
    const sum = o.rows.reduce((n, r) => n + r.findings, 0) + (o.noHost?.findings ?? 0);
    expect(sum).toBe(o.totals.findings);
    expect(o.totals.findings).toBe(4);
  });

  it("matches a finding to its host by id, not by the text of the name", () => {
    const x = doc([entity("h1", "host", "SAME"), entity("h2", "host", "SAME"), finding("a", "high", "h2", { host: { id: "h2", display: "SAME" } })], []);
    const o = buildHostOverview(x);
    expect(o.rows.find((r) => r.entityId === "h2")?.findings).toBe(1);
    expect(o.rows.find((r) => r.entityId === "h1")?.findings).toBe(0);
  });

  it("counts a finding whose host is not in the document (cut by the server) as a finding without a host row", () => {
    const x = doc([entity("h1", "host", "H1"), finding("a", "high", "gone")], []);
    const o = buildHostOverview(x);
    expect(o.noHost?.findings).toBe(1);
    expect(o.rows.reduce((n, r) => n + r.findings, 0) + (o.noHost?.findings ?? 0)).toBe(1);
  });

  it("counts findings with a host mismatch", () => {
    const x = doc([entity("h1", "host", "H1"), finding("a", "high", "h1", { host_mismatch: true }), finding("b", "low", "h1")], []);
    expect(buildHostOverview(x).rows[0].mismatch).toBe(1);
  });

  it("holds for the real-shaped sample and the large mock: the rows and the no-host row add up to every finding", () => {
    for (const d of [sampleDoc(), mockDoc(SPEC_SMALL), mockDoc(SPEC_HUGE)]) {
      const o = buildHostOverview(d);
      const n = d.nodes.filter((x) => x.kind === "finding").length;
      expect(o.totals.findings).toBe(n);
      expect(o.rows.reduce((s, r) => s + r.findings, 0) + (o.noHost?.findings ?? 0)).toBe(n);
      for (const r of o.rows) expect(Object.values(r.counts).reduce((a, b) => a + b, 0)).toBe(r.findings);
    }
  });
});

describe("buildHostOverview: links", () => {
  const base = () => [entity("h1", "host", "H1"), entity("h2", "host", "H2"), entity("h3", "host", "H3")];

  it("retains the undirected inspector key when a live finding reverses row order", () => {
    const d = doc([...base(), entity("a", "account", "Account 01")], [
      gedge("logged_on_to", "entity:a", "entity:h1"), gedge("logged_on_to", "entity:a", "entity:h2"),
    ]);
    const before = buildHostOverview(d).links[0];
    d.nodes.push(finding("1", "critical", "h2"));
    const after = buildHostOverview(d).links[0];
    expect(before.a).toBe(after.b);
    expect(hostRelationshipId(after)).toBe(hostRelationshipId(before));
  });

  it("preserves weaker parallel process assertions and their evidence in either order", () => {
    const ran = (certainty: "possible" | "observed") => gedge("ran_on", "entity:p", "entity:h1", {
      id: certainty, certainty, presentation: presentAssertion({
        predicate: "ran_on", label: "ran on", certainty, reason: null,
        evidence: [{ kind: "event", objectId: certainty, evidenceId: certainty, locator: null }],
      }),
    });
    for (const assertions of [[ran("possible"), ran("observed")], [ran("observed"), ran("possible")]]) {
      const d = doc([...base(), entity("p", "process", "Process 01"), entity("d", "address", "Address 01")], [
        ...assertions, gedge("connected_to", "entity:p", "entity:d"), gedge("connected_from", "entity:d", "entity:h2"),
      ]);
      const link = buildHostOverview(d).links[0];
      expect(hostDetail(link, "H1", "H2").presentation).toMatchObject({ style: "dotted", certaintyText: "Possible" });
      expect(link.evidence?.map(e => e.evidenceId).sort()).toEqual(["observed", "possible"]);
    }
  });

  it("links two hosts that one account logged on to, and names the account", () => {
    const o = buildHostOverview(
      doc([...base(), entity("a1", "account", "CORP\\alice")], [gedge("logged_on_to", "entity:a1", "entity:h1", { certainty: "observed" }), gedge("logged_on_to", "entity:a1", "entity:h2", { certainty: "observed" })]),
    );
    expect(o.links).toHaveLength(1);
    const l = o.links[0];
    expect([l.a, l.b].sort()).toEqual(["entity:h1", "entity:h2"]);
    expect(l.via).toEqual([{ id: "entity:a1", kind: "account", label: "CORP\\alice", certainty: "observed" }]);
    expect(l.certainty).toBe("observed");
    expect(o.rows.find((r) => r.entityId === "h1")?.links).toBe(1);
    expect(o.rows.find((r) => r.entityId === "h3")?.links).toBe(0);
  });

  it("makes no link of an account on one host, or of a built-in account that is on every host", () => {
    const o = buildHostOverview(
      doc(
        [...base(), entity("a1", "account", "alice"), entity("a2", "account", "LocalSystem", { attrs: { builtin: true } })],
        [
          gedge("logged_on_to", "entity:a1", "entity:h1"),
          gedge("logged_on_to", "entity:a2", "entity:h1"),
          gedge("logged_on_to", "entity:a2", "entity:h2"),
        ],
      ),
    );
    expect(o.links).toHaveLength(0);
  });

  it("merges two accounts between the same two hosts into one link with two names", () => {
    const o = buildHostOverview(
      doc(
        [...base(), entity("a1", "account", "alice"), entity("a2", "account", "bob")],
        ["a1", "a2"].flatMap((a) => [gedge("logged_on_to", `entity:${a}`, "entity:h1"), gedge("logged_on_to", `entity:${a}`, "entity:h2")]),
      ),
    );
    expect(o.links).toHaveLength(1);
    expect(o.links[0].via.map((v) => v.label)).toEqual(["alice", "bob"]);
  });

  it("is inferred when any edge that makes the link is inferred, and never says more than the evidence does", () => {
    const o = buildHostOverview(
      doc([...base(), entity("a1", "account", "alice")], [gedge("logged_on_to", "entity:a1", "entity:h1", { certainty: "observed" }), gedge("logged_on_to", "entity:a1", "entity:h2", { certainty: "inferred" })]),
    );
    expect(o.links[0].certainty).toBe("inferred");
  });

  it("links the hosts that one address touches: it came to one, and a process of the other connected to it", () => {
    const o = buildHostOverview(
      doc(
        [...base(), entity("d1", "address", "10.0.0.5"), entity("p1", "process", "c:\\x\\a.exe")],
        [gedge("connected_from", "entity:d1", "entity:h2"), gedge("ran_on", "entity:p1", "entity:h1", { certainty: "inferred" }), gedge("connected_to", "entity:p1", "entity:d1", { certainty: "inferred" })],
      ),
    );
    expect(o.links).toHaveLength(1);
    expect(o.links[0].via[0]).toMatchObject({ kind: "address", label: "10.0.0.5" });
    expect(o.links[0].certainty).toBe("inferred");
  });

  it("does not pair every host of something that is on many hosts: it is listed as wide", () => {
    const hosts = Array.from({ length: MAX_PAIR_HOSTS + 1 }, (_, i) => entity(`w${i}`, "host", `W${i}`));
    const o = buildHostOverview(
      doc(
        [...hosts, entity("a1", "account", "svc_backup")],
        hosts.map((h) => gedge("logged_on_to", "entity:a1", h.id)),
      ),
    );
    expect(o.links).toHaveLength(0);
    expect(o.wide).toEqual([{ id: "entity:a1", kind: "account", label: "svc_backup", hosts: MAX_PAIR_HOSTS + 1 }]);
  });

  it("never uses the words lateral movement", () => {
    const o = buildHostOverview(mockDoc(SPEC_HUGE));
    expect(JSON.stringify(o).toLowerCase()).not.toContain("lateral");
    expect(o.links.length).toBeGreaterThan(0);
  });
});

describe("defaultViewFor", () => {
  it("opens on the hosts when findings are on two or more hosts", () => {
    expect(defaultViewFor(buildHostOverview(mockDoc(SPEC_HUGE)))).toBe("hosts");
    expect(defaultViewFor(buildHostOverview(sampleDoc()))).toBe("hosts");
  });
  it("opens on the evidence trail when the overview would be one row or empty", () => {
    expect(defaultViewFor(buildHostOverview(doc([entity("h1", "host", "H1"), finding("a", "high", "h1"), finding("b", "low", "h1")], [])))).toBe("trail");
    expect(defaultViewFor(buildHostOverview(doc([], [])))).toBe("trail");
    expect(defaultViewFor(buildHostOverview(doc([entity("h1", "host", "H1"), entity("h2", "host", "H2")], [])))).toBe("trail");
  });
});

import { formatSpan } from "./hosts";
describe("formatSpan", () => {
  it("gives one day once", () => {
    expect(formatSpan("2021-11-03T08:15:14.789Z", "2021-11-03T08:21:10Z")).toBe("2021-11-03 08:15 to 08:21");
  });
  it("gives both days when they differ", () => {
    expect(formatSpan("2021-06-10T21:21:26Z", "2021-11-03T08:21:10Z")).toBe("2021-06-10 21:21 to 2021-11-03 08:21");
  });
  it("gives one time when the two are the same, and nothing when there is none", () => {
    expect(formatSpan("2021-06-10T21:21:26Z", "2021-06-10T21:21:56Z")).toBe("2021-06-10 21:21");
    expect(formatSpan(null, null)).toBe("");
    expect(formatSpan("2021-06-10T21:21:26Z", null)).toBe("2021-06-10 21:21");
    expect(formatSpan("not a time", null)).toBe("");
  });
});

describe("the marks of a host (for the small timelines)", () => {
  it("lists the findings of a host in time order, with their severity", () => {
    const o = buildHostOverview({
      case_id: "c",
      version: 1,
      truncated: false,
      dropped_nodes: 0,
      endpoints_outside: 0,
      nodes: [
        { id: "entity:h1", kind: "entity", entity_kind: "host", label: "H1" },
        { id: "finding:b", kind: "finding", label: "B", severity: "low", first_seen: "2021-01-02T00:00:00Z", host: { id: "h1", display: "H1" } },
        { id: "finding:a", kind: "finding", label: "A", severity: "critical", first_seen: "2021-01-01T00:00:00Z", host: { id: "h1", display: "H1" } },
        { id: "finding:n", kind: "finding", label: "No time", severity: "high", host: { id: "h1", display: "H1" } },
      ],
      edges: [],
    });
    expect(o.rows[0].marks).toEqual([
      { t: Date.parse("2021-01-01T00:00:00Z"), sev: "critical", id: "finding:a" },
      { t: Date.parse("2021-01-02T00:00:00Z"), sev: "low", id: "finding:b" },
    ]);
  });
});
