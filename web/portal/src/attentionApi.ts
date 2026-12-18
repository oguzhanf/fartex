import { portalOptions, transport, type ReachRequest } from "./api";
import type { Revision } from "./graphApi";

export interface AttentionItem {
  id: string;
  caseId: string;
  targetId: string;
  title: string;
  kind: "approval" | "contradiction" | "blocked_agent";
  urgency: number;
  impact: number;
  revision: Revision;
  openedAt: string;
  dueAt: string | null;
  interrupt: boolean;
}

export interface AttentionPage {
  items: readonly AttentionItem[];
  nextCursor: string | null;
}

async function readPage(caseId: string | null, query: URLSearchParams, signal: AbortSignal) {
  const path = caseId === null ? "/attention" : "/cases/" + encodeURIComponent(caseId) + "/attention";
  const { request } = transport({ ...portalOptions, fetchFn: (url, init) => fetch(url, { ...init, signal }) });
  signal.throwIfAborted();
  const page = await request<AttentionPage & { review?: ReachRequest }>("GET", path + (query.size ? "?" + query : ""));
  signal.throwIfAborted();
  if (!Array.isArray(page.items) || !(page.nextCursor === null || (typeof page.nextCursor === "string" && page.nextCursor))) {
    throw new Error("Invalid decision page");
  }
  for (const row of page.items) {
    if ((caseId !== null && caseId !== row.caseId) ||
        ![row.caseId, row.id, row.targetId, row.title].every(value => typeof value === "string" && value.trim()) ||
        !["approval", "contradiction", "blocked_agent"].includes(row.kind) ||
        !Number.isSafeInteger(row.urgency) || !Number.isSafeInteger(row.impact) ||
        typeof row.revision !== "string" || !/^[1-9]\d*$/.test(row.revision) ||
        !Number.isFinite(Date.parse(row.openedAt)) || typeof row.interrupt !== "boolean" ||
        !(row.dueAt === null || Number.isFinite(Date.parse(row.dueAt)))) throw new Error("Invalid decision");
  }
  return page;
}

export function fetchAttention(caseId: string | null, cursor: string | null, signal: AbortSignal): Promise<AttentionPage> {
  return readPage(caseId, new URLSearchParams(cursor ? { cursor } : undefined), signal);
}

export async function fetchAttentionPreview(item: AttentionItem, signal: AbortSignal): Promise<ReachRequest> {
  const query = new URLSearchParams({ preview: item.targetId, revision: item.revision });
  const { items, nextCursor, review } = await readPage(item.caseId, query, signal);
  const [decision] = items;
  if (items.length !== 1 || nextCursor !== null || item.kind !== "approval" || decision.kind !== item.kind ||
      decision.id !== item.id || decision.targetId !== item.targetId || decision.revision !== item.revision ||
      !review?.can_approve || review.state !== "pending" || review.case_id !== item.caseId ||
      review.id !== item.targetId || String(review.revision) !== item.revision) throw new Error("Approval unavailable");
  return review;
}
