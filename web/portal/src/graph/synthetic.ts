/**
 * A synthetic case for the graph demo at `#/dev/graph?n=5000`. It is shaped like
 * a real large case: many endpoints with a few collections each, collections that
 * hold a handful of files or a great many, and findings that point into them.
 * Collections with more than twelve files fold into one group node, as they do in
 * the workspace. It makes exactly `n` nodes after folding, the same ones every time.
 */
import type { Collection, Endpoint, EvidenceItem, Finding } from "../api";
import { FOLD_THRESHOLD, groupId, nodeId, type GraphInput } from "./model";

const STATUSES = ["done", "done", "done", "running", "transferring", "waiting_endpoint", "failed", "partial", "done", "queued"];
const SEVERITIES = ["info", "low", "medium", "high", "critical", "low", "medium"];
const CERTAINTY = ["observed", "inferred", "possible"] as const;
/** How many files each collection holds, in turn. More than twelve folds. */
const SIZES = [4, 30, 9, 55, 14, 7, 90, 11, 26, 3, 40, 12];
const NAMES = [
  "Security.evtx",
  "System.evtx",
  "NTUSER.DAT",
  "Amcache.hve",
  "ConsoleHost_history.txt",
  "auth.log",
  "syslog",
  "bash_history",
  "setupapi.dev.log",
  "autoruns.csv",
];
const TITLES = [
  "Encoded PowerShell command",
  "New scheduled task",
  "Credential dumping pattern",
  "Lookalike sender domain",
  "Unsigned binary in a startup folder",
  "Remote service created",
];
const PER_ENDPOINT = 4;
const HAND = 5;

const pad = (n: number, w = 6) => String(n).padStart(w, "0");
const stamp = (i: number) => new Date(Date.UTC(2026, 11, 12, 8, 0, 0) + i * 1000).toISOString();
const nodesFor = (files: number) => (files > FOLD_THRESHOLD ? 1 : files);

export interface SyntheticCase {
  input: GraphInput;
  /** The groups to open: none, unless `open` was asked for. */
  expanded: ReadonlySet<string>;
}

export function syntheticCase(n: number, opts: { open?: boolean } = {}): SyntheticCase {
  const total = Math.max(20, Math.floor(n));
  const wantFindings = Math.max(4, Math.round(total * 0.12));

  // Add collections while the nodes still fit, then give the rest of the budget to findings.
  const sizes: number[] = [];
  let base = 1 + HAND;
  const endpointsFor = (c: number) => Math.ceil(c / PER_ENDPOINT);
  for (let i = 0; ; i++) {
    const files = SIZES[i % SIZES.length];
    const next = 1 + HAND + endpointsFor(sizes.length + 1) + sizes.length + 1 + [...sizes, files].reduce((a, k) => a + nodesFor(k), 0);
    if (next > total - wantFindings) break;
    sizes.push(files);
    base = next;
  }
  if (sizes.length === 0) {
    sizes.push(SIZES[0]);
    base = 1 + HAND + 1 + 1 + nodesFor(SIZES[0]);
  }
  const findings = Math.max(0, total - base);

  const endpoints: Endpoint[] = Array.from({ length: endpointsFor(sizes.length) }, (_, i) => ({
    id: `ep${pad(i, 4)}`,
    hostname: `HOST-${pad(i, 4)}`,
    os: i % 3 === 0 ? "linux" : "windows",
    last_seen_at: stamp(i),
    connected: i % 4 !== 3,
  }));
  const collections: Collection[] = sizes.map((_, i) => ({
    id: `co${pad(i, 5)}`,
    case_id: "case-1",
    endpoint_id: endpoints[Math.floor(i / PER_ENDPOINT)].id,
    endpoint_hostname: endpoints[Math.floor(i / PER_ENDPOINT)].hostname,
    profile: i % 2 === 0 ? "triage-windows" : "triage-linux",
    status: STATUSES[i % STATUSES.length],
    flow_id: `flow-${pad(i, 5)}`,
    requested_at: stamp(i),
    started_at: stamp(i + 1),
    stats: { files_done: Math.max(0, sizes[i] - (i % 3)), files_total: sizes[i], bytes_done: sizes[i] * 40000 },
  }));
  const evidence: EvidenceItem[] = [];
  const add = (i: number, flow: string | null, by: string) => {
    evidence.push({
      id: `ev${pad(evidence.length)}`,
      case_id: "case-1",
      sha256: (pad((i + 1) * 7919, 8) + "ab".repeat(28)).slice(0, 64),
      size_bytes: 4096 + ((i * 7919) % 900000),
      kind: "file",
      original_name: `${NAMES[i % NAMES.length]}${i >= NAMES.length ? `.${pad(Math.floor(i / NAMES.length), 3)}` : ""}`,
      source: flow ? { flow_id: flow } : null,
      added_at: stamp(i),
      added_by: by,
    });
  };
  sizes.forEach((files, c) => {
    for (let k = 0; k < files; k++) add(evidence.length, `flow-${pad(c, 5)}`, "collector");
  });
  for (let k = 0; k < HAND; k++) add(evidence.length, null, "operator");

  const fs: Finding[] = Array.from({ length: findings }, (_, i) => ({
    id: `fi${pad(i, 5)}`,
    case_id: "case-1",
    title: `${TITLES[i % TITLES.length]} ${pad(i, 3)}`,
    severity: SEVERITIES[i % SEVERITIES.length] as Finding["severity"],
    certainty: CERTAINTY[i % CERTAINTY.length],
    summary: "Synthetic finding for the graph demo.",
    created_at: stamp(i),
    evidence: [
      { evidence_id: evidence[(i * 13) % evidence.length].id },
      ...(i % 3 === 0 ? [{ evidence_id: evidence[(i * 29 + 5) % evidence.length].id }] : []),
    ],
  }));

  const expanded = new Set<string>();
  if (opts.open) sizes.forEach((files, c) => files > FOLD_THRESHOLD && expanded.add(groupId(nodeId("collection", `co${pad(c, 5)}`))));
  return {
    input: { kase: { id: "case-demo", ref: "C-DEMO", title: "Synthetic case for the graph demo", status: "open", created_at: stamp(0) }, endpoints, collections, evidence, findings: fs },
    expanded,
  };
}
