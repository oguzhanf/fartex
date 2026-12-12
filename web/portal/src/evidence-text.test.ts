import { describe, expect, it } from "vitest";

// Every string that comes from evidence passes through showText, attributes
// included. This test reads the portal's own sources and holds that line: an
// attribute that shows text to a person or to a screen reader is either fixed
// text or a call to showText.
const sources = import.meta.glob("./*.tsx", { query: "?raw", import: "default", eager: true }) as Record<string, string>;

const TEXT_ATTRIBUTES = ["aria-label", "aria-description", "aria-valuetext", "title", "alt", "placeholder", "dateTime"];

/** Return the expression of `name={...}` attributes, with balanced braces. */
function expressions(source: string, name: string): string[] {
  const found: string[] = [];
  const start = new RegExp(`(?<![\\w-])${name}=\\{`, "g");
  for (let m = start.exec(source); m; m = start.exec(source)) {
    let depth = 1;
    let i = m.index + m[0].length;
    const from = i;
    while (i < source.length && depth > 0) {
      if (source[i] === "{") depth += 1;
      else if (source[i] === "}") depth -= 1;
      i += 1;
    }
    found.push(source.slice(from, i - 1).trim());
  }
  return found;
}

describe("evidence-derived text in the portal sources", () => {
  const files = Object.entries(sources);

  it("finds the sources", () => {
    expect(files.length).toBeGreaterThan(5);
  });

  it("never sets inner HTML", () => {
    for (const [file, source] of files) {
      expect(source, file).not.toContain("dangerouslySetInnerHTML");
      expect(source, file).not.toContain("innerHTML");
    }
  });

  it("passes every text attribute through showText", () => {
    const bad: string[] = [];
    for (const [file, source] of files) {
      for (const name of TEXT_ATTRIBUTES) {
        for (const expr of expressions(source, name)) {
          const plainString = /^"[^"]*"$/.test(expr);
          const templates = expr.startsWith("`") ? [...expr.matchAll(/\$\{([^}]*)\}/g)].map((m) => m[1]) : null;
          const ok =
            plainString ||
            expr.startsWith("showText(") ||
            (templates !== null && templates.every((t) => t.includes("showText(")));
          if (!ok) bad.push(`${file}: ${name}={${expr}}`);
        }
      }
    }
    expect(bad).toEqual([]);
  });
});
