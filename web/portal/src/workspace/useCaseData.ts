import { createGraphClient } from "../graphApi";
import { adaptProjection } from "../graph/liveGraph";
import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import { api, ApiError, type CaseItem, type Collection, type EndpointList, type EvidenceItem, type Finding, type GraphDoc, type GraphReply } from "../api";
import { openEventStream, type EventStreamHandle, type LiveState } from "../events";
import { browserVisibilityEnv, watchPageVisibility } from "../streamGate";
import { createRefetcher, type Refetcher } from "../throttle";
import { ALL_REFRESH, planFor, type RefreshPlan } from "./refreshPlan";
import { reachAccessDenied, reachNotice, type ReachNotice } from "./reachAccess";

export type { ReachNotice } from "./reachAccess";

const ENDPOINTS_POLL_MS = 30000;
/** The least time between two loads of the same list, whatever the stream says. */
const LIST_GAP_MS = 300;
const FINDINGS_GAP_MS = 1000;
const GRAPH_GAP_MS = 1000;

const message = (e: unknown, fallback: string) => (e instanceof Error && e.message ? e.message : fallback);

export async function loadCaseGraph(caseId: string, etag: string | null, investigator?: boolean): Promise<GraphReply | { notice: string }> {
  // An approver can review collection receipts without access to the graph.
  if (investigator === false) return { notice: "Viewing the graph requires the investigator role and access to this case." };
  try {
    return await api.getGraph(caseId, etag);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return { notice: "The graph is unavailable for this case." };
    throw e;
  }
}

export interface CaseData {
  kase: CaseItem | null;
  loadError: string | null;
  evidence: EvidenceItem[] | null;
  findings: Finding[] | null;
  /** True while pages of findings are still coming. The rows so far are in `findings`. */
  findingsLoading: boolean;
  /** True when the portal stopped at its limit of findings and the server has more. */
  findingsMore: boolean;
  listError: string | null;
  collections: Collection[] | null;
  collError: string | null;
  endpoints: EndpointList | null;
  endpointsError: string | null;
  /** The graph document of the case, or null until it has arrived. */
  graph: GraphDoc | null;
  graphEpoch: number;
  graphNotice: string | null;
  graphError: string | null;
  /** Rises when an event can have changed the timeline. */
  timelineStamp: number;
  /** Rises when an agent event arrives or the stream came back: the investigations load again. */
  investigationsStamp: number;
  reachAccessStamp: number;
  briefsStamp: number;
  subscribeReach: (listener: (notice: ReachNotice) => void) => () => void;
  live: LiveState;
  /** When a list of this case last arrived. */
  dataAt: Date | null;
  refresh: () => void;
  refreshCollections: () => void;
  loadEndpoints: () => void;
  /** Reload everything soon, once for a burst of calls. */
  refreshSoon: () => void;
}

interface Refetchers {
  evidence: Refetcher;
  collections: Refetcher;
  findings: Refetcher;
  graph: Refetcher;
}

interface GraphState { graph: GraphDoc | null; epoch: number }

// A clear and replacement can share one React commit. Carry the invalidation
// through that batch, so no prior inspector or slots survive the clear.
export function advanceGraph(state: GraphState, graph: GraphDoc | null): GraphState {
  return { graph, epoch: state.epoch + (state.graph && !graph ? 1 : 0) };
}

/** Everything the workspace shows about one case, kept fresh by the event stream. */
export function useCaseData(caseId: string, investigator?: boolean): CaseData {
  const [kase, setKase] = useState<CaseItem | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [caseAccessDenied, setCaseAccessDenied] = useState(false);
  const [evidence, setEvidence] = useState<EvidenceItem[] | null>(null);
  const [findings, setFindings] = useState<Finding[] | null>(null);
  const [findingsLoading, setFindingsLoading] = useState(false);
  const [findingsMore, setFindingsMore] = useState(false);
  const [listError, setListError] = useState<string | null>(null);
  const [collections, setCollections] = useState<Collection[] | null>(null);
  const [collError, setCollError] = useState<string | null>(null);
  const [endpoints, setEndpoints] = useState<EndpointList | null>(null);
  const [endpointsError, setEndpointsError] = useState<string | null>(null);
  const [{ graph, epoch: graphEpoch }, setGraph] = useReducer(advanceGraph, { graph: null, epoch: 0 });
  const [graphNotice, setGraphNotice] = useState<string | null>(null);
  const [graphError, setGraphError] = useState<string | null>(null);
  const [timelineStamp, setTimelineStamp] = useState(0);
  const [investigationsStamp, setInvestigationsStamp] = useState(0);
  const [reachAccessStamp, setReachAccessStamp] = useState(0);
  const [briefsStamp, setBriefsStamp] = useState(0);
  const [live, setLive] = useState<LiveState>({ kind: "connecting" });
  const [dataAt, setDataAt] = useState<Date | null>(null);
  const rf = useRef<Refetchers | null>(null);
  const reachListeners = useRef(new Set<(notice: ReachNotice) => void>());
  const subscribeReach = useCallback((listener: (notice: ReachNotice) => void) => {
    reachListeners.current.add(listener);
    return () => { reachListeners.current.delete(listener); };
  }, []);

  const refresh = useCallback(() => {
    rf.current?.evidence.request();
    rf.current?.findings.request();
  }, []);
  const refreshCollections = useCallback(() => rf.current?.collections.request(), []);
  const refreshSoon = useCallback(() => {
    const r = rf.current;
    if (!r) return;
    r.evidence.request();
    r.collections.request();
    r.findings.request();
    r.graph.request();
  }, []);

  const loadEndpoints = useCallback(() => {
    api
      .listEndpoints()
      .then((r) => {
        setEndpoints(r);
        setEndpointsError(null);
      })
      .catch((e: unknown) => setEndpointsError(message(e, "Could not load the endpoints.")));
  }, []);

  useEffect(() => {
    // Everything that arrives after the case has changed is dropped.
    let dead = false;

    let haveFindings = false;
    let evidenceScope = 0;
    setGraph(null);
    setGraphNotice(null);
    setGraphError(null);
    setFindingsLoading(false);

    const runEvidence = async () => {
      const scope = evidenceScope;
      try {
        const e = await api.listEvidence(caseId);
        if (dead || scope !== evidenceScope) return;
        setEvidence(e);
        setListError(null);
        setDataAt(new Date());
      } catch (e) {
        if (dead || scope !== evidenceScope) return;
        if (reachAccessDenied(e)) setEvidence([]);
        setListError(message(e, "Could not load the case."));
      }
    };
    const runCollections = async () => {
      try {
        const c = await api.listCollections(caseId);
        if (dead) return;
        setCollections(c);
        setCollError(null);
        setDataAt(new Date());
      } catch (e) {
        if (!dead) setCollError(message(e, "Could not load the collections."));
      }
    };
    const runFindings = async () => {
      // The first load shows each page as it comes. Later loads swap the list once, at the end: a table that
      // shrank to one page and grew again would lose its scroll place and its selection.
      const first = !haveFindings;
      if (first) setFindingsLoading(true);
      try {
        const all = await api.listFindings(caseId, first ? (rows) => !dead && setFindings(rows) : undefined, () => dead);
        if (dead || all.stale) return;
        haveFindings = true;
        setFindings(all.items);
        setFindingsMore(all.more);
        setListError(null);
        setDataAt(new Date());
      } catch (e) {
        if (!dead) setListError(message(e, "Could not load the findings."));
      } finally {
        if (!dead) setFindingsLoading(false);
      }
    };
    const denied = "Viewing the graph requires the investigator role and access to this case.";
    const client = createGraphClient(page => {
      if (dead) return;
      setGraph(page ? adaptProjection(page) : null);
      setGraphNotice(null);
      setGraphError(null);
    }, error => {
      if (dead) return;
      if (error instanceof ApiError && [401, 403, 404].includes(error.status)) {
        setGraphNotice(error.status === 404 ? "The graph is unavailable for this case." : denied);
      } else setGraphError("Could not load the graph.");
    });
    let binding = investigator === false ? null : client.select(caseId);
    const runGraph = async () => {
      if (!binding) setGraphNotice(denied);
      else await binding.refresh();
    };

    const r: Refetchers = {
      evidence: createRefetcher(runEvidence, { minGapMs: LIST_GAP_MS }),
      collections: createRefetcher(runCollections, { minGapMs: LIST_GAP_MS }),
      findings: createRefetcher(runFindings, { minGapMs: FINDINGS_GAP_MS }),
      graph: createRefetcher(runGraph, { minGapMs: GRAPH_GAP_MS }),
    };
    rf.current = r;

    api
      .getCase(caseId)
      .then((k) => !dead && setKase(k))
      .catch((e: unknown) => {
        if (dead) return;
        setLoadError(
          (e as { status?: number } | null)?.status === 404
            ? "This case was not found. Press g then c to return to the case list."
            : message(e, "Could not load the case."),
        );
      });
    r.evidence.request();
    r.collections.request();
    r.findings.request();
    r.graph.request();

    const clearScopedEvidence = () => {
      evidenceScope += 1;
      setEvidence(null);
      setReachAccessStamp((n) => n + 1);
    };
    const publishReach = (notice: ReachNotice) => reachListeners.current.forEach((listener) => listener(notice));
    const apply = (p: RefreshPlan, notice: ReachNotice = { type: "reconnect" }) => {
      if (p.reach) {
        if (notice.type === "access") clearScopedEvidence();
        publishReach(notice);
      }
      if (p.evidence) r.evidence.request();
      if (p.collections) r.collections.request();
      if (p.findings) r.findings.request();
      if (p.graph) r.graph.request();
      if (p.timeline) setTimelineStamp((n) => n + 1);
      if (p.briefs) setBriefsStamp((n) => n + 1);
      if (p.investigations) setInvestigationsStamp((n) => n + 1);
      if (p.endpoints) loadEndpoints();
    };
    let firstLive = true;
    let streamDenied = false;
    let connected = false;
    const disconnect = () => {
      if (!connected) return;
      connected = false;
      publishReach({ type: "disconnect" });
    };
    let stream: EventStreamHandle | null = null;
    let streamGeneration = 0;
    let lastEventId: string | undefined;
    const open = () => {
      if (stream || dead) return;
      const generation = ++streamGeneration;
      stream = openEventStream({
        url: api.eventsUrl(caseId),
        lastEventId,
        onEvent: (ev) => {
          binding?.onEvent(ev);
          if (ev.type === "session.ended") setGraphNotice(denied);
          const plan = planFor(ev.type);
          // The binding already handles graph revisions and access invalidation.
          const refreshGraph = plan.graph && ev.type !== "graph.changed" && ev.type !== "reach.access_changed";
          apply({ ...plan, graph: refreshGraph }, plan.reach ? (reachNotice(ev.type, ev.data) ?? undefined) : undefined);
        },
        onState: (s) => {
          if (streamDenied && s.kind === "live" && investigator !== false) binding = client.select(caseId);
          binding?.onState(s);
          if (s.kind === "live") connected = true;
          else disconnect();
          setLive(s);
          if (s.kind !== "live") return;
          if (streamDenied) {
            streamDenied = false;
            setCaseAccessDenied(false);
          }
          if (firstLive) {
            firstLive = false;
            r.evidence.request();
            r.collections.request();
            return;
          }
          // After a reconnect, load everything once so nothing is missed.
          apply({ ...ALL_REFRESH, graph: false });
        },
        onAccessDenied: () => {
          if (streamDenied) return;
          streamDenied = true;
          binding?.onAccessDenied();
          setGraphNotice(denied);
          apply({ ...ALL_REFRESH, graph: false }, { type: "access" });
          setCaseAccessDenied(true);
        },
        onUnauthorized: () => {
          // A closed fetch can still resolve 401 after a visibility pause.
          if (dead || generation !== streamGeneration) return;
          binding?.onUnauthorized();
          setGraphNotice(denied);
          window.dispatchEvent(new Event("fartex:unauthorized"));
        },
      });
    };
    const shut = () => {
      if (!stream) return;
      streamGeneration++;
      lastEventId = stream.lastId() ?? lastEventId;
      stream.close();
      stream = null;
    };
    open();
    // A tab nobody looks at gives up its stream (see streamGate.ts): six open case tabs would otherwise use all six
    // connections Chrome allows to this host, and the next page load would wait in a queue.
    const unwatch = watchPageVisibility(browserVisibilityEnv(), {
      pause: () => {
        disconnect();
        setLive({ kind: "connecting" });
        shut();
      },
      resume: () => {
        setLive({ kind: "connecting" });
        open();
      },
    });
    return () => {
      dead = true;
      binding?.close();
      unwatch();
      shut();
      r.evidence.cancel();
      r.collections.cancel();
      r.findings.cancel();
      r.graph.cancel();
      if (rf.current === r) rf.current = null;
    };
  }, [caseId, investigator, loadEndpoints]);

  // The collector state comes with the endpoint list. Ask again now and then.
  useEffect(() => {
    loadEndpoints();
    const t = setInterval(loadEndpoints, ENDPOINTS_POLL_MS);
    return () => clearInterval(t);
  }, [loadEndpoints]);

  return {
    kase,
    loadError: caseAccessDenied ? "Access to this case could not be verified." : loadError,
    evidence,
    findings,
    findingsLoading,
    findingsMore,
    listError,
    collections,
    collError,
    endpoints,
    endpointsError,
    graph: investigator === false || caseAccessDenied ? null : graph,
    graphEpoch,
    graphNotice,
    graphError,
    timelineStamp,
    investigationsStamp,
    reachAccessStamp,
    briefsStamp,
    subscribeReach,
    live,
    dataAt,
    refresh,
    refreshCollections,
    loadEndpoints,
    refreshSoon,
  };
}
