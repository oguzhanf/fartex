import { describe, expect, it } from "vitest";
import { createKeymap, type KeyInput } from "./keymap";

const page = { tag: "BODY", editable: false };
const field = { tag: "INPUT", editable: false };

function key(k: string, extra: Partial<KeyInput> = {}): KeyInput {
  return { key: k, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, target: page, now: 0, ...extra };
}

describe("control keys", () => {
  it("maps Ctrl+K, Ctrl+B and Ctrl+J, even while typing", () => {
    const m = createKeymap();
    expect(m.handle(key("k", { ctrlKey: true }))).toEqual({ type: "palette" });
    expect(m.handle(key("b", { ctrlKey: true }))).toEqual({ type: "rail" });
    expect(m.handle(key("j", { ctrlKey: true, target: field }))).toEqual({ type: "panel" });
    expect(m.handle(key("K", { metaKey: true }))).toEqual({ type: "palette" });
  });
  it("ignores other keys with Ctrl, Alt or Meta", () => {
    const m = createKeymap();
    expect(m.handle(key("c", { ctrlKey: true }))).toBeNull();
    expect(m.handle(key("c", { altKey: true }))).toBeNull();
    expect(m.handle(key("u", { metaKey: true }))).toBeNull();
  });
});

describe("Shift+F", () => {
  it("maximises the graph, and a second press is the same command", () => {
    const m = createKeymap();
    expect(m.handle(key("F", { shiftKey: true }))).toEqual({ type: "maximise" });
    expect(m.handle(key("F", { shiftKey: true }))).toEqual({ type: "maximise" });
  });
  it("is not fired by a capital F that came from Caps Lock, and f alone still fits", () => {
    const m = createKeymap();
    expect(m.handle(key("F"))).toBeNull();
    expect(m.handle(key("f"))).toEqual({ type: "fit" });
  });
  it("is quiet while typing in a field, and with Ctrl, Alt or Meta", () => {
    const m = createKeymap();
    expect(m.handle(key("F", { shiftKey: true, target: field }))).toBeNull();
    expect(m.handle(key("F", { shiftKey: true, ctrlKey: true }))).toBeNull();
    expect(m.handle(key("F", { shiftKey: true, altKey: true }))).toBeNull();
  });
});

describe("single keys", () => {
  it("maps the case actions", () => {
    const m = createKeymap();
    expect(m.handle(key("c"))).toEqual({ type: "collect" });
    expect(m.handle(key("u"))).toEqual({ type: "upload" });
    expect(m.handle(key("i"))).toEqual({ type: "investigate" });
    expect(m.handle(key("?"))).toEqual({ type: "help" });
    expect(m.handle(key("n"))).toEqual({ type: "newCase" });
    expect(m.handle(key("/"))).toEqual({ type: "focusSearch" });
    expect(m.handle(key("f"))).toEqual({ type: "fit" });
    expect(m.handle(key("+"))).toEqual({ type: "zoomIn" });
    expect(m.handle(key("="))).toEqual({ type: "zoomIn" });
    expect(m.handle(key("-"))).toEqual({ type: "zoomOut" });
    expect(m.handle(key("Escape"))).toEqual({ type: "escape" });
  });
  it("never fires while typing in a field", () => {
    const m = createKeymap();
    for (const k of ["c", "u", "?", "n", "/", "f", "+", "-", "g", "Escape"]) {
      expect(m.handle(key(k, { target: field })), k).toBeNull();
    }
    expect(m.handle(key("c", { target: { tag: "DIV", editable: true } }))).toBeNull();
    expect(m.handle(key("c", { target: { tag: "SELECT", editable: false } }))).toBeNull();
  });
});

describe("g chords", () => {
  it("goes to the five places", () => {
    const m = createKeymap();
    const cases: [string, string][] = [
      ["c", "cases"],
      ["w", "workspace"],
      ["e", "evidence"],
      ["f", "findings"],
      ["o", "collections"],
    ];
    for (const [second, target] of cases) {
      expect(m.handle(key("g", { now: 0 }))).toBeNull();
      expect(m.handle(key(second, { now: 100 }))).toEqual({ type: "goto", target });
    }
  });
  it("lets the chord consume its second key", () => {
    const m = createKeymap();
    m.handle(key("g"));
    expect(m.handle(key("f", { now: 10 }))).toEqual({ type: "goto", target: "findings" });
    // the next f is a fresh key: it fits the graph
    expect(m.handle(key("f", { now: 20 }))).toEqual({ type: "fit" });
    m.handle(key("g", { now: 30 }));
    expect(m.handle(key("c", { now: 40 }))).toEqual({ type: "goto", target: "cases" });
    expect(m.handle(key("c", { now: 50 }))).toEqual({ type: "collect" });
  });
  it("forgets g after the timeout", () => {
    const m = createKeymap(1000);
    m.handle(key("g", { now: 0 }));
    expect(m.handle(key("c", { now: 1500 }))).toEqual({ type: "collect" });
  });
  it("drops g when the next key is not part of a chord, and handles that key normally", () => {
    const m = createKeymap();
    m.handle(key("g", { now: 0 }));
    expect(m.handle(key("u", { now: 10 }))).toEqual({ type: "upload" });
    expect(m.handle(key("c", { now: 20 }))).toEqual({ type: "collect" });
  });
  it("forgets g when focus goes into a field", () => {
    const m = createKeymap();
    m.handle(key("g", { now: 0 }));
    m.handle(key("x", { now: 5, target: field }));
    expect(m.handle(key("c", { now: 10 }))).toEqual({ type: "collect" });
  });
});

describe("the keys of the graph views and the map", () => {
  it("1, 2 and 3 pick the view, and m shows or hides the map", () => {
    const m = createKeymap();
    expect(m.handle(key("1"))).toEqual({ type: "viewTrail" });
    expect(m.handle(key("2"))).toEqual({ type: "viewActivity" });
    expect(m.handle(key("3"))).toEqual({ type: "viewHosts" });
    expect(m.handle(key("m"))).toEqual({ type: "toggleMinimap" });
    expect(m.handle(key("l"))).toEqual({ type: "toggleRelationshipLabels" });
  });
  it("are quiet while typing in a field", () => {
    const m = createKeymap();
    expect(m.handle(key("1", { target: field }))).toBeNull();
    expect(m.handle(key("m", { target: field }))).toBeNull();
  });
});
