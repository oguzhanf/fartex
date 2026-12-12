/** Typed client for the fartex API. Same-origin, cookie session. */

export interface Operator {
  id: string;
  name: string;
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
  created_by?: string;
  created_at: string;
  updated_at?: string;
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
export interface Finding {
  id: string;
  case_id: string;
  title: string;
  severity: "info" | "low" | "medium" | "high" | "critical";
  certainty: "observed" | "inferred" | "possible";
  summary: string;
  occurred_at?: string | null;
  uncertainty_s?: number;
  source?: unknown;
  created_by?: string;
  created_at: string;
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
  /** Called on a 401 (except from sign-in). The portal goes to sign-in. */
  onUnauthorized?: () => void;
}

const BASE = "/api/v1";

export function createApi(opts: ApiOptions = {}) {
  const fetchFn = opts.fetchFn ?? ((...a: Parameters<typeof fetch>) => fetch(...a));

  async function request<T>(
    method: string,
    path: string,
    body?: unknown,
    quiet401 = false,
  ): Promise<T> {
    const headers: Record<string, string> = { Accept: "application/json" };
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
    if (res.ok) {
      if (res.status === 204) return undefined as T;
      return (await res.json()) as T;
    }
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

  const items = async <T>(path: string) =>
    (await request<{ items: T[] }>("GET", path)).items;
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
    listFindings: (caseId: string) =>
      items<Finding>(`/cases/${id(caseId)}/findings`),
    getCustody: (evidenceId: string) =>
      request<CustodyChain>("GET", `/evidence/${id(evidenceId)}/custody`),
    contentUrl: (evidenceId: string) => `${BASE}/evidence/${id(evidenceId)}/content`,
    eventsUrl: (caseId: string) => `${BASE}/cases/${id(caseId)}/events`,
  };
}

export type Api = ReturnType<typeof createApi>;

/** The portal's own client. A 401 tells the app to show sign-in. */
export const api = createApi({
  onUnauthorized: () => {
    if (typeof window !== "undefined") {
      window.dispatchEvent(new Event("fartex:unauthorized"));
    }
  },
});
