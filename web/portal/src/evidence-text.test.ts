import { describe, expect, it } from "vitest";

// Every string that comes from evidence passes through showText, attributes
// included. This test reads the portal's own sources and holds that line: an
// attribute that shows text to a person or to a screen reader is either fixed
// text or a call to showText.
const sources = import.meta.glob("./**/*.tsx", { query: "?raw", import: "default", eager: true }) as Record<string, string>;
const allSources = import.meta.glob(["./**/*.ts", "./**/*.tsx", "!./**/*.test.ts", "!./fixtures.ts"], {
  query: "?raw",
  import: "default",
  eager: true,
}) as Record<string, string>;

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
    // The scan must reach into folders, or new screens would go unchecked.
    expect(files.some(([f]) => f.includes("/graph/"))).toBe(true);
    expect(files.some(([f]) => f.includes("/shell/"))).toBe(true);
    expect(files.some(([f]) => f.includes("/workspace/"))).toBe(true);
    // The screens of detection: a new file in the workspace folder is scanned like the rest.
    expect(files.some(([f]) => f.endsWith("/workspace/FindingInspector.tsx"))).toBe(true);
    expect(files.some(([f]) => f.endsWith("/workspace/EntityInspector.tsx"))).toBe(true);
    expect(files.some(([f]) => f.endsWith("/workspace/TimelinePanel.tsx"))).toBe(true);
  });

  it("gives an address to the browser only as a safeLink result or as an address of the portal", () => {
    // Everything that is not a plain string goes through one of these, so text from evidence or a rule can not become a link.
    const INTERNAL = /^(api\.contentUrl\(|sectionHref\(|caseHref\(|safeLink\()/;
    const bad: string[] = [];
    for (const [file, source] of files) {
      for (const expr of expressions(source, "href")) {
        // "safeLink(u) ?? undefined" is the shape of a link that was checked.
        const ok = INTERNAL.test(expr) || (file.endsWith("/shell/Rail.tsx") && expr === "href");
        if (!ok) bad.push(`${file}: href={${expr}}`);
      }
      for (const m of source.matchAll(/(?<![\w-])href="([^"]*)"/g)) {
        if (!m[1].startsWith("#")) bad.push(`${file}: href="${m[1]}"`);
      }
    }
    expect(bad).toEqual([]);
  });

  it("checks a link with safeLink in the same expression that uses it", () => {
    const f = files.find(([n]) => n.endsWith("/workspace/FindingInspector.tsx"));
    expect(f).toBeDefined();
    const src = f![1];
    expect(src).toContain("safeLink(");
    expect(src).toContain('rel="noopener noreferrer"');
    expect(src).toContain('target="_blank"');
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

  it("shows an escape as a token of its own, made by React, and in no other way", () => {
    const shown = sources["./Shown.tsx"];
    expect(shown).toBeDefined();
    expect(shown).toContain('className="esc"');
    // The token is the text of a React element: no HTML string, no attribute that repeats the text.
    expect(shown).not.toMatch(/dangerouslySetInnerHTML|innerHTML|aria-label|title=/);
    const bad: string[] = [];
    for (const [file, source] of Object.entries(allSources)) {
      if (/(textContent|innerText)\s*=[^=]/.test(source) || /createTextNode|insertAdjacentText/.test(source)) bad.push(file);
    }
    expect(bad).toEqual([]);
  });

  it("puts evidence text in the page as a React text node: a name in a JSX child goes through Safe, Shown or Parts", () => {
    // showText gives the plain form ([U+202E]); it is for titles and labels. A visible name uses the parts, so that each escape is a token.
    // These are the only children that use it: a fixed sentence, a count and a hash cut to 16 hex digits (HashChip, now in uiWork.tsx).
    // HostsMap draws host names as SVG text: an SVG text cannot hold the escape tokens (HTML spans), so it uses the plain form.
    const allowed = new Set(["./graph/GraphView.tsx", "./graph/HostsMap.tsx", "./ui.tsx", "./uiWork.tsx", "./workspace/EndpointPicker.tsx"]);
    const bad: string[] = [];
    for (const [file, source] of files) {
      if (allowed.has(file)) continue;
      if (/>\s*\{showText\(/.test(source) || /^\s*\{showText\(/m.test(source)) bad.push(file);
    }
    expect(bad).toEqual([]);
  });

  it("keeps the graph model on showText for every label", () => {
    const model = allSources["./graph/model.ts"];
    expect(model).toBeDefined();
    expect((model.match(/showText\(/g) ?? []).length).toBeGreaterThanOrEqual(6);
  });
});

// The server sends a strict Content-Security-Policy: no inline script, no inline
// style in markup, no eval. The portal sources must not need any of them.
describe("the Content-Security-Policy", () => {
  const files = Object.entries(allSources);
  it("finds the sources", () => {
    expect(files.length).toBeGreaterThan(20);
  });
  it("is not broken by any source", () => {
    const forbidden: [string, RegExp][] = [
      ["eval", /\beval\s*\(/],
      ["new Function", /new\s+Function\s*\(/],
      ["a string timer", /set(Timeout|Interval)\s*\(\s*["`]/],
      ["setAttribute style", /setAttribute\(\s*["']style["']/],
      ["insertAdjacentHTML", /insertAdjacentHTML/],
      ["document.write", /document\.write/],
      ["outerHTML", /outerHTML/],
      ["a style attribute in a string", /["`'][^"`'\n]*<[a-z][^>]*\sstyle=/i],
      ["a Worker", /new\s+(Shared)?Worker\s*\(/],
      ["a blob URL", /createObjectURL/],
      ["an external address", /["`']https?:\/\/(?!www\.w3\.org)/],
    ];
    const bad: string[] = [];
    for (const [file, source] of files) {
      for (const [name, re] of forbidden) if (re.test(source)) bad.push(`${file}: ${name}`);
    }
    expect(bad).toEqual([]);
  });
});
