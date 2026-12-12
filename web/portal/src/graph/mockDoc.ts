/**
 * Made-up graph documents for tests and for the preview server. The shapes are the ones of `GET /cases/{id}/graph`.
 * No import at run time: the preview server loads this file as it is. The same seed gives the same document.
 */
import type { GraphDoc, GraphDocEdge, GraphDocNode } from "../api";

export interface MockSpec {
  hosts: number;
  accounts: number;
  processes: number;
  files: number;
  addresses: number;
  findings: number;
  /** Evidence items (event logs). Each finding is supported by one of them. */
  evidence?: number;
  /** Put every process on the first host. */
  oneHost?: boolean;
  seed?: number;
}

export const SPEC_SMALL: MockSpec = { hosts: 2, accounts: 5, processes: 10, files: 8, addresses: 5, findings: 4 };
/** 740 entities and findings. */
export const SPEC_HUGE: MockSpec = { hosts: 30, accounts: 60, processes: 250, files: 200, addresses: 160, findings: 40 };
/** The big case of the performance check: 60 hosts, 740 findings, 40 event logs. The timeline (6,000 items) is made by devmock.ts. */
export const SPEC_BIG: MockSpec = { hosts: 60, accounts: 90, processes: 300, files: 150, addresses: 120, findings: 740, evidence: 40, seed: 11 };
export const SPEC_ONE_HOST: MockSpec = { hosts: 1, accounts: 6, processes: 2000, files: 120, addresses: 40, findings: 12, oneHost: true };

const T0 = Date.UTC(2026, 11, 11, 22, 0, 0);
const iso = (ms: number) => new Date(ms).toISOString();

function rng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const PROC = ["svchost", "winword", "whoami", "wmiprvse", "cscript", "excel", "wscript", "powershell", "rundll32", "cmd", "net", "msiexec", "conhost", "chrome", "taskhostw", "services", "certutil", "schtasks", "mshta", "regsvr32"];
const DIRS = ["c:\\windows\\system32\\", "c:\\windows\\syswow64\\", "c:\\users\\bob\\appdata\\local\\temp\\", "c:\\program files\\microsoft office\\root\\office16\\", "c:\\programdata\\"];
const FILES = ["payroll", "backup", "report", "notes", "meeting", "copy_restore_quarterly_meeting_quarterly_export_draft", "final_update_export", "draft"];
const EXT = [".docm", ".locked", ".bak", ".dat", ".vbe", ".scr", ".mui", ".tmp"];
const TITLES = [
  "Word macro launched an encoded PowerShell command",
  "Credential dumping pattern against LSASS",
  "New scheduled task named updater",
  "Shadow Copies Deleted via Vssadmin",
  "RDP Logon from Jump Host",
  "Security Event Log Cleared",
  "AMSI Bypass Pattern",
  "Backup Agent Service Stopped",
  "Unusual Logon Type 9",
  "Remote Thread in lsass.exe",
  "Account Enumeration via net.exe",
  "Windows Defender Disabled",
];
const DOMAINS = ["CORP", "FINANCE", "OFFSEC", "FIN"];
const USERS = ["carol", "bob", "alice", "erin", "dave", "j.doe", "peggy52", "LocalSystem", "svc_backup", "admin"];
const SEV = ["critical", "high", "high", "medium", "medium", "medium", "low", "low", "info"] as const;

/** The nodes and edges of one case. Ids are `entity:h1`, `entity:p17`, `finding:f3` and so on. */
export function mockDoc(spec: MockSpec): GraphDoc {
  const rand = rng(spec.seed ?? 7);
  const pick = <T>(a: readonly T[]): T => a[Math.floor(rand() * a.length)];
  const nodes: GraphDocNode[] = [];
  const edges: GraphDocEdge[] = [];
  const seen = new Map<string, { a: number; b: number }>();
  const edgeIds = new Set<string>();
  const touch = (id: string, t: number) => {
    const s = seen.get(id);
    if (!s) seen.set(id, { a: t, b: t });
    else {
      s.a = Math.min(s.a, t);
      s.b = Math.max(s.b, t);
    }
  };
  const link = (kind: string, source: string, target: string, role?: string) => {
    const id = `${kind}:${source}>${target}`;
    if (edgeIds.has(id)) return;
    edgeIds.add(id);
    const a = T0 + Math.floor(rand() * 10 * 3600_000);
    const b = a + Math.floor(rand() * 2 * 3600_000);
    touch(source, a);
    touch(source, b);
    touch(target, a);
    touch(target, b);
    const e: GraphDocEdge = { id, kind, source, target, count: 1 + Math.floor(rand() * 40), first_seen: iso(a), last_seen: iso(b) };
    if (role) e.role = role;
    edges.push(e);
  };

  const pad = (n: number, w = 3) => String(n).padStart(w, "0");
  const hosts: string[] = [];
  for (let i = 0; i < spec.hosts; i++) {
    const id = `entity:h${i}`;
    hosts.push(id);
    const name = i === 0 ? "WKS-011.corp.lan" : i === 1 ? "FIN-LAPTOP-07" : `WKS-${pad(20 + i)}.corp.lan`;
    nodes.push({ id, kind: "entity", entity_kind: "host", label: name, links: 0 });
  }
  const accounts: string[] = [];
  const accountHosts = new Map<string, string[]>();
  for (let i = 0; i < spec.accounts; i++) {
    const id = `entity:a${i}`;
    accounts.push(id);
    const label = i === 0 ? "FINANCE\\carol" : i === 1 ? "LocalSystem" : `${DOMAINS[i % 4]}\\${USERS[i % USERS.length]}${i > 9 ? i : ""}`;
    nodes.push({ id, kind: "entity", entity_kind: "account", label, attrs: i === 1 ? { builtin: true } : null });
    const n = spec.oneHost ? 1 : 1 + Math.floor(rand() * 2);
    const hs: string[] = [];
    for (let k = 0; k < n; k++) {
      const h = hosts[Math.floor(rand() * hosts.length)];
      if (!hs.includes(h)) {
        hs.push(h);
        link("logged_on_to", id, h);
      }
    }
    accountHosts.set(id, hs);
  }
  const procs: { id: string; host: string; account: string }[] = [];
  const lastOnHost = new Map<string, string>();
  for (let i = 0; i < spec.processes; i++) {
    const id = `entity:p${i}`;
    // A few hosts run most of the processes.
    const host = spec.oneHost ? hosts[0] : hosts[Math.floor(rand() * rand() * hosts.length)];
    const onHost = accounts.filter((a) => (accountHosts.get(a) ?? []).includes(host));
    const account = onHost.length > 0 ? pick(onHost) : pick(accounts);
    const name = `${pick(PROC)}.exe`;
    nodes.push({ id, kind: "entity", entity_kind: "process", label: `${pick(DIRS)}${name}` });
    link("ran_on", id, host);
    link("ran_as", id, account);
    const parent = lastOnHost.get(host);
    if (parent && rand() < 0.5) link("started", parent, id);
    lastOnHost.set(host, id);
    procs.push({ id, host, account });
  }
  const files: string[] = [];
  for (let i = 0; i < spec.files; i++) {
    const id = `entity:x${i}`;
    files.push(id);
    nodes.push({ id, kind: "entity", entity_kind: "file", label: `C:\\Users\\Public\\${pick(FILES)}_${i}${pick(EXT)}` });
    if (procs.length > 0) link("wrote", pick(procs).id, id);
  }
  const addrs: string[] = [];
  for (let i = 0; i < spec.addresses; i++) {
    const id = `entity:d${i}`;
    addrs.push(id);
    nodes.push({ id, kind: "entity", entity_kind: "address", label: i % 2 === 0 ? `203.0.113.${i % 250}:${[443, 3389, 445, 8080][i % 4]}` : `192.168.${i % 250}.${(i * 7) % 250}` });
    if (procs.length > 0) link("connected_to", pick(procs).id, id);
    if (rand() < 0.4) link("connected_from", id, pick(hosts));
  }
  const evidence: string[] = [];
  for (let i = 0; i < (spec.evidence ?? 0); i++) {
    const id = `evidence:ev${i}`;
    evidence.push(id);
    const hex = Array.from({ length: 64 }, () => "0123456789abcdef"[Math.floor(rand() * 16)]).join("");
    nodes.push({ id, kind: "evidence", label: `${hosts.length > 0 ? nodes[i % hosts.length].label.split(".")[0] : "host"}-Security-${pad(i)}.evtx`, size_bytes: 1_000_000 + Math.floor(rand() * 90_000_000), sha256: hex, status: "done", event_log: true });
  }
  // Findings: each involves a host, an account, a process or two, and sometimes a file and an address.
  const findings: GraphDocNode[] = [];
  for (let i = 0; i < spec.findings; i++) {
    const id = `finding:f${i}`;
    const sev = i === 0 ? "critical" : SEV[Math.floor(rand() * SEV.length)];
    const t = T0 + Math.floor(rand() * 12 * 3600_000);
    const p = procs.length > 0 ? pick(procs) : null;
    const host = p ? p.host : pick(hosts);
    findings.push({
      id,
      kind: "finding",
      label: i < TITLES.length ? TITLES[i] : `${TITLES[i % TITLES.length]} ${i}`,
      severity: sev,
      certainty: "observed",
      ref: `F-${pad(i + 1, 4)}`,
      host: { id: host.slice("entity:".length), display: nodes.find((n) => n.id === host)?.label ?? "" },
      host_display: nodes.find((n) => n.id === host)?.label ?? "",
      // One finding in a few has the flag: the computer name in the event is not the host the log came from.
      ...(i % 9 === 4 ? { host_mismatch: true } : {}),
      count: 1 + Math.floor(rand() * 200),
      first_seen: iso(t),
      last_seen: iso(t + Math.floor(rand() * 3600_000)),
    });
    link("involves", id, host, "host");
    if (evidence.length > 0) link("supports", evidence[i % evidence.length], id);
    if (p) {
      link("involves", id, p.account, "account");
      link("involves", id, p.id, "process");
      if (rand() < 0.5) link("involves", id, pick(procs).id, "process");
    }
    if (files.length > 0 && rand() < 0.6) link("involves", id, pick(files), "file");
    if (addrs.length > 0 && rand() < 0.5) link("involves", id, pick(addrs), "address");
  }
  // Times of every node: the span of the edges that touch it.
  for (const n of nodes) {
    const s = seen.get(n.id);
    if (s) {
      n.first_seen = iso(s.a);
      n.last_seen = iso(s.b);
    }
  }
  nodes.push(...findings);
  return { case_id: "mock", collector: { reachable: true, since: iso(T0) }, version: 1, truncated: false, dropped_nodes: 0, endpoints_outside: 0, nodes, edges };
}
