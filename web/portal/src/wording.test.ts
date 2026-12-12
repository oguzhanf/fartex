import { describe, expect, it } from "vitest";

// A finding says that a rule matched. It never says that an attack happened: the portal cannot know that.
// This test reads every non-test source (comments and fixtures included, so no demo text slips in).
const sources = import.meta.glob(["./**/*.ts", "./**/*.tsx", "!./**/*.test.ts", "!./**/*.test.tsx"], {
  query: "?raw",
  import: "default",
  eager: true,
}) as Record<string, string>;

const BANNED: [string, RegExp][] = [
  ["was detected", /was\s+detected/i],
  ["attack detected", /attack\s+detected/i],
  ["detected an attack", /detected\s+an?\s+attack/i],
  ["malicious", /malicious/i],
  ["compromised", /compromised/i],
];

describe("the wording of findings", () => {
  const files = Object.entries(sources);
  it("finds the sources, the workspace among them", () => {
    expect(files.length).toBeGreaterThan(20);
    expect(files.some(([f]) => f.includes("/workspace/"))).toBe(true);
    expect(files.some(([f]) => f.includes("/graph/"))).toBe(true);
  });
  it("never says that an attack was detected, or that a host is malicious or compromised", () => {
    const bad: string[] = [];
    for (const [file, source] of files) {
      for (const [name, re] of BANNED) if (re.test(source)) bad.push(`${file}: ${name}`);
    }
    expect(bad).toEqual([]);
  });
  it("says that a rule matched", () => {
    expect(sources["./detect.ts"]).toContain("Rule matched:");
  });
});
