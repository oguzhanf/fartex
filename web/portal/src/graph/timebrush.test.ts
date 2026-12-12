import { describe, expect, it } from "vitest";
import type { GraphDoc } from "../api";
import { bucketTimes, dimmedBy, intersects, moveRange, pointsFromDoc, rangeOf, resizeRange, startRange, timeAtX, xAtTime, type Span } from "./timebrush";

const H = 3600_000;
const T0 = Date.UTC(2026, 11, 12, 8, 0, 0);

describe("bucketTimes", () => {
  it("counts the points in equal buckets over the range, the last point in the last bucket", () => {
    const pts = [{ t: T0 }, { t: T0 + 1 }, { t: T0 + 5 * H }, { t: T0 + 10 * H }];
    const b = bucketTimes(pts, { from: T0, to: T0 + 10 * H }, 10);
    expect(b.length).toBe(10);
    expect(b[0]).toBe(2);
    expect(b[5]).toBe(1);
    expect(b[9]).toBe(1);
    expect(b.reduce((a, x) => a + x, 0)).toBe(4);
  });
  it("adds the weight of a point", () => {
    const b = bucketTimes([{ t: T0, w: 7 }, { t: T0 + 2 * H, w: 3 }], { from: T0, to: T0 + 4 * H }, 4);
    expect(b).toEqual([7, 0, 3, 0]);
  });
  it("ignores a point outside the range, and copes with a range of no width", () => {
    expect(bucketTimes([{ t: T0 - 1 }, { t: T0 + 99 * H }], { from: T0, to: T0 + H }, 4)).toEqual([0, 0, 0, 0]);
    const b = bucketTimes([{ t: T0 }], { from: T0, to: T0 }, 4);
    expect(b.reduce((a, x) => a + x, 0)).toBe(1);
  });
  it("has nothing in an empty list", () => {
    expect(bucketTimes([], { from: T0, to: T0 + H }, 3)).toEqual([0, 0, 0]);
  });
});

describe("intersects", () => {
  const sel: Span = { from: T0 + 2 * H, to: T0 + 4 * H };
  it("is true when the time of an item meets the range, and false when it lies wholly outside", () => {
    expect(intersects({ from: T0, to: T0 + 3 * H }, sel)).toBe(true);
    expect(intersects({ from: T0 + 3 * H, to: T0 + 3 * H }, sel)).toBe(true);
    expect(intersects({ from: T0 + 4 * H, to: T0 + 5 * H }, sel)).toBe(true);
    expect(intersects({ from: T0, to: T0 + H }, sel)).toBe(false);
    expect(intersects({ from: T0 + 5 * H, to: T0 + 6 * H }, sel)).toBe(false);
    expect(intersects({ from: T0, to: T0 + 9 * H }, sel)).toBe(true);
  });
  it("does not dim an item with no time, or when no range is chosen", () => {
    expect(intersects(null, sel)).toBe(true);
    expect(intersects(undefined, sel)).toBe(true);
    expect(intersects({ from: T0, to: T0 }, null)).toBe(true);
  });
});

describe("dimmedBy", () => {
  it("lists the ids of the nodes and the edges that the range does not meet", () => {
    const sel: Span = { from: T0 + 2 * H, to: T0 + 4 * H };
    const d = dimmedBy(
      [
        { id: "a", seen: { from: T0, to: T0 + H } },
        { id: "b", seen: { from: T0 + 3 * H, to: T0 + 3 * H } },
        { id: "c" },
      ],
      [{ id: "e1", seen: { from: T0, to: T0 + H } }, { id: "e2", seen: { from: T0 + 2 * H, to: T0 + 6 * H } }],
      sel,
    );
    expect([...d.nodes]).toEqual(["a"]);
    expect([...d.edges]).toEqual(["e1"]);
  });
  it("dims nothing without a range", () => {
    const d = dimmedBy([{ id: "a", seen: { from: 1, to: 2 } }], [], null);
    expect(d.nodes.size + d.edges.size).toBe(0);
  });
});

describe("moving the range", () => {
  const b: Span = { from: T0, to: T0 + 10 * H };
  it("keeps its width and stays inside the bounds", () => {
    const r = moveRange({ from: T0 + 2 * H, to: T0 + 4 * H }, b, H);
    expect(r).toEqual({ from: T0 + 3 * H, to: T0 + 5 * H });
    expect(moveRange({ from: T0 + 8 * H, to: T0 + 10 * H }, b, 5 * H)).toEqual({ from: T0 + 8 * H, to: T0 + 10 * H });
    expect(moveRange({ from: T0 + H, to: T0 + 3 * H }, b, -5 * H)).toEqual({ from: T0, to: T0 + 2 * H });
  });
  it("starts with a quarter of the bounds at the left, or at the right when moved left", () => {
    expect(startRange(b, 1)).toEqual({ from: T0, to: T0 + 2.5 * H });
    expect(startRange(b, -1)).toEqual({ from: T0 + 7.5 * H, to: T0 + 10 * H });
  });
  it("resizes at the end and never to less than one step or beyond the bounds", () => {
    expect(resizeRange({ from: T0 + 2 * H, to: T0 + 4 * H }, b, H, H / 2)).toEqual({ from: T0 + 2 * H, to: T0 + 5 * H });
    expect(resizeRange({ from: T0 + 2 * H, to: T0 + 4 * H }, b, -9 * H, H / 2)).toEqual({ from: T0 + 2 * H, to: T0 + 2.5 * H });
    expect(resizeRange({ from: T0 + 2 * H, to: T0 + 4 * H }, b, 99 * H, H / 2).to).toBe(T0 + 10 * H);
  });
});

describe("the track", () => {
  const b: Span = { from: T0, to: T0 + 10 * H };
  it("maps a time to a pixel and back", () => {
    expect(xAtTime(T0 + 5 * H, 200, b)).toBe(100);
    expect(timeAtX(50, 200, b)).toBe(T0 + 2.5 * H);
    expect(timeAtX(-10, 200, b)).toBe(T0);
    expect(timeAtX(999, 200, b)).toBe(T0 + 10 * H);
  });
});

describe("pointsFromDoc and rangeOf", () => {
  const doc: GraphDoc = {
    version: 1,
    truncated: false,
    dropped_nodes: 0,
    endpoints_outside: 0,
    nodes: [
      { id: "entity:a", kind: "entity", entity_kind: "host", label: "A", first_seen: new Date(T0).toISOString(), last_seen: new Date(T0 + 2 * H).toISOString() },
      { id: "finding:f", kind: "finding", label: "F", count: 10, first_seen: new Date(T0 + H).toISOString(), last_seen: new Date(T0 + 3 * H).toISOString() },
      { id: "entity:b", kind: "entity", entity_kind: "file", label: "B" },
    ],
    edges: [{ id: "e", kind: "wrote", source: "entity:a", target: "entity:b", count: 4, first_seen: new Date(T0 + 5 * H).toISOString(), last_seen: new Date(T0 + 6 * H).toISOString() }],
  };
  it("takes the occurrences of findings and edges, and the sightings of nodes", () => {
    const pts = pointsFromDoc(doc);
    expect(pts.reduce((a, p) => a + (p.w ?? 1), 0)).toBeGreaterThan(10);
    expect(pts.every((p) => Number.isFinite(p.t))).toBe(true);
  });
  it("gives the range from the first sighting to the last, and null for no time at all", () => {
    expect(rangeOf(pointsFromDoc(doc))).toEqual({ from: T0, to: T0 + 6 * H });
    expect(rangeOf([])).toBeNull();
    expect(rangeOf([{ t: T0 }])).toEqual({ from: T0, to: T0 + 60_000 });
  });
});

import { formatSpan, stepOf } from "./timebrush";

describe("formatSpan", () => {
  it("gives the time of day in UTC when both ends are on one day, and the date as well when not", () => {
    expect(formatSpan({ from: T0, to: T0 + 90 * 60_000 })).toBe("08:00 to 09:30 UTC");
    expect(formatSpan({ from: T0, to: T0 + 30 * H })).toBe("2026-12-12 08:00 to 2026-12-13 14:00 UTC");
  });
});

describe("stepOf", () => {
  it("is a twentieth of the bounds, and never under a second", () => {
    expect(stepOf({ from: T0, to: T0 + 20 * H })).toBe(H);
    expect(stepOf({ from: T0, to: T0 + 5 })).toBe(1000);
  });
});
