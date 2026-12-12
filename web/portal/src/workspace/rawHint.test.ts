import { describe, expect, it } from "vitest";
import { rawHint } from "./rawHint";

describe("rawHint", () => {
  it("counts the fields of a record", () => {
    expect(rawHint({ a: 1, b: null, c: [] })).toBe("3 fields");
    expect(rawHint({ a: 1 })).toBe("1 field");
  });
  it("says empty for nothing", () => {
    expect(rawHint({})).toBe("empty");
    expect(rawHint(null)).toBe("empty");
    expect(rawHint(undefined)).toBe("empty");
    expect(rawHint([])).toBe("empty");
  });
  it("counts the items of a list", () => {
    expect(rawHint([1, 2])).toBe("2 items");
  });
  it("says one thing for a plain value", () => {
    expect(rawHint("text")).toBe("1 value");
  });
});
