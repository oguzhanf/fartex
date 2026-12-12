/** Upstream and downstream paths, and keyboard moves along the graph. */
import type { Slot } from "./layout";
import type { GraphModel } from "./model";

interface Adjacency {
  out: Map<string, string[]>;
  inn: Map<string, string[]>;
}

const cache = new WeakMap<object, Adjacency>();

function adjacency(model: GraphModel): Adjacency {
  const hit = cache.get(model.edges);
  if (hit) return hit;
  const out = new Map<string, string[]>();
  const inn = new Map<string, string[]>();
  const push = (m: Map<string, string[]>, k: string, v: string) => {
    const l = m.get(k);
    if (l) l.push(v);
    else m.set(k, [v]);
  };
  // In drawing order, so that "left" is always the lower column.
  for (const e of model.edges) {
    push(out, e.from, e.to);
    push(inn, e.to, e.from);
  }
  const a = { out, inn };
  cache.set(model.edges, a);
  return a;
}

function reach(start: string, next: Map<string, string[]>): Set<string> {
  const seen = new Set<string>();
  const stack = [start];
  while (stack.length > 0) {
    const id = stack.pop()!;
    for (const n of next.get(id) ?? []) {
      if (n !== start && !seen.has(n)) {
        seen.add(n);
        stack.push(n);
      }
    }
  }
  return seen;
}

/** Every node upstream and every node downstream of `id`. The node itself is in neither. */
export function pathSets(model: GraphModel, id: string): { up: Set<string>; down: Set<string> } {
  if (!model.byId.has(id)) return { up: new Set(), down: new Set() };
  const { out, inn } = adjacency(model);
  return { up: reach(id, inn), down: reach(id, out) };
}

/** The node and its whole path, upstream and downstream. */
export function relatedSet(model: GraphModel, id: string): Set<string> {
  const { up, down } = pathSets(model, id);
  return new Set([id, ...up, ...down]);
}

export type Dir = "left" | "right" | "up" | "down";

/**
 * The node to select after an arrow key. Left and right follow an edge to the
 * nearest upstream or downstream node. Up and down move inside the column.
 */
export function neighbor(
  model: GraphModel,
  slots: ReadonlyMap<string, Slot>,
  id: string,
  dir: Dir,
  visible: (id: string) => boolean = () => true,
): string | null {
  const here = slots.get(id);
  if (!here || !model.byId.has(id)) return null;
  if (dir === "left" || dir === "right") {
    const { out, inn } = adjacency(model);
    const list = (dir === "left" ? inn : out).get(id) ?? [];
    let best: string | null = null;
    let bestD = Infinity;
    for (const n of list) {
      const s = slots.get(n);
      if (!s || !visible(n)) continue;
      const d = Math.abs(s.row - here.row);
      if (d < bestD || (d === bestD && best !== null && n < best)) {
        best = n;
        bestD = d;
      }
    }
    return best;
  }
  const step = dir === "down" ? 1 : -1;
  let best: string | null = null;
  let bestRow = Infinity;
  for (const n of model.nodes) {
    const s = slots.get(n.id);
    if (!s || s.col !== here.col || n.id === id || !visible(n.id)) continue;
    const delta = (s.row - here.row) * step;
    if (delta > 0 && delta < bestRow) {
      best = n.id;
      bestRow = delta;
    }
  }
  return best;
}

const MAX_PATH_FINDINGS = 3;
const MAX_PATH_HOPS = 3;

/**
 * What a selection lights in the Activity view: the node, its direct neighbours, and the shortest paths from it to the
 * findings that name it (up to three findings, three hops). Not the whole reach: in a dense graph that would be most of it.
 * `edges` are the ids of the lines on those paths.
 */
export function pathHighlight(model: GraphModel, id: string): { nodes: Set<string>; edges: Set<string> } {
  const nodes = new Set<string>();
  const edges = new Set<string>();
  if (!model.byId.has(id)) return { nodes, edges };
  const inc = new Map<string, { id: string; other: string }[]>();
  for (const e of model.edges) {
    (inc.get(e.source) ?? inc.set(e.source, []).get(e.source)!).push({ id: e.id, other: e.target });
    (inc.get(e.target) ?? inc.set(e.target, []).get(e.target)!).push({ id: e.id, other: e.source });
  }
  nodes.add(id);
  for (const x of inc.get(id) ?? []) {
    nodes.add(x.other);
    edges.add(x.id);
  }
  if (model.byId.get(id)!.kind === "finding") return { nodes, edges };
  const prev = new Map<string, { from: string; edge: string }>();
  const seen = new Set<string>([id]);
  let frontier = [id];
  const found: string[] = [];
  for (let hop = 0; hop < MAX_PATH_HOPS && frontier.length > 0 && found.length < MAX_PATH_FINDINGS; hop++) {
    const next: string[] = [];
    for (const cur of frontier) {
      for (const x of inc.get(cur) ?? []) {
        if (seen.has(x.other)) continue;
        seen.add(x.other);
        prev.set(x.other, { from: cur, edge: x.id });
        if (model.byId.get(x.other)?.kind === "finding") found.push(x.other);
        else next.push(x.other);
      }
    }
    frontier = next;
  }
  for (const f of found.slice(0, MAX_PATH_FINDINGS)) {
    for (let c: string = f; c !== id; ) {
      const p = prev.get(c)!;
      nodes.add(c);
      nodes.add(p.from);
      edges.add(p.edge);
      c = p.from;
    }
  }
  return { nodes, edges };
}
