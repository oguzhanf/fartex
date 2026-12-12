import { useEffect, useRef, useState } from "react";
import { api, type TimelineItem } from "../api";
import { loadAllPages } from "../paging";
import { createRefetcher, type Refetcher } from "../throttle";

/** The table windows its rows, so this many rows stay smooth. More than this is left to the server's filters (from, to). */
export const TIMELINE_MAX_ROWS = 20000;
const TIMELINE_GAP_MS = 3000;

export interface TimelineData {
  rows: TimelineItem[] | null;
  /** True while pages are still coming. */
  loading: boolean;
  /** True when the walk stopped at the limit and the server has more. */
  more: boolean;
  error: string | null;
  retry: () => void;
}

/**
 * The timeline of a case: the occurrences of all findings in time order. It loads only once the tab is open,
 * and again (throttled) when `stamp` says that the data may have changed.
 */
export function useTimeline(caseId: string, active: boolean, stamp: number): TimelineData {
  const [rows, setRows] = useState<TimelineItem[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [more, setMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const rf = useRef<Refetcher | null>(null);
  const loadedFor = useRef<{ caseId: string; stamp: number } | null>(null);
  const stampRef = useRef(stamp);
  stampRef.current = stamp;

  useEffect(() => {
    let dead = false;
    let have = false;
    setRows(null);
    setMore(false);
    setError(null);
    loadedFor.current = null;
    const run = async () => {
      const at = stampRef.current;
      const first = !have;
      if (first) setLoading(true);
      try {
        const r = await loadAllPages(
          (cursor) => api.listTimeline(caseId, cursor),
          {
            key: (t) => String(t.id),
            // The first load fills the table page by page. A later load swaps the rows once at the end.
            onPage: first ? (all) => !dead && setRows(all) : undefined,
            isStale: () => dead,
            maxItems: TIMELINE_MAX_ROWS,
            maxPages: 200,
          },
        );
        if (dead || r.stale) return;
        have = true;
        loadedFor.current = { caseId, stamp: at };
        setRows(r.items);
        setMore(r.more);
        setError(null);
      } catch (e) {
        if (!dead) setError(e instanceof Error && e.message ? e.message : "Could not load the timeline.");
      } finally {
        if (!dead) setLoading(false);
      }
    };
    const r = createRefetcher(run, { minGapMs: TIMELINE_GAP_MS });
    rf.current = r;
    return () => {
      dead = true;
      r.cancel();
      if (rf.current === r) rf.current = null;
    };
  }, [caseId]);

  // Load when the tab opens, and again when the data may have changed while it is open.
  useEffect(() => {
    if (!active) return;
    const l = loadedFor.current;
    if (l && l.caseId === caseId && l.stamp === stamp) return;
    rf.current?.request();
  }, [active, caseId, stamp]);

  return { rows, loading, more, error, retry: () => rf.current?.request() };
}
