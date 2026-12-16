/**
 * The Hosts overview: one row for each host of the case, built from the graph document only.
 *
 * A row says which finding on the host is the worst, how many findings there are by severity, and when the host
 * was first and last seen in the evidence (UTC). Findings that name no host (or a host that the server left out of the
 * document) are counted in a row of their own, so the rows always add up to every finding of the document.
 *
 * Links between hosts are derived, and say so. No edge of the document joins two hosts. What the evidence does
 * show is one thing seen on both: an account that logged on to both, or an address that one host received and a
 * process of the other connected to. A link names that thing. It shows that a link exists, not which way anything
 * moved or why; it is never called lateral movement. Built-in accounts (LocalSystem and the like) are on every host
 * and make no link. A thing that is on more than `MAX_PAIR_HOSTS` hosts makes no pairs; it is listed as wide.
 */
import type { GraphDoc, GraphDocEdge, GraphDocNode } from "../api";
import type { Tone } from "../tone";

export type SevKey = "critical" | "high" | "medium" | "low" | "info" | "unrated";
export const SEV_ORDER: readonly SevKey[] = ["critical", "high", "medium", "low", "info", "unrated"];
export const RANK_OF: Record<SevKey, number> = { critical: 5, high: 4, medium: 3, low: 2, info: 1, unrated: 0 };

export const sevKey = (s: string | null | undefined): SevKey => (s && s in RANK_OF && s !== "unrated" ? (s as SevKey) : "unrated");
/** The tone of a severity, from the one map: info and low neutral, medium wait, high bad, critical critical. */
export const SEV_TONE: Record<SevKey, Tone> = { critical: "critical", high: "bad", medium: "wait", low: "neutral", info: "neutral", unrated: "neutral" };

/** More than this many hosts for one account or address: no pairs are drawn. */
export const MAX_PAIR_HOSTS = 6;
/** At most this many links are kept (the strongest first); the count of all of them is in `linkTotal`. */
export const MAX_LINKS = 200;

export interface WorstFinding {
  /** The graph id, `finding:<uuid>`. */
  id: string;
  entityId: string;
  ref: string | null;
  title: string;
  severity: SevKey;
}

export interface HostRow {
  /** The graph id of the host, `entity:<uuid>`. */
  id: string;
  entityId: string;
  label: string;
  counts: Record<SevKey, number>;
  findings: number;
  /** The sum of the event counts of its findings. */
  events: number;
  worst: WorstFinding | null;
  firstSeen: string | null;
  lastSeen: string | null;
  /** Findings with the host-differs flag. */
  mismatch: number;
  /** How many other hosts it is linked to. */
  links: number;
  /** Its findings in time order (the first `MAX_MARKS`). */
  marks: HostMark[];
}

/** One finding on a host, for the small timeline under the rows: when it was first seen, and how serious it is. */
export interface HostMark {
  /** Milliseconds since 1970 (UTC). */
  t: number;
  sev: SevKey;
  /** The graph id of the finding, `finding:<uuid>`. */
  id: string;
}
/** At most this many marks are kept for a host (the rest are in `findings`). */
export const MAX_MARKS = 200;

export interface NoHostRow {
  counts: Record<SevKey, number>;
  findings: number;
  events: number;
  worst: WorstFinding | null;
}

export interface LinkVia {
  id: string;
  kind: "account" | "address";
  label: string;
  certainty: "observed" | "inferred" | "possible";
}
export interface HostLink {
  evidence?: import("../graphApi").EvidenceLink[];
  /** Graph ids of the two hosts, in the order of the rows. */
  a: string;
  b: string;
  via: LinkVia[];
  /** Weakest certainty across every assertion supporting this link. */
  certainty: "observed" | "inferred" | "possible";
}
/** Host links are undirected and are derived from shared entities in the log edges. */
export function hostLinkLabel(link: HostLink): string {
  const account = link.via.some((v) => v.kind === "account");
  const address = link.via.some((v) => v.kind === "address");
  if (!account && !address) return "unknown relation";
  const via = account && address ? "account and address" : account ? "account" : "address";
  return `shares ${via} (${link.certainty === "observed" ? "log" : link.certainty})`;
}

export interface WideEntity {
  id: string;
  kind: "account" | "address";
  label: string;
  hosts: number;
}

export interface HostOverview {
  rows: HostRow[];
  noHost: NoHostRow | null;
  links: HostLink[];
  linkTotal: number;
  wide: WideEntity[];
  totals: { hosts: number; findings: number; hostsWithFindings: number };
}

const emptyCounts = (): Record<SevKey, number> => ({ critical: 0, high: 0, medium: 0, low: 0, info: 0, unrated: 0 });
const idOf = (nodeId: string) => nodeId.slice(nodeId.indexOf(":") + 1);
const earlier = (a: string | null, b: string | null) => (a === null ? b : b === null ? a : Date.parse(b) < Date.parse(a) ? b : a);
const later = (a: string | null, b: string | null) => (a === null ? b : b === null ? a : Date.parse(b) > Date.parse(a) ? b : a);

/** Worse first: severity, then more events, then the older first time, then the ref. */
const worseThan = (a: GraphDocNode, b: GraphDocNode | null): boolean => {
  if (b === null) return true;
  const ra = RANK_OF[sevKey(a.severity)];
  const rb = RANK_OF[sevKey(b.severity)];
  if (ra !== rb) return ra > rb;
  if ((a.count ?? 0) !== (b.count ?? 0)) return (a.count ?? 0) > (b.count ?? 0);
  return (a.ref ?? a.id) < (b.ref ?? b.id);
};

const worstOf = (f: GraphDocNode | null): WorstFinding | null =>
  f ? { id: f.id, entityId: idOf(f.id), ref: f.ref ?? null, title: f.label, severity: sevKey(f.severity) } : null;

export function buildHostOverview(doc: GraphDoc): HostOverview {
  const byId = new Map(doc.nodes.map((n) => [n.id, n]));
  const hosts = doc.nodes.filter((n) => n.kind === "entity" && n.entity_kind === "host");
  const hostIds = new Set(hosts.map((h) => h.id));
  const findings = doc.nodes.filter((n) => n.kind === "finding");

  type Acc = { marks: HostMark[]; counts: Record<SevKey, number>; n: number; events: number; worst: GraphDocNode | null; first: string | null; last: string | null; mismatch: number };
  const fresh = (): Acc => ({ marks: [], counts: emptyCounts(), n: 0, events: 0, worst: null, first: null, last: null, mismatch: 0 });
  const acc = new Map<string, Acc>(hosts.map((h) => [h.id, { ...fresh(), first: h.first_seen ?? null, last: h.last_seen ?? null }]));
  const none = fresh();
  let noneUsed = false;
  for (const f of findings) {
    // The host is matched by its id: two hosts can have the same name.
    const hid = f.host?.id ? `entity:${f.host.id}` : null;
    const a = hid !== null && hostIds.has(hid) ? acc.get(hid)! : none;
    if (a === none) noneUsed = true;
    a.counts[sevKey(f.severity)] += 1;
    a.n += 1;
    a.events += f.count ?? 0;
    if (worseThan(f, a.worst)) a.worst = f;
    a.first = earlier(a.first, f.first_seen ?? f.at ?? null);
    a.last = later(a.last, f.last_seen ?? f.first_seen ?? f.at ?? null);
    if (f.host_mismatch) a.mismatch += 1;
    const t = Date.parse(f.first_seen ?? f.at ?? "");
    if (!Number.isNaN(t) && a.marks.length < MAX_MARKS) a.marks.push({ t, sev: sevKey(f.severity), id: f.id });
  }

  // --- links ---
  type Support = { certainty: HostLink["certainty"]; evidence: import("../graphApi").EvidenceLink[] };
  function combine(a: Support, b: Support): Support {
    const levels = [a.certainty, b.certainty];
    return { certainty: levels.includes("possible") ? "possible" : levels.includes("inferred") ? "inferred" : "observed",
      evidence: [...a.evidence, ...b.evidence] };
  }
  const support = (e: GraphDocEdge): Support => ({
    certainty: e.certainty === "possible" || e.certainty === "inferred" ? e.certainty : "observed",
    evidence: [...(e.presentation?.evidence ?? [])],
  });
  type SupportByHost = Map<string, Map<string, Support>>;
  const hostsOf: SupportByHost = new Map();
  const procHost: SupportByHost = new Map();
  const touch = (index: SupportByHost, entityId: string, hostId: string, value: Support) => {
    let m = index.get(entityId);
    if (!m) index.set(entityId, (m = new Map()));
    const prior = m.get(hostId);
    m.set(hostId, prior ? combine(prior, value) : value);
  };
  for (const e of doc.edges) if (e.kind === "ran_on" && hostIds.has(e.target)) touch(procHost, e.source, e.target, support(e));
  for (const e of doc.edges) {
    const src = byId.get(e.source);
    if (e.kind === "logged_on_to" && src?.entity_kind === "account" && hostIds.has(e.target)) touch(hostsOf, e.source, e.target, support(e));
    else if (e.kind === "connected_from" && src?.entity_kind === "address" && hostIds.has(e.target)) touch(hostsOf, e.source, e.target, support(e));
    else if (e.kind === "connected_to" && byId.get(e.target)?.entity_kind === "address") {
      for (const [host, value] of procHost.get(e.source) ?? []) touch(hostsOf, e.target, host, combine(value, support(e)));
    }
  }
  const pairs = new Map<string, HostLink>();
  const wide: WideEntity[] = [];
  const entityIds = [...hostsOf.keys()].sort();
  for (const id of entityIds) {
    const n = byId.get(id);
    if (!n || (n.entity_kind !== "account" && n.entity_kind !== "address")) continue;
    if (n.attrs && (n.attrs as Record<string, unknown>).builtin === true) continue;
    const hs = hostsOf.get(id)!;
    if (hs.size < 2) continue;
    const kind = n.entity_kind;
    if (hs.size > MAX_PAIR_HOSTS) {
      wide.push({ id, kind, label: n.label, hosts: hs.size });
      continue;
    }
    const list = [...hs.keys()].sort();
    for (let i = 0; i < list.length; i++) {
      for (let j = i + 1; j < list.length; j++) {
        const key = `${list[i]}|${list[j]}`;
        const { certainty, evidence } = combine(hs.get(list[i])!, hs.get(list[j])!);
        const via: LinkVia = { id, kind, label: n.label, certainty };
        const cur = pairs.get(key);
        if (cur) {
          cur.via.push(via);
          if (certainty === "possible" || cur.certainty === "observed") cur.certainty = certainty;
          if (evidence.length) (cur.evidence ??= []).push(...evidence);
        } else pairs.set(key, { a: list[i], b: list[j], via: [via], certainty, ...(evidence.length ? { evidence } : {}) });
      }
    }
  }

  // --- rows ---
  const rows: HostRow[] = hosts.map((h) => {
    const a = acc.get(h.id)!;
    return {
      id: h.id,
      entityId: idOf(h.id),
      label: h.label,
      counts: a.counts,
      findings: a.n,
      events: a.events,
      worst: worstOf(a.worst),
      firstSeen: a.first,
      lastSeen: a.last,
      mismatch: a.mismatch,
      links: 0,
      marks: a.marks.sort((x, y) => x.t - y.t || (x.id < y.id ? -1 : 1)),
    };
  });
  rows.sort(
    (x, y) =>
      RANK_OF[y.worst?.severity ?? "unrated"] - RANK_OF[x.worst?.severity ?? "unrated"] ||
      (y.worst ? 1 : 0) - (x.worst ? 1 : 0) ||
      y.findings - x.findings ||
      (x.label < y.label ? -1 : x.label > y.label ? 1 : x.id < y.id ? -1 : 1),
  );
  const pos = new Map(rows.map((r, i) => [r.id, i]));
  const all = [...pairs.values()]
    .map((l) => ((pos.get(l.a) ?? 0) <= (pos.get(l.b) ?? 0) ? l : { ...l, a: l.b, b: l.a }))
    .sort((x, y) => y.via.length - x.via.length || (pos.get(x.a) ?? 0) - (pos.get(y.a) ?? 0) || (pos.get(x.b) ?? 0) - (pos.get(y.b) ?? 0));
  const links = all.slice(0, MAX_LINKS);
  const rowOf = new Map(rows.map((r) => [r.id, r]));
  const partners = new Map<string, Set<string>>();
  for (const l of all) {
    (partners.get(l.a) ?? partners.set(l.a, new Set()).get(l.a)!).add(l.b);
    (partners.get(l.b) ?? partners.set(l.b, new Set()).get(l.b)!).add(l.a);
  }
  for (const [id, s] of partners) {
    const r = rowOf.get(id);
    if (r) r.links = s.size;
  }

  return {
    rows,
    noHost: noneUsed ? { counts: none.counts, findings: none.n, events: none.events, worst: worstOf(none.worst) } : null,
    links,
    linkTotal: all.length,
    wide,
    totals: { hosts: rows.length, findings: findings.length, hostsWithFindings: rows.filter((r) => r.findings > 0).length },
  };
}

/**
 * Which view a case opens on, once its graph has arrived.
 * The Hosts overview when findings sit on two or more hosts: it says which machine to look at first, and how the
 * machines are linked, in one screen. With one host (or none) it would be one row or an empty page, so the case
 * opens on the Evidence trail, as before. A person's own choice of view is never overridden.
 */
export function defaultViewFor(o: HostOverview): "hosts" | "trail" {
  return o.totals.hostsWithFindings >= 2 ? "hosts" : "trail";
}

const pad = (n: number) => String(n).padStart(2, "0");
const day = (d: Date) => `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;
const clock = (d: Date) => `${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;

/** "2021-11-03 08:15 to 08:21" (UTC, to the minute; the view says so once and the title holds the exact time). Empty when there is no time. */
export function formatSpan(first: string | null, last: string | null): string {
  const a = first ? new Date(first) : null;
  const b = last ? new Date(last) : null;
  const ok = (d: Date | null): d is Date => d !== null && !Number.isNaN(d.getTime());
  const from = ok(a) ? a : ok(b) ? b : null;
  if (from === null) return "";
  const to = ok(b) ? b : from;
  const start = `${day(from)} ${clock(from)}`;
  if (clock(from) === clock(to) && day(from) === day(to)) return start;
  return day(from) === day(to) ? `${start} to ${clock(to)}` : `${start} to ${day(to)} ${clock(to)}`;
}
