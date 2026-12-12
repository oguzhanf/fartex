import { describe, expect, it } from "vitest";
import { DOT_GAP, DOT_SPACING_MIN, dotStep, gridShift } from "./grid";

describe("dotStep", () => {
  it("is the world gap times the scale when the dots are far enough apart", () => {
    expect(dotStep(1)).toBe(DOT_GAP);
    expect(dotStep(0.8)).toBeCloseTo(DOT_GAP * 0.8);
  });
  it("doubles the gap until the dots are at least the minimum apart", () => {
    for (const s of [0.01, 0.05, 0.1, 0.3, 0.45, 0.5]) {
      const d = dotStep(s);
      expect(d).toBeGreaterThanOrEqual(DOT_SPACING_MIN);
      expect(d).toBeLessThan(DOT_SPACING_MIN * 2 + 1e-9);
    }
  });
  it("never loops for a scale that is zero or not a number", () => {
    expect(Number.isFinite(dotStep(0))).toBe(true);
    expect(Number.isFinite(dotStep(NaN))).toBe(true);
  });
});

describe("gridShift", () => {
  const mod = (a: number, n: number) => ((a % n) + n) % n;
  it("puts a dot of the tile at the screen position of the world origin", () => {
    for (const origin of [0, 13.5, -77, 400.25, 1234]) {
      for (const step of [14, 22.4, 28, 61]) {
        const t = gridShift(origin, step);
        expect(t).toBeLessThanOrEqual(0);
        expect(t).toBeGreaterThan(-step - 1e-9);
        // The dot is at the middle of each tile of the element, which starts at t.
        const off = mod(t + step / 2 - origin, step);
        expect(Math.min(off, step - off)).toBeCloseTo(0, 6);
      }
    }
  });
  it("is the same for origins that are a whole step apart: the dots only move with the phase", () => {
    expect(gridShift(10, 28)).toBeCloseTo(gridShift(10 + 28 * 5, 28), 6);
  });
});
