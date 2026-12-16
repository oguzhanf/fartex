// Fails when the build is over the budget of docs/design/portal-workspace.md section 8.
//   initial JavaScript: the entry chunk and every chunk it loads before first paint (the script tag and the
//   modulepreload links of index.html, and the static imports of those chunks). Limit 190,000 bytes: the plan
//   budget is 200 kB and the rest is room for growth.
//   graph chunk (GraphView-*.js, loaded on demand): provisional, awaiting owner.
//   S6 measured 573,230 bytes. Preserve the old headroom (260,000 - 224,035), rounded up to 610 kB.
// Sizes are bytes on disk (uncompressed). 1 kB = 1000 bytes, as vite prints it.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const LIMITS = { initial: 190_000, graph: 610_000 };

const SRC = /<(?:script|link)\b[^>]*?(?:src|href)="([^"]+\.js)"[^>]*>/g;
// Static imports and re-exports in minified output: import{a}from"./x.js", import"./x.js", export{a}from"./x.js".
// A dynamic import has a bracket after the word, so it does not match.
const STATIC = /(?:^|[;}\s])(?:import|export)\s*(?:[^"';()]*?\sfrom\s*|[^"';()]*?from)?"(\.\/[^"]+\.js)"/g;

/** The files that the browser loads before first paint, as names under `assets/`, entry first. */
export function initialChunks(dist) {
  const html = fs.readFileSync(path.join(dist, "index.html"), "utf8");
  const queue = [...html.matchAll(SRC)].map((m) => m[1].replace(/^\/+/, ""));
  if (queue.length === 0) throw new Error("index.html names no script");
  const seen = new Set();
  while (queue.length) {
    const f = queue.shift();
    if (seen.has(f)) continue;
    seen.add(f);
    const dir = path.posix.dirname(f);
    const code = fs.readFileSync(path.join(dist, f), "utf8");
    for (const m of code.matchAll(STATIC)) queue.push(path.posix.join(dir, m[1]));
  }
  return [...seen];
}

/** @returns {{ ok: boolean, initial: number, graph: number | null, files: {file: string, bytes: number}[], problems: string[] }} */
export function checkSize(dist, limits = LIMITS) {
  const files = initialChunks(dist).map((file) => ({ file, bytes: fs.statSync(path.join(dist, file)).size }));
  const initial = files.reduce((n, f) => n + f.bytes, 0);
  const graphFile = fs.existsSync(path.join(dist, "assets")) ? fs.readdirSync(path.join(dist, "assets")).find((f) => /^GraphView-.*\.js$/.test(f)) : undefined;
  const graph = graphFile ? fs.statSync(path.join(dist, "assets", graphFile)).size : null;
  const problems = [];
  if (initial > limits.initial) problems.push(`initial JavaScript is ${initial} bytes, over the limit of ${limits.initial}`);
  if (graph === null) problems.push("no graph chunk (GraphView-*.js) in the build");
  else if (graph > limits.graph) problems.push(`graph chunk is ${graph} bytes, over the limit of ${limits.graph}`);
  return { ok: problems.length === 0, initial, graph, files, problems };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const dist = path.resolve(process.argv[2] ?? "dist");
  const r = checkSize(dist);
  for (const f of r.files) console.log(`  ${String(f.bytes).padStart(8)}  ${f.file}`);
  console.log(`initial JavaScript ${r.initial} bytes (limit ${LIMITS.initial}); graph chunk ${r.graph ?? "missing"} bytes (limit ${LIMITS.graph})`);
  if (!r.ok) {
    for (const p of r.problems) console.error(`check-size: ${p}`);
    process.exit(1);
  }
  console.log("check-size: ok");
}
