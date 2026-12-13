import type { ReachRequest } from "../api";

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
