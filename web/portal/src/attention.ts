import { fetchAttention, type AttentionItem, type AttentionPage } from "./attentionApi";
import { ApiError } from "./api";
import { sectionHref } from "./route";
import { reachNotice } from "./workspace/reachAccess";

function compare(a: string, b: string) {
  return a < b ? -1 : a > b ? 1 : 0;
}

// Date.parse normalizes offsets but drops sub-millisecond precision.
function fraction(at: string) {
  return (at.match(/\.(\d+)/)?.[1] ?? "").padEnd(9, "0");
}

export function rankAttention(items: readonly AttentionItem[]): AttentionItem[] {
  return [...items].sort((a, b) => b.urgency - a.urgency || b.impact - a.impact ||
    Date.parse(a.openedAt) - Date.parse(b.openedAt) || compare(fraction(a.openedAt), fraction(b.openedAt)) ||
    compare(a.id, b.id));
}

const identity = (item: AttentionItem) => JSON.stringify([item.caseId, item.id]);

export function pollDelay(unchanged: number, hidden: boolean) {
  return hidden ? 60000 : Math.min(30000, 5000 * 2 ** unchanged);
}

export function accessDenied(error: unknown) {
  return error instanceof ApiError && [401, 403, 404].includes(error.status);
}

export async function loadAttention(caseId: string | null, signal: AbortSignal) {
  const seen = new Set<string>();
  const rows = new Map<string, AttentionItem>();
  let cursor: string | null = null;
  do {
    const page: AttentionPage | null = await fetchAttention(caseId, cursor, signal).catch(error => {
      if (!cursor || signal.aborted || accessDenied(error)) throw error;
      return null;
    });
    if (!page) return { items: rankAttention([...rows.values()]), more: true, stale: true };
    for (const item of page.items) {
      const key = identity(item);
      const previous = rows.get(key);
      if (!previous || BigInt(item.revision) > BigInt(previous.revision)) rows.set(key, item);
    }
    cursor = page.nextCursor;
    if (cursor) {
      if (seen.has(cursor)) return { items: rankAttention([...rows.values()]), more: true, stale: true };
      if (seen.size >= 2) break;
      seen.add(cursor);
    }
  } while (cursor);
  return { items: rankAttention([...rows.values()]), more: !!cursor, stale: false };
}

export function pending(item: AttentionItem, now: number) {
  return item.dueAt === null || Date.parse(item.dueAt) > now;
}

// A complete snapshot can retire a decision. Keep its revision fence until
// leaving this scope so an old copy cannot announce it again.
export function attentionTracker() {
  const revisions = new Map<string, bigint>();
  let active = new Set<string>();
  const announced = new Map<string, bigint>();
  let first = true;
  return (items: readonly AttentionItem[], now: number, {
    confirmed = [], preview = false, more = false,
  }: { confirmed?: readonly AttentionItem[]; preview?: boolean; more?: boolean } = {}) => {
    const recheck: AttentionItem[] = [];
    const returning = new Map(confirmed.map(item => [identity(item), item]));
    const changes: AttentionItem[] = [];
    const visible: AttentionItem[] = [];
    const next = new Set<string>();
    for (const item of items) {
      const key = identity(item);
      const revision = BigInt(item.revision);
      const previous = revisions.get(key);
      if (previous !== undefined && previous > revision) continue;
      const restored = previous === revision && !active.has(key);
      if (restored && pending(item, now)) {
        const seen = returning.get(key);
        if (!seen || seen.revision !== item.revision || seen.targetId !== item.targetId || seen.kind !== item.kind) {
          recheck.push(item);
          continue;
        }
      }
      if (!preview) revisions.set(key, revision);
      if (!pending(item, now) || next.has(key)) continue;
      visible.push(item);
      next.add(key);
      if (!item.interrupt) continue;
      if (!first && !restored && announced.get(key) !== revision) changes.push(item);
      if (!preview) announced.set(key, revision);
    }
    if (!preview) {
      // A truncated list cannot establish completion for an off-page item.
      active = more ? new Set([...active, ...next]) : next;
      first = false;
    }
    return { changes, visible, recheck };
  };
}

export function invalidatesReview(item: AttentionItem, type: string, data: string) {
  const notice = reachNotice(type, data);
  return !!notice && (notice.type !== "update" || (item.kind === "approval" && item.targetId === notice.requestId));
}

export function reviewHref(item: AttentionItem, caseId: string | null = null) {
  if (item.kind === "approval" && item.caseId === caseId) return null;
  return sectionHref(item.caseId, item.kind === "approval" ? "collections" : "workspace");
}
