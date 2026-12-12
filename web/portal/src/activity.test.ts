import { describe, expect, it } from "vitest";
import { buildActivity } from "./activity";
import { collection, evidence, finding, kase } from "./fixtures";

describe("buildActivity", () => {
  const rows = buildActivity({
    kase: kase({ created_at: "2026-12-12T08:00:00Z" }),
    collections: [
      collection("c1", "e1", { status: "done", requested_at: "2026-12-12T08:10:00Z", started_at: "2026-12-12T08:11:00Z", finished_at: "2026-12-12T08:20:00Z" }),
      collection("c2", "e1", { status: "queued", requested_at: "2026-12-12T08:40:00Z" }),
    ],
    evidence: [evidence("v1", { added_at: "2026-12-12T08:25:00Z", original_name: "evil‮txt.exe" })],
    findings: [finding("f1", [], { created_at: "2026-12-12T08:50:00Z", title: "Odd\nlogon" })],
  });

  it("lists the newest first", () => {
    const times = rows.map((r) => Date.parse(r.at));
    expect([...times].sort((a, b) => b - a)).toEqual(times);
    expect(rows[0].selection).toEqual({ kind: "finding", id: "f1" });
  });
  it("opens each row on the thing it is about", () => {
    const by = (id: string) => rows.find((r) => r.id === id)!;
    expect(by("case:case-1:opened").selection).toEqual({ kind: "case", id: "case-1" });
    expect(by("collection:c1:requested").selection).toEqual({ kind: "collection", id: "c1" });
    expect(by("evidence:v1:added").selection).toEqual({ kind: "evidence", id: "v1" });
  });
  it("says when a collection finished, in the words of its state", () => {
    const done = rows.find((r) => r.id === "collection:c1:finished")!;
    expect(done.text).toMatch(/Done/);
    expect(done.tone.tone).toBe("ok");
    expect(rows.find((r) => r.id === "collection:c2:finished")).toBeUndefined();
  });
  it("escapes names from evidence", () => {
    expect(rows.find((r) => r.id === "evidence:v1:added")!.text).toContain("evil[U+202E]txt.exe");
    expect(rows.find((r) => r.id === "finding:f1:recorded")!.text).toContain("Odd[U+000A]logon");
  });
  it("has unique row ids and stays small", () => {
    expect(new Set(rows.map((r) => r.id)).size).toBe(rows.length);
    const big = buildActivity({
      kase: kase(),
      collections: [],
      evidence: Array.from({ length: 900 }, (_, i) => evidence(`v${i}`)),
      findings: [],
    });
    expect(big.length).toBeLessThanOrEqual(300);
  });
  it("copes with no case", () => {
    expect(buildActivity({ kase: null, collections: [], evidence: [], findings: [] })).toEqual([]);
  });
});
