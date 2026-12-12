import { describe, expect, it } from "vitest";
import { ROW_H } from "./layout";
import { BASE_SHAPE, shapeScale } from "./shapeSize";

describe("shapeScale", () => {
  it("is what it was where the markers have room: grows with the scale, from 0.45 to 1.3", () => {
    expect(shapeScale(0.6)).toBeCloseTo(0.45 + 1.4 * 0.6);
    expect(shapeScale(2)).toBe(1.3);
  });

  it("keeps two markers of one column apart: the marker is under the spacing of two rows", () => {
    for (const s of [0.4, 0.25, 0.15, 0.1, 0.06]) {
      const pitch = ROW_H * s;
      const diameter = 2 * BASE_SHAPE * shapeScale(s);
      expect(diameter).toBeLessThanOrEqual(0.85 * pitch + 1e-9);
    }
  });

  it("never reaches nothing, and never gets larger when the view goes out", () => {
    expect(shapeScale(0.001)).toBeGreaterThan(0.1);
    let prev = Infinity;
    for (const s of [1, 0.6, 0.4, 0.2, 0.1, 0.05, 0.01]) {
      const v = shapeScale(s);
      expect(v).toBeLessThanOrEqual(prev + 1e-12);
      prev = v;
    }
  });
});
