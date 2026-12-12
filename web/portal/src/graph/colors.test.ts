import { describe, expect, it } from "vitest";
import { mixHex, parseHex } from "./colors";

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
