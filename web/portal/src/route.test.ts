import { describe, expect, it } from "vitest";
import { allowDemo, caseHref, parseRoute, parseToken, sectionHref } from "./route";

describe("parseRoute", () => {
  it("shows the case list by default", () => {
    expect(parseRoute("/", "")).toEqual({ name: "cases" });
    expect(parseRoute("/", "#/")).toEqual({ name: "cases" });
    expect(parseRoute("/", "#/cases")).toEqual({ name: "cases" });
  });
  it("finds a case", () => {
    expect(parseRoute("/", "#/cases/abc-123")).toEqual({
      name: "case",
      id: "abc-123",
    });
  });
  it("finds a section of a case", () => {
    expect(parseRoute("/", "#/cases/abc/evidence")).toEqual({ name: "case", id: "abc", section: "evidence" });
    expect(parseRoute("/", "#/cases/abc/findings")).toEqual({ name: "case", id: "abc", section: "findings" });
    expect(parseRoute("/", "#/cases/abc/collections")).toEqual({ name: "case", id: "abc", section: "collections" });
    expect(parseRoute("/", "#/cases/abc/nope")).toEqual({ name: "unknown" });
  });
  it("finds sign-in by path or by hash", () => {
    expect(parseRoute("/login", "#token=abc")).toEqual({ name: "login" });
    expect(parseRoute("/", "#/login")).toEqual({ name: "login" });
  });
  it("says unknown for anything else", () => {
    expect(parseRoute("/", "#/nope/1")).toEqual({ name: "unknown" });
  });
  it("round-trips a case link", () => {
    expect(caseHref("a b")).toBe("#/cases/a%20b");
    expect(parseRoute("/", caseHref("a b"))).toEqual({ name: "case", id: "a b" });
    expect(sectionHref("a b", "evidence")).toBe("#/cases/a%20b/evidence");
    expect(sectionHref("a b", "workspace")).toBe("#/cases/a%20b");
    expect(parseRoute("/", sectionHref("a b", "findings"))).toEqual({ name: "case", id: "a b", section: "findings" });
  });
});

describe("the graph demo route", () => {
  it("reads the node count from the query in the fragment", () => {
    expect(parseRoute("/", "#/dev/graph?n=5000")).toEqual({ name: "dev-graph", n: 5000 });
    expect(parseRoute("/", "#/dev/graph?n=300")).toEqual({ name: "dev-graph", n: 300 });
  });
  it("uses 5000 when the count is missing or bad, and bounds it", () => {
    expect(parseRoute("/", "#/dev/graph")).toEqual({ name: "dev-graph", n: 5000 });
    expect(parseRoute("/", "#/dev/graph?n=abc")).toEqual({ name: "dev-graph", n: 5000 });
    expect(parseRoute("/", "#/dev/graph?n=5")).toEqual({ name: "dev-graph", n: 20 });
    expect(parseRoute("/", "#/dev/graph?n=999999")).toEqual({ name: "dev-graph", n: 20000 });
  });
  it("does not change the other routes", () => {
    expect(parseRoute("/", "#/dev/other")).toEqual({ name: "unknown" });
  });
});

describe("parseToken", () => {
  it("reads the token from a fragment", () => {
    expect(parseToken("#token=AbC_-123")).toBe("AbC_-123");
  });
  it("reads it from a whole pasted link", () => {
    expect(
      parseToken("Sign in: http://127.0.0.1:7780/login#token=AbC_-123"),
    ).toBe("AbC_-123");
  });
  it("accepts a bare token and refuses junk", () => {
    expect(parseToken("  " + "a".repeat(43) + "\n")).toBe("a".repeat(43));
    expect(parseToken("hello world")).toBeNull();
    expect(parseToken("")).toBeNull();
  });
});

describe("the demo route in a production build", () => {
  it("is a page that does not exist", () => {
    expect(allowDemo({ name: "dev-graph", n: 5000 }, false)).toEqual({ name: "unknown" });
  });
  it("is kept when the demo is switched on", () => {
    expect(allowDemo({ name: "dev-graph", n: 300 }, true)).toEqual({ name: "dev-graph", n: 300 });
  });
  it("does not touch another route", () => {
    expect(allowDemo({ name: "cases" }, false)).toEqual({ name: "cases" });
    expect(allowDemo({ name: "case", id: "x" }, false)).toEqual({ name: "case", id: "x" });
  });
});
