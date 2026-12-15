// Probe entry only. No transport or benchmark globals in the production builds.
import { createElement } from "react";
import { createRoot } from "react-dom/client";
import { flushSync } from "react-dom";
import { RelationshipToggle, useRelationshipLabels } from "../RelationshipTools";
import { panBy, worldToScreen, zoomAt } from "../camera";
import { createRenderer } from "./renderer.js";

const now = () => performance.now();
const sentinel = "n-55";
const focused = { cx: 1250, cy: 650, s: .42 };
// Process 55, File 70 and Peer 90 across the top, with four rows below.
const detail = { cx: 2320, cy: 144, s: 2.6 };
const whole = { cx: 7200, cy: 7800, s: Math.min(1248 / 14400, 768 / 15600) };
const patterns = { observed: [], inferred: [8, 5], possible: [2, 4] };
const distance = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
const frame = () => new Promise(requestAnimationFrame);

function el(parent, tag, text, css = "") {
  const child = document.createElement(tag);
  child.style.cssText = css;
  if (text != null) child.textContent = text;
  parent.append(child);
  return child;
}

// Screen-space index. The mask deliberately has no dependency on toggle state.
function occupancy({ w, h }) {
  const cells = new Map();
  return (x, y, rx, ry, obstacle = false) => {
    if (!obstacle && (x < rx || y < ry || x + rx > w || y + ry > h)) return false;
    const bins = [];
    for (let i = Math.floor((x-rx)/64); i <= Math.floor((x+rx)/64); i++) {
      for (let j = Math.floor((y-ry)/64); j <= Math.floor((y+ry)/64); j++) {
        const key = i + j * 65536;
        if (!cells.has(key)) cells.set(key, []);
        const bin = cells.get(key);
        if (!obstacle && bin.some(b => Math.abs(x-b.x) < rx+b.rx && Math.abs(y-b.y) < ry+b.ry)) return false;
        bins.push(bin);
      }
    }
    const box = { x, y, rx, ry };
    for (const bin of bins) bin.push(box);
    return true;
  };
}

function reserveNames(ctx, visible, points, radius, reserve, theme) {
  const names = [];
  ctx.save();
  ctx.font = "14px Arial";
  for (const n of visible) {
    const p = points.get(n.id);
    const x = Math.round(p.x), y = Math.round(p.y + radius + 20);
    const half = Math.ceil(ctx.measureText(n.label).width / 2) + 5;
    if (reserve(x, y, half, 11)) names.push({ label: n.label, x, y, half });
  }
  ctx.restore();
  return () => {
    ctx.save();
    ctx.font = "14px Arial";
    for (const { label, x, y, half } of names) {
      ctx.fillStyle = theme.bg;
      ctx.fillRect(x-half, y-11, half*2, 22);
      ctx.fillStyle = theme.text;
      ctx.fillText(label, x, y);
    }
    ctx.restore();
  };
}

function paint(ctx, state) {
  const { size, view, nodes, edges, renderer, theme, mode, selected, active, labelsOn } = state;
  const { w, h } = size;
  const points = new Map(), visible = [];
  const radius = 12 * view.s;
  const card = mode === "cards" || mode === "compact";
  const rx = card ? (mode === "cards" ? 73 : 41) : radius;
  const ry = card ? (mode === "cards" ? 22 : 12) : radius;
  let projectionMax = 0;
  ctx.clearRect(0, 0, w, h);
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  ctx.font = "12px Arial";
  for (const n of nodes.values()) {
    const p = worldToScreen(view, size, n);
    const native = renderer.project(n);
    projectionMax = Math.max(projectionMax, distance(native, p));
    points.set(n.id, p);
    if (p.x + rx >= 0 && p.x - rx <= w && p.y + ry >= 0 && p.y - ry <= h) visible.push(n);
  }
  const start = now();
  const reserve = occupancy(size);
  for (const n of visible) {
    const { x, y } = points.get(n.id);
    const margin = n.id === selected ? 5 : 0;
    reserve(x, y, rx + margin, ry + margin, true);
  }
  // Keep captions out from behind the fixture controls.
  for (const rect of state.obstacles) reserve(rect.x + rect.width/2, rect.y + rect.height/2, rect.width/2, rect.height/2, true);
  const drawNames = view === detail && reserveNames(ctx, visible, points, radius, reserve, theme);
  const accepted = [], widths = new Map();
  for (const e of edges) {
    let a = points.get(e.source), b = points.get(e.target);
    // The two concurrent, horizontal parity relationships leave opposite
    // sides of their nodes so their strokes and hit targets stay distinct.
    if (state.lanes.has(e.id)) {
      const dy = state.lanes.get(e.id) * radius;
      a = { x: a.x, y: a.y + dy };
      b = { x: b.x, y: b.y + dy };
    }
    if (Math.max(a.x,b.x) < 0 || Math.min(a.x,b.x) > w || Math.max(a.y,b.y) < 0 || Math.min(a.y,b.y) > h) continue;
    if (!widths.has(e.label)) widths.set(e.label, ctx.measureText(e.label).width + 6);
    const width = widths.get(e.label);
    for (const t of [.5, 1/3, 2/3]) {
      const x = a.x + t * (b.x-a.x), y = a.y + t * (b.y-a.y);
      if (reserve(x, y, width/2, 9)) {
        accepted.push({ e, a, b, x, y, width });
        break;
      }
    }
  }
  const admissionMs = now() - start;
  const lineIds = [], captionIds = [];
  for (const { e, a, b } of accepted) {
    ctx.strokeStyle = e.path || e.id === active ? theme.accent : theme.edge;
    ctx.lineWidth = e.id === active ? 4 : e.path ? 2.5 : 1.5;
    ctx.setLineDash(patterns[e.certainty]);
    ctx.beginPath();
    ctx.moveTo(a.x, a.y);
    ctx.lineTo(b.x, b.y);
    ctx.stroke();
    lineIds.push(e.id);
    ctx.setLineDash([]);
    const angle = Math.atan2(b.y-a.y, b.x-a.x);
    const inset = Math.min(rx/Math.abs(Math.cos(angle)), ry/Math.abs(Math.sin(angle)));
    ctx.save();
    ctx.translate(b.x, b.y);
    ctx.rotate(angle);
    ctx.beginPath();
    ctx.moveTo(-inset-7, -4);
    ctx.lineTo(-inset, 0);
    ctx.lineTo(-inset-7, 4);
    ctx.stroke();
    ctx.restore();
  }
  for (const n of visible) {
    const { x, y } = points.get(n.id);
    ctx.strokeStyle = n.id === selected ? theme.accent : theme.node;
    ctx.lineWidth = 2;
    if (card) {
      ctx.fillStyle = theme.bg;
      ctx.fillRect(x-rx, y-ry, rx*2, ry*2);
      ctx.strokeRect(x-rx, y-ry, rx*2, ry*2);
      ctx.fillStyle = theme.text;
      ctx.fillText(n.label, x, y, 2*rx-4);
    } else if (n.id === selected) {
      ctx.beginPath();
      ctx.arc(x, y, radius+4, 0, 2*Math.PI);
      ctx.stroke();
    }
  }
  if (drawNames) drawNames();
  const glyphStart = now();
  if (labelsOn) for (const { e, x, y, width } of accepted) {
    ctx.fillStyle = theme.bg;
    ctx.fillRect(x-width/2, y-9, width, 18);
    ctx.fillStyle = e.path || e.id === active ? theme.accent : theme.text;
    ctx.fillText(e.label, x, y);
    if (e.label.trim()) captionIds.push(e.id);
  }
  const glyphMs = now() - glyphStart;
  state.hits = accepted;
  return {
    nodes: nodes.size, edges: edges.length, drawnNodes: visible.length, admittedNodes: visible.length,
    admitted: accepted.length, omitted: edges.length - accepted.length, grouped: 0,
    storedLabels: edges.length, lines: lineIds.length, labels: captionIds.length,
    admissionMs, glyphMs, labelMs: admissionMs + glyphMs, projectionMax,
    ...(state.parity ? { lineIds, captionIds } : {}),
  };
}

function crossesViewport(a, b, {w,h}) {
  // Clip the segment parametrically, including lines with both ends outside.
  let start = 0, end = 1;
  for (const [p,q,max] of [[a.x,b.x,w], [a.y,b.y,h]]) {
    if (p === q) {
      if (p < 0 || p > max) return false;
      continue;
    }
    const u = -p/(q-p), v = (max-p)/(q-p);
    start = Math.max(start, Math.min(u,v));
    end = Math.min(end, Math.max(u,v));
  }
  return start <= end;
}

function auditCaption(label, draw, {w,h}) {
  if (!draw?.text?.trim()) return "culled";
  if (draw.text !== label) return "truncated";
  const {x,y,width,height,angle = 0} = draw;
  const c = Math.abs(Math.cos(angle)), s = Math.abs(Math.sin(angle));
  const rx = (width*c + height*s)/2, ry = (width*s + height*c)/2;
  if (!(x >= rx && x+rx <= w && y >= ry && y+ry <= h)) return "clipped";
  return height < 11.99 ? "small" : "full";
}

function nativeMetrics(state) {
  const { nodes, edges, view, size, renderer, parity, labelsOn } = state;
  const evidence = renderer.evidence();
  const native = { source:evidence.source, nodeNames:0, clipped:0, culled:0, truncated:0, small:0,
    full:0, unavailableLines:0, tooShort:0, readabilityVerified:false };
  const points = new Map(), lineIds = [], captionIds = [];
  const r = 12*view.s;
  let drawnNodes = 0, projectionMax = 0;
  for (const n of nodes.values()) {
    const p = renderer.project(n);
    points.set(n.id,p);
    projectionMax = Math.max(projectionMax, distance(p,worldToScreen(view,size,n)));
    if (p.x+r < 0 || p.x-r > size.w || p.y+r < 0 || p.y-r > size.h) continue;
    drawnNodes++;
    if (evidence.names.has(n.id)) native.nodeNames++;
  }
  state.hits = [];
  for (const e of edges) {
    const a = points.get(e.source), b = points.get(e.target);
    if (!crossesViewport(a,b,size)) continue;
    const x = (a.x+b.x)/2, y = (a.y+b.y)/2;
    const line = evidence.edge(e.id,x,y);
    if (!line) { native.unavailableLines++; continue; }
    lineIds.push(e.id);
    const draw = line.draw;
    // Sigma 4 reports IDs before shader clipping. Estimate its footprint
    // using the configured 12px font. This does not establish readability.
    if (!state.widths.has(e.label)) state.widths.set(e.label,state.measure.measureText(e.label).width);
    const width = draw?.width ?? state.widths.get(e.label);
    if (x >= 0 && y >= 0 && x <= size.w && y <= size.h) state.hits.push({e,x,y,width});
    if (!labelsOn && !draw) continue;
    if (width > distance(a,b)-2*r) native.tooShort++;
    const kind = auditCaption(e.label, draw && {...draw,width,angle:Math.atan2(b.y-a.y,b.x-a.x)},size);
    native[kind]++;
    if (kind === "full" || (!labelsOn && draw?.text?.trim())) captionIds.push(e.id);
  }
  return {
    native, nodes:nodes.size, edges:edges.length, drawnNodes, admittedNodes:drawnNodes,
    admitted:lineIds.length, omitted:edges.length-lineIds.length, grouped:0,
    storedLabels:edges.length, lines:lineIds.length, labels:captionIds.length,
    admissionMs:null, glyphMs:null, labelMs:null, projectionMax,
    ...(parity ? {lineIds,captionIds} : {}),
  };
}

function snapshot(state) {
  const { renderer, nodes } = state;
  const positions = new Map();
  for (const n of nodes.values()) positions.set(n.id, {
    world: renderer.position(n.id), screen: renderer.project(n),
  });
  return { positions, camera: JSON.stringify(renderer.camera()), selected: state.selected, focus: document.activeElement };
}

function compare(before, state) {
  const after = snapshot(state);
  let sum = 0, max = 0, moved = 0, missing = 0, screenMax = 0;
  for (const [id, a] of before.positions) {
    const b = after.positions.get(id);
    if (!b) { missing++; continue; }
    const d = distance(a.world, b.world);
    if (d) moved++;
    sum += d;
    max = Math.max(max, d);
    screenMax = Math.max(screenMax, distance(a.screen, b.screen));
  }
  const retained = before.positions.size - missing;
  return {
    mean: retained ? sum / retained : null, max, moved, missing, retained, screenMax,
    cameraStable: before.camera === after.camera,
    selectionStable: before.selected === sentinel && after.selected === sentinel,
    focusStable: before.focus === state.stage && after.focus === state.stage,
  };
}

export async function mount(root) {
  const api = window.s6 = { ready: false, samples: [] };
  try {
    const params = new URLSearchParams(location.search);
    const response = await fetch("/fixture.jsonl");
    if (!response.ok) throw Error("Fixture " + response.status);
    const rows = (await response.text()).trim().split("\n").map(line => JSON.parse(line));
    const size = { w: innerWidth, h: innerHeight };
    const saved = params.get("view") === "detail" ? detail : params.get("view") === "whole" ? whole : focused;
    const theme = params.get("theme") === "light"
      ? { bg:"#ffffff", text:"#131b29", node:"#115ca6", accent:"#8c3700", edge:"#526881" }
      : { bg:"#101720", text:"#e8f1ff", node:"#7ac4ff", accent:"#ffbf65", edge:"#8fa8bf" };
    root.style.cssText = "font:14px Arial;color:" + theme.text + ";background:" + theme.bg;
    const stage = el(root, "div", null, "position:relative;width:100vw;height:100vh;overflow:hidden;outline-offset:-2px");
    stage.id = "stage";
    stage.tabIndex = 0;
    stage.setAttribute("role", "application");
    stage.setAttribute("aria-label", "Case graph. Brackets move between relationships. Enter inspects. L toggles labels.");
    const host = el(stage, "div", null, "position:absolute;inset:0;pointer-events:none");
    const variant = params.get("variant") ?? "overlay";
    if (!["native","overlay"].includes(variant)) throw Error("Unknown variant");
    const native = variant === "native";
    const renderer = createRenderer(host, size, theme.node, native ? theme : undefined);
    let ctx;
    if (!native) {
      const overlay = el(stage, "canvas", null, "position:absolute;inset:0;pointer-events:none");
      overlay.width = size.w;
      overlay.height = size.h;
      ctx = overlay.getContext("2d");
    }
    const focusedItem = el(stage, "span", null, "position:absolute;clip-path:inset(50%);width:1px;height:1px");
    focusedItem.setAttribute("role", "button");
    const tools = el(root, "div", null, "position:absolute;bottom:0;right:0;padding:6px;background:" + theme.bg);
    const status = el(tools, "span", null, "margin-right:10px");
    status.setAttribute("role", "status");
    const expand = el(tools, "button", "Expand path");
    const toggleHost = el(tools, "span");
    const react = createRoot(toggleHost);
    const details = el(root, "section", null, "padding:12px");
    const inspector = el(details, "aside");
    inspector.setAttribute("aria-label", "Relationship inspector");
    const table = el(details, "table");
    table.setAttribute("aria-label", "Relationships");
    const outline = el(details, "ol");
    outline.setAttribute("aria-label", "Relationship outline");
    const state = {
      stage, renderer, size, theme, nodes: new Map(), edges: [], lanes: new Map(), mode: "normal",
      parity: params.get("parity") === "1", view: saved, selected: sentinel, active: null,
    };
    let epoch = 0, queue = Promise.resolve(), keyboard = false, lastClick, expanded = false;
    api.drain = () => queue;
    if (native) {
      state.widths = new Map();
      state.measure = new OffscreenCanvas(1,1).getContext("2d");
      state.measure.font = "12px Arial";
    }
    function add({ nodes, edges }) {
      renderer.add(nodes, edges, state.labelsOn);
      for (const n of nodes) state.nodes.set(n.id, n);
      for (const e of edges) {
        if (!e.label.trim() || !patterns[e.certainty]) throw Error("Invalid relationship " + e.id);
        state.edges.push(e);
      }
      // Stable partition retains canonical numeric edge order within each group.
      state.edges.sort((a,b) => Number(b.path) - Number(a.path));
    }
    function submit(kind, change, extra = {}, at = now()) {
      queue = queue.then(async () => {
        const before = kind === "update" ? snapshot(state) : null;
        change();
        await renderer.render(state.view, state.labelsOn);
        const delta = before ? compare(before, state) : {};
        state.obstacles = [tools.getBoundingClientRect()];
        const metrics = native ? nativeMetrics(state) : paint(ctx, state);
        const rendered = now();
        performance.mark("s6-" + kind + "-" + (++epoch));
        // A pair of RAF callbacks brackets a browser paint opportunity. Keep
        // the exact renderer/overlay completion for comparison with the trace.
        if (kind === "startup") {
          await frame();
          await frame();
          performance.mark("s6-startup-paint-observation");
        }
        const done = kind === "startup" ? now() : rendered;
        const accessibleNames = [...outline.querySelectorAll("button")].map(b => b.getAttribute("aria-label"));
        api.samples.push({
          variant, kind, epoch, at, rendered, renderMs: rendered-at, done, ms: done-at, labelsOn: state.labelsOn, mode: state.mode,
          view: state.view, camera: renderer.camera(), selected: state.selected, active: state.active,
          focusId: stage.getAttribute("aria-activedescendant"),
          ...(state.parity ? { accessibleNames } : {}),
          ...metrics, ...delta, ...extra,
        });
      }).catch(error => { api.error = String(error); throw error; });
      return queue;
    }
    function Toggle() {
      const controls = useRelationshipLabels();
      state.labelsOn = controls.labelsOn;
      return createElement(RelationshipToggle, {
        labelsOn: controls.labelsOn,
        toggleLabels() {
          const at = now();
          flushSync(controls.toggleLabels);
          if (api.ready) submit("toggle", () => {}, {}, at);
        },
      });
    }
    flushSync(() => react.render(createElement(Toggle)));
    const button = toggleHost.querySelector(".relationship-toggle");
    if (state.labelsOn !== (params.get("labels") !== "off")) button.click();
    api.toggle = () => { button.click(); return queue; };
    const describe = e => [state.nodes.get(e.source).label, e.label, state.nodes.get(e.target).label, e.certainty].join(" · ");
    function focusItem(id, name) {
      focusedItem.id = id;
      focusedItem.setAttribute("aria-label", name);
      stage.setAttribute("aria-activedescendant", id);
    }
    function inspect(e) {
      state.active = e.id;
      state.inspected = e;
      focusItem(e.id, describe(e));
      inspector.replaceChildren();
      el(inspector, "h2", describe(e));
      for (const [title, id, detail] of [["Evidence", e.evidence, e.id], ["Reasoning", e.reasoning, e.explanation]]) {
        if (!id) continue;
        const item = el(inspector, "details");
        el(item, "summary", title + " " + id);
        el(item, "p", detail);
      }
      status.textContent = describe(e);
    }
    function listRelations() {
      table.replaceChildren();
      outline.replaceChildren();
      const adjacent = state.edges.filter(e => e.path || e.source === state.selected || e.target === state.selected || e.id === state.active);
      for (const e of adjacent) {
        const tr = el(table, "tr");
        for (const text of [e.source, e.label, e.target, e.certainty]) el(tr, "td", text);
        const item = el(el(outline, "li"), "button", describe(e));
        item.setAttribute("aria-label", describe(e));
        item.onclick = () => submit("inspect", () => { inspect(e); listRelations(); });
      }
    }
    function select(id) {
      state.selected = id;
      state.active = null;
      focusItem(id, state.nodes.get(id).label);
      status.textContent = "Selected " + state.nodes.get(id).label;
      listRelations();
    }
    stage.onkeydown = event => {
      if (event.key.toLowerCase() === "l") return button.click();
      if (!["[", "]", "Enter"].includes(event.key)) return;
      event.preventDefault();
      const edges = state.edges;
      const idx = edges.findIndex(e => e.id === state.active);
      const e = edges[(idx + (event.key === "[" ? -1 : 1) + edges.length) % edges.length];
      if (event.key === "Enter" && idx >= 0) {
        submit("inspect", () => { inspect(edges[idx]); listRelations(); keyboard = true; });
      } else submit("focus", () => {
        state.active = e.id;
        status.textContent = describe(e);
        focusItem(e.id, describe(e));
      });
    };
    let drag = null;
    const point = e => ({ x:e.clientX, y:e.clientY });
    const hit = p => state.hits.find(h => Math.abs(h.x-p.x) <= h.width/2 && Math.abs(h.y-p.y) <= 9);
    stage.onpointerdown = e => {
      e.preventDefault();
      stage.focus({ preventScroll:true });
      if (e.isTrusted) stage.setPointerCapture(e.pointerId);
      drag = { ...point(e), moved:false };
    };
    stage.onpointermove = e => {
      const p = point(e);
      if (!drag) {
        const edge = hit(p)?.e;
        if (edge && edge.id !== state.active) submit("hover", () => { state.active = edge.id; });
        return;
      }
      const dx = p.x-drag.x, dy = p.y-drag.y;
      drag = { ...p, moved:true };
      submit("pan", () => { state.view = panBy(state.view, dx, dy); }, {inputId:e.s6InputId});
    };
    stage.onpointerup = () => { lastClick = drag?.moved; drag = null; };
    stage.onclick = e => {
      if (lastClick) { lastClick = false; return; }
      const at = now(), p = point(e);
      const node = [...state.nodes.values()].find(n => distance(worldToScreen(state.view,size,n),p) < 12);
      const edge = hit(p)?.e;
      if (node) submit("select", () => select(node.id), {}, at);
      else if (edge) submit("inspect", () => { inspect(edge); listRelations(); }, {}, at);
    };
    stage.onwheel = e => {
      e.preventDefault();
      submit("wheel", () => { state.view = zoomAt(state.view, size, Math.exp(-e.deltaY*.001), point(e)); }, {inputId:e.s6InputId});
    };
    expand.onclick = () => submit("expand", () => {
      state.view = { cx: 1970, cy: 250, s: .8 };
      state.mode = "normal";
    });
    api.reset = () => submit("reset", () => { state.view = saved; });
    api.apply = index => submit("update", () => {
      add(rows[index]);
      status.textContent = "Finding " + rows[index].nodes[0].label + " · Selected " + state.nodes.get(state.selected).label;
    }, { index });
    api.inspect = async () => {
      expand.click();
      await queue;
      const p = renderer.project(state.nodes.get("n-50"));
      lastClick = false;
      stage.dispatchEvent(new MouseEvent("click", { clientX:p.x, clientY:p.y }));
      await queue;
      if (state.selected !== "n-50") throw Error("Scripted graph click missed path host");
      for (const key of ["]", "Enter"]) {
        stage.dispatchEvent(new KeyboardEvent("keydown", { key }));
        await queue;
      }
      await api.reset();
    };
    api.search = () => {
      const result = [...state.nodes.values()].find(n => n.label === "Process 55");
      return submit("search", () => { status.textContent = "Search result · " + result.label; });
    };
    api.scenario = async mode => {
      let extra;
      if (mode === "expanded" && !expanded) extra = await (await fetch("/parity.json")).json();
      if (mode === "hover") {
        const h = state.hits[0];
        if (!h) throw Error("No visible hover target");
        state.active = null;
        stage.dispatchEvent(new PointerEvent("pointermove", { clientX:h.x, clientY:h.y }));
        return queue;
      }
      return submit("scenario", () => {
        state.mode = mode;
        state.view = mode === "low" ? whole : mode === "expanded" ? { cx:1280, cy:1490, s:1.25 }
          : mode === "cards" || mode === "compact" ? { cx:1970, cy:250, s:1 } : focused;
        if (extra) {
          add(extra);
          extra.edges.forEach((e, i) => state.lanes.set(e.id, i ? .85 : -.85));
          expanded = true;
          select(extra.nodes[0].id);
          inspect(extra.edges[0]);
          listRelations();
        }
      });
    };
    api.parity = () => {
      const frames = api.samples.map(({ epoch, lineIds, captionIds, labelsOn, projectionMax }) =>
        ({ epoch, lineIds, captionIds, labelsOn, projectionMax }));
      const route = state.edges.filter(e => e.path);
      const path = route.length === 3 && route.every(e => frames.some(f => f.lineIds.includes(e.id)));
      const inspected = state.inspected;
      const checks = {
        ...(native ? { readabilityVerified:api.samples.every(s => !s.labelsOn || s.native.readabilityVerified),
          nativeLines:api.samples.every(s => s.lines > 0 && !s.native.unavailableLines),
          nativeNames:api.samples.every(s => s.native.nodeNames > 0) } : {}),
        keyboard, path,
        accessibleNames: api.samples.every(sample => route.every(e => sample.accessibleNames.includes(describe(e)))),
        inspector: !!inspected && inspector.textContent.includes(describe(inspected)) &&
          inspector.textContent.includes(inspected.evidence) &&
          (!inspected.reasoning || inspector.textContent.includes(inspected.reasoning)),
        table: table.textContent.includes("runs process"),
        outline: outline.textContent.includes("runs process"),
        labels: frames.every(f => f.labelsOn ? JSON.stringify(f.lineIds) === JSON.stringify(f.captionIds) : f.captionIds.length === 0),
        projection: frames.every(f => f.projectionMax < .02),
        concurrent: !expanded || frames.some(f => ["e-6699","e-6700"].every(id => f.lineIds.includes(id))),
        inert: !expanded || (outline.textContent.includes("has <account>") &&
          outline.textContent.includes('Host <A> & "B"') && !outline.querySelector("account,a")),
      };
      return { ...checks, pass: Object.values(checks).every(Boolean), frames };
    };
    api.close = async () => {
      await queue;
      react.unmount();
      renderer.close();
      root.replaceChildren();
      window.s6 = { ready:false };
    };
    const target = Number(params.get("size") || 500);
    await submit("startup", () => {
      for (const row of rows) {
        add(row);
        if (state.nodes.size >= target) break;
      }
      if (state.nodes.size !== target) throw Error("Unexpected fixture size");
      select(sentinel);
      stage.focus({ preventScroll:true });
    }, {}, 0);
    api.ready = true;
  } catch (error) {
    api.error = String(error);
  }
}
