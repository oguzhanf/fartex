import { describe, expect, it } from "vitest";
import { concatParts, formatBytes, formatUtc, partsToText, showParts, showText } from "./text";

describe("showText", () => {
  it("leaves plain text alone", () => {
    expect(showText("report-2026.log")).toBe("report-2026.log");
    expect(showText("")).toBe("");
  });

  it("shows a newline as a visible escape", () => {
    expect(showText("a\nb")).toBe("a[U+000A]b");
    expect(showText("a\r\nb\tc")).toBe("a[U+000D][U+000A]b[U+0009]c");
  });

  it("keeps <script> as literal text and does not HTML-encode it", () => {
    expect(showText("x<script>alert(1)</script>")).toBe(
      "x<script>alert(1)</script>",
    );
  });

  it("escapes a right-to-left override", () => {
    expect(showText("evil‮txt.exe")).toBe("evil[U+202E]txt.exe");
  });

  it("escapes zero-width and other invisible characters", () => {
    expect(showText("a​b")).toBe("a[U+200B]b");
    expect(showText("a﻿b")).toBe("a[U+FEFF]b");
    expect(showText("a⁦b⁩")).toBe("a[U+2066]b[U+2069]");
    expect(showText("a b")).toBe("a[U+2028]b");
  });

  it("escapes C0, DEL and C1 control characters", () => {
    expect(showText("a\u0000b")).toBe("a[U+0000]b");
    expect(showText("a\u001Bb")).toBe("a[U+001B]b");
    expect(showText("a\u007Fb")).toBe("a[U+007F]b");
    expect(showText("a\u0085b")).toBe("a[U+0085]b");
  });

  it("escapes a lone surrogate but keeps a valid pair", () => {
    expect(showText("a\uD800b")).toBe("a[U+D800]b");
    expect(showText("a\u{1F600}b")).toBe("a\u{1F600}b");
  });

  it("shows a backslash as an ordinary character", () => {
    expect(showText("FINANCE\\carol")).toBe("FINANCE\\carol");
    expect(showText("c:\\windows\\system32")).toBe("c:\\windows\\system32");
  });

  it("keeps typed text that looks like an escape apart from a real escape", () => {
    // The text \u202E is six ordinary characters: one plain part, no token.
    expect(showParts("\\u202E")).toEqual([{ text: "\\u202E" }]);
    // A real right-to-left override is a token of its own.
    expect(showParts("a\u202Eb")).toEqual([{ text: "a" }, { esc: "U+202E" }, { text: "b" }]);
    // Typed brackets are plain text too: only the parts form tells them from a token.
    expect(showParts("[U+202E]")).toEqual([{ text: "[U+202E]" }]);
  });

  it("gives parts for text, escapes and the cut", () => {
    expect(showParts("")).toEqual([]);
    expect(showParts("plain")).toEqual([{ text: "plain" }]);
    expect(showParts("x\u200B\u200By")).toEqual([{ text: "x" }, { esc: "U+200B" }, { esc: "U+200B" }, { text: "y" }]);
    expect(showParts("a".repeat(10), 4)).toEqual([{ text: "aaaa… (6 more)" }]);
    expect(showParts("ab\u202Ecd", 3)).toEqual([{ text: "ab" }, { esc: "U+202E" }, { text: "… (2 more)" }]);
    expect(showParts("a\u{E0041}")).toEqual([{ text: "a" }, { esc: "U+E0041" }]);
  });

  it("gives the plain form from the parts, with the escape in brackets", () => {
    const parts = showParts("evil\u202Etxt");
    expect(partsToText(parts)).toBe("evil[U+202E]txt");
    expect(showText("evil\u202Etxt")).toBe(partsToText(parts));
  });

  it("joins parts and strings", () => {
    expect(concatParts("Added: ", showParts("a\u202Eb"), " now")).toEqual([{ text: "Added: a" }, { esc: "U+202E" }, { text: "b now" }]);
  });

  it("keeps the hostile path name as data", () => {
    expect(showText("../../etc/passwd")).toBe("../../etc/passwd");
  });

  it("does not shorten a long name by default", () => {
    const long = "a".repeat(5000);
    expect(showText(long)).toBe(long);
  });

  it("shortens to a limit by code point and says how much was cut", () => {
    const long = "a".repeat(300);
    const out = showText(long, 100);
    expect(out.startsWith("a".repeat(100))).toBe(true);
    expect(out).toContain("200 more");
    const emoji = "\u{1F600}".repeat(10);
    expect(showText(emoji, 4).startsWith("\u{1F600}".repeat(4))).toBe(true);
  });
});

describe("formatUtc", () => {
  it("shows UTC with the zone name", () => {
    expect(formatUtc("2026-12-12T14:03:05Z")).toBe("2026-12-12 14:03:05 UTC");
  });
  it("converts an offset time to UTC", () => {
    expect(formatUtc("2026-12-12T15:03:05+01:00")).toBe(
      "2026-12-12 14:03:05 UTC",
    );
  });
  it("shows an unreadable value as escaped text", () => {
    expect(formatUtc("not a time\n")).toBe("not a time[U+000A]");
  });
});

describe("formatBytes", () => {
  it("uses binary units", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1023)).toBe("1023 B");
    expect(formatBytes(1536)).toBe("1.5 KiB");
    expect(formatBytes(1073741824)).toBe("1.0 GiB");
  });
});
