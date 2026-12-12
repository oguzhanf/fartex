/** Small builders for tests. Not part of the app bundle. */
import type { CaseItem, Collection, Endpoint, EvidenceItem, Finding, GraphDoc, GraphDocEdge, GraphDocNode } from "./api";

export const kase = (extra: Partial<CaseItem> = {}): CaseItem => ({
  id: "case-1",
  ref: "C-0001",
  title: "Phishing on finance",
  status: "open",
  created_at: "2026-12-12T08:00:00Z",
  ...extra,
});

export const endpoint = (id: string, extra: Partial<Endpoint> = {}): Endpoint => ({
  id,
  hostname: `host-${id}`,
  os: "windows",
  last_seen_at: "2026-12-12T09:00:00Z",
  connected: true,
  ...extra,
});

export const collection = (id: string, endpointId: string, extra: Partial<Collection> = {}): Collection => ({
  id,
  case_id: "case-1",
  endpoint_id: endpointId,
  endpoint_hostname: `host-${endpointId}`,
  profile: "triage-windows",
  status: "done",
  flow_id: `flow-${id}`,
  requested_at: "2026-12-12T08:10:00Z",
  ...extra,
});

export const evidence = (id: string, extra: Partial<EvidenceItem> = {}): EvidenceItem => ({
  id,
  case_id: "case-1",
  sha256: (id + "0".repeat(64)).slice(0, 64),
  size_bytes: 1024,
  kind: "file",
  original_name: `file-${id}.log`,
  source: null,
  added_at: "2026-12-12T08:30:00Z",
  added_by: "operator",
  ...extra,
});

export const finding = (id: string, evidenceIds: string[] = [], extra: Partial<Finding> = {}): Finding => ({
  id,
  case_id: "case-1",
  title: `Finding ${id}`,
  severity: "medium",
  certainty: "observed",
  summary: "Something happened.",
  created_at: "2026-12-12T09:30:00Z",
  evidence: evidenceIds.map((e) => ({ evidence_id: e })),
  ...extra,
});

// --- The demo cases ---------------------------------------------------------
// One source for the tests, the routing checks and the preview server that the
// screenshots come from. Nothing here is in the app bundle.

export interface DemoCase {
  kase: CaseItem;
  collections: Collection[];
  evidence: EvidenceItem[];
  findings: Finding[];
}

const iso = (m: number) => new Date(Date.UTC(2026, 11, 12, 8, 0, 0) + m * 60000).toISOString();
const hex = (i: number) => (i.toString(16).padStart(8, "0") + "abcdef0123456789".repeat(4)).slice(0, 64);
const NAMES = [
  "Security.evtx", "System.evtx", "Application.evtx", "Microsoft-Windows-PowerShell%4Operational.evtx", "NTUSER.DAT", "UsrClass.dat",
  "Amcache.hve", "SYSTEM", "SOFTWARE", "SAM", "POWERSHELL.EXE-A1B2C3D4.pf", "WINWORD.EXE-5F6A7B8C.pf", "CMD.EXE-0D1E2F3A.pf",
  "ConsoleHost_history.txt", "Chrome-History.sqlite", "Firefox-places.sqlite", "hosts", "setupapi.dev.log", "$MFT", "autoruns.csv",
];

/** The three endpoints of the small case. */
export const DEMO_SMALL_ENDPOINTS: Endpoint[] = [
  { id: "ep1", hostname: "FIN-LAPTOP-07", os: "windows", last_seen_at: iso(150), connected: true },
  { id: "ep2", hostname: "build-srv-02", os: "linux", last_seen_at: iso(149), connected: true },
  { id: "ep3", hostname: "HR-DESKTOP-14", os: "windows", last_seen_at: iso(20), connected: false },
];
const LARGE_HOSTS = ["DC-PRIMARY-01", "DC-REPLICA-02", "SQL-PROD-03", "SQL-PROD-04", "WEB-FRONT-05", "WEB-FRONT-06", "FILE-SRV-07", "BACKUP-08", "JUMP-HOST-09", "MAIL-GW-10", "PRINT-SRV-11", "DEV-BOX-12"];
/** The twelve endpoints of the large case: nine of them have a collection. */
export const DEMO_LARGE_ENDPOINTS: Endpoint[] = LARGE_HOSTS.map((h, i) => ({
  id: `xe${i}`,
  hostname: h,
  os: i % 3 === 2 ? "linux" : "windows",
  last_seen_at: iso(300 - i),
  connected: i % 4 !== 3,
}));
/** The fleet of the case with many endpoints, `n` of them, and the three that have a collection. */
export const demoFleet = (n: number): Endpoint[] =>
  Array.from({ length: n }, (_, i) => ({
    id: `fl${String(i).padStart(3, "0")}`,
    hostname: `FLEET-${String(i + 1).padStart(3, "0")}`,
    os: i % 5 === 4 ? "linux" : "windows",
    last_seen_at: iso(400 - i),
    connected: i % 3 !== 2,
  }));
export const DEMO_FLEET_WITH_COLLECTIONS = [6, 18, 30];

function small(): DemoCase {
  const kase: CaseItem = { id: "case-1", ref: "C-0001", title: "Phishing on finance", status: "open", created_at: iso(0) };
  const collections: Collection[] = [
    { id: "co1", case_id: "case-1", endpoint_id: "ep1", endpoint_hostname: "FIN-LAPTOP-07", profile: "triage-windows", status: "done", flow_id: "F.1", requested_at: iso(5), started_at: iso(6), finished_at: iso(20), stats: { files_done: 20, files_total: 20, bytes_done: 48000000 } },
    { id: "co2", case_id: "case-1", endpoint_id: "ep2", endpoint_hostname: "build-srv-02", profile: "triage-linux", status: "transferring", flow_id: "F.2", requested_at: iso(130), started_at: iso(131), stats: { files_done: 4, files_total: 9, bytes_done: 5200000 } },
  ];
  const evidence: EvidenceItem[] = [];
  for (let i = 0; i < 20; i++) {
    evidence.push({ id: `ev${i}`, case_id: "case-1", sha256: hex(i * 7919 + 13), size_bytes: 40000 * (i + 3) + i * 377, kind: "file", original_name: NAMES[i], source: { flow_id: "F.1" }, added_at: iso(16 + i / 10), added_by: "collector" });
  }
  ["auth.log", "syslog", "bash_history"].forEach((name, i) => {
    evidence.push({ id: `lx${i}`, case_id: "case-1", sha256: hex(500 + i * 31), size_bytes: 120000 + i * 9000, kind: "file", original_name: name, source: { flow_id: "F.2" }, added_at: iso(136 + i), added_by: "collector" });
  });
  evidence.push({ id: "hand0", case_id: "case-1", sha256: hex(900), size_bytes: 88211, kind: "file", original_name: "invoice-4471.pdf", source: null, added_at: iso(60), added_by: "analyst" });
  evidence.push({ id: "hand1", case_id: "case-1", sha256: hex(901), size_bytes: 2312, kind: "file", original_name: "reported-email.eml", source: null, added_at: iso(62), added_by: "analyst" });
  const f = (id: string, title: string, severity: Finding["severity"], certainty: string, ev: string[], at: number): Finding => ({
    id, case_id: "case-1", title, severity, certainty: certainty as Finding["certainty"], summary: "Seeded finding.", created_at: iso(at), evidence: ev.map((e) => ({ evidence_id: e })),
  });
  const findings = [
    f("f1", "Word macro launched an encoded PowerShell command", "critical", "observed", ["ev11", "ev3", "hand0"], 70),
    f("f2", "Credential dumping pattern against LSASS", "high", "inferred", ["ev0", "ev9"], 71),
    f("f3", "New scheduled task named updater", "medium", "possible", ["ev12"], 72),
    f("f4", "Reported email came from a lookalike domain", "low", "observed", ["hand1"], 73),
  ];
  return { kase, collections, evidence, findings };
}

function large(): DemoCase {
  const kase: CaseItem = { id: "case-3", ref: "C-0003", title: "Intrusion across the data centre", status: "open", created_at: iso(-60) };
  const SIZES = [30, 9, 22, 5, 18, 14, 11, 26, 7];
  const STATUS = ["done", "done", "running", "done", "transferring", "failed", "done", "waiting_endpoint", "queued"];
  const collections: Collection[] = SIZES.map((n, i) => ({
    id: `xc${i}`, case_id: "case-3", endpoint_id: `xe${i}`, endpoint_hostname: LARGE_HOSTS[i], profile: i % 3 === 2 ? "triage-linux" : "triage-windows", status: STATUS[i],
    flow_id: `F.x${i}`, requested_at: iso(-50 + i * 3), started_at: iso(-49 + i * 3), stats: { files_done: STATUS[i] === "done" ? n : Math.floor(n / 2), files_total: n, bytes_done: n * 410000 },
  }));
  const evidence: EvidenceItem[] = [];
  SIZES.forEach((n, ci) => {
    for (let k = 0; k < n; k++) {
      const i = evidence.length;
      evidence.push({
        id: `xv${i}`, case_id: "case-3", sha256: hex(2000 + i * 17), size_bytes: 9000 + ((i * 7919) % 800000), kind: "file",
        original_name: NAMES[i % NAMES.length] + (i >= NAMES.length ? "." + String(Math.floor(i / NAMES.length)).padStart(2, "0") : ""),
        source: { flow_id: `F.x${ci}` }, added_at: iso(-40 + ci + k / 100), added_by: "collector",
      });
    }
  });
  ["ransom-note.txt", "vpn-export.csv", "ticket-9921.eml"].forEach((name, k) => {
    evidence.push({ id: `xh${k}`, case_id: "case-3", sha256: hex(4000 + k), size_bytes: 20000 + k * 3331, kind: "file", original_name: name, source: null, added_at: iso(-20 + k), added_by: "analyst" });
  });
  const TITLES = ["Encoded PowerShell from Word", "LSASS handle from unsigned binary", "New service for remote exec", "Lookalike sender domain", "Scheduled task at logon", "RDP from jump host at 03:12", "Shadow copies deleted", "Large archive staged on file server", "Unusual SMB admin share access", "Backup agent disabled", "Kerberoasting pattern", "Webshell dropped in wwwroot", "DNS tunnelling to rare domain", "Registry run key persistence", "Mimikatz strings in memory", "Failed logons then success", "Outbound transfer to cloud storage", "Cleared Security event log"];
  const SEV = ["critical", "high", "high", "medium", "medium", "low", "critical", "high", "medium", "low", "high", "critical", "medium", "low", "high", "medium", "info", "low"];
  const CERT = ["observed", "inferred", "possible"];
  const findings: Finding[] = TITLES.map((t, i) => ({
    id: `xf${i}`, case_id: "case-3", title: t, severity: SEV[i] as Finding["severity"], certainty: CERT[i % 3] as Finding["certainty"], summary: `Seeded finding number ${i + 1}.`, created_at: iso(-10 + i),
    evidence: [{ evidence_id: `xv${(i * 7) % 140}` }, ...(i % 2 ? [{ evidence_id: `xv${(i * 11 + 3) % 140}` }] : [])],
  }));
  return { kase, collections, evidence, findings };
}

/** A case that has just been opened: nothing collected, nothing added. */
function empty(): DemoCase {
  return { kase: { id: "case-4", ref: "C-0004", title: "New case, nothing yet", status: "open", created_at: iso(200) }, collections: [], evidence: [], findings: [] };
}

/** A case on a large fleet: three endpoints have a collection. */
function fleet(): DemoCase {
  const kase: CaseItem = { id: "case-5", ref: "C-0005", title: "Fleet sweep after the VPN alert", status: "open", created_at: iso(100) };
  const hosts = demoFleet(40);
  const collections: Collection[] = DEMO_FLEET_WITH_COLLECTIONS.map((e, i) => ({
    id: `fc${i}`, case_id: "case-5", endpoint_id: hosts[e].id, endpoint_hostname: hosts[e].hostname, profile: "triage-windows", status: "done", flow_id: `F.f${i}`,
    requested_at: iso(110 + i), started_at: iso(111 + i), stats: { files_done: 6, files_total: 6, bytes_done: 2400000 },
  }));
  const evidence: EvidenceItem[] = [];
  collections.forEach((c, ci) => {
    for (let k = 0; k < 6; k++) {
      evidence.push({ id: `fv${ci}-${k}`, case_id: "case-5", sha256: hex(7000 + ci * 10 + k), size_bytes: 12000 + k * 5100, kind: "file", original_name: NAMES[(ci * 6 + k) % NAMES.length], source: { flow_id: c.flow_id }, added_at: iso(120 + ci + k / 10), added_by: "collector" });
    }
  });
  const findings: Finding[] = [
    { id: "ff0", case_id: "case-5", title: "Beacon to a rare domain", severity: "high", certainty: "inferred", summary: "Seeded finding.", created_at: iso(130), evidence: [{ evidence_id: "fv0-1" }, { evidence_id: "fv1-2" }] },
    { id: "ff1", case_id: "case-5", title: "Same dropper on two hosts", severity: "critical", certainty: "observed", summary: "Seeded finding.", created_at: iso(131), evidence: [{ evidence_id: "fv1-0" }, { evidence_id: "fv2-0" }] },
  ];
  return { kase, collections, evidence, findings };
}

/** All demo cases by id: 1 small, 2 contained and empty, 3 large, 4 empty and new, 5 on a large fleet. */
export function demoCases(): Record<string, DemoCase> {
  const c2: DemoCase = { kase: { id: "case-2", ref: "C-0002", title: "Ransom note on file server", status: "contained", created_at: iso(-600) }, collections: [], evidence: [], findings: [] };
  return { "case-1": small(), "case-2": c2, "case-3": large(), "case-4": empty(), "case-5": fleet() };
}

// --- Graph documents ---------------------------------------------------------

export const gnode = (id: string, extra: Partial<GraphDocNode> & Pick<GraphDocNode, "kind" | "label">): GraphDocNode => ({ id, ...extra });
export const gedge = (kind: string, source: string, target: string, extra: Partial<GraphDocEdge> = {}): GraphDocEdge => ({
  id: `${kind}:${source}>${target}`,
  kind,
  source,
  target,
  ...extra,
});
export const entity = (id: string, entityKind: string, label: string, extra: Partial<GraphDocNode> = {}): GraphDocNode => ({
  id: `entity:${id}`,
  kind: "entity",
  entity_kind: entityKind,
  label,
  links: 1,
  first_seen: "2021-11-03T08:15:14Z",
  last_seen: "2021-11-03T08:21:10Z",
  ...extra,
});
export const doc = (nodes: GraphDocNode[], edges: GraphDocEdge[], extra: Partial<GraphDoc> = {}): GraphDoc => ({
  case_id: "case-1",
  collector: { reachable: true, since: "2026-12-12T07:00:00Z" },
  version: 1,
  truncated: false,
  dropped_nodes: 0,
  endpoints_outside: 0,
  nodes,
  edges,
  ...extra,
});

/**
 * A small case in the shape of the contract: an endpoint, a collection, an event log that was analysed,
 * a file added by hand, two findings, and what the findings involve (a host, accounts, processes, a file, an address).
 */
export function sampleDoc(): GraphDoc {
  const nodes: GraphDocNode[] = [
    gnode("endpoint:e1", { kind: "endpoint", label: "FS03", os: "windows", connected: true, first_seen: "2026-12-12T07:00:00Z", last_seen: "2026-12-12T08:09:00Z" }),
    gnode("collection:c1", { kind: "collection", label: "triage-windows", status: "done", at: "2026-12-12T08:10:00Z", progress: { files_done: 20, files_total: 20, files_failed: 0, bytes_done: 48000000 } }),
    gnode("evidence:v1", { kind: "evidence", label: "System-tchopper.evtx", status: "done", size_bytes: 1118208, sha256: "54706872".padEnd(64, "a"), event_log: true, at: "2026-12-12T08:12:00Z" }),
    gnode("evidence:v2", { kind: "evidence", label: "notes.txt", status: "not_event_log", size_bytes: 120, sha256: "bb".repeat(32), event_log: false, at: "2026-12-12T08:13:00Z" }),
    gnode("finding:f1", { kind: "finding", label: "Suspicious Service Installation Script", severity: "high", certainty: "observed", ref: "F-0001", count: 244, host: { id: "h1", display: "FS03.offsec.lan" }, host_display: "FS03.offsec.lan", first_seen: "2021-11-03T08:15:14Z", last_seen: "2021-11-03T08:21:10Z" }),
    gnode("finding:f2", { kind: "finding", label: "HackTool - Mimikatz Kirbi File Creation", severity: "critical", certainty: "observed", ref: "F-0002", count: 1, host: { id: "h2", display: "MSEDGEWIN10" }, host_display: "MSEDGEWIN10", host_mismatch: true }),
    entity("h1", "host", "FS03.offsec.lan", { links: 4 }),
    entity("h2", "host", "MSEDGEWIN10"),
    entity("a1", "account", "LocalSystem", { attrs: { builtin: true, domain_unknown: true } }),
    entity("a2", "account", "OFFSEC\\alice"),
    entity("p1", "process", "c:\\windows\\system32\\cmd.exe"),
    entity("p2", "process", "c:\\windows\\system32\\windowspowershell\\v1.0\\powershell.exe"),
    entity("x1", "file", "C:\\Windows\\System32\\mimilsa.log"),
    entity("d1", "address", "10.0.0.5"),
  ];
  const edges: GraphDocEdge[] = [
    gedge("collected_from", "endpoint:e1", "collection:c1"),
    gedge("produced", "collection:c1", "evidence:v1"),
    gedge("supports", "evidence:v1", "finding:f1"),
    gedge("supports", "evidence:v1", "finding:f2"),
    gedge("involves", "finding:f1", "entity:h1", { role: "host" }),
    gedge("involves", "finding:f1", "entity:a1", { role: "account" }),
    gedge("involves", "finding:f2", "entity:x1", { role: "file" }),
    gedge("logged_on_to", "entity:a2", "entity:h1", { certainty: "observed", count: 3, first_seen: "2021-11-03T08:15:14Z", last_seen: "2021-11-03T08:21:10Z" }),
    gedge("ran_on", "entity:p1", "entity:h1", { certainty: "observed", count: 1 }),
    gedge("started", "entity:p1", "entity:p2", { certainty: "observed", count: 2 }),
    gedge("ran_as", "entity:p2", "entity:a1", { certainty: "observed", count: 2 }),
    gedge("wrote", "entity:p2", "entity:x1", { certainty: "observed", count: 1 }),
    gedge("connected_to", "entity:p2", "entity:d1", { certainty: "observed", count: 1 }),
    gedge("connected_from", "entity:d1", "entity:h2", { certainty: "observed", count: 1 }),
  ];
  return doc(nodes, edges, { version: 423 });
}

// --- Shapes of the detection API (made-up values; the fields are the ones of the live API) ---------------

import type { EntityDetail, Occurrence, TimelineItem } from "./api";

export const occurrence = (id: number, extra: Partial<Occurrence> = {}): Occurrence => ({
  id,
  finding_id: "fi-1",
  evidence_id: "ev-1",
  channel: "System",
  event_id: 7045,
  record_id: 9000 + id,
  record_id_text: String(9000 + id),
  happened_at: "2021-11-03T08:15:14.789447Z",
  time_as_claimed: null,
  fields: { ServiceName: "svc", ImagePath: "c:\\windows\\system32\\cmd.exe /c powershell" },
  ...extra,
});

export const timelineItem = (id: number, extra: Partial<TimelineItem> = {}): TimelineItem => ({
  ...occurrence(id),
  finding_ref: "F-0001",
  finding_title: "Suspicious Service Installation Script",
  severity: "high",
  host: { id: "h1", display: "FS03.offsec.lan" },
  host_display: "FS03.offsec.lan",
  ...extra,
});

export const entityDetail = (extra: Partial<EntityDetail> = {}): EntityDetail => ({
  id: "h1",
  case_id: "case-1",
  kind: "host",
  display: "FS03.offsec.lan",
  attrs: {},
  first_seen: "2021-11-03T08:15:14.789447Z",
  last_seen: "2021-11-03T08:21:10.084518Z",
  findings: {
    items: [{ id: "f1", ref: "F-0001", title: "Suspicious Service Installation Script", severity: "high", certainty: "observed", roles: ["host"], created_at: "2026-12-12T08:30:00Z" }],
    next_cursor: null,
    total: 1,
  },
  neighbours: {
    items: [
      {
        edge_id: "e1",
        edge_kind: "logged_on_to",
        direction: "in",
        certainty: "observed",
        count: 3,
        first_seen: "2021-11-03T08:15:14Z",
        last_seen: "2021-11-03T08:21:10Z",
        entity: { id: "a2", kind: "account", display: "OFFSEC\\alice" },
      },
    ],
    next_cursor: null,
    total: 1,
  },
  ...extra,
});
