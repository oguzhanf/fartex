import type { ReachEvidence, ReachRequest } from "../api";

export interface GuidedJob { id: string; request: ReachRequest }
export interface GuidedReceipt extends ReachEvidence { request: ReachRequest }

/** Only admitted jobs have a collection id. Receipts are custody records, never ordinary downloadable files. */
export function guidedRows(caseId: string, rows: ReachRequest[] | null) {
  const collections: GuidedJob[] = [];
  const evidence: GuidedReceipt[] = [];
  for (const request of rows ?? []) {
    if (request.case_id !== caseId || !request.collection_id) continue;
    collections.push({ id: request.collection_id, request });
    for (const item of request.evidence) evidence.push({ ...item, request });
  }
  return { collections, evidence };
}

export type ReachNotice =
  | { type: "update"; requestId: string; revoked: boolean }
  | { type: "access" }
  | { type: "disconnect" }
  | { type: "reconnect" };

export function reachNotice(type: string, data: string): ReachNotice | null {
  if (type === "reach.access_changed") return { type: "access" };
  if (type !== "reach.updated") return null;
  try {
    const event = JSON.parse(data) as { request_id?: unknown; state?: unknown } | null;
    if (typeof event?.request_id === "string" && event.request_id) {
      return { type: "update", requestId: event.request_id, revoked: event.state === "revoked" };
    }
  } catch {
    // An unusable update still requires a fresh server view.
  }
  return { type: "reconnect" };
}

export function reachAccessDenied(error: unknown): boolean {
  const status = (error as { status?: number } | null)?.status;
  return status === 403 || status === 404;
}

export function withoutRevokedReach(rows: ReachRequest[] | null, requestId: string): ReachRequest[] | null {
  return rows?.filter((row) => row.id !== requestId) ?? null;
}
