/**
 * Development only: a made-up case on the dev server and the preview server, so that a case too big to make by hand
 * can be looked at in the real portal. It answers the case routes for the case id `mock-huge` and passes everything else
 * to the proxy (the real stack). It is a plugin of `vite dev` and `vite preview`: `vite build` never runs it, and nothing
 * of it is in the bundle. Turn it on with FARTEX_DEV_MOCK=1.
 */
import type { Connect, Plugin } from "vite";
import type { GraphDoc, GraphDocNode } from "./src/api.ts";
import { mockDoc, SPEC_BIG, type MockSpec } from "./src/graph/mockDoc.ts";
import { createAiMock, type AiReq } from "./devmockAi.ts";
import { createReachMock, type ReachMockRequest } from "./devmockReach.ts";

const now = "2026-12-12T17:00:00.000Z";

interface MockCase {
  id: string;
  ref: string;
  title: string;
  doc: GraphDoc;
  findings: GraphDocNode[];
  byId: Map<string, GraphDocNode>;
  timeline: Record<string, unknown>[];
  evidence: Record<string, unknown>[];
  ai: ReturnType<typeof createAiMock> | null;
}

const CHANNELS: [string, number][] = [["Security", 4688], ["Security", 4624], ["System", 7045], ["Security", 1102], ["Microsoft-Windows-Sysmon/Operational", 1], ["Security", 4672]];

/** One case: a graph document, its findings, a timeline of `timeline` items spread over the findings, and the evidence of the document. */
function makeCase(id: string, ref: string, title: string, spec: MockSpec, timeline: number, ai: boolean): MockCase {
  const doc = mockDoc(spec);
  doc.case_id = id;
  const findings = doc.nodes.filter((n) => n.kind === "finding");
  const byId = new Map(doc.nodes.map((n) => [n.id, n]));
  const evNodes = doc.nodes.filter((n) => n.kind === "evidence");
  const evOf = new Map<string, string>();
  for (const e of doc.edges) if (e.kind === "supports") evOf.set(e.target, e.source.slice("evidence:".length));
  const items: Record<string, unknown>[] = [];
  const per = Math.floor(timeline / Math.max(1, findings.length));
  const extra = timeline - per * findings.length;
  findings.forEach((f, i) => {
    const n = per + (i < extra ? 1 : 0);
    f.count = n;
    const a = Date.parse(f.first_seen ?? now);
    const b = Math.max(a + 1000, Date.parse(f.last_seen ?? now));
    for (let k = 0; k < n; k++) {
      const [channel, eventId] = CHANNELS[(i + k) % CHANNELS.length];
      items.push({
        id: 0,
        finding_id: f.id.slice("finding:".length),
        evidence_id: evOf.get(f.id) ?? "ev",
        channel,
        event_id: eventId,
        record_id: 1000 + k * 7 + i,
        record_id_text: String(1000 + k * 7 + i),
        happened_at: new Date(a + Math.floor(((b - a) * k) / Math.max(1, n))).toISOString(),
        time_as_claimed: null,
        fields: { NewProcessName: "C:\\Windows\\System32\\cmd.exe" },
        finding_ref: f.ref,
        finding_title: f.label,
        severity: f.severity,
        host: f.host ?? null,
        host_display: f.host_display ?? null,
      });
    }
  });
  items.sort((x, y) => String(x.happened_at).localeCompare(String(y.happened_at)));
  items.forEach((x, i) => (x.id = i + 1));
  const evidence = evNodes.map((e, i) => ({
    id: e.id.slice("evidence:".length),
    case_id: id,
    sha256: e.sha256,
    size_bytes: e.size_bytes,
    kind: "event_log",
    original_name: e.label,
    source: null,
    added_at: now,
    added_by: "operator",
    display_kind: "event_log",
    event_log: true,
    analysis: { status: "done", message: "", findings: findings.filter((f) => evOf.get(f.id) === e.id.slice("evidence:".length)).length, run_id: null },
    _i: i,
  }));
  const first = (list: GraphDocNode[], i: number) => list[i % Math.max(1, list.length)];
  const hosts = doc.nodes.filter((n) => n.kind === "entity" && n.entity_kind === "host");
  const aiMock = ai
    ? createAiMock({
        id,
        findings: findings.slice(0, 4).map((f) => ({ id: f.id.slice("finding:".length), ref: f.ref ?? "", title: f.label })),
        host: { id: first(hosts, 0).id.slice("entity:".length), label: first(hosts, 0).label },
        host2: { id: first(hosts, 1).id.slice("entity:".length), label: first(hosts, 1).label },
        evidence: { id: evNodes.length > 0 ? evNodes[0].id.slice("evidence:".length) : "ev", name: evNodes[0]?.label ?? "Security.evtx" },
      })
    : null;
  return { id, ref, title, doc, findings, byId, timeline: items, evidence, ai: aiMock };
}

const REACH_CASE = "mock-reach";
const reach = createReachMock(REACH_CASE);
const CASES: MockCase[] = [
  makeCase("mock-huge", "C-9999", "Mock: 60 hosts, 740 findings, 6,000 timeline items (made-up data)", SPEC_BIG, 6000, false),
  makeCase("mock-ai", "C-9998", "Mock: lateral movement, with an AI investigation (made-up data)", { hosts: 2, accounts: 5, processes: 10, files: 6, addresses: 4, findings: 4, evidence: 3, seed: 5 }, 40, true),
  makeCase(REACH_CASE, "C-9997", "Mock: guided collection (made-up data)", { hosts: 2, accounts: 5, processes: 10, files: 6, addresses: 4, findings: 4, evidence: 3, seed: 13 }, 40, false),
];
export const caseOf = (id: string) => CASES.find((c) => c.id === id);
const findingOwner = (fid: string) => CASES.find((c) => c.byId.has(`finding:${fid}`));
const entityOwner = (eid: string) => CASES.find((c) => c.byId.has(`entity:${eid}`));

const kaseOf = (c: MockCase) => ({ id: c.id, ref: c.ref, title: c.title, status: "open", created_by: "x", created_by_name: "operator", created_at: now, updated_at: now });

const asFinding = (c: MockCase, f: GraphDocNode) => ({
  id: f.id.slice("finding:".length),
  case_id: c.id,
  title: f.label,
  severity: f.severity,
  certainty: "observed",
  summary: `Rule matched: ${f.label}`,
  created_by: "detect",
  created_at: now,
  evidence: [],
  ref: f.ref,
  kind: "rule_match",
  rule_id: "00000000-0000-0000-0000-000000000000",
  tactics: ["execution"],
  techniques: ["T1059"],
  host: f.host ?? null,
  host_mismatch: !!f.host_mismatch,
  first_seen: f.first_seen,
  last_seen: f.last_seen,
  occurrence_count: f.count ?? 0,
});

const occurrences = (f: GraphDocNode, n: number) =>
  Array.from({ length: n }, (_, i) => ({
    id: i + 1,
    finding_id: f.id.slice(8),
    evidence_id: "ev",
    channel: "Security",
    event_id: 4688,
    record_id: 1000 + i,
    record_id_text: String(1000 + i),
    happened_at: f.first_seen,
    time_as_claimed: null,
    fields: { NewProcessName: "C:\\Windows\\System32\\cmd.exe" },
  }));

type Res = Parameters<Connect.NextHandleFunction>[1];

function send(res: Res, body: unknown, status = 200) {
  res.statusCode = status;
  res.setHeader("content-type", "application/json");
  res.setHeader("cache-control", "no-store");
  res.end(JSON.stringify(body));
}

const TIMELINE_PAGE = 500;

const handle: Connect.NextHandleFunction = (req, res, next) => {
  const url = new URL((req as unknown as { url?: string }).url ?? "/", "http://x");
  const p = url.pathname;
  const method = (req as unknown as { method?: string }).method ?? "GET";
  const ai = CASES.find((c) => c.ai)?.ai ?? null;
  const areq = req as unknown as AiReq;
  if (p === "/__mock/scenario") return ai?.handle(method, "__mock/scenario", url, areq, res) ? undefined : next();
  const reachReq = req as unknown as ReachMockRequest;
  if (p === "/__mock/reach") return reach.handle(method, "__mock/reach", url, reachReq, res) ? undefined : next();
  if (!p.startsWith("/api/v1/")) return next();
  const rest = p.slice("/api/v1/".length);
  // With FARTEX_DEV_MOCK=session the mock also signs the person in and says the server is ready, so that the portal can be
  // looked at with no stack behind it (for a screenshot or a layout check). Never in a build.
  if (SESSION && method === "GET" && rest === "session") return send(res, { operator: reach.operator(), expires_at: "2099-01-01T00:00:00Z" });
  if (SESSION && method === "GET" && rest === "cases") return send(res, { items: CASES.map(kaseOf) });
  if (SESSION && method === "GET" && rest === "status")
    return send(res, { version: "dev-mock", profile: "dev", database: "ok", schema_version: 13, model: "not configured", started_at: "2026-01-01T00:00:00Z", ready: true });
  // The investigator: the model status, and the routes of the case that has one.
  if (ai && (rest === "model" || rest.startsWith("investigations/"))) {
    if (ai.handle(method, rest, url, areq, res)) return;
  }
  const cm = /^cases\/([^/]+)(?:\/(.*))?$/.exec(rest);
  const c = cm ? caseOf(cm[1]) : undefined;
  if (c && cm) {
    const sub = cm[2] ?? "";
    if (c.id === REACH_CASE && reach.handle(method, rest, url, reachReq, res)) return;
    if (c.ai && c.ai.handle(method, rest, url, areq, res)) return;
    if (sub === "") return send(res, kaseOf(c));
    if (sub === "evidence") return send(res, { items: c.evidence });
    if (sub === "collections") return send(res, { items: [] });
    if (method === "GET" && (sub === "collection-targets" || sub === "reach-requests")) return send(res, { items: [] });
    if (sub === "findings") return send(res, { items: c.findings.map((f) => asFinding(c, f)), next_cursor: null, search_capped: false });
    if (sub === "graph") {
      res.setHeader("etag", '"g1-0-1"');
      return send(res, c.doc);
    }
    if (sub === "timeline") {
      const from = Number(url.searchParams.get("cursor") ?? 0) || 0;
      const items = c.timeline.slice(from, from + TIMELINE_PAGE);
      return send(res, { items, next_cursor: from + TIMELINE_PAGE < c.timeline.length ? String(from + TIMELINE_PAGE) : null });
    }
    // A case with no investigator: no runs and no notes.
    if (sub === "investigations" && method === "GET") return send(res, { items: [], next_cursor: null });
    if (sub === "notes") return send(res, { items: [], next_cursor: null });
    if (sub === "detection") return send(res, { engine: null, runs: [], waiting: [] });
    if (sub === "events") {
      res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-store" });
      res.write(": mock\n\n");
      return; // held open
    }
    return next();
  }
  const f = /^findings\/(.+)$/.exec(rest);
  if (f) {
    const c2 = findingOwner(f[1]);
    const n = c2?.byId.get(`finding:${f[1]}`);
    if (!c2 || !n) return next(); // not one of the mock ids: the real stack answers
    return send(res, { ...asFinding(c2, n), rule_authors: ["Made up"], rule_references: [], entities: [], hosts: n.host ? [n.host] : [], evidence_item: null, run_status: "done", occurrences: { items: occurrences(n, Math.min(50, n.count ?? 0)), next_cursor: null } });
  }
  const e = /^entities\/(.+)$/.exec(rest);
  if (e) {
    const c2 = entityOwner(e[1]);
    const n = c2?.byId.get(`entity:${e[1]}`);
    if (!c2 || !n) return next(); // not one of the mock ids: the real stack answers
    const { doc, byId } = c2;
    const mine = doc.edges.filter((x) => x.source === n.id || x.target === n.id);
    const fl = mine.filter((x) => x.kind === "involves" && x.target === n.id).map((x) => byId.get(x.source)!).filter(Boolean);
    const nb = mine.filter((x) => x.kind !== "involves");
    return send(res, {
      id: e[1],
      case_id: c2.id,
      kind: n.entity_kind,
      display: n.label,
      attrs: n.attrs ?? {},
      first_seen: n.first_seen,
      last_seen: n.last_seen,
      findings: { items: fl.slice(0, 50).map((x) => ({ id: x.id.slice(8), ref: x.ref, title: x.label, severity: x.severity, certainty: "observed", roles: ["host"], created_at: now })), next_cursor: null, total: fl.length },
      neighbours: {
        items: nb.slice(0, 100).map((x) => {
          const other = byId.get(x.source === n.id ? x.target : x.source)!;
          return { edge_id: x.id, edge_kind: x.kind, direction: x.source === n.id ? "out" : "in", certainty: x.certainty ?? "observed", count: x.count ?? 1, first_seen: x.first_seen, last_seen: x.last_seen, entity: { id: other.id.slice(7), kind: other.entity_kind, display: other.label } };
        }),
        next_cursor: null,
        total: nb.length,
      },
    });
  }
  return next();
};

let SESSION = false;

/** `session`: also answer the session and the status routes (see the handler). */
export function mockApi(o: { session?: boolean } = {}): Plugin {
  SESSION = o.session === true;
  return {
    name: "fartex-dev-mock",
    configureServer: (s) => void s.middlewares.use(handle),
    configurePreviewServer: (s) => void s.middlewares.use(handle),
  };
}
