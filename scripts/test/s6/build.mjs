// Only run in the isolated Docker build stage. Never modify the source checkout.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { gzipSync } from "node:zlib";
import { cpSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { checkSize } from "/portal/scripts/check-size.mjs";

const read = file => readFileSync(file, "utf8");
const json = file => JSON.parse(read(file));
const digest = file => createHash("sha256").update(readFileSync(file)).digest("hex");
const steps = [];
assert.deepEqual(json("/driver-lock.json"), json("/spike/package-lock.json"));

function run(receipt, name, cmd, ...args) {
  const p = spawnSync(cmd, args, { encoding: "utf8" });
  receipt[name] = p.status;
  console.log(receipt.candidate, name, p.status, p.stdout, p.stderr);
  if (p.status !== 0) receipt.problems.push([name, p.error, p.signal, p.stdout, p.stderr].filter(Boolean).join(" "));
}

// Fail loudly on source drift. Preserve the portal's lazy import and React
// controller. Only the two alternative bundles replace its Sigma 3 bindings.
function adaptPortal() {
  const file = "src/graph/GraphView.tsx";
  let source = read(file).replaceAll("\r\n", "\n");
  function change(pattern, value) {
    assert.match(source, pattern);
    source = source.replace(pattern, value);
  }
  change(/import Sigma from "sigma";[^]*?from "sigma\/types";/,
    'import { PortalRenderer as Sigma, type Display as NodeDisplayData, type Display as EdgeDisplayData } from "./s6/portal";');
  change(/  BBOX_HALF,\n/, "");
  change(/  viewToCamera,\n/, "");
  change(/createShapeProgram, RING_STYLE, SHAPE,/, "RING_STYLE,");
  change(/r = new Sigma\([^]*?\n      \}\);/,
    "r = new Sigma(el, id => reduceNode(id, state.current), a => reduceEdge(a, state.current));");
  change(/r\.setCustomBBox\(.*?\);/g, "");
  change(/r\.setSetting\("hideEdgesOnMove".*?\);/, "");
  change(/r\.getCamera\(\)\.setState\(viewToCamera\(v, size\)\);/g, "r.paint(v);");
  change(/\.refresh\(\{ skipIndexation: true \}\)/g, ".refresh()");
  writeFileSync(file, source);
  const shapes = "src/graph/shapes.ts";
  const code = read(shapes);
  assert.match(code, /export interface ShapeData/);
  writeFileSync(shapes, code.slice(code.indexOf("export const SHAPE"), code.indexOf("const VERTEX")));
  for (const f of ["portal.ts", "renderer.d.ts"]) cpSync("/spike/" + f, "src/graph/s6/" + f);
}

function inventory(dir) {
  return readdirSync(dir, { recursive: true, withFileTypes: true })
    .filter(f => f.isFile()).map(f => {
      const file = f.parentPath + "/" + f.name;
      const data = readFileSync(file);
      return { file: file.slice(dir.length + 1), bytes: data.length, gzipBytes: gzipSync(data).length, sha256: digest(file) };
    }).sort((a,b) => a.file.localeCompare(b.file));
}

function measure(receipt, out) {
  const size = checkSize("dist");
  const manifest = json("dist/.vite/manifest.json");
  const graph = Object.keys(manifest).find(k => /^assets\/GraphView-.*\.js$/.test(manifest[k].file));
  assert.ok(graph, "missing GraphView in manifest");
  const seen = new Set();
  function closure(key, dynamic) {
    if (seen.has(key)) return;
    seen.add(key);
    const chunk = manifest[key];
    for (const dep of chunk.imports ?? []) closure(dep, dynamic);
    if (dynamic) for (const dep of chunk.dynamicImports ?? []) closure(dep, true);
  }
  closure("index.html", false);
  const initialFiles = new Set([...size.files.map(x => x.file), ...[...seen].map(k => manifest[k].file)]);
  // A shared import back to the entry can reach every unrelated lazy route.
  // Stop at entry files and separate optional dynamic loads from graph startup.
  function graphClosure(dynamic) {
    seen.clear();
    for (const [key, chunk] of Object.entries(manifest)) if (initialFiles.has(chunk.file)) seen.add(key);
    closure(graph, dynamic);
    return [...seen].map(k => manifest[k].file).filter(f => f.endsWith(".js") && !initialFiles.has(f));
  }
  const graphFiles = graphClosure(false);
  const reachable = graphClosure(true);
  const assets = inventory("dist");
  const bytes = (files, key = "bytes") => [...files].reduce((n, f) => n + assets.find(x => x.file === f)[key], 0);
  Object.assign(receipt, { initial: bytes(initialFiles), initialFiles: [...initialFiles], graph: size.graph,
    graphFiles, graphClosure: bytes(graphFiles), graphWithDynamicFiles: reachable, graphWithDynamic: bytes(reachable),
    assets, initialGzip: bytes(initialFiles, "gzipBytes"),
    graphGzip: bytes([manifest[graph].file], "gzipBytes"), graphClosureGzip: bytes(graphFiles, "gzipBytes") });
  if (receipt.initial > 190000 || !graphFiles.length) receipt.problems.push("initial closure over budget or graph not lazy");
  cpSync("dist", out + "/dist", {recursive:true});
}

function notices(receipt, out) {
  receipt.dependencies = [];
  for (const [path, pkg] of Object.entries(json("package-lock.json").packages)) {
    if (!path || pkg.dev) continue;
    const notices = readdirSync(path).filter(f => /^(license|licence|notice|copying)/i.test(f));
    receipt.dependencies.push({path, version: pkg.version, license: pkg.license, integrity: pkg.integrity, notices});
    if (!notices.length) receipt.problems.push("missing licence: " + path);
    for (const f of notices) cpSync(path + "/" + f, out + "/licenses/" + path.slice(13) + "/" + f);
  }
}

function renderer(candidate) {
  const dir = "src/graph/s6/";
  mkdirSync(dir, { recursive: true });
  cpSync("/spike/" + candidate + ".js", dir + "renderer.js");
  if (candidate !== "cytoscape") cpSync("/spike/sigma.js", dir + "sigma.js");
}

for (const candidate of ["diagnostic", "sigma3", "sigma4", "cytoscape"]) {
  const out = "/out/" + candidate;
  mkdirSync(out, { recursive: true });
  const receipt = { candidate, ok:false, typecheck:null, bundle:null, size:null, probe:null, problems:[] };
  steps.push(receipt);
  const base = candidate === "diagnostic" ? "sigma3" : candidate;
  process.chdir("/build/" + base);
  cpSync("/portal", ".", {recursive:true, filter: f => !["/portal/package.json", "/portal/package-lock.json"].includes(f)});
  receipt.lockSha256 = digest("package-lock.json");
  try {
    const pin = json("/spike/pins.json")[base];
    const pkg = json("package-lock.json").packages["node_modules/" + pin.name];
    assert.equal(pkg.version, pin.version);
    assert.equal(pkg.integrity, pin.integrity);
    assert.equal(json("package.json").dependencies[pin.name], pin.version);
    assert.equal(json("node_modules/" + pin.name + "/package.json").version, pin.version);
    notices(receipt, out);
    if (base !== "sigma3") {
      renderer(candidate);
      adaptPortal();
    }
    run(receipt, "typecheck", "node_modules/.bin/tsc", "--noEmit");
    run(receipt, "bundle", "node_modules/.bin/vite", "build", "--manifest");
    if (receipt.bundle === 0) {
      run(receipt, "size", "node", "scripts/check-size.mjs");
      measure(receipt, out);
    }
  } catch (e) { receipt.problems.push(e.stack); }

  if (candidate !== "diagnostic") try {
    renderer(candidate);
    cpSync("/spike/adapter.js", "src/graph/s6/adapter.js");
    writeFileSync("index.html", `<!doctype html><html lang="en"><head><meta charset="UTF-8">
      <title>S6</title><style>body{margin:0}</style></head><body><div id="root"></div>
      <script type="module">import {mount} from "./src/graph/s6/adapter.js";
      await mount(document.getElementById("root"));</script></body></html>`);
    run(receipt, "probe", "node_modules/.bin/vite", "build", "--outDir", "probe", "--base", "./");
    if (receipt.probe === 0) {
      receipt.probeAssets = inventory("probe");
      cpSync("probe", out + "/probe", { recursive:true });
    }
  } catch (e) { receipt.problems.push(e.stack); }
  receipt.ok = !receipt.problems.length;
  console.log(candidate, receipt.problems);
}
writeFileSync("/out/builds.json", JSON.stringify(steps, null, 2) + "\n");
