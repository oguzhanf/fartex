import { describe, expect, it } from "vitest";
import { partsToText } from "../text";
import { ROWS_SHOWN, kindWord, rowName, rowsToShow } from "./entityRows";

const items = (n: number) => Array.from({ length: n }, (_, i) => ({ kind: "process", id: `p${i}`, display: `proc${i}.exe`, role: "process" }));

describe("rowsToShow", () => {
  it("shows eight rows of a long list and says how many are hidden", () => {
    const r = rowsToShow(items(21), false);
    expect(r.rows.length).toBe(ROWS_SHOWN);
    expect(ROWS_SHOWN).toBe(8);
    expect(r.hidden).toBe(13);
    expect(r.button).toBe("Show all 21");
  });
  it("shows every row when asked, and offers to fold them again", () => {
    const r = rowsToShow(items(21), true);
    expect(r.rows.length).toBe(21);
    expect(r.hidden).toBe(0);
    expect(r.button).toBe("Show fewer");
  });
  it("has no button for a list that fits", () => {
    expect(rowsToShow(items(8), false).button).toBeNull();
    expect(rowsToShow(items(3), true).button).toBeNull();
    expect(rowsToShow([], false).rows).toEqual([]);
  });
});

describe("rowName", () => {
  it("cuts the middle of a path and keeps its end", () => {
    const t = partsToText(rowName("file", "C:\\Users\\Public\\copy_restore_quarterly_meeting_quarterly_export_draft_7.docm", 34));
    expect(t.length).toBeLessThanOrEqual(34);
    expect(t.endsWith("7.docm")).toBe(true);
    expect(t).toContain("…");
  });
  it("cuts the end of a name that is not a path", () => {
    const t = partsToText(rowName("account", "A very long account name without any separator or dot in it at all", 30));
    expect(t.length).toBeLessThanOrEqual(30);
    expect(t.endsWith("…")).toBe(true);
    expect(t.startsWith("A very long")).toBe(true);
  });
  it("leaves a short name alone, and keeps one backslash as one", () => {
    expect(partsToText(rowName("account", "FINANCE\\carol", 34))).toBe("FINANCE\\carol");
  });
  it("shows a control character as a token and never as the character", () => {
    const t = partsToText(rowName("file", "evil\u202Etxt.exe", 34));
    expect(t).toBe("evil[U+202E]txt.exe");
  });
});

describe("kindWord", () => {
  it("is the role when there is one, else the kind, in words", () => {
    expect(kindWord("process", "process")).toBe("process");
    expect(kindWord("host", "")).toBe("host");
    expect(kindWord("account", undefined)).toBe("account");
  });
});
