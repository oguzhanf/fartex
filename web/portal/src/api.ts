/** Typed client for the fartex API. Same-origin, cookie session. */
import { loadAllPages } from "./paging";
import type { ProjectedText } from "./text";

export interface Operator {
  id: string;
  name: string;
  investigator?: boolean;
}
export interface SessionInfo {
  operator: Operator;
  expires_at: string;
}
export interface CaseItem {
  id: string;
  ref: string;
  title: string;
  status: "open" | "contained" | "closed";
  /** The id of the operator. Show `created_by_name`. */
  created_by?: string;
  created_by_name?: string;
  created_at: string;
  updated_at?: string;
}
/** The state of the analysis of one evidence item, as the server states it. */
export type AnalysisStatus = "not_event_log" | "not_analysed" | "queued" | "running" | "done" | "partial" | "failed";
export interface Analysis {
  status: AnalysisStatus | string;
  /** Plain words from the server, for a tooltip. */
  message: string;
  /** The findings of the latest run. */
  findings: number;
  run_id: string | null;
}
export interface EvidenceItem {
  id: string;
  case_id: string;
  sha256: string;
  size_bytes: number;
  kind: string;
  original_name: string;
  source: unknown;
  collected_at?: string | null;
  added_at: string;
  added_by: string;
  /** What the sender said is `kind`. This is what the stored bytes are. */
  display_kind?: string;
  event_log?: boolean;
  analysis?: Analysis;
}
export interface CustodyEntry {
  id: number;
  evidence_id: string;
  at: string;
  actor: string;
  action:
    | "received"
    | "verified"
    | "verify_failed"
    | "read"
    | "exported"
    | "duplicate_add";
  detail: unknown;
  prev_hash: string;
  entry_hash: string;
}
export interface CustodyChain {
  items: CustodyEntry[];
  /** False means the record is inconsistent. True means no inconsistency was found. */
  chain_valid: boolean;
  /** True for evidence recorded before the case id joined the hashed payload. */
  legacy: boolean;
  /** When the stored file last passed a hash check, or null. */
  file_verified_at: string | null;
  /** When the stored file last failed a hash check, or null. */
  file_verify_failed_at: string | null;
}
/** A host entity as the API names it: the id is the plain uuid that `GET /entities/{id}` takes. */
export interface HostRef {
  id: string;
  display: string;
}
export interface Finding {
  id: string;
  case_id: string;
  title: string;
  /** The server may send null for a finding that has not been rated. */
  severity: "info" | "low" | "medium" | "high" | "critical" | null;
  certainty: "observed" | "inferred" | "possible" | null;
  summary: string;
  occurred_at?: string | null;
  uncertainty_s?: number;
  source?: unknown;
  created_by?: string;
  created_at: string;
  /** The evidence that supports the finding. */
  evidence?: FindingEvidenceLink[];
  /** A rule match has these. A finding made by hand has null or nothing. */
  kind?: "rule_match" | "manual" | string;
  ref?: string | null;
  rule_id?: string | null;
  tactics?: string[];
  techniques?: string[];
  host?: HostRef | null;
  /** True when the computer name in the event is another host than the endpoint the log came from. A flag, not a verdict. */
  host_mismatch?: boolean;
  evidence_id?: string | null;
  run_id?: string | null;
  first_seen?: string | null;
  last_seen?: string | null;
  occurrence_count?: number;
  engine_version?: string | null;
  ruleset_version?: string | null;
}
export interface FindingEvidenceLink {
  evidence_id: string;
  locator?: unknown;
}
/** One matched event. `fields` holds only the names that the server allows, as text. */
export interface Occurrence {
  id: number;
  finding_id: string;
  evidence_id: string;
  channel: string;
  event_id: number | null;
  /** A JSON number: it loses digits above 2^53. Show `record_id_text`. */
  record_id: number | null;
  record_id_text?: string | null;
  /** Null when the log's time was outside 1990 to now plus two days. Then `time_as_claimed` holds what the log said. */
  happened_at: string | null;
  time_as_claimed?: string | null;
  fields: Record<string, string>;
  display_fields?: Record<string, ProjectedText>;
}
export interface OccurrencePage {
  items: Occurrence[];
  next_cursor: string | null;
}
export interface FindingDetail extends Finding {
  rule_authors?: string[];
  /** Rule reference addresses shown as plain text. */
  rule_references?: string[];
  entities?: { id: string; kind: string; display: string; role: string }[];
  hosts?: { id: string; display: string }[];
  evidence_item?: { id: string; original_name: string; sha256: string; size_bytes: number } | null;
  run_status?: string | null;
  occurrences?: OccurrencePage;
}
export interface TimelineItem extends Occurrence {
  finding_ref: string | null;
  finding_title: string;
  severity: string | null;
  host: HostRef | null;
  /** The same name as text. */
  host_display?: string | null;
}
export interface FindingPage {
  items: Finding[];
  next_cursor: string | null;
  /** True when a text search saw only the 5,000 newest findings of a larger case. */
  search_capped?: boolean;
}
export interface TimelinePage {
  items: TimelineItem[];
  next_cursor: string | null;
}

/** The document of `GET /cases/{id}/graph`. Every string in it comes from evidence or an endpoint. */
export interface GraphDocNode {
  id: string;
  kind: "endpoint" | "collection" | "evidence" | "finding" | "entity";
  label: string;
  os?: string;
  status?: string;
  message?: string | null;
  at?: string | null;
  size_bytes?: number;
  sha256?: string;
  event_log?: boolean;
  severity?: string | null;
  certainty?: string | null;
  ref?: string | null;
  count?: number;
  /** A finding node: the host entity, left out when the finding has none. */
  host?: HostRef | null;
  host_display?: string | null;
  /** A finding node: true only; absent when false. */
  host_mismatch?: boolean;
  /** An endpoint node: the collection service reaches it now. */
  connected?: boolean;
  /** A collection node. */
  progress?: CollectionStats | null;
  first_seen?: string | null;
  last_seen?: string | null;
  entity_kind?: "host" | "account" | "process" | "file" | "address" | string;
  links?: number;
  attrs?: Record<string, unknown> | null;
}
export interface GraphDocEdge {
  presentation?: import("./graph/assertionPresentation").RelationshipPresentation;
  id: string;
  kind: string;
  source: string;
  target: string;
  role?: string;
  certainty?: string | null;
  count?: number;
  first_seen?: string | null;
  last_seen?: string | null;
}
export interface GraphDoc {
  case_id?: string;
  /** The collection service, so that no second request is needed. */
  collector?: CollectorState | null;
  /** Legacy documents have numeric versions. Live projections use exact decimal revisions. */
  version: number | string;
  truncated: boolean;
  dropped_nodes: number;
  endpoints_outside: number;
  nodes: GraphDocNode[];
  edges: GraphDocEdge[];
}
/** The answer to a graph request: unchanged (a 304), or the new document and its tag. */
export type GraphReply = { notModified: true } | { notModified: false; doc: GraphDoc; etag: string | null };

/** `GET /entities/{id}`: one entity, the findings that involve it and the entities next to it. Each list has its own cursor. */
export interface EntityFindingRow {
  id: string;
  ref: string | null;
  title: string;
  severity: string | null;
  certainty: string | null;
  roles: string[];
  created_at: string;
}
export interface EntityNeighbour {
  edge_id: string;
  edge_kind: string;
  /** `out` when the edge leaves this entity, `in` when it arrives. */
  direction: "in" | "out";
  certainty: string | null;
  count: number;
  first_seen: string | null;
  last_seen: string | null;
  entity: { id: string; kind: string; display: string };
}
export interface EntityList<T> {
  items: T[];
  next_cursor: string | null;
  /** The full count of the list. */
  total: number;
}
export interface EntityDetail {
  id: string;
  case_id: string;
  kind: string;
  display: string;
  attrs: Record<string, unknown> | null;
  first_seen: string | null;
  last_seen: string | null;
  findings: EntityList<EntityFindingRow>;
  neighbours: EntityList<EntityNeighbour>;
}

export interface DetectionRun {
  id: string;
  evidence_id: string;
  evidence_name: string;
  status: string;
  message: string;
  matched_events: number;
  findings: number;
  engine: string;
  engine_version: string;
  ruleset_version: string;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
  /** The host name of the endpoint that the log was collected from. Left out for an upload. */
  source_endpoint?: string;
}
export interface DetectionInfo {
  engine: { name: string; version: string; ruleset_version: string } | null;
  runs: DetectionRun[];
  waiting: { evidence_id: string; evidence_name: string }[];
}
export interface AnalyseReply {
  queued: boolean;
  message?: string;
  analysis?: Analysis;
}

/** Status values of a collection, one to one with the server. */
export type CollectionStatus =
  | "queued"
  | "waiting_endpoint"
  | "running"
  | "transferring"
  | "done"
  | "partial"
  | "failed"
  | "cancelled"
  | "expired";
export interface Endpoint {
  id: string;
  hostname: string;
  os: string;
  last_seen_at: string | null;
  connected: boolean;
}
export interface CollectorState {
  reachable: boolean;
  since?: string | null;
}
export interface EndpointList {
  items: Endpoint[];
  collector?: CollectorState | null;
}
export interface ProfileLimits {
  timeout_seconds?: number;
  max_bytes?: number;
  cpu_percent?: number;
}
export interface CollectionProfile {
  id: string;
  title: string;
  description: string;
  limits?: ProfileLimits;
}
export interface CollectionStats {
  files_done?: number;
  files_total?: number;
  files_failed?: number;
  bytes_done?: number;
}
export interface Collection {
  id: string;
  case_id: string;
  endpoint_id: string;
  endpoint_hostname?: string;
  profile: string;
  /** One of CollectionStatus. Kept as a string so an unknown value is shown, not hidden. */
  status: string;
  flow_id?: string | null;
  message?: string | null;
  stats?: CollectionStats | null;
  requested_at: string;
  started_at?: string | null;
  finished_at?: string | null;
}

export interface ReachLimits {
  requests: number;
  pages: number;
  objects: number;
  bytes: number;
  deadline_ns: number;
  concurrent: number;
}

export interface ReachScope {
  target_id: string;
  target_revision: number;
  profile_id: string;
  profile_revision: number;
  policy_revision: number;
  operation: string;
  purpose: string;
  source: string;
  boundary: string;
  window_start: string;
  window_end: string;
  expires_at: string;
  limits: ReachLimits;
}

export interface ReachTarget extends ReachScope {
  source_owner: string;
  expected_coverage: string;
  retention_ns: number;
  can_request: boolean;
  can_approve: boolean;
}

export interface ReachProposal {
  target_id: string;
  profile_id: string;
  window_start: string;
  window_end: string;
  reason?: string;
}

export type ReachDecision = "approve" | "deny" | "revoke";
export type ReachOutcome = "complete" | "empty" | "partial" | "denied" | "unsupported" | "failed" | "stopped" | "unknown_coverage";
export type ReachGapReason = "access-denied" | "query-failed" | "truncated" | "unavailable" | "retention" | "verification-failed";

export interface ReachGap {
  window_start: string;
  window_end: string;
  reason: ReachGapReason;
}

export interface ReachCoverage {
  state: "unknown" | "partial" | "verified";
  window_start: string | null;
  window_end: string | null;
  gaps: ReachGap[];
}

export interface ReachEvidence {
  id: string;
  size_bytes: number;
}

export interface ReachRequest {
  id: string;
  revision: number;
  case_id: string;
  requester_id: string;
  run_id: string | null;
  collection_id: string | null;
  state: "pending" | "approved" | "denied" | "revoked" | "cancelled";
  cancellation_reason?: string;
  at: string;
  scope: ReachScope;
  source_owner: string;
  reason: string;
  can_approve: boolean;
  can_deny: boolean;
  can_revoke: boolean;
  impact: string;
  stop_behavior: string;
  job_status: "queued" | "running" | "done" | "failed" | null;
  outcome: ReachOutcome | null;
  coverage: ReachCoverage | null;
  evidence: ReachEvidence[];
}

/** `GET /model`: what the deployment says about its AI model. No secret is in it. */
export type QualificationState = "not_checked" | "qualified" | "qualified_with_limits" | "not_qualified" | "inconclusive";
export interface ModelStatus {
  configured: boolean;
  family: "anthropic" | "openai_compatible" | null;
  model: string | null;
  host: string | null;
  stays_on_network: boolean;
  data_notice: string;
  qualification: {
    state: QualificationState | string;
    label: string;
    limits: string[];
    reasons: string[];
    checked_at: string | null;
  };
  subscription_notice?: string;
  connect_hint: string | null;
  label: string;
  /** The health of the gateway, as the investigator service last found it. Absent from a server that does not send it. */
  gateway?: { state: "reachable" | "unreachable" | "unknown" | string; checked_at: string | null };
}

/** `queued` and `running` are active. `stopped` carries a `stop_reason` (a limit, a refusal, or an operator stop). */
export type RunStatus = "queued" | "running" | "done" | "stopped" | "failed";
export interface InvestigationRun {
  id: string;
  case_id: string;
  role: string;
  status: RunStatus | string;
  stop_reason: string;
  message: string;
  requested_by: string;
  graph_version_read: number | null;
  tokens_in: number;
  tokens_out: number;
  turns: number;
  /** The model that answered the run, as the gateway reported it when the run began. Null for a run whose model was not recorded. */
  model_family: string | null;
  model_id: string | null;
  stop_requested_at: string | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
  active: boolean;
}
export type StepKind = "model_turn" | "tool_call" | "tool_result" | "note" | "error";
export interface InvestigationStep {
  run_id: string;
  seq: number;
  kind: StepKind | string;
  summary: string;
  /** Any JSON value. Above 32 KiB it is `{"truncated":true,"bytes":N}`. */
  payload: unknown;
  payload_bytes: number;
  tokens_in: number;
  tokens_out: number;
  at: string;
}
export interface Citation {
  kind: "finding" | "occurrence" | "evidence" | "entity" | string;
  /** Always a string, also for an occurrence number. */
  id: string;
  label: string;
  /** An API path, or null when the item is not available in this case. The portal never follows it. */
  href: string | null;
  ref?: string | null;
  finding_id?: string;
  finding_ref?: string | null;
  entity_kind?: string;
}
export interface InvestigationNote {
  id: string;
  case_id: string;
  run_id: string;
  seq: number;
  text: string;
  certainty: "observed" | "inferred" | "possible" | string;
  citations: Citation[];
  /** The model that wrote the note: the model of its run. Null when it was not recorded. */
  model_family: string | null;
  model_id: string | null;
  created_at: string;
}
export interface RunPage {
  items: InvestigationRun[];
  next_cursor: string | null;
}
export interface RunDetail {
  run: InvestigationRun;
  steps: { items: InvestigationStep[]; next_cursor: string | null };
  /** At most the first 500 notes of the run. */
  notes: InvestigationNote[];
}
export interface NotePage {
  items: InvestigationNote[];
  next_cursor: string | null;
}

export class ApiError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

export interface ApiOptions {
  fetchFn?: typeof fetch;
  /** The most pages of findings to follow (200 a page). For tests. */
  maxFindingPages?: number;
  /** Called on a 401 (except from sign-in). The portal goes to sign-in. */
  onUnauthorized?: () => void;
}

const BASE = "/api/v1";
/** Pages of findings to follow: 200 findings a page. */
const MAX_FINDING_PAGES = 100;
const cursorQuery = (c: string | null) => (c ? `?cursor=${encodeURIComponent(c)}` : "");

export function transport(opts: ApiOptions) {
  const fetchFn = opts.fetchFn ?? ((...a: Parameters<typeof fetch>) => fetch(...a));

  /** Send a request. Returns the response when it is a success, or a 304 that the caller asked for. Throws an ApiError otherwise. */
  async function send(
    method: string,
    path: string,
    body: unknown,
    quiet401: boolean,
    extra: Record<string, string> = {},
    allow304 = false,
  ): Promise<Response> {
    const headers: Record<string, string> = { Accept: "application/json", ...extra };
    const init: RequestInit = {
      method,
      headers,
      credentials: "same-origin",
      cache: "no-store",
    };
    if (method !== "GET" && method !== "HEAD") headers["X-Fartex-Request"] = "1";
    if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(body);
    }
    let res: Response;
    try {
      res = await fetchFn(BASE + path, init);
    } catch {
      throw new ApiError(
        0,
        "network",
        "Cannot reach the server. Check that fartex is running, then try again.",
      );
    }
    if (res.ok || (allow304 && res.status === 304)) return res;
    let code = "error";
    let message = `The server reported an error (${res.status}). Try again. If it keeps failing, check the fartex logs.`;
    try {
      const j = (await res.json()) as { error?: unknown; message?: unknown };
      if (typeof j.error === "string") code = j.error;
      if (typeof j.message === "string" && j.message) message = j.message;
    } catch {
      /* body was not JSON; keep the plain message */
    }
    if (res.status === 401 && !quiet401) opts.onUnauthorized?.();
    throw new ApiError(res.status, code, message);
  }

  async function request<T>(method: string, path: string, body?: unknown, quiet401 = false): Promise<T> {
    const res = await send(method, path, body, quiet401);
    if (res.status === 204) return undefined as T;
    return (await res.json()) as T;
  }

  const items = async <T>(path: string) =>
    (await request<{ items: T[] }>("GET", path)).items;
  return { send, request, items };
}

export function createApi(opts: ApiOptions = {}) {
  const { send, request, items } = transport(opts);
  const id = encodeURIComponent;

  return {
    login: (token: string) =>
      request<void>("POST", "/session/login", { token }, true),
    logout: () => request<void>("POST", "/session/logout"),
    getSession: () => request<SessionInfo>("GET", "/session"),
    listCases: () => items<CaseItem>("/cases"),
    createCase: (title: string) => request<CaseItem>("POST", "/cases", { title }),
    getCase: (caseId: string) => request<CaseItem>("GET", `/cases/${id(caseId)}`),
    listEvidence: (caseId: string) =>
      items<EvidenceItem>(`/cases/${id(caseId)}/evidence`),
    /** One page of findings. A null cursor is the first page. */
    listFindingsPage: (caseId: string, cursor: string | null = null) =>
      request<FindingPage>("GET", `/cases/${id(caseId)}/findings${cursorQuery(cursor)}`),
    /** Every finding of the case: follows next_cursor. `onPage` gets the rows so far after each page. */
    listFindings: (caseId: string, onPage?: (rows: Finding[]) => void, isStale?: () => boolean) =>
      loadAllPages<Finding>((c) => request<FindingPage>("GET", `/cases/${id(caseId)}/findings${cursorQuery(c)}`), {
        key: (f) => f.id,
        onPage,
        isStale,
        maxPages: opts.maxFindingPages ?? MAX_FINDING_PAGES,
      }),
    getFinding: (findingId: string) => request<FindingDetail>("GET", `/findings/${id(findingId)}`),
    listOccurrences: (findingId: string, cursor: string | null = null) =>
      request<OccurrencePage>("GET", `/findings/${id(findingId)}/occurrences${cursorQuery(cursor)}`),
    listTimeline: (caseId: string, cursor: string | null = null) =>
      request<TimelinePage>("GET", `/cases/${id(caseId)}/timeline${cursorQuery(cursor)}`),
    /** The graph of the case. With the tag of the copy that the caller holds, an unchanged graph is a cheap 304. */
    getGraph: async (caseId: string, etag: string | null): Promise<GraphReply> => {
      const res = await send("GET", `/cases/${id(caseId)}/graph`, undefined, false, etag ? { "If-None-Match": etag } : {}, true);
      if (res.status === 304) return { notModified: true };
      return { notModified: false, doc: (await res.json()) as GraphDoc, etag: res.headers.get("ETag") };
    },
    /** One entity of a case. Each cursor continues its own list; a null one is the first page. */
    getEntity: (entityId: string, cursors: { findings?: string | null; neighbours?: string | null } = {}) => {
      const q = new URLSearchParams();
      if (cursors.findings) q.set("findings_cursor", cursors.findings);
      if (cursors.neighbours) q.set("neighbours_cursor", cursors.neighbours);
      const qs = q.toString();
      return request<EntityDetail>("GET", `/entities/${id(entityId)}${qs ? `?${qs}` : ""}`);
    },
    getDetection: (caseId: string) => request<DetectionInfo>("GET", `/cases/${id(caseId)}/detection`),
    analyse: (evidenceId: string) => request<AnalyseReply>("POST", `/evidence/${id(evidenceId)}/analyse`),
    listEndpoints: () => request<EndpointList>("GET", "/endpoints"),
    listProfiles: () => items<CollectionProfile>("/collection-profiles"),
    listCollections: (caseId: string) =>
      items<Collection>(`/cases/${id(caseId)}/collections`),
    startCollection: (caseId: string, endpointId: string, profile: string) =>
      request<Collection>("POST", `/cases/${id(caseId)}/collections`, {
        endpoint_id: endpointId,
        profile,
      }),
    cancelCollection: (collectionId: string) =>
      request<unknown>("POST", `/collections/${id(collectionId)}/cancel`),
    getModel: () => request<ModelStatus>("GET", "/model"),
    /** Starts a run, or answers with the run that is active already. Needs a configured model (else 409 `model_not_configured`). */
    startInvestigation: (caseId: string) => request<InvestigationRun>("POST", `/cases/${id(caseId)}/investigations`, {}),
    listInvestigations: (caseId: string, cursor: string | null = null) =>
      request<RunPage>("GET", `/cases/${id(caseId)}/investigations${cursorQuery(cursor)}`),
    /** One run with a page of its steps (the cursor pages the steps only) and its notes. */
    getInvestigation: (runId: string, cursor: string | null = null) =>
      request<RunDetail>("GET", `/investigations/${id(runId)}${cursorQuery(cursor)}`),
    stopInvestigation: (runId: string) => request<InvestigationRun>("POST", `/investigations/${id(runId)}/stop`),
    listNotes: (caseId: string, cursor: string | null = null) =>
      request<NotePage>("GET", `/cases/${id(caseId)}/notes${cursorQuery(cursor)}`),
    getCustody: (evidenceId: string) =>
      request<CustodyChain>("GET", `/evidence/${id(evidenceId)}/custody`),
    contentUrl: (evidenceId: string) => `${BASE}/evidence/${id(evidenceId)}/content`,
    eventsUrl: (caseId: string) => `${BASE}/cases/${id(caseId)}/events`,
  };
}

export type Api = ReturnType<typeof createApi>;

/** A 401 tells the app to show sign-in. */
export const portalOptions: ApiOptions = {
  onUnauthorized: () => {
    if (typeof window !== "undefined") {
      window.dispatchEvent(new Event("fartex:unauthorized"));
    }
  },
};
export const api = createApi(portalOptions);
