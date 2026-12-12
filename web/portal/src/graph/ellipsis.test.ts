import { describe, expect, it } from "vitest";
import { ellipsize, isFileLike, middleEllipsis, nameCut } from "./ellipsis";

describe("isFileLike", () => {
  it("is true for a name with an extension or a path separator", () => {
    expect(isFileLike("cmd.exe")).toBe(true);
    expect(isFileLike("Security.evtx")).toBe(true);
    expect(isFileLike("c:\\windows\\system32")).toBe(true);
    expect(isFileLike("/etc/passwd")).toBe(true);
  });
  it("is false for a title or a plain name", () => {
    expect(isFileLike("Word macro launched an encoded PowerShell command.")).toBe(false);
    expect(isFileLike("Credential dumping pattern against LSASS")).toBe(false);
    expect(isFileLike("FIN-LAPTOP-07")).toBe(false);
    expect(isFileLike("")).toBe(false);
  });
});

describe("ellipsize", () => {
  it("leaves a name that fits", () => {
    expect(ellipsize("cmd.exe", 18, true)).toBe("cmd.exe");
    expect(ellipsize("A short title", 40, false)).toBe("A short title");
  });
  it("cuts a file name in the middle and keeps its extension", () => {
    const r = ellipsize("quarterly_report_final_v2_export_draft.xlsx", 20, true);
    expect(r.length).toBeLessThanOrEqual(20);
    expect(r.endsWith(".xlsx")).toBe(true);
    expect(r).toContain("…");
  });
  it("cuts a title at the end, never in the middle", () => {
    const r = ellipsize("Credential dumping pattern against LSASS memory by a macro", 24, false);
    expect(r).toBe("Credential dumping patt…");
    expect(r.length).toBe(24);
  });
  it("never cuts a surrogate pair at the end", () => {
    const r = ellipsize("😀".repeat(30), 10, false);
    expect(r).not.toMatch(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/);
    expect(Array.from(r).length).toBeLessThanOrEqual(10);
  });
});

describe("nameCut by kind", () => {
  it("uses the middle only for the kinds that hold file names, and only when the text looks like one", () => {
    const long = "very-long-process-name-that-goes-on-and-on.exe";
    expect(nameCut("process", long, 20)).toContain("…");
    expect(nameCut("process", long, 20).endsWith(".exe")).toBe(true);
    // A host name with a domain looks like it has an extension, but it is a name: cut at the end.
    expect(nameCut("host", "WORKSTATION-0001-LONGNAME.corp.local", 20)).toBe("WORKSTATION-0001-LO…");
    expect(nameCut("finding", "Word macro launched an encoded PowerShell command", 20)).toBe("Word macro launched…");
    expect(nameCut("evidence", "Microsoft-Windows-Sysmon%4Operational.evtx", 20).endsWith(".evtx")).toBe(true);
  });
  it("keeps middleEllipsis as it was", () => {
    expect(middleEllipsis("abcdefghijklmnopqrstuvwxyz", 11)).toBe("abcde…vwxyz");
  });
});
