import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { checkSize, initialChunks, LIMITS } from "./check-size.mjs";

// Builds a small fake dist/ so that the size check is tested without a build.
const dirs = [];
function fakeDist(files, html) {
  const d = fs.mkdtempSync(path.join(os.tmpdir(), "fx-size-"));
  dirs.push(d);
  fs.mkdirSync(path.join(d, "assets"));
  fs.writeFileSync(path.join(d, "index.html"), html);
  for (const [name, body] of Object.entries(files)) fs.writeFileSync(path.join(d, "assets", name), typeof body === "number" ? "x".repeat(body) : body);
  return d;
}
afterEach(() => {
  for (const d of dirs.splice(0)) fs.rmSync(d, { recursive: true, force: true });
});

const HTML = `<script type="module" crossorigin src="/assets/index-A.js"></script><link rel="stylesheet" href="/assets/index-A.css">`;

describe("check-size: the build budget", () => {
  it("checks the entry and provisional S6 limits: 190,000 bytes initial, 610,000 bytes graph", () => {
    expect(LIMITS).toEqual({ initial: 190_000, graph: 610_000 });
  });

  it("passes a build that is inside both limits and counts the entry with its static imports", () => {
    const d = fakeDist({ "index-A.js": `import{a}from"./vendor-B.js";import("./Lazy-C.js");a()` + "x".repeat(1000), "vendor-B.js": "y".repeat(2000), "Lazy-C.js": 50_000, "GraphView-D.js": 200_000 }, HTML);
    const r = checkSize(d);
    expect(r.ok).toBe(true);
    expect(initialChunks(d)).toEqual(["assets/index-A.js", "assets/vendor-B.js"]);
    expect(r.initial).toBe(r.files.reduce((n, f) => n + f.bytes, 0));
    expect(r.graph).toBe(200_000);
  });

  it("does not count a lazy chunk (a dynamic import) as initial", () => {
    const d = fakeDist({ "index-A.js": `import("./Lazy-C.js")`, "Lazy-C.js": 300_000, "GraphView-D.js": 1000 }, HTML);
    expect(checkSize(d).initial).toBeLessThan(1000);
  });

  it("fails when the entry chunk is over 190,000 bytes", () => {
    const d = fakeDist({ "index-A.js": 190_001, "GraphView-D.js": 1000 }, HTML);
    const r = checkSize(d);
    expect(r.ok).toBe(false);
    expect(r.problems.join()).toMatch(/initial JavaScript is 190001 bytes/);
  });

  it("fails when a static import pushes the initial JavaScript over the limit", () => {
    const d = fakeDist({ "index-A.js": `export{a}from"./vendor-B.js";` + "x".repeat(100_000), "vendor-B.js": 95_000, "GraphView-D.js": 1000 }, HTML);
    expect(checkSize(d).ok).toBe(false);
  });

  it("counts a modulepreload link of index.html as initial", () => {
    const d = fakeDist({ "index-A.js": 1000, "pre-E.js": 190_000, "GraphView-D.js": 1000 }, `${HTML}<link rel="modulepreload" crossorigin href="/assets/pre-E.js">`);
    expect(checkSize(d).ok).toBe(false);
  });

  it("fails when the graph chunk is over 610,000 bytes, and when it is missing", () => {
    expect(checkSize(fakeDist({ "index-A.js": 1000, "GraphView-D.js": 610_001 }, HTML)).problems.join()).toMatch(/graph chunk is 610001 bytes/);
    expect(checkSize(fakeDist({ "index-A.js": 1000 }, HTML)).ok).toBe(false);
  });

  it("passes at exactly the limits", () => {
    expect(checkSize(fakeDist({ "index-A.js": 190_000, "GraphView-D.js": 610_000 }, HTML)).ok).toBe(true);
  });
});
