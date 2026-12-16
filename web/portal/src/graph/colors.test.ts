import { describe, expect, it } from "vitest";
import { mixHex, parseHex, relationshipStroke } from "./colors";

describe("parseHex", () => {
  it("reads #rrggbb and #rgb", () => {
    expect(parseHex("#0b0e14")).toEqual([11, 14, 20]);
    expect(parseHex("#fff")).toEqual([255, 255, 255]);
  });
  it("gives null for anything else", () => {
    expect(parseHex("red")).toBeNull();
    expect(parseHex("#12345")).toBeNull();
    expect(parseHex("")).toBeNull();
  });
});

describe("mixHex", () => {
  it("mixes two colours", () => {
    expect(mixHex("#000000", "#ffffff", 0.5)).toBe("#808080");
    expect(mixHex("#ff0000", "#0000ff", 0)).toBe("#ff0000");
    expect(mixHex("#ff0000", "#0000ff", 1)).toBe("#0000ff");
  });
  it("keeps the first colour when one cannot be read", () => {
    expect(mixHex("#ff0000", "nonsense", 0.5)).toBe("#ff0000");
  });
});

it("keeps possible strokes heavy and at 3:1 contrast even when dimmed in either theme", () => {
  function light(hex: string) {
    return parseHex(hex)!.reduce((sum, n, i) => {
      const v = n / 255;
      return sum + [0.2126, 0.7152, 0.0722][i] * (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
    }, 0);
  }
  for (const [canvas, text] of [["#eceef2", "#4d5666"], ["#0d1118", "#9aa4b5"]]) {
    for (const pattern of ["solid", "dashed", "dotted"] as const) {
      const stroke = relationshipStroke(pattern, { color: canvas, size: 1 }, text);
      expect(stroke.pattern).toBe(pattern);
      if (pattern !== "dotted") continue;
      expect(stroke.width).toBeGreaterThanOrEqual(2.4);
      const values = [light(canvas), light(stroke.color)].sort((a, b) => a - b);
      expect((values[1] + 0.05) / (values[0] + 0.05)).toBeGreaterThanOrEqual(3);
    }
  }
});
