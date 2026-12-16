import { describe, expect, it } from "vitest";
import { collection, endpoint, evidence, finding, kase } from "../fixtures";
import { cardName, compactGlyph, KIND_WORD } from "./card";
import { buildDocModel, buildModel, nodeId } from "./model";
import { doc, entity, sampleDoc } from "../fixtures";

const m = buildModel({
  kase: kase(),
  endpoints: [endpoint("e1", { os: "linux" })],
  collections: [collection("c1", "e1", { status: "running", stats: { files_done: 1, files_total: 4, bytes_done: 1 } })],
  evidence: [evidence("v1", { source: { flow_id: "flow-c1" } })],
  findings: [finding("f1", ["v1"], { severity: "high", certainty: "inferred", title: "Odd\u202E thing" })],
});
const n = (k: Parameters<typeof nodeId>[0], id: string) => m.byId.get(nodeId(k, id))!;

describe("cardName", () => {
  it("says the kind, the name, the state and the key fact, so a screen reader needs no colour", () => {
    // The raw text: the component passes the sentence through showText once, so it is not escaped twice.
    expect(cardName(n("finding", "f1"))).toBe("Finding: Odd\u202E thing, High, Inferred");
    expect(cardName(n("collection", "c1"))).toBe("Collection: triage-windows, Collecting, 1 of 4 files");
    expect(cardName(n("endpoint", "e1"))).toBe("Endpoint: host-e1, Connected, linux");
  });
  it("leaves out what is missing", () => {
    const name = cardName(n("evidence", "v1"));
    expect(name.startsWith("Evidence: file-v1.log, ")).toBe(true);
    expect(name).not.toContain("undefined");
  });
  it("has a word for every kind", () => {
    for (const k of ["case", "endpoint", "collection", "evidence", "finding", "group", "host", "account", "process", "file", "address"] as const) {
      expect(KIND_WORD[k].length).toBeGreaterThan(2);
    }
  });
});

describe("compactGlyph", () => {
  const m = buildModel({
    kase: kase(),
    endpoints: [endpoint("e1"), endpoint("e2", { connected: false })],
    collections: [
      collection("c1", "e1", { status: "done" }),
      collection("c2", "e1", { status: "failed" }),
      collection("c3", "e1", { status: "waiting_endpoint" }),
      collection("c4", "e1", { status: "running" }),
    ],
    evidence: [evidence("v1")],
    findings: [finding("f1", [], { severity: "critical" }), finding("f2", [], { severity: "high" }), finding("f3", [], { severity: "low" })],
  });
  const g = (kind: string, id: string) => compactGlyph(m.byId.get(nodeId(kind as "finding", id))!);
  it("shows a glyph for a state that needs a look, so colour is not the only cue", () => {
    expect(g("collection", "c2")).toBe("▲");
    expect(g("collection", "c3")).toBe("◔");
    expect(g("collection", "c4")).toBe("◐");
    expect(g("finding", "f1")).toBe("◆");
    expect(g("finding", "f2")).toBe("▲");
  });
  it("shows none for a quiet state", () => {
    expect(g("collection", "c1")).toBeNull();
    expect(g("finding", "f3")).toBeNull();
    expect(g("evidence", "v1")).toBeNull();
    expect(g("endpoint", "e1")).toBeNull();
    expect(g("endpoint", "e2")).toBeNull();
  });
});

describe("compactGlyph for a cancelled collection and an endpoint that is not connected", () => {
  const m = buildModel({
    kase: kase(),
    endpoints: [endpoint("e1", { connected: false }), endpoint("e2", { connected: true })],
    collections: [collection("c1", "e1", { status: "cancelled" }), collection("c2", "e2", { status: "done" }), collection("c3", "e2", { status: "expired" })],
    evidence: [],
    findings: [],
  });
  const g = (kind: string, id: string) => compactGlyph(m.byId.get(nodeId(kind as "finding", id))!);
  it("tells a cancelled collection from a done one without colour", () => {
    expect(g("collection", "c1")).toBe("○");
    expect(g("collection", "c3")).toBe("▲");
    expect(g("collection", "c2")).toBeNull();
  });
  it("marks an endpoint of this case that the collection service does not reach", () => {
    expect(g("endpoint", "e1")).toBe("○");
    expect(g("endpoint", "e2")).toBeNull();
  });
});

describe("cardName in both card modes", () => {
  it("is the same full sentence, so a compact card still has its accessible name", () => {
    const m = buildModel({ kase: kase(), endpoints: [], collections: [], evidence: [], findings: [finding("f1", [], { title: "Odd logon", severity: "high", certainty: "inferred" })] });
    expect(cardName(m.byId.get(nodeId("finding", "f1"))!)).toBe("Finding: Odd logon, High, Inferred");
  });
});

import { compactName, middleEllipsis, nameBudget } from "./card";
import { compactLevel } from "./route";

describe("middleEllipsis: the end of a file name stays", () => {
  it("leaves a short name alone", () => {
    expect(middleEllipsis("cmd.exe", 18)).toBe("cmd.exe");
  });
  it("cuts the middle and keeps the extension", () => {
    const r = middleEllipsis("Microsoft-Windows-Sysmon%4Operational.evtx", 20);
    expect(r.length).toBeLessThanOrEqual(20);
    expect(r.endsWith(".evtx")).toBe(true);
    expect(r.startsWith("Microsoft")).toBe(true);
    expect(r).toContain("…");
  });
  it("keeps a little of the name in front of the extension", () => {
    const r = middleEllipsis("a-very-long-name-for-a-log-file-2026-12-12.txt", 18);
    expect(r.endsWith("12.txt")).toBe(true);
  });
  it("cuts a name with no extension in the middle too, or at the end for a very small budget", () => {
    expect(middleEllipsis("abcdefghijklmnopqrstuvwxyz", 11)).toBe("abcde…vwxyz");
    expect(middleEllipsis("abcdefghijklmnopqrstuvwxyz", 3)).toBe("ab…");
  });
  it("treats a long extension as part of the name", () => {
    const r = middleEllipsis("report.thisisnotanextensionreally", 16);
    expect(r.length).toBeLessThanOrEqual(16);
  });
  it("never cuts a surrogate pair", () => {
    const r = middleEllipsis("😀".repeat(20) + ".txt", 10);
    expect(r).not.toMatch(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/);
  });
});

describe("the name on a compact card", () => {
  const level = (s: number) => compactLevel(s).level;
  it("has a budget that grows with the width of the card", () => {
    expect(nameBudget(0)).toBeLessThan(nameBudget(3));
    expect(nameBudget(3)).toBeGreaterThanOrEqual(18);
    expect(nameBudget(5)).toBeGreaterThanOrEqual("Connection change 03".length);
    expect(nameBudget(0)).toBeGreaterThanOrEqual(12);
  });
  it("is the file name for a process and a file, cut in the middle, then made safe", () => {
    const m = buildDocModel({ kase: kase(), doc: sampleDoc() }, { view: "activity" });
    const p = m.byId.get("entity:p2")!;
    expect(compactName(p, level(0.5))).toMatch(/\.exe$/);
    expect(compactName(p, level(0.5))).toContain("…");
    expect(compactName(p, level(0.9))).toBe("powershell.exe");
    const f = m.byId.get("entity:x1")!;
    expect(compactName(f, level(0.5)).endsWith(".log")).toBe(true);
  });
  it("is made safe after the cut: a hostile character is shown as an escape, whole", () => {
    const m = buildDocModel({ kase: kase(), doc: doc([entity("f", "file", "x".repeat(40) + "‮.txt")], []) }, { view: "activity" });
    const t = compactName(m.byId.get("entity:f")!, 0);
    expect(t).not.toContain("‮");
    expect(t).not.toMatch(/\\u[0-9A-F]{0,3}…/);
  });
  it("does not cut a name that fits", () => {
    const m = buildDocModel({ kase: kase(), doc: sampleDoc() }, { view: "activity" });
    expect(compactName(m.byId.get("entity:h1")!, 3)).toBe("FS03.offsec.lan");
  });
});
