/**
 * The graph model. It is built in the browser from the lists the API already
 * gives: endpoints, collections, evidence and findings. It holds no drawing
 * code and no positions: see `layout.ts` for those. Every label passes through
 * `showText`, because names come from evidence and from endpoints.
 */
import type { CaseItem, Collection, Endpoint, EvidenceItem, Finding, GraphDoc, GraphDocNode } from "../api";
import { collectionForEvidence, shortProgress, shortStatus } from "../collections";
import { analysisShortInfo, relationshipLabel, UNKNOWN_RELATION } from "../detect";
import type { IconName } from "../Icons";
import { formatBytes, showText, type TextPart } from "../text";
import type { ActivityView, Focus } from "./activityView";
import { hostText } from "../host";
import { ellipsize, nameCut } from "./ellipsis";
import { caseTone, collectionTone, endpointTone, ringTone, severityTone, certaintyTone, type Tone, type ToneInfo } from "../tone";

/** The things that evidence names: each has a column, a shape and an icon of its own. */
export type EntityKind = "host" | "account" | "process" | "file" | "address";
export const ENTITY_KINDS: readonly EntityKind[] = ["host", "account", "process", "file", "address"];
export const isEntityKind = (k: string): k is EntityKind => (ENTITY_KINDS as readonly string[]).includes(k);

export type NodeKind = "case" | "endpoint" | "collection" | "evidence" | "finding" | "group" | EntityKind;

/** The two views of one canvas. A finding is in both. */
export type GraphView = "trail" | "activity";
/** The views of the workspace canvas: the two graph views, and the Hosts overview (which is not drawn by the graph). */
export type WorkView = GraphView | "hosts";
export const VIEWS: readonly GraphView[] = ["trail", "activity"];
export const VIEW_WORD: Record<GraphView, string> = { trail: "Evidence trail", activity: "Activity" };

/** The view that a kind of node lives in. A finding is in both. */
export function viewOfKind(kind: NodeKind): GraphView | "both" {
  if (kind === "finding") return "both";
  return isEntityKind(kind) ? "activity" : "trail";
}

/** More than this many evidence items under one parent fold into one group node. */
export const FOLD_THRESHOLD = 12;
/** With more endpoints than this in the whole fleet, the graph shows only the case's own by default. */
export const ONLY_CASE_ENDPOINTS_ABOVE = 20;

/** Whether "Only endpoints in this case" starts on, for a fleet of this many endpoints. */
export const defaultOnlyCaseEndpoints = (fleetSize: number): boolean => fleetSize > ONLY_CASE_ENDPOINTS_ABOVE;

export interface GraphInput {
  kase: CaseItem | null;
  endpoints: Endpoint[];
  collections: Collection[];
  evidence: EvidenceItem[];
  findings: Finding[];
}

/** What a card shows beside the name. Every string is already passed through showText. */
export interface CardFacts {
  /** A state or severity pill. */
  pill?: ToneInfo;
  /** One key fact, short. */
  fact: string;
  /** True when the fact is machine text, such as a size and a hash: shown in mono. */
  mono?: boolean;
  /** The tone of the thin border on the left of the card. */
  tone: Tone;
}

export interface GNode {
  id: string;
  kind: NodeKind;
  /** The id of the thing in the API. For a group, the group's own id. */
  entityId: string;
  /** Short text for the screen. Always passed through `showText`. */
  label: string;
  /** The whole text as it came, not escaped: for `showText` at the place where it is shown (a title, a screen reader). */
  raw: string;
  /** 0 case and endpoint, 1 collection, 2 evidence and group, 3 finding. */
  column: number;
  /** Ring tone: active, wait or bad, else null. */
  ring: Exclude<Tone, "neutral" | "ok" | "critical"> | null;
  /** True only while a collection is really running. */
  pulse: boolean;
  /** Needs the analyst: a ring, or a high or critical finding. */
  attention: boolean;
  severity?: string | null;
  certainty?: string | null;
  /** Group: how many items it holds, and their node ids. */
  count?: number;
  members?: string[];
  /** Group: the node that owns the items. */
  parentId?: string;
  /** Evidence shown because its group is expanded. */
  groupId?: string;
  /** An entity: what it is. For a group, the kind of the items that it holds. */
  entityKind?: EntityKind;
  /** A group of the Activity view: the kind of the items that it holds (a finding group has `finding`). */
  groupKind?: EntityKind | "finding";
  /** A group of the Activity view: how many items are open already. */
  revealed?: number;
  /** Endpoint: whether this case has a collection on it. */
  inCase?: boolean;
  /** Nodes that this node takes its position from when it has none. */
  anchors: string[];
  /** What the card shows. */
  card: CardFacts;
  /** A group: the words on its card as parts, so that a name from evidence inside them shows each escape as a token. */
  parts?: TextPart[];
  /** First and last time (ms since 1970, UTC) that the evidence saw this thing, or null. For the time brush. */
  seen?: { from: number; to: number } | null;
  /** For search: lower-case name, hash start and ref. */
  name: string;
  hash?: string;
  ref?: string;
}

export interface GEdge {
  presentation?: import("./assertionPresentation").RelationshipPresentation;
  id: string;
  /** The meaning of the edge: what the source did to the target. The arrow points at the target. */
  source: string;
  target: string;
  label: string;
  /** The kind in the graph document, for an edge that comes from it. */
  kind?: string;
  /** True for an edge that the evidence does not prove as a fact (a path said where a process ran or wrote). Drawn dashed and labelled. */
  inferred?: boolean;
  /** The ends in drawing order: `from` is in the lower column (or is the source, when both are in one column). Layout, routes and paths use these. */
  from: string;
  to: string;
  /** True when the target is in the lower column: the route is drawn from `from` to `to` and the arrow goes at its start. */
  reversed: boolean;
  /** First and last time (ms) that the evidence saw what this edge says, or null. For the time brush. */
  seen?: { from: number; to: number } | null;
}

export interface GraphModel {
  nodes: GNode[];
  edges: GEdge[];
  byId: Map<string, GNode>;
  /** Evidence node id to the group that holds it, for folded evidence. */
  foldedInto: Map<string, string>;
  /** How many endpoints of the fleet have no collection in this case, whether or not they are in the graph. */
  endpointsOutside: number;
  view?: GraphView;
  /** The columns of the view, with the words and icons of their headers. */
  columns?: ColumnInfo[];
  /** A plain line to show above the graph, for example that it was cut. */
  notice?: string | null;
  /** The Activity view: what is shown of how much. */
  activity?: ActivityInfo;
}

export interface ColumnInfo {
  col: number;
  title: string;
  icon: IconName;
  /** The Activity view: the kind of item that the column holds, to look up its totals. */
  kind?: "host" | "account" | "process" | "file" | "address" | "finding";
}

/** What the Activity view says about itself: what is shown of how much, for the counter and the headers. */
export interface ActivityInfo {
  focus: Focus;
  /** Items drawn one by one, and items in the scope of the focus. */
  shownItems: number;
  totalItems: number;
  /** For each kind: shown one by one, and in the scope. */
  totals: ActivityView["totals"];
  /** The hosts of the case, for the Host focus. */
  hosts: { id: string; label: string }[];
}

export interface ModelOptions {
  foldThreshold?: number;
  /** Ids of groups that are shown open. */
  expanded?: ReadonlySet<string>;
  /** Leave out the endpoints that have no collection in this case. */
  onlyCaseEndpoints?: boolean;
}

/** The id of a node. An entity has the id of the graph document (`entity:` and its id), whatever its kind. */
export const nodeId = (kind: NodeKind, id: string): string => (isEntityKind(kind) ? `entity:${id}` : `${kind}:${id}`);
export const groupId = (parent: string): string => `group:${parent}`;

const LABEL_MAX = 40;

/**
 * A label for a title, an aria-label and a measure: the raw text cut to the label length (in the middle for a file name, at the
 * end for a title), then made plain-safe (`[U+202E]`). A card shows the parts instead (see `labelParts`).
 */
const short = (raw: string): string => showText(ellipsize(raw, LABEL_MAX, false));
/** The same for the name of a thing of a kind: a file name is cut in the middle. */
/** The title of a finding: two lines on a card, so it is cut only past 60 letters. */
const titled = (raw: string): string => showText(ellipsize(raw, 60, false));
const named = (kind: NodeKind, raw: string): string => showText(nameCut(kind, raw, LABEL_MAX));

const byTime = <T>(time: (x: T) => string, id: (x: T) => string) => (a: T, b: T) =>
  time(a) < time(b) ? -1 : time(a) > time(b) ? 1 : id(a) < id(b) ? -1 : id(a) > id(b) ? 1 : 0;

export function buildModel(input: GraphInput, opts: ModelOptions = {}): GraphModel {
  const { kase } = input;
  if (!kase) return { nodes: [], edges: [], byId: new Map(), foldedInto: new Map(), endpointsOutside: 0 };
  const threshold = opts.foldThreshold ?? FOLD_THRESHOLD;
  const expanded = opts.expanded ?? new Set<string>();

  const nodes: GNode[] = [];
  const edges: GEdge[] = [];
  const byId = new Map<string, GNode>();
  const foldedInto = new Map<string, string>();
  const edgeIds = new Set<string>();

  const add = (n: Omit<GNode, "anchors" | "ring" | "pulse" | "attention" | "raw"> & Partial<GNode>): GNode => {
    const node: GNode = { anchors: [], ring: null, pulse: false, attention: false, raw: n.label, ...n };
    nodes.push(node);
    byId.set(node.id, node);
    return node;
  };
  const link = (source: string, target: string, kind: string) => {
    const id = `${source}>${target}`;
    if (edgeIds.has(id)) return;
    edgeIds.add(id);
    edges.push({ id, source, target, kind, label: relationshipLabel(kind), from: source, to: target, reversed: false });
  };

  // The case.
  const caseNode = nodeId("case", kase.id);
  add({
    id: caseNode,
    kind: "case",
    entityId: kase.id,
    label: short(kase.title),
    raw: kase.title,
    column: 0,
    card: { pill: caseTone(kase.status), fact: showText(kase.ref), mono: true, tone: caseTone(kase.status).tone },
    name: `${kase.ref} ${kase.title}`.toLowerCase(),
    ref: kase.ref.toLowerCase(),
  });

  // Collections, and the endpoints they use.
  const collections = [...input.collections].sort(byTime((c) => c.requested_at, (c) => c.id));
  const known = new Map(input.endpoints.map((e) => [e.id, e]));
  const used = new Map<string, { hostname: string; os: string; connected?: boolean }>();
  for (const c of collections) {
    if (used.has(c.endpoint_id)) continue;
    const e = known.get(c.endpoint_id);
    used.set(c.endpoint_id, {
      hostname: e ? e.hostname : c.endpoint_hostname || c.endpoint_id,
      os: e ? e.os : "",
      connected: e ? e.connected : undefined,
    });
  }
  const endpoints = [...used.entries()].sort(
    ([ia, a], [ib, b]) => (a.hostname < b.hostname ? -1 : a.hostname > b.hostname ? 1 : ia < ib ? -1 : ia > ib ? 1 : 0),
  );
  // The fleet's other endpoints follow, in the same order of names. They have no collection here.
  const others = input.endpoints
    .filter((e) => !used.has(e.id))
    .sort((a, b) => (a.hostname < b.hostname ? -1 : a.hostname > b.hostname ? 1 : a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const endpointsOutside = others.length;
  // Several endpoints can have one host name (a client that was enrolled again): the start of the id tells them apart.
  const nameCount = new Map<string, number>();
  for (const [, e] of endpoints) nameCount.set(e.hostname, (nameCount.get(e.hostname) ?? 0) + 1);
  if (!opts.onlyCaseEndpoints) for (const e of others) nameCount.set(e.hostname, (nameCount.get(e.hostname) ?? 0) + 1);
  const endpointNode = (id: string, e: { hostname: string; os: string; connected?: boolean }, inCase: boolean) => {
    const raw = (nameCount.get(e.hostname) ?? 0) > 1 ? `${e.hostname} ${id.slice(0, 4)}` : e.hostname;
    return add({
      id: nodeId("endpoint", id),
      kind: "endpoint",
      entityId: id,
      label: short(raw),
      raw,
      column: 0,
      inCase,
      card:
        e.connected === undefined
          ? { fact: "", tone: "neutral" }
          : { pill: endpointTone(e.connected), fact: showText(e.os), tone: inCase && e.connected ? "ok" : "neutral" },
      name: `${e.hostname} ${e.os}`.toLowerCase(),
    });
  };
  for (const [id, e] of endpoints) endpointNode(id, e, true);
  if (!opts.onlyCaseEndpoints) for (const e of others) endpointNode(e.id, e, false);
  for (const c of collections) {
    const tone = collectionTone(c.status);
    const ring = ringTone(tone.tone);
    const id = nodeId("collection", c.id);
    add({
      id,
      kind: "collection",
      entityId: c.id,
      label: short(c.profile),
      raw: c.profile,
      column: 1,
      card: {
        pill: { ...tone, label: shortStatus(c.status) },
        fact: showText(shortProgress(c.stats, c.status)),
        tone: tone.tone,
      },
      ring,
      pulse: tone.pulse === true,
      attention: ring !== null,
      name: `${c.profile} ${c.endpoint_hostname ?? ""} ${tone.label}`.toLowerCase(),
    });
    link(nodeId("endpoint", c.endpoint_id), id, "collected_from");
  }

  // Evidence, folded when a parent has many.
  const evidence = [...input.evidence].sort(byTime((e) => e.added_at, (e) => e.id));
  const children = new Map<string, EvidenceItem[]>();
  for (const ev of evidence) {
    const from = collectionForEvidence(ev.source, collections);
    const parent = from ? nodeId("collection", from.id) : caseNode;
    const list = children.get(parent);
    if (list) list.push(ev);
    else children.set(parent, [ev]);
  }
  const evidenceNode = (ev: EvidenceItem, extra: Partial<GNode> = {}) =>
    add({
      id: nodeId("evidence", ev.id),
      kind: "evidence",
      entityId: ev.id,
      label: named("evidence", ev.original_name),
      raw: ev.original_name,
      column: 2,
      card: { fact: [formatBytes(ev.size_bytes), showText(ev.sha256.slice(0, 8))].filter(Boolean).join(" · "), mono: true, tone: "neutral" },
      name: ev.original_name.toLowerCase(),
      hash: ev.sha256.toLowerCase(),
      ...extra,
    });
  // Parents in node order, so the evidence of one collection stays together.
  for (const parent of [caseNode, ...collections.map((c) => nodeId("collection", c.id))]) {
    const list = children.get(parent);
    if (!list) continue;
    const edgeKind = parent === caseNode ? "holds" : "produced";
    if (list.length <= threshold) {
      for (const ev of list) {
        evidenceNode(ev);
        link(parent, nodeId("evidence", ev.id), edgeKind);
      }
      continue;
    }
    const gid = groupId(parent);
    if (expanded.has(gid)) {
      list.forEach((ev, i) => {
        evidenceNode(ev, { groupId: gid, anchors: i === 0 ? [gid] : [] });
        link(parent, nodeId("evidence", ev.id), edgeKind);
      });
      continue;
    }
    const members = list.map((ev) => nodeId("evidence", ev.id));
    add({
      id: gid,
      kind: "group",
      entityId: gid,
      label: showText(`${list.length} evidence items`),
      column: 2,
      card: { fact: "Click to open", tone: "neutral" },
      count: list.length,
      members,
      parentId: parent,
      anchors: members,
      name: `${list.length} evidence items`,
    });
    for (const m of members) foldedInto.set(m, gid);
    link(parent, gid, edgeKind);
  }

  // Findings.
  const findings = [...input.findings].sort(byTime((f) => f.created_at, (f) => f.id));
  for (const f of findings) {
    const fid = nodeId("finding", f.id);
    const severity = f.severity ?? null;
    add({
      id: fid,
      kind: "finding",
      entityId: f.id,
      label: titled(f.title),
      raw: f.title,
      column: 3,
      card: { pill: severityTone(severity), fact: showText(certaintyTone(f.certainty ?? null).label), tone: severityTone(severity).tone },
      severity,
      certainty: f.certainty ?? null,
      attention: severity === "high" || severity === "critical",
      name: `${f.title} ${severity ?? ""}`.toLowerCase(),
    });
    let linked = false;
    for (const l of f.evidence ?? []) {
      const en = nodeId("evidence", l.evidence_id);
      const source = byId.has(en) ? en : foldedInto.get(en);
      if (source) {
        link(source, fid, "supports");
        linked = true;
      }
    }
    if (!linked) link(caseNode, fid, "records");
  }

  return { nodes, edges, byId, foldedInto, endpointsOutside };
}

// --- The model from the graph document ----------------------------------------------------

export interface DocInput {
  kase: CaseItem | null;
  /** The document of `GET /cases/{id}/graph`. Null until it has arrived. */
  doc: GraphDoc | null;
  /** The lists give a card a little more than the document does (progress, connection). They are optional. */
  collections?: Collection[];
  endpoints?: Endpoint[];
}

export interface DocOptions {
  view: GraphView;
  foldThreshold?: number;
  /** Ids of groups that are shown open. */
  expanded?: ReadonlySet<string>;
}

const TRAIL_COLUMNS: ColumnInfo[] = [
  { col: 0, title: "Endpoints", icon: "endpoint" },
  { col: 1, title: "Collections", icon: "collection" },
  { col: 2, title: "Evidence", icon: "evidence" },
  { col: 3, title: "Findings in graph", icon: "finding" },
];
const ACTIVITY_COLUMNS: ColumnInfo[] = [
  { col: 0, title: "Hosts", icon: "host" },
  { col: 1, title: "Accounts", icon: "account" },
  { col: 2, title: "Processes", icon: "process" },
  { col: 3, title: "Files", icon: "file" },
  { col: 4, title: "Addresses", icon: "address" },
  { col: 5, title: "Findings", icon: "finding" },
];
const ENTITY_WORD: Record<EntityKind, string> = { host: "Host", account: "Account", process: "Process", file: "File", address: "Address" };

/** The last part of a path, whichever slash it uses. */
export function baseName(path: string): string {
  const parts = path.split(/[\\/]/).filter((p) => p !== "");
  return parts.length > 0 ? parts[parts.length - 1] : path;
}

const attrWords = (attrs: Record<string, unknown> | null | undefined): string[] => {
  const out: string[] = [];
  if (attrs?.builtin === true) out.push("built-in");
  if (attrs?.domain_unknown === true) out.push("domain unknown");
  return out;
};

const timeOf = (n: GraphDocNode): string => n.at ?? n.first_seen ?? "";
const byNode = (a: GraphDocNode, b: GraphDocNode) => {
  const ta = timeOf(a);
  const tb = timeOf(b);
  return ta < tb ? -1 : ta > tb ? 1 : a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
};
const byLabel = (a: GraphDocNode, b: GraphDocNode) => (a.label < b.label ? -1 : a.label > b.label ? 1 : a.id < b.id ? -1 : a.id > b.id ? 1 : 0);

/** The card of a finding of the document. `column` is 3 in the trail and 5 in the Activity view. */
export function findingGNode(f: GraphDocNode, column: number): GNode {
  const severity = f.severity ?? null;
  return {
    id: f.id,
    kind: "finding",
    entityId: f.id.slice(f.id.indexOf(":") + 1),
    label: titled(f.label),
    raw: f.label,
    column,
    card: { pill: severityTone(severity), fact: showText(certaintyTone(f.certainty ?? null).label), tone: severityTone(severity).tone },
    severity,
    certainty: f.certainty ?? null,
    anchors: [],
    ring: null,
    pulse: false,
    attention: severity === "high" || severity === "critical",
    name: `${f.label} ${severity ?? ""} ${f.ref ?? ""} ${hostText(f) ?? ""}`.toLowerCase(),
    ref: f.ref ? f.ref.toLowerCase() : undefined,
    seen: spanOf(f.first_seen ?? f.at, f.last_seen ?? f.first_seen ?? f.at),
  };
}

const ENTITY_COLUMN: Record<EntityKind, number> = { host: 0, account: 1, process: 2, file: 3, address: 4 };
/** The column of a kind in the Activity view; the findings are in the last one. */
export const activityColumn = (kind: EntityKind | "finding"): number => (kind === "finding" ? 5 : ENTITY_COLUMN[kind]);

/** The card of a host, account, process, file or address of the document. */
export function entityGNode(e: GraphDocNode, kind: EntityKind): GNode {
  const text = kind === "process" || kind === "file" ? baseName(e.label) : e.label;
  const notes = attrWords(e.attrs);
  return {
    id: e.id,
    kind,
    entityKind: kind,
    entityId: e.id.slice(e.id.indexOf(":") + 1),
    label: named(kind, text),
    raw: e.label,
    column: ENTITY_COLUMN[kind],
    card: { fact: showText([ENTITY_WORD[kind], ...notes].join(" · ")), tone: "neutral" },
    anchors: [],
    ring: null,
    pulse: false,
    attention: false,
    name: `${e.label} ${kind}`.toLowerCase(),
    seen: spanOf(e.first_seen, e.last_seen ?? e.first_seen),
  };
}

/** A span of time from two RFC 3339 strings, in ms; null when the first is missing or unreadable. */
export function spanOf(from: string | null | undefined, to: string | null | undefined): { from: number; to: number } | null {
  const a = from ? Date.parse(from) : NaN;
  if (Number.isNaN(a)) return null;
  const b = to ? Date.parse(to) : NaN;
  return { from: a, to: Number.isNaN(b) ? a : Math.max(a, b) };
}

export function buildDocModel(input: DocInput, opts: DocOptions): GraphModel {
  const { kase, doc } = input;
  const view = opts.view;
  const columns = view === "trail" ? TRAIL_COLUMNS : ACTIVITY_COLUMNS;
  const nodes: GNode[] = [];
  const edges: GEdge[] = [];
  const byId = new Map<string, GNode>();
  const foldedInto = new Map<string, string>();
  const empty = (): GraphModel => ({ nodes: [], edges: [], byId, foldedInto, endpointsOutside: doc?.endpoints_outside ?? 0, view, columns, notice: null });
  if (view === "trail" ? !kase : !doc) return empty();
  const threshold = opts.foldThreshold ?? FOLD_THRESHOLD;
  const expanded = opts.expanded ?? new Set<string>();
  const dn = doc?.nodes ?? [];
  const de = doc?.edges ?? [];
  const lists = {
    collections: new Map((input.collections ?? []).map((c) => [c.id, c])),
    endpoints: new Map((input.endpoints ?? []).map((e) => [e.id, e])),
  };

  const add = (n: Omit<GNode, "anchors" | "ring" | "pulse" | "attention" | "raw"> & Partial<GNode>): GNode => {
    const node: GNode = { anchors: [], ring: null, pulse: false, attention: false, raw: n.label, ...n };
    nodes.push(node);
    byId.set(node.id, node);
    return node;
  };
  const pairs = new Set<string>();
  const link = (source: string, target: string, kind: string, role?: string, certainty?: string | null) => {
    const a = byId.get(source);
    const b = byId.get(target);
    if (!a || !b || source === target) return;
    // Combine only identical relationship types between the same ordered pair.
    const key = `${kind}:${source}>${target}:${role ?? ""}`;
    if (pairs.has(key)) return;
    pairs.add(key);
    const back = b.column < a.column;
    edges.push({ id: key, source, target, label: relationshipLabel(kind, role, certainty), kind, inferred: certainty === "inferred", from: back ? target : source, to: back ? source : target, reversed: back });
  };

  const findingNode = (f: GraphDocNode) => add(findingGNode(f, view === "trail" ? 3 : 5));

  if (view === "trail") {
    const k = kase!;
    const caseNode = nodeId("case", k.id);
    add({
      id: caseNode,
      kind: "case",
      entityId: k.id,
      label: short(k.title),
      raw: k.title,
      column: 0,
      card: { pill: caseTone(k.status), fact: showText(k.ref), mono: true, tone: caseTone(k.status).tone },
      name: `${k.ref} ${k.title}`.toLowerCase(),
      ref: k.ref.toLowerCase(),
    });
    const idOf = (n: GraphDocNode) => n.id.slice(n.id.indexOf(":") + 1);
    for (const e of dn.filter((n) => n.kind === "endpoint").sort(byLabel)) {
      const known = lists.endpoints.get(idOf(e));
      add({
        id: e.id,
        kind: "endpoint",
        entityId: idOf(e),
        label: short(e.label),
        raw: e.label,
        column: 0,
        inCase: true,
        card: known
          ? { pill: endpointTone(known.connected), fact: showText(e.os ?? known.os), tone: known.connected ? "ok" : "neutral" }
          : { fact: showText(e.os ?? ""), tone: "neutral" },
        name: `${e.label} ${e.os ?? ""}`.toLowerCase(),
      });
    }
    for (const c of dn.filter((n) => n.kind === "collection").sort(byNode)) {
      const status = c.status ?? "";
      const tone = collectionTone(status);
      const ring = ringTone(tone.tone);
      const known = lists.collections.get(idOf(c));
      add({
        id: c.id,
        kind: "collection",
        entityId: idOf(c),
        label: short(c.label),
        raw: c.label,
        column: 1,
        card: { pill: { ...tone, label: shortStatus(status) }, fact: known ? showText(shortProgress(known.stats, status)) : "", tone: tone.tone },
        ring,
        pulse: tone.pulse === true,
        attention: ring !== null,
        name: `${c.label} ${tone.label}`.toLowerCase(),
      });
    }
    // Evidence: under the collection that made it, or else under the case. Many under one parent fold into a group.
    const parentOf = new Map<string, string>();
    for (const e of de) if (e.kind === "produced") parentOf.set(e.target, e.source);
    const children = new Map<string, GraphDocNode[]>();
    for (const ev of dn.filter((n) => n.kind === "evidence").sort(byNode)) {
      const p = parentOf.get(ev.id);
      const parent = p && dn.some((n) => n.id === p) ? p : caseNode;
      const list = children.get(parent);
      if (list) list.push(ev);
      else children.set(parent, [ev]);
    }
    const evidenceNode = (ev: GraphDocNode, extra: Partial<GNode> = {}) => {
      const pill = analysisShortInfo(ev.status);
      const ring = pill ? ringTone(pill.tone) : null;
      return add({
        id: ev.id,
        kind: "evidence",
        entityId: idOf(ev),
        label: named("evidence", ev.label),
        raw: ev.label,
        column: 2,
        card: {
          pill: pill ?? undefined,
          fact: [formatBytes(ev.size_bytes ?? 0), showText((ev.sha256 ?? "").slice(0, 8))].filter(Boolean).join(" · "),
          mono: true,
          tone: pill && pill.tone !== "ok" ? pill.tone : "neutral",
        },
        ring,
        pulse: pill?.pulse === true,
        attention: ring !== null,
        name: ev.label.toLowerCase(),
        hash: (ev.sha256 ?? "").toLowerCase(),
        ...extra,
      });
    };
    const parents = [caseNode, ...dn.filter((n) => n.kind === "collection").sort(byNode).map((c) => c.id)];
    const holds: [string, string, string][] = [];
    for (const parent of parents) {
      const list = children.get(parent);
      if (!list) continue;
      const word = parent === caseNode ? "holds" : "produced";
      if (list.length <= threshold) {
        for (const ev of list) {
          evidenceNode(ev);
          holds.push([parent, ev.id, word]);
        }
        continue;
      }
      const gid = groupId(parent);
      if (expanded.has(gid)) {
        list.forEach((ev, i) => {
          evidenceNode(ev, { groupId: gid, anchors: i === 0 ? [gid] : [] });
          holds.push([parent, ev.id, word]);
        });
        continue;
      }
      const members = list.map((ev) => ev.id);
      add({
        id: gid,
        kind: "group",
        entityId: gid,
        label: showText(`${list.length} evidence items`),
        column: 2,
        card: { fact: "Click to open", tone: "neutral" },
        count: list.length,
        members,
        parentId: parent,
        anchors: members,
        name: `${list.length} evidence items`,
      });
      for (const m of members) foldedInto.set(m, gid);
      holds.push([parent, gid, word]);
    }
    for (const f of dn.filter((n) => n.kind === "finding").sort(byNode)) findingNode(f);
    // Edges, now that every node exists.
    for (const e of de) if (e.kind === "collected_from") link(e.source, e.target, e.kind, e.role, e.certainty);
    for (const [parent, child, kind] of holds) link(parent, child, kind);
    const supported = new Set<string>();
    for (const e of de) {
      if (e.kind !== "supports") continue;
      const source = byId.has(e.source) ? e.source : foldedInto.get(e.source);
      if (source && byId.has(e.target)) {
        link(source, e.target, e.kind, e.role, e.certainty);
        supported.add(e.target);
      }
    }
    for (const f of dn.filter((n) => n.kind === "finding")) if (!supported.has(f.id)) link(caseNode, f.id, "records");
    for (const e of de) {
      if (relationshipLabel(e.kind) === UNKNOWN_RELATION) link(foldedInto.get(e.source) ?? e.source, foldedInto.get(e.target) ?? e.target, e.kind);
    }
  } else {
    const ents = dn.filter((n) => n.kind === "entity" && n.entity_kind !== undefined && isEntityKind(n.entity_kind));
    for (const kind of ENTITY_KINDS) {
      for (const e of ents.filter((n) => n.entity_kind === kind).sort(byLabel)) add(entityGNode(e, kind));
    }
    for (const f of dn.filter((n) => n.kind === "finding").sort(byNode)) findingNode(f);
    for (const e of de) link(e.source, e.target, e.kind, e.role, e.certainty);
  }

  const notice =
    doc && doc.truncated ? `Showing the ${doc.nodes.length} most connected items of ${doc.nodes.length + doc.dropped_nodes}` : null;
  return { nodes, edges, byId, foldedInto, endpointsOutside: doc?.endpoints_outside ?? 0, view, columns, notice };
}

