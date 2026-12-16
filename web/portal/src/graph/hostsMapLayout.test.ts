import { describe, expect, it } from "vitest";
import type { HostLink, HostRow } from "./hosts";
import { MAP_MAX_HOSTS, hostTurns, linkMap, miniTimelines, TIMELINE_MAX_HOSTS } from "./hostsMapLayout";
import { HOST_GUTTER, hostLabelWidth, hostPairFits, hostArc, placeHostRelationships } from "./HostRelationship";
import { lineStatus } from "./RelationshipFeedback";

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
    const candidates = [{ id: "1", a: { x: 130, y: 45 }, b: { x: 170, y: 45 }, x: 150, y: 45, label: "shares account (log)" }];
    const view = { x0: 0, y0: 0, x1: 300, y1: 90 };
    expect(placeHostRelationships(candidates, view).get("1")?.marker).toBeUndefined();
    expect(placeHostRelationships(candidates, view, [{ x0: 190, y0: 40, x1: 206, y1: 56 }]).get("1")?.marker).toBe(1);
  });

  it("moves a shared midpoint to another lane and keeps its leader on the cubic", () => {
    const label = "shares account (log)";
    const paths = [{ id: "a", ...hostArc(102, 170, label) }, { id: "b", ...hostArc(34, 238, label) }];
    const placements = placeHostRelationships(paths, { x0: 0, y0: 0, x1: HOST_GUTTER, y1: 272 });
    expect(placements.size).toBe(2);
    const one = placements.get("a")!, two = placements.get("b")!;
    expect(one.marker).toBeUndefined();
    expect(two.marker).toBeUndefined();
    expect(Math.abs(one.y - two.y)).toBeGreaterThan(22);
    for (const path of paths) {
      const { y, leaderX } = placements.get(path.id)!;
      const t = (1 - Math.sqrt(1 - leaderX! / path.apex)) / 2;
      const offset = (path.b.y - path.a.y) * t ** 2 * (3 - 2 * t);
      expect(Math.min(y - path.a.y, path.b.y - y)).toBeCloseTo(offset);
    }
  });

  it("tries other points along a ring chord before numbering it", () => {
    const label = "shares account (log)";
    const chord = { id: "ab", label, a: { x: 40, y: 150 }, b: { x: 560, y: 150 }, x: 300, y: 150 };
    const view = { x0: 0, y0: 0, x1: 600, y1: 300 };
    const placements = placeHostRelationships([chord], view, [{ x0: 290, x1: 310, y0: 140, y1: 160 }]);
    const placed = placements.get("ab")!;
    expect(placed.marker).toBeUndefined();
    expect(placed.y).toBe(150);
    expect(Math.abs(placed.x - 300)).toBeGreaterThan(hostLabelWidth(label) / 2 + 10);
    expect(placed.x).toBeGreaterThan(chord.a.x);
    expect(placed.x).toBeLessThan(chord.b.x);
  });

  it("numbers clipped captions on their lines without discarding visible links or admitting clipped endpoints", () => {
    const label = "shares account and address (possible)";
    const arc = { id: "arc", ...hostArc(34, 102, label) };
    const chord = { id: "ring", label, a: { x: 60, y: 150 }, b: { x: 150, y: 150 }, x: 105, y: 120 };
    const paths = [arc, chord, { id: "outside", ...hostArc(102, 170, label) }];
    const view = { x0: 0, y0: 10, x1: 160, y1: 159 };
    const placed = placeHostRelationships(paths, view);
    expect(placed.size).toBe(2);
    expect(placed.get("arc")).toMatchObject({ x: arc.apex, y: arc.y, marker: 1 });
    expect(placed.get("ring")).toMatchObject({ x: chord.x, y: chord.y, marker: 2 });
    expect(placeHostRelationships(paths, view)).toEqual(placed);
  });

  it("keeps every visible relationship beyond the former placement cap and continues numbering across views", () => {
    const paths = Array.from({ length: 121 }, (_, i) => ({
      id: String(i), ...hostArc(34 + i * 68, 102 + i * 68, "shares account (log)"),
    }));
    const view = { x0: 0, y0: 0, x1: 100, y1: 8300 };
    const placed = placeHostRelationships(paths, view, [], 3);
    expect(placed.size).toBe(paths.length);
    expect(placed.get("0")?.marker).toBe(4);
    expect(placed.get("120")?.marker).toBe(124);
    expect(lineStatus(1, 0)).toBe("1 line visible");
    expect(lineStatus(48, 1)).toBe("48 lines visible · 1 caption on hover");
    expect(lineStatus(121, 121)).toBe("121 lines visible · 121 captions on hover");
  });

  it("keeps all row arcs and leaders clear of the left-aligned caption column", () => {
    const short = hostArc(34, 102, "shares account (log)");
    const long = hostArc(34, 442, "shares account (possible)");
    const far = hostArc(1394, 34, "shares account and address (inferred)");
    expect(short.apex).toBeLessThan(long.apex);
    for (const c of [short, long, far]) {
      expect(c.y).toBe((c.a.y + c.b.y) / 2);
      expect(c.apex).toBeLessThan(c.left - 8);
      expect(c.left).toBe(short.left);
      expect(c.x - hostLabelWidth(c.label) / 2).toBe(c.left);
      expect(c.x + hostLabelWidth(c.label) / 2 + 3).toBeLessThanOrEqual(c.width);
      const [x1, y1, dx, cy1, dx2, cy2, x2, y2] = c.d.replace(/[MC,]/g, "").split(" ").map(Number);
      expect([x1, y1, cy1, cy2, x2, y2]).toEqual([0, c.a.y, c.a.y, c.b.y, 0, c.b.y]);
      expect((dx + dx2) * 3 / 8).toBeCloseTo(c.apex);
    }
  });

  it("fits full one-line captions in the gutter without overlapping neighbouring caption boxes including halos", () => {
    const label = "shares account and address (possible)";
    expect(hostLabelWidth(label) + 12).toBeLessThanOrEqual(HOST_GUTTER);
    const points = [68, 68, 87, 102, 136].map((y, i) => ({ id: String(i), ...hostArc(y - 2, y + 2, label) }));
    const placements = placeHostRelationships(points, { x0: 0, y0: 0, x1: points[0].width, y1: 204 });
    expect(placements.size).toBe(points.length);
    const captions = [...placements].filter(([, p]) => !p.marker);
    expect(captions.map(([id]) => id)).toEqual(["0", "3", "4"]);
    const boxes = captions.map(([, p]) => ({ top: p.y - 11, bottom: p.y + 11 }));
    boxes.forEach((box, i) => boxes.slice(i + 1).forEach(other => expect(other.top).toBeGreaterThan(box.bottom)));
  });

  it("rejects clipped endpoints or a clipped caption when scrolling in either direction", () => {
    const view = { x0: 0, x1: 320, y0: 68, y1: 240 };
    const a = { x: 4, y: 102 }, b = { x: 4, y: 170 };
    const caption = { x: 150, y: 136, label: "shares account (log)" };
    expect(hostPairFits(view, a, b, caption)).toBe(true);
    expect(hostPairFits(view, { ...a, y: 34 }, b, caption)).toBe(false);
    expect(hostPairFits(view, { ...b, y: 245 }, a, caption)).toBe(false);
    expect(hostPairFits(view, a, b, { ...caption, y: 74 })).toBe(false);
    expect(hostPairFits(view, a, b, { ...caption, x: 10 })).toBe(false);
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
