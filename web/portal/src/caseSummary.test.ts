import { describe, expect, it } from "vitest";
import type { CaseItem } from "./api";
import { caseSummary } from "./caseSummary";

const c = (id: string, status: CaseItem["status"]): CaseItem => ({ id, ref: id, title: id, status, created_at: "2026-12-12T08:00:00Z" });

describe("caseSummary", () => {
  it("counts cases by state, in the order of the case lifecycle", () => {
    const s = caseSummary([c("1", "closed"), c("2", "open"), c("3", "open"), c("4", "contained")]);
    expect(s.total).toBe(4);
    expect(s.states).toEqual([
      { status: "open", label: "Open", tone: "neutral", count: 2 },
      { status: "contained", label: "Contained", tone: "ok", count: 1 },
      { status: "closed", label: "Closed", tone: "neutral", count: 1 },
    ]);
  });
  it("leaves out a state with no case", () => {
    expect(caseSummary([c("1", "open")]).states.map((x) => x.status)).toEqual(["open"]);
  });
  it("lists a state it does not know, after the known ones, as escaped text", () => {
    const s = caseSummary([c("1", "open"), c("2", "arch\u202Eived" as CaseItem["status"])]);
    expect(s.states.map((x) => x.label)).toEqual(["Open", "arch[U+202E]ived"]);
  });
  it("is empty for no cases", () => {
    expect(caseSummary([])).toMatchObject({ total: 0, states: [], words: "0 cases" });
  });
  it("says in words how many cases there are", () => {
    expect(caseSummary([c("1", "open")]).words).toBe("1 case");
    expect(caseSummary([c("1", "open"), c("2", "open")]).words).toBe("2 cases");
  });
});
