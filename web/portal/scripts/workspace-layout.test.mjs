import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";

const css = readFileSync(new URL("../src/styles/app.css", import.meta.url), "utf8");

// Check the actual portal rules in the Node suite, without a second copy of the theme.
function rule(selector, sheet = css) {
  const start = sheet.indexOf(selector + " {");
  expect(start, selector).toBeGreaterThanOrEqual(0);
  return sheet.slice(start, sheet.indexOf("}", start));
}

describe("collection workspace layout", () => {
  it("reserves a row outside the graph and its zoom dock for workspace notices", () => {
    expect(rule(".ws-graph")).toContain("flex-direction: column");
    expect(rule(".ws-graph > .graph")).toContain("min-height: 0");
    expect(rule(".ws-graph > .graph-note")).toContain("position: static");
  });

  it("keeps the focused receipt outline inside the inspector and off the lower panel", () => {
    expect(rule(".inspector:focus-visible")).toContain("outline-offset: -2px");
    expect(rule(":focus-visible")).toContain("outline: 2px solid var(--accent)");
  });

  it("leaves space for the case title and the pending decision at screenshot width", () => {
    const compact = css.slice(css.indexOf("@media (max-width: 1560px)"));
    expect(rule(".ctx-case ~ .palette-field", compact)).toContain("min-width: 0");
    expect(rule(".ctx-case ~ .palette-field span", compact)).toContain("display: none");
    expect(rule(".guided-pending", compact)).toContain("display: grid");
    expect(rule(".guided-pending > span", compact)).toContain("grid-column: 2 / -1");
  });
});
