import { describe, expect, it } from "vitest";
import { buildGrid, nearest } from "./spatial";

describe("nearest", () => {
  const pts = [
    { x: 0, y: 0 },
    { x: 100, y: 0 },
    { x: 100, y: 10 },
    { x: -400, y: 900 },
  ];
  const grid = buildGrid(pts, 64);
  it("finds the closest point inside the radius", () => {
    expect(nearest(grid, 3, 4, 20)).toBe(0);
    expect(nearest(grid, 99, 9, 20)).toBe(2);
    expect(nearest(grid, -390, 905, 20)).toBe(3);
  });
  it("returns -1 when nothing is in the radius", () => {
    expect(nearest(grid, 50, 500, 20)).toBe(-1);
    expect(nearest(grid, 30, 0, 20)).toBe(-1);
  });
  it("picks the lower index when two points are equally near", () => {
    const g = buildGrid([{ x: 10, y: 0 }, { x: -10, y: 0 }], 64);
    expect(nearest(g, 0, 0, 20)).toBe(0);
  });
  it("is exact for many points", () => {
    const many = Array.from({ length: 5000 }, (_, i) => ({ x: (i * 7919) % 20011, y: (i * 104729) % 30011 }));
    const g = buildGrid(many, 64);
    for (let k = 0; k < 50; k++) {
      const q = { x: (k * 977) % 20011, y: (k * 1291) % 30011 };
      let best = -1;
      let bestD = 30 * 30;
      many.forEach((p, i) => {
        const d = (p.x - q.x) ** 2 + (p.y - q.y) ** 2;
        if (d <= bestD && (d < bestD || best === -1)) {
          best = i;
          bestD = d;
        }
      });
      expect(nearest(g, q.x, q.y, 30)).toBe(best);
    }
  });
});
