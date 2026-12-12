import { describe, expect, it } from "vitest";
import { formatBytes, formatUtc, showText } from "./text";

describe("showText", () => {
  it("leaves plain text alone", () => {
    expect(showText("report-2026.log")).toBe("report-2026.log");
    expect(showText("")).toBe("");
  });

  it("shows a newline as a visible escape", () => {
    expect(showText("a\nb")).toBe("a\\nb");
    expect(showText("a\r\nb\tc")).toBe("a\\r\\nb\\tc");
  });

  it("keeps <script> as literal text and does not HTML-encode it", () => {
    expect(showText("x<script>alert(1)</script>")).toBe(
      "x<script>alert(1)</script>",
    );
  });

  it("escapes a right-to-left override", () => {
    expect(showText("evil‮txt.exe")).toBe("evil\\u202Etxt.exe");
  });

  it("escapes zero-width and other invisible characters", () => {
    expect(showText("a​b")).toBe("a\\u200Bb");
    expect(showText("a﻿b")).toBe("a\\uFEFFb");
    expect(showText("a⁦b⁩")).toBe("a\\u2066b\\u2069");
    expect(showText("a b")).toBe("a\\u2028b");
  });

  it("escapes C0, DEL and C1 control characters", () => {
    expect(showText("a\u0000b")).toBe("a\\u0000b");
    expect(showText("a\u001Bb")).toBe("a\\u001Bb");
    expect(showText("a\u007Fb")).toBe("a\\u007Fb");
    expect(showText("a\u0085b")).toBe("a\\u0085b");
  });

  it("escapes a lone surrogate but keeps a valid pair", () => {
    expect(showText("a\uD800b")).toBe("a\\uD800b");
    expect(showText("a\u{1F600}b")).toBe("a\u{1F600}b");
  });

  it("escapes a backslash so a typed escape cannot pass for a real one", () => {
    expect(showText("\\u202E")).toBe("\\\\u202E");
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
    expect(formatUtc("not a time\n")).toBe("not a time\\n");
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
