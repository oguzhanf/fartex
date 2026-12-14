import { useEffect, useMemo, useState } from "react";
import {
  AnalysisError, analysisError, fetchAnalysisProgress, fetchEvent, fetchEventCSV, fetchEvents, scopeDenied,
  type AnalysisProgressView, type EventPage, type EventQuery, type EventRecord,
} from "../analysisApi";
import { api } from "../api";

type Notice = "refresh" | "access";
const UPDATE_DELAY = 200;
const MAX_ROWS = 2_000;
const DEFAULT_QUERY: EventQuery = { include_unknown: true };

export function subscribeAnalysis(caseId: string, listener: (notice: Notice) => void) {
  const url = api.eventsUrl(caseId);
  const refresh = () => listener("refresh");
  const access = () => listener("access");
  window.addEventListener(`${url}:analysis:refresh`, refresh);
  window.addEventListener(`${url}:analysis:access`, access);
  return () => {
    window.removeEventListener(`${url}:analysis:refresh`, refresh);
    window.removeEventListener(`${url}:analysis:access`, access);
  };
}

export interface EventSearchState {
  query: EventQuery;
  page: EventPage | null;
  capped: boolean;
  pending: "search" | "more" | null;
  stale: boolean;
  error: AnalysisError | null;
  progress: AnalysisProgressView | null;
  progressError: AnalysisError | null;
  detail: { id: string; event?: EventRecord; error?: AnalysisError } | null;
  exporting: boolean;
  exportError: AnalysisError | null;
  exportCoverage: Awaited<ReturnType<typeof fetchEventCSV>> | null;
}

function initialState(): EventSearchState {
  return {
    query: DEFAULT_QUERY, page: null, capped: false, pending: "search", stale: false, error: null,
    progress: null, progressError: null, detail: null, exporting: false, exportError: null, exportCoverage: null,
  };
}

export function waitingToRetry(error: AnalysisError | null | undefined, now = Date.now()): boolean {
  return error?.retryAt != null && error.retryAt > now;
}

/** All reads belong to one case. Abort is also the fence for late replies from cancelled reads. */
export function createEventSearch(caseId: string, changed: (state: EventSearchState) => void) {
  let state = initialState();
  let search: AbortController | undefined;
  let queue: AbortController | undefined;
  let detail: AbortController | undefined;
  let csv: AbortController | undefined;
  let update: ReturnType<typeof setTimeout> | undefined;
  let restoreFocus: (() => void) | undefined;

  const patch = (fields: Partial<EventSearchState>) => {
    state = { ...state, ...fields };
    changed(state);
  };

  function stop() {
    clearTimeout(update);
    update = undefined;
    search?.abort();
    queue?.abort();
    detail?.abort();
    csv?.abort();
    restoreFocus = undefined;
  }

  function denied(error: AnalysisError) {
    stop();
    patch({
      page: null, capped: false, pending: null, stale: false, progress: null, detail: null,
      exporting: false, exportError: null, exportCoverage: null, error, progressError: error,
    });
  }

  function searchPage(query: EventQuery, cursor?: string) {
    search?.abort();
    const ctl = new AbortController();
    search = ctl;
    const previous = cursor ? state.page : null;
    patch({ query, pending: cursor ? "more" : "search", error: null, stale: !!state.page && !cursor });
    void fetchEvents(caseId, { ...query, cursor }, ctl.signal).then((page) => {
      if (ctl.signal.aborted) return;
      if (previous && previous.snapshot_id !== page.snapshot_id) throw new AnalysisError(409, "stale_cursor");
      const items = previous ? [...new Map([...previous.items, ...page.items].map((item) => [item.id, item])).values()] : page.items;
      const capped = items.length > MAX_ROWS || (items.length === MAX_ROWS && page.next_cursor !== null);
      patch({ page: { ...page, items: items.slice(0, MAX_ROWS) }, capped, pending: null, stale: false });
    }).catch((cause: unknown) => {
      if (ctl.signal.aborted) return;
      const error = analysisError(cause);
      if (scopeDenied(error)) denied(error);
      else patch({ error, pending: null, stale: !!state.page });
    }).finally(() => {
      if (search === ctl) restoreFocus = undefined;
    });
  }

  function loadProgress() {
    if (waitingToRetry(state.progressError)) return;
    queue?.abort();
    const ctl = new AbortController();
    queue = ctl;
    patch({ progressError: null });
    void fetchAnalysisProgress(caseId, ctl.signal).then((progress) => {
      if (!ctl.signal.aborted) patch({ progress });
    }).catch((cause: unknown) => {
      if (ctl.signal.aborted) return;
      const error = analysisError(cause);
      if (scopeDenied(error)) denied(error);
      else patch({ progressError: error });
    });
  }

  function closeDetail() {
    detail?.abort();
    patch({ detail: null });
  }

  function submit(query: EventQuery) {
    if (waitingToRetry(state.error)) return;
    if (update !== undefined || (state.progressError && scopeDenied(state.progressError))) {
      clearTimeout(update);
      update = undefined;
      loadProgress();
    }
    csv?.abort();
    restoreFocus = undefined;
    detail?.abort();
    patch({ detail: null, exporting: false, exportError: null, exportCoverage: null });
    searchPage(query);
  }

  function invalidate(notice: Notice) {
    if (notice === "access") {
      denied(new AnalysisError(403, "scope_changed"));
      return;
    }
    if (update !== undefined) return;
    // Task 8 uses the same frame for new commits and source-scope withdrawals.
    // Drop the old authorized view before relying on responses from the new scope.
    const hold = waitingToRetry(state.error);
    stop();
    patch({
      page: null, capped: false, pending: hold ? null : "search", stale: false, progress: null, detail: null,
      exporting: false, exportError: null, exportCoverage: null,
    });
    update = setTimeout(() => {
      update = undefined;
      if (!waitingToRetry(state.error)) searchPage(state.query);
      loadProgress();
    }, UPDATE_DELAY);
  }

  return {
    current: () => state,
    start() { searchPage(state.query); loadProgress(); },
    submit,
    retryProgress: loadProgress,
    more(focus: () => void) {
      const cursor = state.page?.next_cursor;
      if (!cursor || state.pending || state.stale || state.capped) return;
      restoreFocus = focus;
      searchPage(state.query, cursor);
    },
    cancelPage() {
      if (state.pending !== "more") return;
      search?.abort();
      patch({ pending: null });
      restoreFocus?.();
      restoreFocus = undefined;
    },
    closeDetail,
    async openDetail(id: string) {
      if (state.detail?.id === id && waitingToRetry(state.detail.error)) return;
      detail?.abort();
      const ctl = new AbortController();
      detail = ctl;
      patch({ detail: { id } });
      try {
        const event = await fetchEvent(caseId, id, ctl.signal);
        if (!ctl.signal.aborted) patch({ detail: { id, event } });
      } catch (cause) {
        if (ctl.signal.aborted) return;
        const error = analysisError(cause);
        if (scopeDenied(error)) denied(error);
        else patch({ detail: { id, error } });
      }
    },
    async exportCSV() {
      const token = state.page?.snapshot_token;
      if (!token || state.stale || state.exporting || waitingToRetry(state.exportError)) return;
      const ctl = new AbortController();
      csv = ctl;
      patch({ exporting: true, exportCoverage: null, exportError: null });
      try {
        const exportCoverage = await fetchEventCSV(caseId, state.query, token, ctl.signal);
        if (ctl.signal.aborted) return;
        patch({ exporting: false, exportCoverage });
      } catch (cause) {
        if (ctl.signal.aborted) return;
        const error = analysisError(cause);
        if (scopeDenied(error)) denied(error);
        else patch({ exporting: false, exportError: error });
      }
    },
    invalidate,
    dispose() { stop(); state = initialState(); },
  };
}

export function useEventSearch(caseId: string) {
  const [view, setView] = useState(() => ({ caseId, state: initialState() }));
  const reader = useMemo(() => createEventSearch(caseId, (state) => setView({ caseId, state })), [caseId]);
  useEffect(() => {
    const unsubscribe = subscribeAnalysis(caseId, reader.invalidate);
    reader.start();
    return () => { unsubscribe(); reader.dispose(); };
  }, [caseId, reader]);
  return { reader, state: view.caseId === caseId ? view.state : initialState() };
}
