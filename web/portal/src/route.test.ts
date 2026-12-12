import { describe, expect, it } from "vitest";
import { caseHref, parseRoute, parseToken } from "./route";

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
