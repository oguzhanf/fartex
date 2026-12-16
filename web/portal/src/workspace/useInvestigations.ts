import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, type InvestigationNote, type InvestigationRun, type InvestigationStep } from "../api";
import { isActive } from "../investigations";
import { loadAllPages } from "../paging";
import { createRefetcher, type Refetcher } from "../throttle";

/** The least time between two loads of the investigations, whatever the stream says. */
const GAP_MS = 700;
/** While a run is active the portal also asks now and then, so that an event that was lost never leaves a stale `running`. */
export const ACTIVE_POLL_MS = 5000;
const MAX_RUN_PAGES = 4;
const MAX_STEP_PAGES = 20;
const MAX_NOTE_PAGES = 10;

const message = (e: unknown, fallback: string) => (e instanceof Error && e.message ? e.message : fallback);

export interface RunDetailState {
  run: InvestigationRun;
  steps: InvestigationStep[];
  notes: InvestigationNote[];
  /** True when the run has more steps than the portal loads. */
  stepsMore: boolean;
  fetchedAt: Date;
}

export interface InvestigationsData {
  caseId: string;
  stamp: number;
  /** Newest first. Null until the first load. */
  runs: InvestigationRun[] | null;
  runsError: string | null;
  runsFetchedAt: Date | null;
  /** Every note of the case, oldest first. */
  notes: InvestigationNote[];
  /** The run that is open: the one the person chose, else the newest. */
  openRunId: string | null;
  detail: RunDetailState | null;
  detailError: string | null;
  starting: boolean;
  startError: string | null;
  /** True while a stop request is on its way. */
  stopping: boolean;
  openRun: (id: string | null) => void;
  start: () => Promise<void>;
  /** Asks the server to stop the run. Gives the run as the server answers: it can already be ended, or still active. Null when the request failed. */
  stop: (runId: string) => Promise<InvestigationRun | null>;
  refresh: () => void;
}

/**
 * The investigations of one case. The caller raises `stamp` when an agent event arrives or the stream came back: every rise
 * loads runs, the open run (with its steps) and the notes again, at most once in a while. A run that is active is also
 * loaded on a timer, so the view cannot stay on `running` after the run ended.
 */
export function useInvestigations(caseId: string, stamp: number, enabled = true): InvestigationsData {
  const [runs, setRuns] = useState<InvestigationRun[] | null>(null);
  const [runsError, setRunsError] = useState<string | null>(null);
  const [runsFetchedAt, setRunsFetchedAt] = useState<Date | null>(null);
  const [notes, setNotes] = useState<InvestigationNote[]>([]);
  const [chosen, setChosen] = useState<string | null>(null);
  const [detail, setDetail] = useState<RunDetailState | null>(null);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [starting, setStarting] = useState(false);
  const [startError, setStartError] = useState<string | null>(null);
  const [stopping, setStopping] = useState(false);
  const rf = useRef<Refetcher | null>(null);
  const openId = useRef<string | null>(null);

  const openRunId = chosen ?? runs?.[0]?.id ?? null;
  openId.current = openRunId;

  useEffect(() => {
    if (!enabled) return;
    let dead = false;
    const run = async () => {
      // The runs.
      let list: InvestigationRun[] | null = null;
      try {
        const r = await loadAllPages((c) => api.listInvestigations(caseId, c), { key: (x) => x.id, maxPages: MAX_RUN_PAGES, isStale: () => dead });
        if (dead || r.stale) return;
        list = r.items;
        setRuns(list);
        setRunsFetchedAt(new Date());
        setRunsError(null);
      } catch (e) {
        if (!dead) setRunsError(message(e, "Could not load the investigations."));
      }
      // The open run, with its steps. It is the chosen one, or else the newest.
      const id = openId.current ?? list?.[0]?.id ?? null;
      if (id) {
        try {
          let first: Awaited<ReturnType<typeof api.getInvestigation>> | null = null;
          const steps = await loadAllPages<InvestigationStep>(
            async (c) => {
              const d = await api.getInvestigation(id, c);
              if (!first) first = d;
              return d.steps;
            },
            { key: (s) => String(s.seq), maxPages: MAX_STEP_PAGES, isStale: () => dead },
          );
          if (dead || steps.stale || !first) return;
          const d = first as Awaited<ReturnType<typeof api.getInvestigation>>;
          setDetail({ run: d.run, steps: steps.items, notes: d.notes, stepsMore: steps.more, fetchedAt: new Date() });
          setDetailError(null);
          // The list may be older than the run: keep the run that was read last.
          setRuns((cur) => (cur ? cur.map((x) => (x.id === d.run.id ? d.run : x)) : cur));
        } catch (e) {
          if (!dead) setDetailError(message(e, "Could not load the investigation."));
        }
      } else if (!dead) {
        setDetail(null);
      }
      // The notes of the case, for the findings and the hosts.
      try {
        const n = await loadAllPages<InvestigationNote>((c) => api.listNotes(caseId, c), { key: (x) => x.id, maxPages: MAX_NOTE_PAGES, isStale: () => dead });
        if (!dead && !n.stale) setNotes(n.items);
      } catch {
        /* the notes of a run are in its detail; the case list is a convenience */
      }
    };
    const r = createRefetcher(run, { minGapMs: GAP_MS });
    rf.current = r;
    r.request();
    return () => {
      dead = true;
      r.cancel();
      if (rf.current === r) rf.current = null;
    };
  }, [caseId, enabled]);

  // Every rise of the stamp (an agent event, or the stream came back) loads again.
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    rf.current?.request();
  }, [stamp]);

  // A new choice of run loads that run.
  useEffect(() => {
    rf.current?.request();
  }, [chosen]);

  // While a run is active, ask now and then whatever the stream says.
  const anyActive = !!runs?.some(isActive) || (detail ? isActive(detail.run) : false);
  useEffect(() => {
    if (!anyActive) return;
    const t = setInterval(() => rf.current?.request(), ACTIVE_POLL_MS);
    return () => clearInterval(t);
  }, [anyActive]);

  const refresh = useCallback(() => rf.current?.request(), []);
  const start = useCallback(async () => {
    setStarting(true);
    setStartError(null);
    try {
      const r = await api.startInvestigation(caseId);
      setChosen(r.id);
      setRuns((cur) => [r, ...(cur ?? []).filter((x) => x.id !== r.id)]);
      rf.current?.request();
    } catch (e) {
      setStartError(message(e, "Could not start the investigation."));
    } finally {
      setStarting(false);
    }
  }, [caseId]);
  const stop = useCallback(async (runId: string) => {
    setStopping(true);
    try {
      const r = await api.stopInvestigation(runId);
      setRuns((cur) => (cur ? cur.map((x) => (x.id === r.id ? r : x)) : cur));
      setDetail((d) => (d && d.run.id === r.id ? { ...d, run: r } : d));
      rf.current?.request();
      return r;
    } catch (e) {
      setStartError(message(e, "Could not stop the investigation."));
      rf.current?.request();
      return null;
    } finally {
      setStopping(false);
    }
  }, []);

  return useMemo(
    () => ({ caseId, stamp, runs, runsError, runsFetchedAt, notes, openRunId, detail: detail && detail.run.id === openRunId ? detail : null, detailError, starting, startError, stopping, openRun: setChosen, start, stop, refresh }),
    [caseId, stamp, runs, runsError, runsFetchedAt, notes, openRunId, detail, detailError, starting, startError, stopping, start, stop, refresh],
  );
}
