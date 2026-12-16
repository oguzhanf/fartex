import { describe, expect, it } from "vitest";
import type { HostLink, HostRow } from "./hosts";
import { MAP_MAX_HOSTS, hostTurns, linkMap, miniTimelines, TIMELINE_MAX_HOSTS } from "./hostsMapLayout";
import { hostLabelWidth, placeHostLabels, wrapHostLabel } from "./RelationshipTools";

const row = (n: number, over: Partial<HostRow> = {}): HostRow => ({
  id: `entity:h${n}`,
  entityId: `h${n}`,
  label: `HOST-${n}`,
  counts: { critical: 0, high: 0, medium: 0, low: 0, info: 0, unrated: 0 },
  findings: 0,
  events: 0,
  worst: null,
  firstSeen: null,
  lastSeen: null,
  mismatch: 0,
  links: 0,
  marks: [],
  ...over,
});
const link = (a: number, b: number): HostLink => ({ a: `entity:h${a}`, b: `entity:h${b}`, via: [{ id: "entity:a1", kind: "account", label: "CORP\\bob", certainty: "observed" }], certainty: "observed" });

describe("linkMap: the hosts on a circle, a chord for each link", () => {
  it("keeps ring positions through clipping, row changes and appends", () => {
    const linked = [0, 1, 2, 3].map(i => row(i, { links: 1 }));
    const prior = hostTurns(linked.slice(0, 3), new Map());
    const next = hostTurns([linked[3], linked[1]], prior);
    const restored = hostTurns(linked.slice().reverse(), next);
    for (const [id, turn] of prior) expect(restored.get(id)).toBe(turn);
    expect(new Set(restored.values()).size).toBe(4);
  });

  it("rejects a caption that would be covered by a ring node", () => {
    const candidates = [{ id: "1", x: 150, y: 45, label: "shares account (log)" }];
    const view = { w: 300, h: 90 };
    expect(placeHostLabels(candidates, view).size).toBe(1);
    expect(placeHostLabels(candidates, view, [{ x0: 190, y0: 40, x1: 206, y1: 56 }]).size).toBe(0);
  });

  it("keeps arc captions inside the gutter and drops overlapping wrapped pairs", () => {
    const label = "shares account and address (possible)";
    const lines = wrapHostLabel(label, 80);
    expect(lines.join(" ")).toBe(label);
    expect(lines.every(line => hostLabelWidth(line) <= 80)).toBe(true);
    const one = { id: "1", x: 48, y: 68, label, lines };
    const near = { ...one, id: "2", y: 102 };
    expect([...placeHostLabels([one, near], { w: 96, h: 204 })]).toEqual(["1"]);
  });
  it("puts every host with a link on the circle, inside the box, with its chords", () => {
    const rows = [row(0, { links: 2 }), row(1, { links: 1 }), row(2, { links: 1 }), row(3)];
    const m = linkMap(rows, [link(0, 1), link(0, 2)], { w: 600, h: 320 });
    expect(m.nodes.map((n) => n.id)).toEqual(["entity:h0", "entity:h1", "entity:h2"]);
    for (const n of m.nodes) {
      expect(n.x).toBeGreaterThan(0);
      expect(n.x).toBeLessThan(600);
      expect(n.y).toBeGreaterThan(0);
      expect(n.y).toBeLessThan(320);
    }
    expect(m.chords).toHaveLength(2);
    expect(m.chords[0]).toMatchObject({ a: "entity:h0", b: "entity:h1" });
    expect(m.hidden).toBe(0);
  });
  it("is the same for the same input", () => {
    const rows = [row(0, { links: 1 }), row(1, { links: 1 })];
    expect(linkMap(rows, [link(0, 1)], { w: 500, h: 300 })).toEqual(linkMap(rows, [link(0, 1)], { w: 500, h: 300 }));
  });
  it("draws no more than the most linked hosts of a big case and says how many it left out", () => {
    const rows = Array.from({ length: 60 }, (_, i) => row(i, { links: 1 + (i % 7) }));
    const links = Array.from({ length: 59 }, (_, i) => link(i, i + 1));
    const m = linkMap(rows, links, { w: 800, h: 400 });
    expect(m.nodes.length).toBe(MAP_MAX_HOSTS);
    expect(m.hidden).toBe(60 - MAP_MAX_HOSTS);
    // A chord needs both of its ends on the map.
    const ids = new Set(m.nodes.map((n) => n.id));
    for (const c of m.chords) {
      expect(ids.has(c.a)).toBe(true);
      expect(ids.has(c.b)).toBe(true);
    }
  });
  it("puts the label of a host on the outer side of the ring: beside it on the left and right, above or below at the top and bottom", () => {
    const rows = Array.from({ length: 8 }, (_, i) => row(i, { links: 1 }));
    const m = linkMap(rows, [link(0, 1)], { w: 900, h: 400 });
    const bySide = (s: string) => m.nodes.filter((n) => n.side === s);
    expect(bySide("top").length).toBeGreaterThan(0);
    expect(bySide("bottom").length).toBeGreaterThan(0);
    for (const n of bySide("left")) expect(n.x).toBeLessThan(450);
    for (const n of bySide("right")) expect(n.x).toBeGreaterThan(450);
    for (const n of bySide("top")) expect(n.y).toBeLessThan(200);
    for (const n of bySide("bottom")) expect(n.y).toBeGreaterThan(200);
  });
  it("keeps the names of neighbours apart: no two nodes at the top or bottom are closer than a name is long", () => {
    const rows = Array.from({ length: MAP_MAX_HOSTS }, (_, i) => row(i, { links: 1 }));
    const m = linkMap(rows, [], { w: 1500, h: 420 });
    for (const side of ["top", "bottom"] as const) {
      const xs = m.nodes.filter((n) => n.side === side).map((n) => n.x).sort((a, b) => a - b);
      for (let i = 1; i < xs.length; i++) expect(xs[i] - xs[i - 1]).toBeGreaterThanOrEqual(120);
    }
  });
  it("has no nodes when there is no link", () => {
    expect(linkMap([row(0), row(1)], [], { w: 500, h: 300 }).nodes).toEqual([]);
  });
});

describe("miniTimelines: when the findings of each host were first seen", () => {
  const T0 = Date.parse("2026-12-11T22:00:00Z");
  const H = 3600_000;
  it("gives each host with findings a row, and x as a share of the span of the case", () => {
    const rows = [
      row(0, { findings: 2, marks: [{ t: T0, sev: "critical", id: "finding:a" }, { t: T0 + 10 * H, sev: "low", id: "finding:b" }] }),
      row(1, { findings: 1, marks: [{ t: T0 + 5 * H, sev: "high", id: "finding:c" }] }),
      row(2),
    ];
    const m = miniTimelines(rows, 500);
    expect(m.rows.map((r) => r.id)).toEqual(["entity:h0", "entity:h1"]);
    expect(m.from).toBe(T0);
    expect(m.to).toBe(T0 + 10 * H);
    expect(m.rows[0].dots.map((d) => Math.round(d.x))).toEqual([0, 500]);
    expect(m.rows[1].dots.map((d) => Math.round(d.x))).toEqual([250]);
  });
  it("centres a case in which every finding has one time", () => {
    const rows = [row(0, { findings: 1, marks: [{ t: T0, sev: "high", id: "finding:a" }] })];
    const m = miniTimelines(rows, 400);
    expect(m.rows[0].dots[0].x).toBe(200);
  });
  it("merges findings of one host that fall on the same pixel, and keeps the worst severity of them", () => {
    const marks = Array.from({ length: 50 }, (_, i) => ({ t: T0 + i, sev: i === 7 ? ("critical" as "critical" | "low" | "info") : ("low" as "critical" | "low" | "info"), id: `finding:${i}` }));
    marks.push({ t: T0 + 10 * H, sev: "info", id: "finding:z" });
    const m = miniTimelines([row(0, { findings: 51, marks })], 500);
    expect(m.rows[0].dots).toHaveLength(2);
    expect(m.rows[0].dots[0]).toMatchObject({ sev: "critical", n: 50 });
  });
  it("leaves out a host with no time, and counts the hosts it did not draw", () => {
    const rows = Array.from({ length: 30 }, (_, i) => row(i, { findings: 1, marks: [{ t: T0 + i * H, sev: "low", id: `finding:${i}` }] }));
    const m = miniTimelines(rows, 500);
    expect(m.rows).toHaveLength(TIMELINE_MAX_HOSTS);
    expect(m.hidden).toBe(30 - TIMELINE_MAX_HOSTS);
  });
  it("says nothing when no host has a time", () => {
    expect(miniTimelines([row(0, { findings: 1 })], 500).rows).toEqual([]);
  });
});
