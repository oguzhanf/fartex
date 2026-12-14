import type { TextPart } from "./text";

export interface AnalysisPolicy {
  sources: ("upload" | "ssh" | "kubernetes" | "import")[];
  readers: string[];
}

export interface AnalysisBackfillRequest {
  evidence_ids: string[];
}

export interface AnalysisBackfillResult {
  approved: number;
}

export const EQUALITY_FIELDS = ["source_id", "event_id", "evidence_id", "source_format", "mapping_version", "parser_version", "schema_version"] as const;

export interface EventQuery {
  from?: string;
  to?: string;
  equal_field?: typeof EQUALITY_FIELDS[number];
  equal_value?: string;
  contains?: string;
  include_unknown?: boolean;
  limit?: number;
  cursor?: string;
}

export interface DisplayText {
  parts: TextPart[] | null;
  truncated: boolean;
}

export interface EventClock {
  claimed: DisplayText;
  zone: DisplayText;
  basis: DisplayText;
  best_utc: string | null;
  earliest_utc: string | null;
  latest_utc: string | null;
  observed_at: string | null;
  ingested_at: string | null;
  precision_ns: number;
  unknown: boolean;
}

export interface EventRecord {
  id: string;
  source_id: DisplayText;
  parser_version: string;
  schema_version: string;
  mapping_version: string;
  class_uid: number;
  ref: { case_id: string; evidence_id: string; sha256: string; format: string; size: number; locator: string };
  time: EventClock;
  fields: Record<string, DisplayText>;
  fields_truncated: boolean;
  other_fields?: { name: DisplayText; value: DisplayText }[];
  ocsf?: DisplayText;
}

type CoverageState = "pending" | "partial" | "unavailable" | "complete";

export interface Coverage {
  state: CoverageState;
  unknown: boolean;
  parsed: number;
  fallback: number;
  skipped: number;
  verified_ranges: { from_utc: string; to_utc: string }[];
  verified_ranges_total: number;
  reason_codes: string[];
  reason_codes_total: number;
  truncated: boolean;
}

export interface EventPage {
  items: EventRecord[];
  total_matches: number;
  truncated: boolean;
  next_cursor: string | null;
  coverage: Coverage;
  snapshot_id: string | null;
  snapshot_token: string;
}

export interface AnalysisProgressView {
  state: CoverageState;
  pending: number;
  deferred: number;
  active: number;
  failed: number;
  covered: number;
  oldest_pending_at: string | null;
  last_covered_at: string | null;
  reason: string | null;
}

export class AnalysisError extends Error {
  constructor(readonly status: number, readonly code: string, readonly retryAt: number | null = null) {
    super(code);
  }
}

export function analysisError(error: unknown): AnalysisError {
  return error instanceof AnalysisError ? error : new AnalysisError(0, "network_error");
}

export const scopeDenied = (error: AnalysisError) => [401, 403, 404].includes(error.status);

function retryTime(header: string | null): number | null {
  if (!header) return null;
  const at = /^\d+$/.test(header) ? Date.now() + Number(header) * 1000 : Date.parse(header);
  return Number.isFinite(at) ? at : null;
}

const casePath = (caseId: string) => `/api/v1/cases/${encodeURIComponent(caseId)}`;

function queryPath(query: EventQuery, snapshotToken?: string): string {
  const csv = snapshotToken !== undefined;
  const params = new URLSearchParams();
  for (const key of ["from", "to", "equal_field", "equal_value", "contains", "include_unknown", "limit", "cursor"] as const) {
    const value = query[key];
    if (value !== undefined && !(csv && (key === "limit" || key === "cursor"))) params.set(key, String(value));
  }
  if (csv) params.set("snapshot_token", snapshotToken);
  return `/event-records${csv ? ".csv" : ""}?${params}`;
}

async function request(caseId: string, path: string, signal: AbortSignal, accept = "application/json"): Promise<Response> {
  const result = await fetch(casePath(caseId) + path, {
    signal, cache: "no-store", credentials: "same-origin", headers: { Accept: accept },
  });
  if (result.ok) return result;
  if (result.status === 401 && !signal.aborted && typeof window !== "undefined") {
    window.dispatchEvent(new Event("fartex:unauthorized"));
  }
  const body = await result.json().catch(() => null) as { error?: unknown } | null;
  const code = typeof body?.error === "string" ? body.error : "";
  const retryAt = result.status === 429 || result.status === 503 ? retryTime(result.headers.get("Retry-After")) : null;
  throw new AnalysisError(result.status, code, retryAt);
}

export async function fetchEvents(caseId: string, query: EventQuery, signal: AbortSignal): Promise<EventPage> {
  return (await request(caseId, queryPath(query), signal)).json();
}

export async function fetchAnalysisProgress(caseId: string, signal: AbortSignal): Promise<AnalysisProgressView> {
  return (await request(caseId, "/analysis-progress", signal)).json();
}

export async function fetchEvent(caseId: string, eventId: string, signal: AbortSignal): Promise<EventRecord> {
  if (!/^[0-9a-f]{64}$/.test(eventId)) throw new AnalysisError(400, "invalid_event_id");
  return (await request(caseId, `/event-records/${eventId}`, signal)).json();
}

export async function fetchEventCSV(caseId: string, query: EventQuery, snapshotToken: string, signal: AbortSignal) {
  const path = queryPath(query, snapshotToken);
  const response = await request(caseId, path, signal, "text/csv");
  // The server materializes and authorizes the CSV before sending its headers.
  // The browser uses a native same-origin attachment download under the portal CSP.
  await response.body?.cancel();
  return {
    url: casePath(caseId) + path,
    coverage: response.headers.get("X-Fartex-Coverage"),
    unknown: response.headers.get("X-Fartex-Coverage-Unknown") !== "false",
  };
}
