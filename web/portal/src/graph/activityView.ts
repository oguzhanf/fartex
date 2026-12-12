/**
 * The view model of the Activity view: what part of the case is shown, and what is folded. It sits between the graph
 * document (everything the evidence names) and the layout (where each card goes). Pure and deterministic.
 *
 * - Findings focus: the findings (all, or those that the severity chips allow, at most `FINDING_CAP`), the hosts and
 *   accounts they involve, and the processes, files and addresses that a shown finding names directly. The rest is folded.
 * - Host focus: one host and everything that happened on it, the first `FOLD_PAGE` of each kind, the rest folded.
 * - Everything: all of it, nothing folded.
 *
 * Items that are not shown fold into group cards, one group for the items of one kind under one parent (the processes of
 * one host, the files that one process wrote, the addresses that one host contacted). A group opens in pages of `FOLD_PAGE`.
 * An edge to a folded item goes to its group card and is merged with the others of the same kind.
 * No case, however large, gives more than a few hundred cards in a focus that folds.
 */
import type { GraphDoc, GraphDocEdge, GraphDocNode } from "../api";
import { hostText } from "../host";
import { ENTITY_KINDS, type EntityKind } from "./model";

/** A group opens this many items at a time. */
export const FOLD_PAGE = 25;
/** The findings drawn one by one in the Findings focus; the rest fold into one group. */
export const FINDING_CAP = 40;
/** Findings and entities drawn one by one in the Findings focus. Groups come on top (at most `MAX_GROUPS` of each kind). */
export const SHOWN_BUDGET = 120;
/** At most this many groups of one kind: the smallest merge into one group with no parent. */
export const MAX_GROUPS = 6;

export type ItemKind = EntityKind | "finding";
export const ITEM_KINDS: readonly ItemKind[] = [...ENTITY_KINDS, "finding"];

export type Focus = { mode: "findings" } | { mode: "host"; hostId: string } | { mode: "everything" };

export interface ViewOptions {
  focus: Focus;
  /** The severities of findings that are shown ("none" is a finding with no rating). */
  severities: ReadonlySet<string>;
  /** Group id to the number of items opened in it: a multiple of `FOLD_PAGE`. */
  expanded: ReadonlyMap<string, number>;
  /** Ids that are shown whatever the focus says: the selection, a search result, and what they bring in. */
  reveal: ReadonlySet<string>;
  /** Items drawn one by one in the Findings focus. */
  budget?: number;
}

export const SEVERITY_RANK: Record<string, number> = { critical: 5, high: 4, medium: 3, low: 2, info: 1 };
export const rankOf = (s: string | null | undefined): number => SEVERITY_RANK[s ?? ""] ?? 0;
const wordOf = (rank: number): string | null => (rank <= 0 ? null : (Object.keys(SEVERITY_RANK).find((k) => SEVERITY_RANK[k] === rank) ?? null));

const ACTIVITY = new Set(["logged_on_to", "ran_on", "started", "ran_as", "wrote", "connected_to", "connected_from", "involves"]);

const ms = (iso: string | null | undefined): number | null => {
  if (!iso) return null;
  const t = Date.parse(iso);
  return Number.isNaN(t) ? null : t;
};

export interface ActivityIndex {
  doc: GraphDoc;
  byId: Map<string, GraphDocNode>;
  /** Every host, account, process, file and address of the document, in document order. */
  entities: GraphDocNode[];
  /** Every finding: the most severe first, then the earliest. */
  findings: GraphDocNode[];
  /** The edges of the Activity view. */
  edges: GraphDocEdge[];
  adj: Map<string, GraphDocEdge[]>;
  /** The entities that a finding names, in document order. */
  involves: Map<string, string[]>;
  /** The findings that name an entity. */
  involvedBy: Map<string, string[]>;
  hostOf: Map<string, string | null>;
  hostsOfAccount: Map<string, string[]>;
  writerOf: Map<string, string | null>;
  hosts: GraphDocNode[];
  totalItems: number;
  from: Map<string, number | null>;
  to: Map<string, number | null>;
}

export const kindOf = (n: GraphDocNode): ItemKind | null =>
  n.kind === "finding" ? "finding" : n.kind === "entity" && n.entity_kind && (ENTITY_KINDS as readonly string[]).includes(n.entity_kind) ? (n.entity_kind as EntityKind) : null;

const push = <K, V>(m: Map<K, V[]>, k: K, v: V) => {
  const l = m.get(k);
  if (l) l.push(v);
  else m.set(k, [v]);
};

export function indexActivity(doc: GraphDoc): ActivityIndex {
  const byId = new Map<string, GraphDocNode>();
  const entities: GraphDocNode[] = [];
  const findings: GraphDocNode[] = [];
  const from = new Map<string, number | null>();
  const to = new Map<string, number | null>();
  for (const n of doc.nodes) {
    const k = kindOf(n);
    if (!k) continue;
    byId.set(n.id, n);
    (k === "finding" ? findings : entities).push(n);
    from.set(n.id, ms(n.first_seen ?? n.at));
    to.set(n.id, ms(n.last_seen ?? n.first_seen ?? n.at));
  }
  findings.sort((a, b) => rankOf(b.severity) - rankOf(a.severity) || (from.get(a.id) ?? 0) - (from.get(b.id) ?? 0) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const edges: GraphDocEdge[] = [];
  const adj = new Map<string, GraphDocEdge[]>();
  const involves = new Map<string, string[]>();
  const involvedBy = new Map<string, string[]>();
  const hostOf = new Map<string, string | null>();
  const hostsOfAccount = new Map<string, string[]>();
  const writerOf = new Map<string, string | null>();
  const viaProcess = new Map<string, string[]>();
  for (const e of doc.edges) {
    if (!ACTIVITY.has(e.kind) || !byId.has(e.source) || !byId.has(e.target)) continue;
    edges.push(e);
    push(adj, e.source, e);
    push(adj, e.target, e);
    switch (e.kind) {
      case "involves":
        push(involves, e.source, e.target);
        push(involvedBy, e.target, e.source);
        break;
      case "ran_on":
        if (!hostOf.has(e.source)) hostOf.set(e.source, e.target);
        break;
      case "logged_on_to":
        push(hostsOfAccount, e.source, e.target);
        break;
      case "wrote":
        if (!writerOf.has(e.target)) writerOf.set(e.target, e.source);
        break;
      case "connected_from":
        // The address is the source, the host or the process the target.
        if (byId.get(e.target)?.entity_kind === "host" && !hostOf.has(e.source)) hostOf.set(e.source, e.target);
        else if (byId.get(e.target)?.entity_kind === "process") push(viaProcess, e.source, e.target);
        break;
      case "connected_to":
        push(viaProcess, e.target, e.source);
        break;
    }
  }
  // An account that logged on nowhere has the host of the process that ran as it; a file or an address, the host of its process.
  for (const e of entities) {
    if (e.entity_kind === "file") {
      const w = writerOf.get(e.id);
      hostOf.set(e.id, w ? (hostOf.get(w) ?? null) : null);
    } else if (e.entity_kind === "address" && !hostOf.has(e.id)) {
      const p = viaProcess.get(e.id)?.[0];
      hostOf.set(e.id, p ? (hostOf.get(p) ?? null) : null);
    }
  }
  for (const l of hostsOfAccount.values()) l.sort();
  const hosts = entities.filter((e) => e.entity_kind === "host").sort((a, b) => (a.label < b.label ? -1 : a.label > b.label ? 1 : a.id < b.id ? -1 : 1));
  return { doc, byId, entities, findings, edges, adj, involves, involvedBy, hostOf, hostsOfAccount, writerOf, hosts, totalItems: entities.length + findings.length, from, to };
}

export interface ViewGroup {
  /** `group:<kind>:<parent id, or root>` */
  id: string;
  kind: ItemKind;
  /** The shown item that the group hangs from, or null. */
  parent: string | null;
  /** The items that are still folded, in the order that they open. */
  members: string[];
  /** How many are open already. */
  revealed: number;
  /** Folded and open together. */
  total: number;
  /** The highest severity among the folded members that a finding names. Null when none is. */
  severity: string | null;
  from: number | null;
  to: number | null;
}

export interface ViewEdge {
  id: string;
  kind: string;
  /** Item ids or group ids. */
  source: string;
  target: string;
  role?: string;
  /** The sum of the counts of the edges that were merged into this one. */
  count: number;
  /** How many edges of the document it stands for. */
  members: number;
  /** `inferred` when any edge that was merged into this one is inferred: a merge never raises certainty. */
  certainty?: string | null;
  from: number | null;
  to: number | null;
}

export interface ActivityView {
  focus: Focus;
  /** The items drawn one by one: ids of entities and findings. */
  shown: string[];
  groups: ViewGroup[];
  /** A folded item to the group that holds it. */
  foldedInto: Map<string, string>;
  /** An item that is shown because its group was opened, to that group. The layout puts it where the group is. */
  openedFrom: Map<string, string>;
  edges: ViewEdge[];
  /** For each kind: how many are shown one by one, and how many there are in the scope of the focus. */
  totals: Record<ItemKind, { shown: number; total: number }>;
  shownItems: number;
  totalItems: number;
}

const emptyTotals = (): Record<ItemKind, { shown: number; total: number }> => ({
  host: { shown: 0, total: 0 },
  account: { shown: 0, total: 0 },
  process: { shown: 0, total: 0 },
  file: { shown: 0, total: 0 },
  address: { shown: 0, total: 0 },
  finding: { shown: 0, total: 0 },
});

/** The graph id of a host entity from the plain id of `host.id`. */
const nodeEntityId = (id: string | undefined): string | null => (id ? `entity:${id}` : null);
const byIdText = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

export function selectActivity(ix: ActivityIndex, o: ViewOptions): ActivityView {
  const budget = o.budget ?? SHOWN_BUDGET;
  const active = ix.findings.filter((f) => o.severities.has(f.severity && f.severity in SEVERITY_RANK ? f.severity : "none"));
  // The most severe finding that names an item, for the order and for the severity of a group.
  const linkRank = new Map<string, number>();
  for (const f of active) {
    const r = rankOf(f.severity);
    for (const e of ix.involves.get(f.id) ?? []) if ((linkRank.get(e) ?? 0) < r) linkRank.set(e, r);
  }
  const order = (a: string, b: string) =>
    (linkRank.get(b) ?? 0) - (linkRank.get(a) ?? 0) || (ix.from.get(a) ?? Infinity) - (ix.from.get(b) ?? Infinity) || byIdText(a, b);

  const focus = o.focus;
  const shown = new Set<string>();
  // The scope: the items that the focus is about. A group holds only items of the scope.
  let scope: Set<string>;
  let scopeFindings: GraphDocNode[];

  if (focus.mode === "everything") {
    scope = new Set(ix.entities.map((e) => e.id));
    scopeFindings = ix.findings;
    for (const id of scope) shown.add(id);
    for (const f of ix.findings) shown.add(f.id);
  } else if (focus.mode === "host" && ix.byId.get(focus.hostId)?.entity_kind === "host") {
    const h = focus.hostId;
    scope = new Set([h]);
    const procs = ix.entities.filter((e) => e.entity_kind === "process" && ix.hostOf.get(e.id) === h);
    const onHost = new Set(procs.map((p) => p.id));
    for (const p of procs) scope.add(p.id);
    for (const e of ix.entities) {
      if (e.entity_kind === "account") {
        const logged = (ix.hostsOfAccount.get(e.id) ?? []).includes(h);
        const ran = (ix.adj.get(e.id) ?? []).some((x) => x.kind === "ran_as" && x.target === e.id && onHost.has(x.source));
        if (logged || ran) scope.add(e.id);
      } else if (e.entity_kind === "file" || e.entity_kind === "address") {
        if (ix.hostOf.get(e.id) === h) scope.add(e.id);
      }
    }
    // The host of a finding is matched by id: two hosts can have the same text.
    scopeFindings = active.filter((f) => nodeEntityId(f.host?.id) === h || (ix.involves.get(f.id) ?? []).some((e) => scope.has(e)));
    // The host, then the first page of each kind: what a finding names first.
    shown.add(h);
    for (const kind of ENTITY_KINDS) {
      if (kind === "host") continue;
      const list = [...scope].filter((id) => ix.byId.get(id)!.entity_kind === kind).sort(order);
      for (const id of list.slice(0, FOLD_PAGE)) shown.add(id);
    }
    for (const f of scopeFindings.slice(0, FOLD_PAGE)) shown.add(f.id);
  } else {
    scope = new Set(ix.entities.map((e) => e.id));
    scopeFindings = ix.findings;
    const fs = active.slice(0, FINDING_CAP);
    for (const f of fs) shown.add(f.id);
    // The entities that a shown finding names, and the hosts and accounts around them, by the severity of the finding.
    const score = new Map<string, number>();
    const direct = new Set<string>();
    const bump = (id: string, r: number, isDirect: boolean) => {
      if ((score.get(id) ?? -1) < r) score.set(id, r);
      if (isDirect) direct.add(id);
    };
    for (const f of fs) {
      const r = rankOf(f.severity);
      for (const e of ix.involves.get(f.id) ?? []) {
        bump(e, r, true);
        const k = ix.byId.get(e)?.entity_kind;
        if (k === "process" || k === "file" || k === "address") {
          const h = ix.hostOf.get(e);
          if (h) bump(h, r, false);
        }
        if (k === "process") {
          for (const x of ix.adj.get(e) ?? []) if (x.kind === "ran_as" && x.source === e) bump(x.target, r, false);
        }
      }
    }
    const cands = [...score.keys()].sort((a, b) => (score.get(b)! - score.get(a)!) || (direct.has(b) ? 1 : 0) - (direct.has(a) ? 1 : 0) || order(a, b));
    for (const id of cands.slice(0, Math.max(0, budget - fs.length))) shown.add(id);
  }

  // What the person asked to see: the selection, a search result, and what they bring in.
  for (const id of o.reveal) if (ix.byId.has(id)) shown.add(id);

  const groups = focus.mode === "everything" ? [] : makeGroups(ix, shown, scope, scopeFindings, active, linkRank, order);
  const foldedInto = new Map<string, string>();
  const openedFrom = new Map<string, string>();
  // Open the pages that were asked for, and make the groups say what is left.
  const done: ViewGroup[] = [];
  for (const g of groups) {
    const n = Math.min(g.members.length, Math.max(0, Math.floor((o.expanded.get(g.id) ?? 0) / FOLD_PAGE) * FOLD_PAGE));
    const open = g.members.slice(0, n);
    for (const id of open) {
      shown.add(id);
      openedFrom.set(id, g.id);
    }
    const rest = g.members.slice(n);
    // A group that has been opened to the end stays as a card with nothing in it, so that it can be closed.
    if (rest.length === 0 && n === 0) continue;
    let sev = 0;
    let a: number | null = null;
    let b: number | null = null;
    for (const id of rest) {
      sev = Math.max(sev, g.kind === "finding" ? rankOf(ix.byId.get(id)?.severity) : (linkRank.get(id) ?? 0));
      const f = ix.from.get(id) ?? null;
      const t = ix.to.get(id) ?? null;
      if (f !== null) a = a === null ? f : Math.min(a, f);
      if (t !== null) b = b === null ? t : Math.max(b, t);
      foldedInto.set(id, g.id);
    }
    done.push({ ...g, members: rest, revealed: n, total: g.members.length, severity: wordOf(sev), from: a, to: b });
  }

  const shownList = [...ix.entities.map((e) => e.id), ...ix.findings.map((f) => f.id)].filter((id) => shown.has(id));
  const totals = emptyTotals();
  for (const id of scope) totals[kindOf(ix.byId.get(id)!)!].total += 1;
  totals.finding.total = scopeFindings.length;
  for (const id of shownList) {
    const k = kindOf(ix.byId.get(id)!)!;
    totals[k].shown += 1;
    // An item that a person revealed outside the scope still counts in the total.
    if (k === "finding" ? !scopeFindings.some((f) => f.id === id) : !scope.has(id)) totals[k].total += 1;
  }
  const totalItems = ITEM_KINDS.reduce((a, k) => a + totals[k].total, 0);
  return { focus, shown: shownList, groups: done, foldedInto, openedFrom, edges: mergeEdges(ix, shown, foldedInto), totals, shownItems: shownList.length, totalItems };
}

/** The groups of everything in the scope that is not shown. Each has its members in the order that they open. */
function makeGroups(
  ix: ActivityIndex,
  shown: Set<string>,
  scope: Set<string>,
  scopeFindings: GraphDocNode[],
  active: GraphDocNode[],
  linkRank: Map<string, number>,
  order: (a: string, b: string) => number,
): ViewGroup[] {
  const parentOf = (id: string, kind: EntityKind): string | null => {
    const visible = (h: string | null | undefined) => (h && shown.has(h) ? h : null);
    switch (kind) {
      case "host":
        return null;
      case "account":
        for (const h of ix.hostsOfAccount.get(id) ?? []) if (shown.has(h)) return h;
        return null;
      case "process":
        return visible(ix.hostOf.get(id));
      case "file": {
        const w = ix.writerOf.get(id);
        return visible(w) ?? visible(ix.hostOf.get(id));
      }
      case "address":
        return visible(ix.hostOf.get(id));
    }
  };
  const buckets = new Map<string, { kind: ItemKind; parent: string | null; members: string[] }>();
  const put = (kind: ItemKind, parent: string | null, id: string) => {
    const gid = `group:${kind}:${parent ?? "root"}`;
    const b = buckets.get(gid);
    if (b) b.members.push(id);
    else buckets.set(gid, { kind, parent, members: [id] });
  };
  for (const id of scope) {
    if (shown.has(id)) continue;
    const kind = ix.byId.get(id)!.entity_kind as EntityKind;
    put(kind, parentOf(id, kind), id);
  }
  const activeIds = new Set(active.map((f) => f.id));
  for (const f of scopeFindings) if (!shown.has(f.id) && (activeIds.has(f.id) || scopeFindings === ix.findings)) put("finding", null, f.id);

  // At most MAX_GROUPS of a kind: the biggest stay, the others merge into the group with no parent.
  const list = [...buckets.entries()].map(([id, b]) => ({ id, ...b }));
  const out: ViewGroup[] = [];
  for (const kind of ITEM_KINDS) {
    const mine = list.filter((g) => g.kind === kind);
    if (mine.length === 0) continue;
    mine.sort((a, b) => b.members.length - a.members.length || byIdText(a.id, b.id));
    let keep = mine;
    if (mine.length > MAX_GROUPS) {
      const rootId = `group:${kind}:root`;
      const root = mine.find((g) => g.id === rootId) ?? { id: rootId, kind, parent: null, members: [] as string[] };
      keep = mine.slice(0, MAX_GROUPS - 1).filter((g) => g.id !== rootId);
      for (const g of mine) if (!keep.includes(g) && g !== root) root.members.push(...g.members);
      keep.push(root);
    }
    for (const g of keep) {
      const members = g.members.sort(kind === "finding" ? findingOrder(ix) : order);
      out.push({ id: g.id, kind, parent: g.parent, members, revealed: 0, total: members.length, severity: null, from: null, to: null });
    }
  }
  void linkRank;
  return out.sort((a, b) => ITEM_KINDS.indexOf(a.kind) - ITEM_KINDS.indexOf(b.kind) || byIdText(a.id, b.id));
}

const findingOrder = (ix: ActivityIndex) => (a: string, b: string) =>
  rankOf(ix.byId.get(b)?.severity) - rankOf(ix.byId.get(a)?.severity) || (ix.from.get(a) ?? 0) - (ix.from.get(b) ?? 0) || byIdText(a, b);

/** The edges between shown items and group cards. An edge to a folded item goes to its group, and the edges of one kind between one pair merge. */
function mergeEdges(ix: ActivityIndex, shown: Set<string>, foldedInto: Map<string, string>): ViewEdge[] {
  const at = (id: string): string | null => (shown.has(id) ? id : (foldedInto.get(id) ?? null));
  const out = new Map<string, ViewEdge>();
  for (const e of ix.edges) {
    const a = at(e.source);
    const b = at(e.target);
    if (a === null || b === null || a === b) continue;
    const id = `${e.kind}:${a}>${b}`;
    const f = ms(e.first_seen);
    const t = ms(e.last_seen);
    const cur = out.get(id);
    if (!cur) {
      out.set(id, { id, kind: e.kind, source: a, target: b, role: e.role, count: e.count ?? 1, members: 1, certainty: e.certainty ?? null, from: f, to: t });
      continue;
    }
    cur.count += e.count ?? 1;
    cur.members += 1;
    if (e.certainty === "inferred") cur.certainty = "inferred";
    if (f !== null) cur.from = cur.from === null ? f : Math.min(cur.from, f);
    if (t !== null) cur.to = cur.to === null ? t : Math.max(cur.to, t);
  }
  return [...out.values()];
}

/**
 * The ids to show so that the item `id` is on screen with what it needs: itself, its neighbours (at most `FOLD_PAGE` of each
 * kind, so that a hub does not open everything), and the shortest paths to the findings that name it. Nothing for an unknown id.
 */
export function revealFor(ix: ActivityIndex, id: string): string[] {
  const node = ix.byId.get(id);
  if (!node) return [];
  const out = new Set<string>([id]);
  const rank = (x: string) => (ix.byId.get(x)?.kind === "finding" ? rankOf(ix.byId.get(x)?.severity) : 0);
  const neigh = new Map<string, Set<string>>();
  for (const e of ix.adj.get(id) ?? []) push2(neigh, e.source === id ? e.target : e.source);
  function push2(m: Map<string, Set<string>>, other: string) {
    const k = kindOf(ix.byId.get(other)!)!;
    const s = m.get(k) ?? new Set<string>();
    s.add(other);
    m.set(k, s);
  }
  for (const set of neigh.values()) {
    const list = [...set].sort((a, b) => rank(b) - rank(a) || (ix.from.get(a) ?? Infinity) - (ix.from.get(b) ?? Infinity) || byIdText(a, b));
    for (const x of list.slice(0, FOLD_PAGE)) out.add(x);
  }
  // Shortest paths to findings, up to three hops, when the item is not a finding.
  if (node.kind !== "finding") {
    const prev = new Map<string, string>();
    let frontier = [id];
    const seen = new Set<string>([id]);
    const found: string[] = [];
    for (let hop = 0; hop < 3 && frontier.length > 0 && found.length < 3; hop++) {
      const next: string[] = [];
      for (const cur of frontier) {
        for (const e of ix.adj.get(cur) ?? []) {
          const o = e.source === cur ? e.target : e.source;
          if (seen.has(o)) continue;
          seen.add(o);
          prev.set(o, cur);
          if (ix.byId.get(o)?.kind === "finding") found.push(o);
          else next.push(o);
        }
      }
      frontier = next.slice(0, 2000);
    }
    for (const f of found.slice(0, 3)) for (let c: string | undefined = f; c !== undefined; c = prev.get(c)) out.add(c);
  }
  return [...out];
}

/** Every item whose name, ref or kind-free text holds the typed text. The text is not a pattern. Folded items are searched too. */
export function searchAll(ix: ActivityIndex, query: string): string[] {
  const q = query.trim().toLowerCase();
  if (q === "") return [];
  const out: string[] = [];
  const hit = (n: GraphDocNode): boolean => {
    if (n.label.toLowerCase().includes(q)) return true;
    if (n.kind === "finding") return (n.ref ?? "").toLowerCase().startsWith(q) || (hostText(n) ?? "").toLowerCase().includes(q) || (n.severity ?? "").toLowerCase() === q;
    return false;
  };
  for (const n of ix.entities) if (hit(n)) out.push(n.id);
  for (const n of ix.findings) if (hit(n)) out.push(n.id);
  return out.slice(0, 2000);
}
