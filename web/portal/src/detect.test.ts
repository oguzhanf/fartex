import { describe, expect, it } from "vitest";
import type { EvidenceItem } from "./api";
import { analysisInfo, canAnalyseAgain, edgeWord, findingLead, plural, ruleCredit, safeLink } from "./detect";

const ev = (extra: Partial<EvidenceItem>): EvidenceItem => ({
  id: "e1", case_id: "c", sha256: "0".repeat(64), size_bytes: 1, kind: "file", original_name: "x.evtx", source: null, added_at: "2026-12-12T08:00:00Z", added_by: "op", ...extra,
});
const analysis = (status: string, findings = 0) => ({ status, message: "m", findings, run_id: null });

describe("plural", () => {
  it("says 1 finding and 2 findings", () => {
    expect(plural(0, "finding")).toBe("0 findings");
    expect(plural(1, "finding")).toBe("1 finding");
    expect(plural(12, "finding")).toBe("12 findings");
  });
});

describe("analysisInfo", () => {
  it("gives the four pills of the plan, in plain words", () => {
    expect(analysisInfo(analysis("running"))).toMatchObject({ label: "Analysing", tone: "active", pulse: true });
    expect(analysisInfo(analysis("done", 12))).toMatchObject({ label: "Analysed: 12 findings", tone: "ok" });
    expect(analysisInfo(analysis("failed"))).toMatchObject({ label: "Analysis failed", tone: "bad" });
    expect(analysisInfo(analysis("not_event_log"))).toMatchObject({ label: "Not an event log", tone: "neutral" });
  });
  it("says 1 finding, not 1 findings", () => {
    expect(analysisInfo(analysis("done", 1))!.label).toBe("Analysed: 1 finding");
    expect(analysisInfo(analysis("done", 0))!.label).toBe("Analysed: no findings");
  });
  it("has plain words for the other states, and pulses only while a run is really going", () => {
    expect(analysisInfo(analysis("queued"))).toMatchObject({ label: "Waiting to be analysed", tone: "wait" });
    expect(analysisInfo(analysis("queued"))!.pulse).toBeFalsy();
    expect(analysisInfo(analysis("not_analysed"))).toMatchObject({ label: "Not analysed yet", tone: "neutral" });
    expect(analysisInfo(analysis("partial", 3))).toMatchObject({ label: "Partly analysed: 3 findings", tone: "wait" });
    expect(analysisInfo(analysis("done"))!.pulse).toBeFalsy();
  });
  it("shows an unknown state as inert text, and nothing for an item without analysis", () => {
    expect(analysisInfo(analysis("weird‮"))!.label).toBe("weird[U+202E]");
    expect(analysisInfo(undefined)).toBeNull();
  });
});

describe("canAnalyseAgain", () => {
  it("is true for an event log that is not waiting or running", () => {
    for (const s of ["not_analysed", "done", "partial", "failed"]) expect(canAnalyseAgain(ev({ event_log: true, analysis: analysis(s) }))).toBe(true);
  });
  it("is false while a run waits or runs, for a file that is not an event log, and for an old server", () => {
    for (const s of ["queued", "running"]) expect(canAnalyseAgain(ev({ event_log: true, analysis: analysis(s) }))).toBe(false);
    expect(canAnalyseAgain(ev({ event_log: false, analysis: analysis("not_event_log") }))).toBe(false);
    expect(canAnalyseAgain(ev({}))).toBe(false);
  });
});

describe("safeLink", () => {
  it("lets http and https through", () => {
    expect(safeLink("https://example.org/a?b=1")).toBe("https://example.org/a?b=1");
    expect(safeLink("http://example.org")).toBe("http://example.org/");
  });
  it("refuses everything else, and what is not an address", () => {
    for (const u of ["javascript:alert(1)", "JaVaScRiPt:alert(1)", " javascript:alert(1)", "data:text/html,<b>", "file:///etc/passwd", "ftp://x.org", "//evil.example/x", "/relative", "vbscript:x", "", "not a url", "https:", "https://"]) {
      expect(safeLink(u), u).toBeNull();
    }
  });
  it("refuses an address that has a user name or a password in it", () => {
    expect(safeLink("https://user:pw@example.org/")).toBeNull();
  });
});

describe("ruleCredit", () => {
  it("credits the authors, the Sigma rules and the licence", () => {
    expect(ruleCredit(["pH-T (Nextron Systems)", "Florian Roth"])).toBe("Rule by pH-T (Nextron Systems), Florian Roth, Sigma rules, DRL 1.1");
  });
  it("still credits the Sigma rules when no author is given", () => {
    expect(ruleCredit([])).toBe("Rule from the Sigma rules, DRL 1.1");
    expect(ruleCredit(undefined)).toBe("Rule from the Sigma rules, DRL 1.1");
  });
});

describe("findingLead", () => {
  it("says what rule matched and where, and never that an attack happened", () => {
    const t = findingLead({ title: "Mimikatz Kirbi File Creation", host: "MSEDGEWIN10", evidenceName: "Sysmon.evtx", count: 3 });
    expect(t).toBe("Rule matched: Mimikatz Kirbi File Creation, on MSEDGEWIN10, 3 events in Sysmon.evtx.");
    expect(t).not.toMatch(/attack|detect|malicious|compromis/i);
  });
  it("leaves out what it does not know", () => {
    expect(findingLead({ title: "T", host: null, evidenceName: null, count: 0 })).toBe("Rule matched: T.");
    expect(findingLead({ title: "T", host: "H", evidenceName: null, count: 1 })).toBe("Rule matched: T, on H, 1 event.");
  });
});

describe("edgeWord", () => {
  it("names the activity edges in plain words", () => {
    expect(edgeWord("logged_on_to")).toBe("logged on to");
    expect(edgeWord("started")).toBe("started");
    expect(edgeWord("ran_as")).toBe("ran as");
    expect(edgeWord("wrote")).toBe("wrote");
    expect(edgeWord("connected_to")).toBe("connected to");
    expect(edgeWord("ran_on")).toBe("ran on");
    expect(edgeWord("connected_from")).toBe("connection from");
    expect(edgeWord("involves", "file")).toBe("involves the file");
    expect(edgeWord("supports")).toBe("supports");
  });
  it("shows an unknown kind as inert text", () => {
    expect(edgeWord("odd‮kind")).toBe("odd[U+202E]kind");
  });
});

import { analysisShortInfo } from "./detect";
describe("analysisShortInfo (for a card)", () => {
  it("has a short pill for a state that needs a look or that is done, and none for a file that is not analysed", () => {
    expect(analysisShortInfo("running")).toMatchObject({ label: "Analysing", tone: "active", pulse: true });
    expect(analysisShortInfo("queued")).toMatchObject({ label: "Waiting", tone: "wait" });
    expect(analysisShortInfo("done")).toMatchObject({ label: "Analysed", tone: "ok" });
    expect(analysisShortInfo("partial")).toMatchObject({ label: "Partly analysed", tone: "wait" });
    expect(analysisShortInfo("failed")).toMatchObject({ label: "Analysis failed", tone: "bad" });
    expect(analysisShortInfo("not_event_log")).toBeNull();
    expect(analysisShortInfo("not_analysed")).toBeNull();
    expect(analysisShortInfo(undefined)).toBeNull();
    expect(analysisShortInfo("what")).toBeNull();
  });
});
