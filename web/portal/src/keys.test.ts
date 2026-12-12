import { describe, expect, it } from "vitest";
import { createChord, ignoreKey, moveIndex } from "./keys";

describe("moveIndex", () => {
  it("moves and stops at the ends", () => {
    expect(moveIndex(0, 1, 3)).toBe(1);
    expect(moveIndex(2, 1, 3)).toBe(2);
    expect(moveIndex(0, -1, 3)).toBe(0);
    expect(moveIndex(1, -1, 3)).toBe(0);
  });
  it("returns -1 for an empty list", () => {
    expect(moveIndex(0, 1, 0)).toBe(-1);
  });
  it("clamps a stale index", () => {
    expect(moveIndex(9, 0, 3)).toBe(2);
  });
});

describe("createChord", () => {
  it("reports g then c", () => {
    const c = createChord(1000);
    expect(c.press("g", 0)).toBeNull();
    expect(c.press("c", 500)).toBe("cases");
  });
  it("forgets g after the timeout", () => {
    const c = createChord(1000);
    c.press("g", 0);
    expect(c.press("c", 1500)).toBeNull();
  });
  it("forgets g after another key", () => {
    const c = createChord(1000);
    c.press("g", 0);
    c.press("x", 100);
    expect(c.press("c", 200)).toBeNull();
  });
  it("needs a fresh g each time", () => {
    const c = createChord(1000);
    c.press("g", 0);
    expect(c.press("c", 10)).toBe("cases");
    expect(c.press("c", 20)).toBeNull();
  });
});

describe("ignoreKey", () => {
  const none = { ctrlKey: false, metaKey: false, altKey: false };
  it("ignores typing in a field", () => {
    expect(ignoreKey(none, { tag: "INPUT", editable: false })).toBe(true);
    expect(ignoreKey(none, { tag: "TEXTAREA", editable: false })).toBe(true);
    expect(ignoreKey(none, { tag: "DIV", editable: true })).toBe(true);
  });
  it("ignores keys with Ctrl, Alt or Meta", () => {
    expect(
      ignoreKey({ ...none, ctrlKey: true }, { tag: "BODY", editable: false }),
    ).toBe(true);
  });
  it("accepts a plain key on the page", () => {
    expect(ignoreKey(none, { tag: "BODY", editable: false })).toBe(false);
    expect(ignoreKey(none, { tag: "TR", editable: false })).toBe(false);
  });
});
