// Read one complete JSONL trial at a time. The runner may still be appending
// its last row. A partial snapshot must never stand in for qualification.
import { createReadStream, existsSync, openSync, closeSync, readFileSync, writeFileSync, writeSync } from "node:fs";
import { createInterface } from "node:readline";
import { createHash } from "node:crypto";
import { parseArgs } from "node:util";

const { values: { out } } = parseArgs({options:{out:{type:"string", default:"/results"}}});
const candidates = ["sigma3", "sigma4", "cytoscape"];
const cases = [["growth",500,"focused"],["stationary",500,"focused"],["stationary",2500,"focused"],
  ["stationary",5000,"focused"],["stationary",5000,"whole"]];
const modes = ["parity","native","timing","memory"];
const issues = [];
function json(name) {
  try { return JSON.parse(readFileSync(out + "/" + name, "utf8")); }
  catch (e) { issues.push(name + " " + e.message); return null; }
}
const builds = json("builds.json") ?? [];
const environment = json("environment.json");
const variant = environment?.variant ?? "overlay";
const inputMode = environment?.inputMode ?? "cdp";
if (!["overlay","native"].includes(variant) || !["dom","cdp"].includes(inputMode)) issues.push("invalid variant or input mode");
const limitsMs = {startup:1000, select:100, wheel:100, toggle:100, search:1000, update:2000};
const finite = Number.isFinite;
const digest = data => createHash("sha256").update(JSON.stringify(data)).digest("hex");
const delta = (a,b) => finite(a) && finite(b) ? a-b : null;
function stats(values = []) {
  const a = values.filter(finite).sort((x,y) => x-y);
  const percentile = p => a[Math.ceil(a.length*p/100)-1] ?? null;
  return {n:a.length, min:a[0] ?? null, p50:percentile(50), p95:percentile(95), p99:percentile(99), max:a.at(-1) ?? null};
}
function add(bucket, name, value) {
  if (!Object.hasOwn(bucket,name)) bucket[name] = [];
  if (finite(value)) bucket[name].push(value);
}
function summarize(bucket) {
  return Object.fromEntries(Object.entries(bucket).map(([k,a]) => [k,stats(a)]));
}
function key(r) {
  return [r.candidate,r.stage,r.size,r.view,r.labels,r.theme,r.rep].join("/");
}
const expected = {timing:new Set(), warmup:new Set(), memory:new Set(), parity:new Set(), native:new Set()};
for (const candidate of candidates) {
  expected.parity.add(key({candidate,stage:"diagnostic",theme:"dark"}));
  for (const [stage,size,view] of cases) for (const labels of ["on","off"]) {
    const run = {candidate,stage,size,view,labels,theme:"dark"};
    if (stage === "stationary") for (const theme of ["dark","light"]) expected.parity.add(key({...run,theme}));
    if (size === 5000 && view === "focused") expected.warmup.add(key({...run,rep:0}));
    for (let rep=1; rep<=5; rep++) for (const mode of ["timing","memory"]) expected[mode].add(key({...run,rep}));
  }
}
for (const size of [500,2500,5000]) {
  expected.native.add(key({candidate:"diagnostic",stage:"diagnostic",theme:"dark",size}));
}
const coverage = Object.fromEntries(Object.entries(expected).map(([name,set]) =>
  [name,{expected:set.size, recorded:0, measured:0, failed:0, inputIncomplete:0, latencyFailed:0, unsupported:0, duplicates:0}]));
const runs = [], parity = [], groups = new Map(), pairGroups = new Map();
const metrics = ["admissionMs","glyphMs","labelMs","nodes","edges","admittedNodes","drawnNodes","admitted",
  "omitted","grouped","storedLabels","lines","labels","projectionMax"];
const nativeMetrics = ["nodeNames","clipped","culled","truncated","small","full","unavailableLines"];
const memoryFields = ["current","usedSize","backingStorageSize"];
const stability = ["mean","max","moved","missing","retained","screenMax"];
const stableFlags = ["cameraStable","selectionStable","focusStable"];
const casesKey = r => [r.mode,r.candidate,r.stage,r.size,r.view,r.labels].join("/");

function checkReceipts(r, record, gestures) {
  const samples = r.samples ?? [];
  if (samples.some((s,i) => s.epoch !== i+1 || !finite(s.ms) || !finite(s.at)))
    record.missing.push("render epoch or receipt");
  if (record.failures.some(f => /missing input receipt|missing epoch or timing/.test(f)))
    record.missing.push("runner reported missing receipt or epoch");
  if (!gestures) return;
  if (r.gestures?.length !== gestures || r.gestures.some(g => g.events?.length !== 8 ||
      g.events.some(e => !finite(e.receipt) || (["mouseMoved","mouseWheel"].includes(e.type) && !e.epoch))))
    record.missing.push("gesture receipt or render epoch");
  for (const [kind,n] of Object.entries({pan:gestures*5,wheel:gestures,reset:gestures})) {
    const count = samples.filter(s => s.kind === kind).length;
    if (count < n) record.missing.push(kind + " " + count + "/" + n);
  }
}

function recordTimed(r, record) {
  const samples = r.samples ?? [], phases = r.phases ?? [];
  const growth = r.stage === "growth";
  const updates = samples.filter(s => s.kind === "update");
  const required = {startup:1, search:1, select:1, toggle:2, inspect:1, update:growth?18:0};
  const missing = record.missing;
  for (const [kind,n] of Object.entries(required)) {
    const count = samples.filter(s => s.kind === kind).length;
    if (count < n || (kind === "update" && count !== n)) missing.push(kind + " " + count + "/" + n);
  }
  checkReceipts(r,record,growth ? 18 : 10);
  if (growth && (r.releases?.length !== 18 || r.releases.some((v,i) => v.index !== i+1))) missing.push("release sequence");
  if (updates.some((s,i) => s.index !== i+1 || s.nodes !== 500+250*(i+1) || s.edges !== 67*s.nodes/50-1))
    missing.push("fixture sequence");
  for (const phase of growth ? ["growth"] : ["idleBefore","motion","idleAfter"]) {
    if (!phases.find(p => p.phase === phase)?.intervals?.length) missing.push(phase);
  }
  if (r.mode === "memory") {
    const {cgroup,heaps,...memory} = r.memory ?? {};
    record.memory = memory;
    for (const k of memoryFields) if (!["blank","final","peak","baseline","retained"].every(field => finite(memory[k]?.[field])))
      missing.push(k);
    if (!cgroup?.length || !heaps?.length || !finite(memory.containerLifetimePeak)) missing.push("memory counters");
    if (memory.unavailable?.length) missing.push("unavailable memory target");
  }
  if (r.partial) missing.push("interrupted trial");
  if (r.warmup || r.rep === 0) return;
  const id = casesKey(r);
  const {mode,candidate,stage,size,view,labels,rep} = r;
  if (!groups.has(id)) groups.set(id,{mode,candidate,stage,size,view,labels,repetitions:[],latency:{},phases:{},
    stability:{updates:0,cameraChanges:0,selectionChanges:0,focusChanges:0,values:{}}, memory:{},releaseLateMs:[]});
  const g = groups.get(id);
  g.repetitions.push(rep);
  for (const v of r.releases ?? []) g.releaseLateMs.push(v.actual-v.due);
  const latency = {};
  for (const s of samples) {
    add(latency,s.kind,s.ms);
    add(g.latency,s.kind,s.ms);
    if (s.ms > limitsMs[s.kind]) record.exceeded[s.kind] = (record.exceeded[s.kind] ?? 0)+1;
  }
  record.latency = summarize(latency);
  record.updates = updates.map(s => {
    g.stability.updates++;
    for (const k of stability) add(g.stability.values,k,s[k]);
    for (const k of stableFlags) if (s[k] !== true) g.stability[k.replace("Stable","Changes")]++;
    if (s.mean !== 0 || s.max !== 0 || s.missing !== 0 || s.moved !== 0 || !finite(s.screenMax) ||
      s.screenMax > .01 || stableFlags.some(k => s[k] !== true)) record.unstable = true;
    return Object.fromEntries(["index","nodes","edges","ms",...stability,...stableFlags].map(k => [k,s[k]]));
  });
  if (record.memory) for (const k of memoryFields) {
    for (const field of ["blank","peak","final","baseline","retained","peakDelta","finalDelta","retainedDelta"])
      add(g.memory,k+"."+field,record.memory[k]?.[field]);
  }
  record.phases = {};
  for (const [i,p] of phases.entries()) {
    const bucket = g.phases[p.phase] ??= {};
    for (const v of p.intervals ?? []) add(bucket,"frameMs",v);
    add(bucket,"crossedByMs",p.crossedByMs);
    const work = samples.filter(s => s.at >= r.window?.start+p.from &&
      s.at < (i === phases.length-1 ? r.window?.end : r.window?.start+p.to));
    const values = {};
    for (const s of work) {
      for (const metric of metrics) {
        add(bucket,metric,s[metric]);
        add(values,metric,s[metric]);
      }
      if (variant === "native") for (const metric of nativeMetrics) {
        add(bucket,metric,s.native?.[metric]);
        add(values,metric,s.native?.[metric]);
      }
      if (s.kind === "update") { add(bucket,"updateMs",s.ms); add(values,"updateMs",s.ms); }
      if (s.labels !== (labels === "on" ? s.lines : 0)) record.countMismatch = true;
      if (variant === "overlay" && (s.lines !== s.admitted ||
          s.admitted+s.omitted+s.grouped !== s.edges)) record.countMismatch = true;
    }
    record.phases[p.phase] = {...summarize(values),frameMs:stats(p.intervals),crossedByMs:p.crossedByMs,
      renders:work.length, countSignature:digest(work.map(s => [s.kind,s.nodes,s.admitted,s.lines]))};
  }
  const pairKey = [mode,candidate,stage,size,view,rep].join("/");
  if (!pairGroups.has(pairKey)) pairGroups.set(pairKey,{mode,candidate,stage,size,view,rep});
  pairGroups.get(pairKey)[labels] = record;
}

const proofMasks = new Map();
function recordParity(r, record) {
  const checks = (r.checks ?? []).map(({frames,...check}) => check);
  const row = {key:record.key,mode:r.mode,candidate:r.candidate,size:r.size,view:r.view,theme:r.theme,labels:r.labels,
    checks,shots:r.shots,trace:r.trace,events:r.events,native:r.native,nativeIdEquality:r.nativeIdEquality,
    nativePixels:r.nativePixels,graphBeforeOpen:r.graphBeforeOpen};
  parity.push(row);
  if (r.stage === "diagnostic") {
    if (!Array.isArray(r.graphBeforeOpen)) record.missing.push("lazy-load diagnostic");
    if (r.candidate === "diagnostic" && r.native?.length !== 3) record.missing.push("native toggle");
    return;
  }
  const proof = r.samples ?? [];
  if (!proof.length || !checks.length || !r.shots?.length) record.missing.push("parity observations");
  const traced = r.size === 5000 && r.theme === "dark" && r.view === "focused";
  checkReceipts(r,record,traced ? 3 : 0);
  if (traced && !r.trace) record.missing.push("trace");
  if (r.size === 500) for (const name of ["normal","cards","compact","low","expanded","hover"]) {
    if (!checks.some(check => check.mode === name)) record.missing.push(name);
  }
  row.epochs = proof.length;
  row.mismatches = proof.filter(s => !s.lineIds || !s.captionIds ||
    (s.labelsOn ? JSON.stringify(s.lineIds) !== JSON.stringify(s.captionIds) : s.captionIds.length !== 0)).length;
  if (variant === "native") {
    row.initialNative = proof[0]?.native;
    if (!r.nativePixels) record.missing.push("native toggle pixels");
  }
  row.initial = Object.fromEntries(metrics.map(k => [k,proof[0]?.[k]]));
  if (row.mismatches || checks.some(c => !c.pass)) record.countMismatch = true;
  const id = [r.candidate,r.size,r.view,r.theme].join("/");
  if (!proofMasks.has(id)) proofMasks.set(id,{id});
  if (proof.length) proofMasks.get(id)[r.labels] = digest(proof.map(s => [s.kind,s.nodes,s.view,s.lineIds]));
}

const samplesFile = openSync(out + "/samples.jsonl","w");
const seen = new Set();
try {
  for (const mode of modes) {
    const file = out + "/" + mode + ".jsonl";
    if (!existsSync(file)) continue;
    let lineNumber = 0;
    for await (const line of createInterface({input:createReadStream(file),crlfDelay:Infinity})) {
      lineNumber++;
      if (!line.trim()) continue;
      let r;
      try { r = JSON.parse(line); }
      catch { issues.push(mode+" line "+lineNumber+" incomplete or malformed"); continue; }
      if (!r || r.mode !== mode || !r.key) { issues.push(mode+" line "+lineNumber+" invalid"); continue; }
      if ((r.variant ?? "overlay") !== variant || (r.inputMode ?? "cdp") !== inputMode ||
          r.samples?.some(sample => sample.variant && sample.variant !== variant)) {
        issues.push(mode+" line "+lineNumber+" incompatible variant or input mode");
        continue;
      }
      const data = Buffer.from(line+"\n");
      for (let pos=0; pos<data.length;) pos += writeSync(samplesFile,data,pos,data.length-pos);
      const lane = r.candidate === "diagnostic" && r.size ? "native" :
        mode === "timing" && r.rep === 0 ? "warmup" : mode;
      const k = key(r), unique = lane + "/" + k;
      if (seen.has(unique)) { coverage[lane].duplicates++; continue; }
      seen.add(unique);
      if (mode === "memory" && r.rep === 0) {
        runs.push({mode,key:r.key,warmup:true,failures:r.failures});
        continue;
      }
      if (!expected[lane].delete(k)) {
        issues.push("outside protocol " + unique);
        continue;
      }
      const count = coverage[lane];
      count.recorded++;
      const record = {variant,inputMode,mode,key:r.key,candidate:r.candidate,rep:r.rep,labels:r.labels,stage:r.stage,size:r.size,view:r.view,
        started:r.started,duration:r.duration,graphics:r.graphics,unsupported:r.unsupported,errors:r.errors,
        failures:r.failures ?? [], missing:[],exceeded:{}};
      runs.push(record);
      try {
        if (mode === "timing" || mode === "memory") recordTimed(r,record);
        else recordParity(r,record);
      } catch (e) { record.missing.push("invalid trial data " + e.message); }
      if (r.unsupported) count.unsupported++;
      record.inputIncomplete = record.missing.some(m => /gesture|receipt|epoch|^(pan|wheel|reset) /.test(m)) ||
        record.failures.some(m => /unexpected input receipt/.test(m));
      if (record.inputIncomplete) count.inputIncomplete++;
      if (Object.keys(record.exceeded).length) count.latencyFailed++;
      if (!record.missing.length && !r.unsupported) count.measured++;
      record.failed = !!(r.unsupported || record.failures.length || record.errors?.length || record.missing.length ||
        record.countMismatch || record.unstable || Object.keys(record.exceeded).length);
      if (record.failed) count.failed++;
    }
  }
} finally { closeSync(samplesFile); }
for (const [lane,set] of Object.entries(expected)) coverage[lane].missing = [...set];

const paired = [];
for (const {on,off,...info} of pairGroups.values()) {
  const phases = {};
  const pair = { ...info, on:on?.key, off:off?.key, phases, complete:!!(on && off && !on.missing.length && !off.missing.length) };
  const names = info.stage === "growth" ? ["growth"] : ["idleBefore","motion","idleAfter"];
  for (const name of names) {
    const a = on?.phases?.[name], b = off?.phases?.[name];
    phases[name] = {
      frameP95Ms:delta(a?.frameMs.p95,b?.frameMs.p95), updateWorstMs:delta(a?.updateMs?.max,b?.updateMs?.max),
      admissionP95Ms:delta(a?.admissionMs?.p95,b?.admissionMs?.p95),
      glyphP95Ms:delta(a?.glyphMs?.p95,b?.glyphMs?.p95), labelP95Ms:delta(a?.labelMs?.p95,b?.labelMs?.p95),
      sameOrderedCounts:a?.renders && b?.renders ? a.countSignature === b.countSignature : null,
    };
  }
  if (info.mode === "memory") pair.peakBytes = Object.fromEntries(memoryFields.map(k =>
    [k,delta(on?.memory?.[k]?.peak,off?.memory?.[k]?.peak)]));
  paired.push(pair);
}
const maskComparison = [...proofMasks.values()].map(({id,on,off}) => ({id,identical: on && off ? on === off : null}));
const distributions = [...groups.values()].map(g => ({...g,latency:summarize(g.latency),memory:summarize(g.memory),
  phases:Object.fromEntries(Object.entries(g.phases).map(([k,p]) => [k,summarize(p)])),
  stability:{...g.stability,values:summarize(g.stability.values)},releaseLateMs:stats(g.releaseLateMs)}));
const requiredBuilds = [...candidates,"diagnostic"];
const failedBuilds = requiredBuilds.filter(candidate => !builds.some(b => b.candidate === candidate && b.ok &&
  b.initial <= 190000 && b.graph > 0 && b.graph <= 260000 && b.graphFiles?.length));
const incomplete = issues.length > 0 || Object.values(coverage).some(c => c.measured !== c.expected);
const failed = incomplete || failedBuilds.length > 0 || Object.values(coverage).some(c => c.failed || c.duplicates)
  || maskComparison.some(m => m.identical !== true) || paired.some(p => Object.values(p.phases).some(v => v.sameOrderedCounts === false));
const summary = {
  variant, inputMode, failed, incomplete, ownerReview:"open", issues, coverage, environment, builds, failedBuilds,
  rules:{
    limitsMs, initialBytes:190000, graphChunkBytes:260000, byteBasis:"uncompressed, graph closure reported separately",
    repetitions:5, warmupsPerCandidateVariantLabel:1, direction:"labels on minus labels off",
    aggregation:"Nearest rank over pooled raw observations by mode, candidate, stage, size, view and labels. Warmups excluded. Observed late and failed samples retained. Null means unavailable.",
    frameMs:"Consecutive animation callbacks grouped by interval start. Trace event counts are separate from presented or missed frame counts.",
    labelMs:variant === "native" ? "No separately instrumented native label work. Null means unavailable." : "Placement plus glyph drawing per render epoch. No imputed work for idle periods without renders.",
    mask:"Timing pairs compare ordered kind, node, admission and line counts only. Parity pairs compare ordered kind, nodes, camera view and line IDs. Diverging inputs can change sequences.",
    stability:"Zero prior movement or loss. Check fixed-camera CSS projection within 0.01 px and retain focus, camera and selection.",
    memory:"Bytes. Peak is the per-trial sampled maximum. Retained delta uses the post-GC shell baseline. Container lifetime peak spans trials. Phase-aligned peak differences unavailable.",
    limitsOpen:["frame time","memory","label cost"],
    unqualified:["hardware GPU","presented-frame caption equality","manual keyboard and screen reader","contrast and visual review","M4 API, ledger and independent analyst"],
  },
  distributions, paired, maskComparison, parity, runs,
};
writeFileSync(out+"/summary.json",JSON.stringify(summary,null,2)+"\n");

const lines = [];
const fmt = (n,digits=1) => finite(n) ? n.toFixed(digits) : "—";
const columns = (a,keys,d=1) => keys.map(k => fmt(a?.[k],d)).join(" / ");
const names = {sigma3:"Sigma 3",sigma4:"Sigma 4",cytoscape:"Cytoscape"};
const display = (candidate,labels) => names[candidate]+" "+labels;
const table = (head,rows) => {
  const md = cells => "| " + cells.map(s => s ?? "—").join(" | ") + " |";
  lines.push(md(head),md(head.map(() => "---")),...rows.map(md),"");
};
const each = fn => candidates.flatMap(c => ["on","off"].map(l => fn(c,l)));
const cell = (mode,candidate,labels,stage="stationary",view="focused",size=5000) =>
  groups.get([mode,candidate,stage,size,view,labels].join("/"));
const swift = "Renderer · "+variant;
lines.push("## S6 measurements · "+variant+" · "+inputMode, "",
  "Software graphics only. " + (incomplete ? "Incomplete run." : "All required observations recorded.") +
  " Counts show measured trials against the protocol. Failed observations remain in the distributions. A dash means unavailable.", "");
table(["Lane","Measured / required","Recorded","Failed","Incomplete inputs","Latency failures","Unsupported"], Object.entries(coverage)
  .map(([name,c]) => [name==="native"?"Untouched product toggle":name,c.measured+" / "+c.expected,c.recorded,c.failed,c.inputIncomplete,c.latencyFailed,c.unsupported]));
lines.push("Incomplete inputs and latency failures can overlap. Measured counts require complete records even when a latency limit failed.","");
table(["Portal","Entry bytes","Graph chunk bytes","Graph closure bytes","Size gate"], candidates.map(candidate => {
  const b = builds.find(v => v.candidate === candidate);
  return [names[candidate],b?.initial,b?.graph,b?.graphClosure,b?.size === 0 ? "Pass" : b?.size === 1 ? "Fail" : "—"];
}));
for (const view of ["focused","whole"]) {
  lines.push("### "+(view==="focused"?"Focused":"Whole")+" view at 5,000 nodes", "",
    "Pooled callback intervals and input timings in milliseconds. Warm case startup uses the synthetic probe. Warm-ups excluded.", "");
  table([swift,"Runs","Warm p50 / max","Motion p50 / p95 / p99 / max","Worst select / wheel / toggle / search"],
    each((c,l) => {
      const g = cell("timing",c,l,"stationary",view);
      return [display(c,l),g?.repetitions.length ?? 0,columns(stats(g?.latency.startup),["p50","max"]),
        columns(stats(g?.phases.motion?.frameMs),["p50","p95","p99","max"]),
        ["select","wheel","toggle","search"].map(k => fmt(stats(g?.latency[k]).max)).join(" / ")];
    }));
  table([swift,"Motion p50 lines / labels / omitted","Admission / glyph / total p95 ms","Peak heap / backing / container MiB"],
    each((c,l) => {
      const g = cell("timing",c,l,"stationary",view)?.phases.motion;
      const m = cell("memory",c,l,"stationary",view)?.memory;
      return [display(c,l),["lines","labels","omitted"].map(k => fmt(stats(g?.[k]).p50,0)).join(" / "),
        ["admissionMs","glyphMs","labelMs"].map(k => fmt(stats(g?.[k]).p95,2)).join(" / "),
        ["usedSize","backingStorageSize","current"].map(k => {
          const peak = stats(m?.[k+".peak"]).max;
          return finite(peak) ? fmt(peak/1048576) : "—";
        }).join(" / ")];
    }));
  if (variant === "native") {
    lines.push("Native counts use renderer observations and estimated glyph bounds. Overlap and readability remain unverified. Native label time is unavailable separately.","");
    table([swift,"Motion p50 named nodes / unavailable lines","Full / clipped / culled / truncated / small captions p50"],
      each((c,l) => {
        const g = cell("timing",c,l,"stationary",view)?.phases.motion;
        const medians = keys => keys.map(k => fmt(stats(g?.[k]).p50,0)).join(" / ");
        return [display(c,l),medians(["nodeNames","unavailableLines"]),medians(["full","clipped","culled","truncated","small"])];
      }));
  }
}
lines.push("### Growth from 500 to 5,000 nodes", "");
table([swift,"Updates / 90","Worst append ms","Max mean / max shift","Moved / missing max","Max drift px","Camera / selection / focus changes"],
  each((c,l) => {
    const g = cell("timing",c,l,"growth","focused",500);
    const s = g?.stability;
    const max = k => stats(s?.values[k]).max;
    return [display(c,l),(s?.updates ?? 0)+" / 90",fmt(stats(g?.latency.update).max),
      fmt(max("mean"),3)+" / "+fmt(max("max"),3),fmt(max("moved"),0)+" / "+fmt(max("missing"),0),
      fmt(max("screenMax"),3),s?.updates ? [s.cameraChanges,s.selectionChanges,s.focusChanges].join(" / ") : "—"];
  }));
lines.push("### Automated parity", "");
table([swift,"Checked / 16","Passed","Epoch ID mismatches","Keyboard / inspector / table / outline failures"],
  candidates.map(c => {
    const rows = parity.filter(p => p.candidate === c && p.checks.length);
    return [names[c],rows.length+" / 16",rows.filter(p => p.checks.every(x => x.pass)).length,
      rows.length ? rows.reduce((n,p) => n+p.mismatches,0) : null,
      rows.length ? ["keyboard","inspector","table","outline"].map(k => rows.filter(p => p.checks.some(x => !x[k])).length).join(" / ") : null];
  }));
lines.push("These checks cover recorded probe epochs. Manual accessibility, contrast and composited-frame review remain open.",
  "See `summary.json` for smaller sizes, whole-frame and idle phases, per-repetition label differences, memory deltas and native toggle observations.","");
writeFileSync(out+"/tables.md",lines.join("\n"));
console.log(JSON.stringify({variant,inputMode,failed,incomplete,failedBuilds,issues,
  coverage:Object.fromEntries(Object.entries(coverage).map(([k,{missing,...v}]) => [k,v]))}));
