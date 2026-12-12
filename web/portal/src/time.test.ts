import { describe, expect, it } from "vitest";
import {
  formatAgo,
  formatClock,
  formatClockSeconds,
  formatDuration,
  formatRelative,
} from "./time";

const NOW = new Date("2026-12-12T14:03:05Z");

describe("formatClock", () => {
  it("shows UTC HH:MM:SS for today", () => {
    expect(formatClock("2026-12-12T09:05:07Z", NOW)).toBe("09:05:07");
  });
  it("adds the date when it is not today in UTC", () => {
    expect(formatClock("2026-12-11T23:59:59Z", NOW)).toBe("2026-12-11 23:59:59");
  });
  it("converts a zone offset to UTC", () => {
    expect(formatClock("2026-12-12T10:05:07+02:00", NOW)).toBe("08:05:07");
  });
  it("compares the UTC date, not the local one", () => {
    const justAfterMidnight = new Date("2026-12-13T00:00:30Z");
    expect(formatClock("2026-12-12T23:59:59Z", justAfterMidnight)).toBe("2026-12-12 23:59:59");
  });
  it("escapes a value that is not a time", () => {
    expect(formatClock("not\na time", NOW)).toBe("not[U+000A]a time");
  });
});

describe("formatRelative", () => {
  const at = (s: number) => new Date(NOW.getTime() - s * 1000).toISOString();
  it("says just now for a few seconds", () => {
    expect(formatRelative(at(0), NOW)).toBe("just now");
    expect(formatRelative(at(4), NOW)).toBe("just now");
  });
  it("counts seconds, minutes, hours and days", () => {
    expect(formatRelative(at(5), NOW)).toBe("5 s ago");
    expect(formatRelative(at(59), NOW)).toBe("59 s ago");
    expect(formatRelative(at(180), NOW)).toBe("3 min ago");
    expect(formatRelative(at(3600 * 2 + 20), NOW)).toBe("2 h ago");
    expect(formatRelative(at(86400 * 3 + 5), NOW)).toBe("3 d ago");
  });
  it("treats a time a little in the future as just now", () => {
    expect(formatRelative(at(-3), NOW)).toBe("just now");
  });
  it("says nothing for a bad value", () => {
    expect(formatRelative("x", NOW)).toBe("");
  });
});

describe("formatAgo", () => {
  it("is used by the status strip", () => {
    expect(formatAgo(0)).toBe("0 s ago");
    expect(formatAgo(2.7)).toBe("2 s ago");
    expect(formatAgo(125)).toBe("2 min ago");
    expect(formatAgo(-5)).toBe("0 s ago");
  });
});

describe("formatDuration", () => {
  it("shows the two largest units", () => {
    expect(formatDuration(42)).toBe("42 s");
    expect(formatDuration(180)).toBe("3 min");
    expect(formatDuration(3600 * 2 + 14 * 60)).toBe("2 h 14 min");
    expect(formatDuration(86400 * 5 + 3 * 3600)).toBe("5 d 3 h");
    expect(formatDuration(-1)).toBe("0 s");
  });
});

describe("formatClockSeconds", () => {
  it("shows UTC time of day with seconds", () => {
    expect(formatClockSeconds(NOW)).toBe("14:03:05");
  });
});
