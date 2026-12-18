import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { buildActivity, type ActivityRow, type Selection } from "../activity";
import { api, type Endpoint, type Finding, type ReachEvidence } from "../api";
import { canCancel, unreachableLine } from "../collections";
import { isModalOpen, runCommand, useCommand } from "../commands";
import { buildDocModel, isEntityKind, nodeId, type GraphView as ViewName, type WorkView } from "../graph/model";
import { hostDetail, hostRelationshipId, RelationshipInspector, useRelationshipLabels, type RelationshipDetail } from "../graph/RelationshipTools";
import { hostTurns } from "../graph/hostsMapLayout";
import { buildHostOverview, defaultViewFor } from "../graph/hosts";
import { adaptProjection, projectModel, viewSlots } from "../graph/liveGraph";
import { ReplayControls, ReplayEvents, ReplayInspector } from "../graph/ReplayControls";
import { availableBounds, incidentBounds, loadReplay, replayVisibility, type WindowUTC } from "../graph/replay";
import type { ReplayPage, ReplayQuery } from "../graphApi";
import { groupDuplicates } from "../graph/relationshipFolding";
import type { SlotMap } from "../graph/stableLayout";
import { buildActivityModel } from "../graph/activityModel";
import { FOLD_PAGE, indexActivity, revealFor, searchAll, selectActivity, type Focus } from "../graph/activityView";
import { allFilters, type Filters } from "../graph/filter";
import { pointsFromDoc } from "../graph/timebrush";
import { Icon } from "../Icons";
import { CANVAS_MIN, INSPECTOR_MAX, INSPECTOR_MIN, PANEL_MIN, PANEL_TABS, type PanelTab } from "../layoutPrefs";
import { panelHeightForTab } from "../panelSize";
import type { PaletteItem } from "../palette";
import { sectionHref, type CaseSection, type BriefPage } from "../route";
import { useLayout } from "../shell/layout";
import { Resizer } from "../shell/Resizer";
import { notify, shell, useShell } from "../shellStore";
import { canInvestigate, isActive, notesPerHost } from "../investigations";
import { DataTable } from "../tables/DataTable";
import { showText } from "../text";
import { collectionTone } from "../tone";
import { ErrorLine, Skeleton } from "../ui";
import { forPage, useKeydown } from "../uiWork";
import { EndpointPicker } from "./EndpointPicker";
import { Inspector } from "./Inspector";
import { activityColumns, collectionColumns, endpointColumns, evidenceColumns, findingColumns, type CollectionRow, type EvidenceRow, type TableContext } from "./tables";
import { guidedRows } from "./reachAccess";
import type { RequestView } from "./ReachWorkspace";
import { TimelinePanel } from "./TimelinePanel";
import { viewForSelection } from "./viewSelection";
import { UploadTray } from "./UploadTray";
import { InvestigatorContext, type InvestigatorValue } from "./investigatorContext";
import { useInvestigations } from "./useInvestigations";
import { useCaseData } from "./useCaseData";
import { useUploads } from "./useUploads";

// The graph and its renderer load on demand: they are a chunk of their own.
// The investigator panel is not needed to draw the case: it loads when its tab is opened (its code stays out of the case chunk).
const InvestigatorPanel = lazy(() => import("./InvestigatorPanel").then((m) => ({ default: m.InvestigatorPanel })));
const ReachWorkspace = lazy(() => import("./ReachWorkspace"));
const BriefsWorkspace = lazy(() => import("./BriefsWorkspace"));
const EventSearch = lazy(() => import("./EventSearch"));
const GraphView = lazy(() => import("../graph/GraphView"));
// The Hosts overview is a chunk of its own too: a case that opens on the graph never loads it, and the other way round.
const HostsOverviewView = lazy(() => import("../graph/HostsOverview").then((m) => ({ default: m.HostsOverviewView })));

const evKey = (e: EvidenceRow) => e.id;
const fiKey = (f: Finding) => f.id;
const coKey = (c: CollectionRow) => c.id;
const enKey = (e: Endpoint) => e.id;
const acKey = (r: ActivityRow) => r.id;
const evText = (e: EvidenceRow) => "request" in e ? `Verified collection item ${e.id} ${e.request.scope.source}` : `${e.original_name} ${e.sha256} ${e.kind}`;
const fiText = (f: Finding) => `${f.title} ${f.summary} ${f.severity ?? ""} ${f.certainty ?? ""}`;
const coText = (c: CollectionRow) => "request" in c ? `Guided ${c.request.scope.source} ${c.request.scope.profile_id} ${c.request.job_status ?? c.request.state} ${c.request.outcome ?? ""}` : `${c.endpoint_hostname} ${c.profile} ${c.status}`;
const enText = (e: Endpoint) => `${e.hostname} ${e.os}`;
const acText = (r: ActivityRow) => r.text;

const TAB_WORDS: Record<PanelTab, string> = {
  activity: "Activity",
  evidence: "Evidence",
  findings: "Findings",
  timeline: "Timeline",
  investigator: "Investigator",
  collections: "Collections",
  endpoints: "Endpoints",
};

/** How many selections keep what they brought in. */
const REVEAL_KEEP = 4;
const noFresh = new Set<string>();

const message = (e: unknown, fallback: string) => (e instanceof Error && e.message ? e.message : fallback);
const fileDrag = (e: DragEvent) => !!e.dataTransfer && Array.from(e.dataTransfer.types).includes("Files");

interface Props {
  caseId: string;
  operatorId: string;
  investigator?: boolean;
  section?: Exclude<CaseSection, "workspace">;
  briefPage?: BriefPage;
}

/** The case workspace: graph, lower panel, inspector. Everything is one set of objects with three views. */
export default function CaseWorkspace(props: Props) {
  const [generation, setGeneration] = useState(0);
  const refresh = useRef<() => void>(() => {});
  const up = useUploads(props.caseId, () => refresh.current());
  const resume = useCallback(() => setGeneration(g => g + 1), []);
  // Return through the normal authorized snapshot path. Keep pending uploads
  // outside the binding so replacing it cannot lose their progress or controls.
  return <WorkspaceBody key={JSON.stringify([props.caseId, props.operatorId, generation])} {...props}
    up={up} refresh={refresh} restoreFocus={generation > 0} resume={resume} />;
}

function WorkspaceBody({ caseId, operatorId, investigator, section, briefPage, up, refresh, resume, restoreFocus }: Props & {
  up: ReturnType<typeof useUploads>; refresh: { current: () => void }; resume: () => void; restoreFocus: boolean;
}) {
  const live = useCaseData(caseId, investigator);
  useLayoutEffect(() => { refresh.current = live.refreshSoon; }, [live.refreshSoon, refresh]);
  const [query, setQuery] = useState<ReplayQuery | null>(null);
  const [result, setResult] = useState<{ query: ReplayQuery; page?: ReplayPage }>();
  const [savedBounds, setBounds] = useState<{ knownAt: string; window: WindowUTC }>();
  const [pinnedEpoch, setPinnedEpoch] = useState<number>();
  const visibility = replayVisibility(pinnedEpoch, live.graphEpoch, live.graph?.version);
  const replaying = visibility !== "live";
  const page = visibility === "ready" && query && result?.query === query ? result.page : undefined;
  const bounds = availableBounds(query, page, savedBounds);
  const changeReplay = useCallback((next: ReplayQuery | null) => {
    if (!next) return resume();
    setPinnedEpoch(live.graphEpoch);
    setQuery(next);
  }, [resume, live.graphEpoch]);
  useEffect(() => {
    if (!query) return;
    const controller = new AbortController();
    const { signal } = controller;
    loadReplay(caseId, query, signal).then(value => {
      if (signal.aborted) return;
      if (query.mode === "revision") setBounds({ knownAt: query.knownAt, window: incidentBounds(value) });
      setResult({ query, page: value });
    }).catch(() => {
      if (!signal.aborted) setResult({ query });
    });
    return () => controller.abort();
  }, [caseId, query]);
  const historical = useMemo(() => page ? adaptProjection({
    ...page.projection, edges: [...page.projection.edges, ...page.unknownTime],
  }) : null, [page]);
  const data = replaying ? { ...live, graph: historical } : live;
  const { prefs, update } = useLayout();
  const [sel, setSel] = useState<Selection | null>(null);
  const [inspOpen, setInspOpen] = useState(false);
  const [relationshipId, setRelationship] = useState<string | null>(null);
  const [reachView, setReachView] = useState<RequestView>({ rows: null, fetchedAt: null, error: null });
  const receiptId = useRef<string | null>(null);
  const relationshipLabels = useRelationshipLabels();
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  // The Activity view: what to focus on, which folded groups are open (and how far), and what a selection brought in.
  const [focus, setFocus] = useState<Focus>({ mode: "findings" });
  const [pages, setPages] = useState<ReadonlyMap<string, number>>(() => new Map());
  const [revealLog, setRevealLog] = useState<readonly { sel: string; ids: string[] }[]>([]);
  const [filters, setFilters] = useState<Filters>(allFilters);
  const [picking, setPicking] = useState<{ endpointId?: string } | null>(null);
  const [confirmId, setConfirmId] = useState<string | null>(null);
  // The confirm of "Cancel this investigation".
  const [confirmStop, setConfirmStop] = useState(false);
  const [roster, setRoster] = useState(false);
  const [fresh, setFresh] = useState<ReadonlySet<string>>(() => new Set());
  const [dragging, setDragging] = useState(false);
  const [mainH, setMainH] = useState(0);
  // The view of the canvas that the person chose: Hosts, Evidence trail or Activity. Null until they choose; then the case's own default applies.
  const [chosen, setChosen] = useState<WorkView | null>(null);
  // The graph has the whole height: the lower panel is out of the way until the same key is pressed again.
  const [maximised, setMaximised] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const mainRef = useRef<HTMLDivElement>(null);
  const known = useRef<Set<string> | null>(null);
  const pendingSel = useRef<string | null>(null);

  const aiModel = useShell().model;
  const inv = useInvestigations(caseId, data.investigationsStamp);
  const { kase, evidence, findings, collections, endpoints } = data;
  const guided = useMemo(() => guidedRows(caseId, reachView.rows), [caseId, reachView.rows]);
  const evidenceRows = useMemo(() => evidence && [...guided.evidence, ...evidence], [guided, evidence]);
  const collectionRows = useMemo(() => collections && [...guided.collections, ...collections], [guided, collections]);
  const loaded = !!kase && evidence !== null && findings !== null && collections !== null;
  // The graph document is the other half: a layout made before it arrived is not kept.
  const graphReady = loaded && data.graph !== null;
  // Reset before rendering descendants. Otherwise a replacement page in the
  // same commit could reserve slots or open an inspector for the old focus.
  const [graphEpoch, setGraphEpoch] = useState(data.graphEpoch);
  if (graphEpoch !== data.graphEpoch || (query && visibility === "withdrawn") || (replaying && section)) {
    setQuery(null);
    if (section) setPinnedEpoch(undefined);
    setResult(undefined);
    setBounds(undefined);
    setGraphEpoch(data.graphEpoch);
    setRelationship(null);
    setMaximised(false);
    setFocus({ mode: "findings" });
    setExpanded(new Set());
    setPages(new Map());
    setRevealLog([]);
    if (sel && sel.kind !== "run") {
      setSel(null);
      setInspOpen(false);
    }
  }
  // The Hosts overview, and the view that the case opens on (see `defaultViewFor`). A choice of the person always wins.
  const overview = useMemo(() => (data.graph ? buildHostOverview(data.graph) : null), [data.graph]);
  const hostSlots = useMemo(() => ({ turns: new Map<string, number>() }), [caseId, operatorId, graphEpoch, replaying]);
  const turns = useMemo(() => hostTurns(overview?.rows ?? [], hostSlots.turns), [overview, hostSlots]);
  useLayoutEffect(() => { hostSlots.turns = turns; }, [turns, hostSlots]);
  useEffect(() => {
    if (overview && !chosen) setChosen(defaultViewFor(overview));
  }, [overview, chosen]);
  const decided: WorkView | null = !data.graph ? null : chosen ?? (overview ? defaultViewFor(overview) : null);
  const workView: WorkView = decided ?? "trail";
  // The graph views build their model from `view`; the Hosts overview has no graph model, so it leaves the trail's.
  const view: ViewName = workView === "hosts" ? "trail" : workView;
  const workViewRef = useRef<WorkView>(workView);
  workViewRef.current = workView;

  // --- the model: built here, drawn by the graph, listed by the tables ---------
  const ix = useMemo(() => (data.graph ? indexActivity(data.graph) : null), [data.graph]);
  const revealed = useMemo(() => new Set(revealLog.flatMap((r) => r.ids)), [revealLog]);
  const activityView = useMemo(
    () => (view === "activity" && ix ? selectActivity(ix, { focus, severities: filters.severities, expanded: pages, reveal: revealed }) : null),
    [view, ix, focus, filters.severities, pages, revealed],
  );
  const graphCase = useMemo<typeof kase>(() => {
    if (!page || !kase) return kase;
    const status = page.projection.caseStatus;
    return status === "open" || status === "closed" || status === "contained" ? { ...kase, status } : null;
  }, [page, kase]);
  const baseModel = useMemo(
    () =>
      view === "activity" && ix && activityView
        ? buildActivityModel({ kase: graphCase, doc: data.graph }, ix, activityView)
        : buildDocModel({ kase: graphCase, doc: data.graph, collections: replaying ? [] : collections ?? [], endpoints: replaying ? [] : endpoints?.items ?? [] }, { view, expanded }),
    [graphCase, data.graph, collections, endpoints, view, expanded, ix, activityView, replaying],
  );
  const model = useMemo(() => data.graph ? projectModel(baseModel, data.graph) : baseModel, [baseModel, data.graph]);
  const { drawing, membersById } = useMemo(() => {
    const { edges, membersById } = groupDuplicates(model.edges, model.foldedInto.size ? data.graph?.edges : undefined);
    return { drawing: membersById.size ? { ...model, edges } : model, membersById };
  }, [model, data.graph]);
  // Resolve against the current scope every time. Never retain prior evidence
  // or reasoning when an upsert replaces an assertion or a removal hides it.
  const relationship = useMemo<RelationshipDetail | null>(() => {
    if (!relationshipId || !data.graph) return null;
    if (workView === "hosts" && overview) {
      const link = overview.links.find(l => hostRelationshipId(l) === relationshipId);
      const name = (id: string) => overview.rows.find(row => row.id === id)?.label ?? "";
      return link ? hostDetail(link, name(link.a), name(link.b)) : null;
    }
    const e = drawing.edges.find(edge => edge.id === relationshipId);
    if (!e) return null;
    const original = data.graph.edges.find(edge => edge.id === e.id);
    const name = (id: string) => showText(data.graph?.nodes.find(n => n.id === id)?.label ?? model.byId.get(id)?.raw ?? "");
    return { id: e.id, label: e.label, source: name(original?.source ?? e.source),
      target: name(original?.target ?? e.target), presentation: e.presentation, members: membersById.get(e.id) };
  }, [relationshipId, data.graph, workView, model, overview, drawing, membersById]);
  useEffect(() => {
    if (!relationship && (!query || page)) setRelationship(null);
  }, [relationship, query, page]);
  const reservations = useMemo<Record<ViewName, SlotMap>>(
    () => ({ trail: new Map(), activity: new Map() }), [caseId, operatorId, graphEpoch, replaying],
  );
  const slots = useMemo(() => viewSlots(model, reservations[view]), [model, reservations, view]);
  useLayoutEffect(() => {
    if (data.graph) reservations[view] = slots;
  }, [reservations, view, slots, data.graph]);

  // --- what is new since the case was opened -----------------------------------
  useEffect(() => {
    // The first set is taken when every page of findings is in: else each later page would show as new.
    if (!loaded || data.findingsLoading) return;
    const ids = [
      ...evidence.map((e) => nodeId("evidence", e.id)),
      ...findings.map((f) => nodeId("finding", f.id)),
      ...collections.map((c) => nodeId("collection", c.id)),
    ];
    if (known.current === null) {
      known.current = new Set(ids);
      return;
    }
    const seen = known.current;
    const added = ids.filter((i) => !seen.has(i));
    if (added.length > 0) {
      added.forEach((i) => seen.add(i));
      setFresh((f) => new Set([...f, ...added]));
    }
  }, [loaded, data.findingsLoading, evidence, findings, collections]);
  const markSeen = useCallback(
    (id: string) =>
      setFresh((f) => {
        if (!f.has(id)) return f;
        const n = new Set(f);
        n.delete(id);
        return n;
      }),
    [],
  );

  // --- selection ---------------------------------------------------------------
  const selectItem = useCallback(
    (s: Selection, open: boolean) => {
      setRelationship(null);
      if (s.kind === "run") {
        // A run is not a node of the graph: no view changes, and nothing is marked as seen.
        setSel(s);
        if (open) setInspOpen(true);
        return;
      }
      const kind = s.kind;
      setSel(s);
      // At the moment of the selection only: the person can still change the view afterwards.
      setChosen((c) => viewForSelection(c ?? workViewRef.current, kind));
      if (open) setInspOpen(true);
      markSeen(nodeId(kind, s.id));
    },
    [markSeen],
  );
  const openReachEvidence = useCallback((next: ReachEvidence | null) => {
    const previous = receiptId.current;
    receiptId.current = next?.id ?? null;
    if (next) selectItem({ kind: "evidence", id: next.id }, true);
    else if (previous) setSel((selection) => selection?.kind === "evidence" && selection.id === previous ? null : selection);
  }, [selectItem]);
  useEffect(() => {
    if (!data.reachAccessStamp) return;
    setSel((selection) => selection?.kind === "evidence" ? null : selection);
  }, [data.reachAccessStamp]);
  // "Show in graph" from an inspector: select the node, in the view that has it, and leave a full-page table for the workspace.
  const [revealKey, setRevealKey] = useState(0);
  const showInGraph = useCallback(
    (s: Selection) => {
      selectItem(s, true);
      // Even when the node is selected already, the graph brings it into view.
      setRevealKey((k) => k + 1);
      setMaximised(false);
      if (section) window.location.hash = sectionHref(caseId, "workspace");
    },
    [selectItem, section, caseId],
  );
  const selectFinding = useCallback((id: string) => selectItem({ kind: "finding", id }, true), [selectItem]);
  const selectedNode = sel && sel.kind !== "run" ? nodeId(sel.kind, sel.id) : null;
  const entityGone = !!sel && isEntityKind(sel.kind) && !ix?.byId.has(selectedNode!);
  useEffect(() => {
    if (entityGone && (!query || page)) {
      setSel(null);
      setInspOpen(false);
    }
  }, [entityGone, query, page]);
  const selectedId = selectedNode ? (model.byId.has(selectedNode) ? selectedNode : (model.foldedInto.get(selectedNode) ?? null)) : null;

  // A folded evidence item that is selected opens its group.
  useEffect(() => {
    if (!selectedNode || view === "activity") return;
    const g = model.foldedInto.get(selectedNode);
    if (g) setExpanded((prev) => new Set(prev).add(g));
  }, [selectedNode, model, view]);

  // In the Activity view a selection brings in the item and what is next to it, folded or not. The last few selections are kept,
  // so that a click does not take away what the one before it showed.
  useEffect(() => {
    if (view !== "activity" || !ix || !selectedNode) return;
    setRevealLog((log) => {
      if (log.some((r) => r.sel === selectedNode)) return log;
      const ids = revealFor(ix, selectedNode);
      return ids.length === 0 ? log : [...log, { sel: selectedNode, ids }].slice(-REVEAL_KEEP);
    });
  }, [selectedNode, view, ix, focus]);
  const showMore = useCallback((id: string) => setPages((p) => new Map(p).set(id, (p.get(id) ?? 0) + FOLD_PAGE)), []);
  const collapse = useCallback((id: string) => {
    setPages((p) => {
      if (!p.has(id)) return p;
      const n = new Map(p);
      n.delete(id);
      return n;
    });
  }, []);
  const changeFocus = useCallback((f: Focus) => {
    setFocus(f);
    setPages(new Map());
    setRevealLog([]);
  }, []);
  // A click on a host of the overview opens that host in the Activity view, and in the inspector.
  const openHost = useCallback(
    (entityId: string) => {
      selectItem({ kind: "host", id: entityId }, true);
      changeFocus({ mode: "host", hostId: `entity:${entityId}` });
    },
    [selectItem, changeFocus],
  );
  const openNoHost = useCallback(() => {
    setChosen("activity");
    changeFocus({ mode: "findings" });
  }, [changeFocus]);
  useCommand("viewHosts", () => {
    if (!section) setChosen("hosts");
  });
  const find = useCallback((q: string) => (ix ? searchAll(ix, q) : []), [ix]);
  const points = useMemo(() => (data.graph ? pointsFromDoc(data.graph) : []), [data.graph]);

  const onSelectNode = useCallback(
    (id: string | null, o: { open: boolean }) => {
      setRelationship(null);
      if (id === null) {
        setSel(null);
        setInspOpen(false);
        return;
      }
      const n = model.byId.get(id);
      if (!n) {
        // An item that is folded (a search result): select it, and the selection brings it in.
        const d = view === "activity" ? ix?.byId.get(id) : undefined;
        if (d) selectItem({ kind: d.kind === "finding" ? "finding" : (d.entity_kind as Selection["kind"]), id: id.slice(id.indexOf(":") + 1) }, o.open);
        return;
      }
      if (n.kind === "group") {
        // Arrow keys only reach a group card; a click or Enter opens it.
        if (!o.open) return;
        if (view === "activity") showMore(id);
        else setExpanded((prev) => new Set(prev).add(id));
        return;
      }
      selectItem({ kind: n.kind, id: n.entityId }, o.open);
    },
    [model, selectItem, view, ix, showMore],
  );
  const fold = useCallback(() => {
    setPages(new Map());
    setRevealLog([]);
    setExpanded(new Set());
    if (selectedNode && model.byId.get(selectedNode)?.groupId) {
      setSel(null);
      setInspOpen(false);
    }
  }, [model, selectedNode]);

  // A collection that was just started is shown as soon as the list has it.
  useEffect(() => {
    const id = pendingSel.current;
    if (id && collections?.some((c) => c.id === id)) {
      pendingSel.current = null;
      selectItem({ kind: "collection", id }, true);
    }
  }, [collections, selectItem]);

  // --- actions -------------------------------------------------------------------
  const { loadEndpoints } = data;
  const readOnly = useCallback(() => notify("Return to live to change this case."), []);
  const openPicker = useCallback(
    (endpointId?: string) => {
      if (replaying) return readOnly();
      setConfirmId(null);
      loadEndpoints();
      setPicking({ endpointId });
    },
    [loadEndpoints, replaying, readOnly],
  );
  const startCollection = async (endpointId: string, profileId: string): Promise<string | null> => {
    try {
      const c = await api.startCollection(caseId, endpointId, profileId);
      const existed = (collections ?? []).some((x) => x.id === c.id);
      notify(existed ? "This endpoint already has an active collection with that profile." : "Collection requested.");
      setPicking(null);
      pendingSel.current = c.id;
      data.refreshCollections();
      return null;
    } catch (e) {
      return message(e, "Could not start the collection.");
    }
  };
  const confirmCancel = (id: string) => {
    setConfirmId(null);
    api
      .cancelCollection(id)
      .then(() => {
        notify("Cancel requested.");
        data.refreshCollections();
      })
      .catch((e: unknown) => notify(message(e, "Could not cancel the collection.")));
  };

  useCommand("maximise", () => {
    if (!section) setMaximised((v) => !v);
  });
  useCommand("collect", () => openPicker());
  useCommand("upload", () => replaying ? readOnly() : fileInput.current?.click());
  // The run that is open, when it is still active: the one that Cancel (x) and its confirm (y) act on.
  const openRunNow = (inv.detail && inv.detail.run.id === inv.openRunId ? inv.detail.run : null) ?? inv.runs?.find((r) => r.id === inv.openRunId) ?? null;
  const runSelected = sel?.kind === "run" ? (inv.runs?.find((r) => r.id === sel.id) ?? null) : null;
  const openActiveRun = (runSelected ?? openRunNow) && isActive((runSelected ?? openRunNow)!) ? (runSelected ?? openRunNow) : null;
  const confirmStopRun = () => {
    setConfirmStop(false);
    if (openActiveRun)
      void inv.stop(openActiveRun.id).then((r) => {
        if (!r) return; // the error is shown by the panel
        notify(r.active ? "Stop requested. The investigator applies it at its next step." : "The investigation was stopped.");
      });
  };
  // Investigate: start a run, or say in plain words why not. The panel shows the reason and the run.
  const gate = canInvestigate(aiModel, inv.runs ?? [], inv.starting);
  const showInvestigator = useCallback(() => {
    setRoster(false);
    if (!section) update({ panelTab: "investigator", panelCollapsed: false });
    setMaximised(false);
  }, [section, update]);
  const investigate = () => {
    if (replaying) return readOnly();
    showInvestigator();
    if (!gate.ok) {
      notify(gate.reason ?? "The investigation cannot start now.");
      return;
    }
    void inv.start().then(() => notify("Investigation requested."));
  };
  useCommand("investigate", investigate);
  useCommand("escape", () => {
    if (section === "briefs") return;
    if (confirmStop) setConfirmStop(false);
    else if (confirmId) setConfirmId(null);
    else if (relationship) setRelationship(null);
    else if (inspOpen) setInspOpen(false);
    else if (sel) setSel(null);
  });
  useKeydown((e) => {
    if (replaying || section === "briefs" || e.defaultPrevented || isModalOpen() || !forPage(e)) return;
    if (e.key === "x" && sel?.kind === "collection" && inspOpen) {
      const c = collections?.find((x) => x.id === sel.id);
      if (c && canCancel(c.status)) {
        e.preventDefault();
        setConfirmId(c.id);
      }
    } else if (e.key === "x" && !confirmId && openActiveRun && (sel?.kind === "run" || (prefs.panelTab === "investigator" && !roster)) && !section) {
      e.preventDefault();
      setConfirmStop(true);
    } else if (e.key === "y" && confirmStop && openActiveRun) {
      e.preventDefault();
      confirmStopRun();
    } else if (e.key === "y" && confirmId) {
      e.preventDefault();
      confirmCancel(confirmId);
    }
  });

  // A file dropped anywhere on the page is added. Outside a drop it must not make the browser leave.
  useEffect(() => {
    let depth = 0;
    const over = (e: DragEvent) => e.preventDefault();
    const enter = (e: DragEvent) => {
      if (!fileDrag(e)) return;
      depth += 1;
      setDragging(true);
    };
    const leave = (e: DragEvent) => {
      if (!fileDrag(e)) return;
      depth = Math.max(0, depth - 1);
      if (depth === 0) setDragging(false);
    };
    const drop = (e: DragEvent) => {
      e.preventDefault();
      depth = 0;
      setDragging(false);
      if (e.dataTransfer?.files?.length) replaying ? readOnly() : up.addFiles(e.dataTransfer.files);
    };
    window.addEventListener("dragover", over);
    window.addEventListener("dragenter", enter);
    window.addEventListener("dragleave", leave);
    window.addEventListener("drop", drop);
    return () => {
      window.removeEventListener("dragover", over);
      window.removeEventListener("dragenter", enter);
      window.removeEventListener("dragleave", leave);
      window.removeEventListener("drop", drop);
    };
  }, [up.addFiles, replaying, readOnly]);

  // --- publish into the shell -------------------------------------------------------
  const attention = (collections ?? []).filter((c) => {
    const t = collectionTone(c.status).tone;
    return t === "wait" || t === "bad";
  }).length;
  const running = (collections ?? []).filter((c) => c.status === "running" || c.status === "transferring").length;
  useEffect(() => {
    if (!kase || data.loadError) {
      shell.setCaseInfo(null);
      return;
    }
    shell.setCaseInfo({
      id: kase.id,
      ref: kase.ref,
      title: kase.title,
      status: kase.status,
      createdAt: kase.created_at,
      evidence: evidenceRows?.length ?? 0,
      findings: findings?.length ?? 0,
      collections: collectionRows?.length ?? 0,
      attention,
    });
    document.title = `${showText(kase.ref, 40)} ${showText(kase.title, 80)} - fartex`;
  }, [kase, evidenceRows, findings, collectionRows, attention, data.loadError]);
  useEffect(
    () => () => {
      shell.setCaseInfo(null);
      shell.setStrip(null);
      shell.setPaletteItems("workspace", null);
      document.title = "fartex";
    },
    [],
  );
  const gateOk = gate.ok;
  const gateReason = gate.reason;
  const runActive = (inv.runs ?? []).some(isActive);
  useEffect(() => {
    shell.setInvestigate({ ok: gateOk, reason: gateReason, active: runActive });
  }, [gateOk, gateReason, runActive]);
  useEffect(
    () => () => {
      shell.setInvestigate(null);
    },
    [],
  );
  useEffect(() => {
    shell.setStrip({ live: data.live, dataAt: data.dataAt, collector: endpoints ? (endpoints.collector ?? null) : undefined, running });
  }, [data.live, data.dataAt, endpoints, running]);

  useEffect(() => {
    if (!kase || data.loadError) {
      shell.setPaletteItems("workspace", null);
      return;
    }
    const go = (to: CaseSection) => () => {
      window.location.hash = sectionHref(kase.id, to);
    };
    const items: PaletteItem[] = [
      { id: "go-workspace", group: "Go to", title: "Workspace", hint: "g w", run: go("workspace") },
      { id: "go-evidence", group: "Go to", title: "Evidence", hint: "g e", run: go("evidence") },
      { id: "go-findings", group: "Go to", title: "Findings", hint: "g f", run: go("findings") },
      { id: "go-collections", group: "Go to", title: "Collections", hint: "g o", run: go("collections") },
      { id: "go-briefs", group: "Go to", title: "Briefs", run: go("briefs") },
      { id: "act-collect", group: "Actions", title: "Collect from an endpoint", hint: "c", keywords: ["collection"], run: () => openPicker() },
      { id: "act-upload", group: "Actions", title: "Add evidence", hint: "u", keywords: ["upload", "file"], run: () => fileInput.current?.click() },
      { id: "act-investigate", group: "Actions", title: "Investigate this case with the AI model", hint: "i", keywords: ["ai", "model", "investigator", "notes"], run: () => runCommand("investigate") },
    ];
    for (const e of (evidence ?? []).slice(0, 2000)) {
      items.push({
        id: `ev:${e.id}`,
        group: "Evidence",
        title: showText(e.original_name, 100),
        hint: showText(e.sha256.slice(0, 8)),
        keywords: [e.sha256.toLowerCase()],
        run: () => {
          selectItem({ kind: "evidence", id: e.id }, true);
        },
      });
    }
    for (const e of endpoints?.items ?? []) {
      items.push({
        id: `en:${e.id}`,
        group: "Endpoints",
        title: showText(e.hostname, 80),
        hint: showText(e.os, 20),
        keywords: [e.hostname.toLowerCase()],
        run: () => selectItem({ kind: "endpoint", id: e.id }, true),
      });
    }
    shell.setPaletteItems("workspace", replaying ? items.filter(item => item.id.startsWith("go-")) : items);
  }, [kase, evidence, endpoints, openPicker, selectItem, data.loadError, replaying]);

  // --- tables ---------------------------------------------------------------------------
  const tableCtx = useMemo<TableContext>(
    () => ({ collections: collections ?? [], fresh, onSelect: (s) => selectItem(s, true) }),
    [collections, fresh, selectItem],
  );
  const evCols = useMemo(() => evidenceColumns(tableCtx), [tableCtx]);
  const fiCols = useMemo(() => findingColumns(tableCtx), [tableCtx]);
  const coCols = useMemo(() => collectionColumns(tableCtx), [tableCtx]);
  const enCols = useMemo(() => endpointColumns(collections ?? []), [collections]);
  const acCols = useMemo(() => activityColumns(), []);
  const activity = useMemo(
    () => (loaded ? buildActivity({ kase, collections, evidence, findings, guided: guided.collections }) : null),
    [loaded, kase, collections, evidence, findings, guided],
  );

  const onEv = useCallback((r: EvidenceRow, o: { open: boolean }) => selectItem({ kind: "evidence", id: r.id }, o.open), [selectItem]);
  const onFi = useCallback((r: Finding, o: { open: boolean }) => selectItem({ kind: "finding", id: r.id }, o.open), [selectItem]);
  const onCo = useCallback((r: CollectionRow, o: { open: boolean }) => selectItem({ kind: "collection", id: r.id }, o.open), [selectItem]);
  const onEn = useCallback((r: Endpoint, o: { open: boolean }) => selectItem({ kind: "endpoint", id: r.id }, o.open), [selectItem]);
  const onAc = useCallback((r: ActivityRow, o: { open: boolean }) => selectItem(r.selection, o.open), [selectItem]);

  // The timeline loads once its tab is open, and follows the stream while it is open.

  const keyFor = (kind: Selection["kind"]) => (sel?.kind === kind ? sel.id : null);
  const listError = data.listError ? <ErrorLine message={data.listError} onRetry={data.refresh} /> : undefined;
  const guidedError = reachView.error ? <ErrorLine message={reachView.error} onRetry={() => runCommand("guidedCollection")} /> : undefined;
  const activityError = guidedError ? <>{listError}{guidedError}</> : listError;
  const collError = data.collError ? <ErrorLine message={data.collError} onRetry={data.refreshCollections} /> : undefined;
  const collectorLine = unreachableLine(endpoints?.collector);

  const addButton = (
    <button type="button" className="btn small" onClick={() => fileInput.current?.click()}>
      <Icon name="upload" size={14} /> Add evidence (u)
    </button>
  );
  const collectButton = (
    <button type="button" className="btn small" onClick={() => openPicker()}>
      <Icon name="collection" size={14} /> Collect (c)
    </button>
  );

  const table = (kind: PanelTab | "evidence" | "findings" | "collections") => {
    switch (kind) {
      case "evidence":
        return (
          <DataTable
            label="Evidence"
            rows={evidenceRows}
            columns={evCols}
            rowKey={evKey}
            text={evText}
            selectedKey={keyFor("evidence")}
            onSelect={onEv}
            error={activityError}
            tools={addButton}
            empty={<p>No evidence yet. Press <kbd>u</kbd> to add files, or <kbd>c</kbd> to collect from an endpoint.</p>}
          />
        );
      case "findings":
        return (
          <DataTable
            label="Findings"
            rows={findings}
            columns={fiCols}
            rowKey={fiKey}
            text={fiText}
            selectedKey={keyFor("finding")}
            onSelect={onFi}
            error={
              <>
                {listError}
                {data.findingsMore && (
                  <p className="muted small table-note" role="status">
                    Showing the first {findings?.length ?? 0} findings. The server has more. Narrow the case or ask for the rest through the API.
                  </p>
                )}
                {data.findingsLoading && findings && findings.length > 0 && (
                  <p className="muted small table-note" role="status">
                    Loading more findings...
                  </p>
                )}
              </>
            }
            empty={<p>No findings yet. A finding is recorded with the evidence that supports it.</p>}
          />
        );
      case "timeline":
        return <Suspense fallback={<Skeleton rows={4} />}><EventSearch caseId={caseId}
          findings={<TimelinePanel caseId={caseId} stamp={data.timelineStamp} onSelectFinding={selectFinding} />}
          onEvidence={(id) => {
            if (!evidence?.some((item) => item.id === id)) data.refreshSoon();
            selectItem({ kind: "evidence", id }, true);
          }} /></Suspense>;
      case "investigator":
        return (
          <Suspense fallback={<Skeleton rows={4} />}>
            <InvestigatorPanel
              roster={roster}
              accessEpoch={data.reachAccessStamp}
              toggleRoster={() => { setConfirmStop(false); setRoster(!roster); }}
              inv={inv}
              model={aiModel}
              live={data.live}
              confirming={confirmStop}
              onAskStop={() => setConfirmStop(true)}
              onConfirmStop={confirmStopRun}
              onKeep={() => setConfirmStop(false)}
              onStart={investigate}
              onOpenInspector={(id) => selectItem({ kind: "run", id }, true)}
            />
          </Suspense>
        );
      case "collections":
        return (
          <DataTable
            label="Collections"
            rows={collectionRows}
            columns={coCols}
            rowKey={coKey}
            text={coText}
            selectedKey={keyFor("collection")}
            onSelect={onCo}
            error={
              <>
                {collError}
                {guidedError}
                {collectorLine && (
                  <p className="error-line" role="status">
                    <span className="error-glyph" aria-hidden="true">
                      ▲
                    </span>
                    <span>{collectorLine}</span>
                  </p>
                )}
              </>
            }
            tools={collectButton}
            empty={<p>No collection yet. Press <kbd>c</kbd> to collect from an endpoint.</p>}
          />
        );
      case "endpoints":
        return (
          <DataTable
            label="Endpoints"
            rows={endpoints ? endpoints.items : null}
            columns={enCols}
            rowKey={enKey}
            text={enText}
            selectedKey={keyFor("endpoint")}
            onSelect={onEn}
            error={data.endpointsError ? <ErrorLine message={data.endpointsError} onRetry={data.loadEndpoints} /> : undefined}
            empty={<p>No endpoints are enrolled yet.{guided.collections.length > 0 && " Guided sources are listed under Collections."}</p>}
          />
        );
      default:
        return (
          <DataTable
            label="Activity"
            rows={activity}
            columns={acCols}
            rowKey={acKey}
            text={acText}
            selectedKey={null}
            onSelect={onAc}
            error={activityError}
            empty={<p>Nothing has happened in this case yet.</p>}
          />
        );
    }
  };

  // --- layout ----------------------------------------------------------------------------
  useEffect(() => {
    const el = mainRef.current;
    if (!el) return;
    setMainH(el.clientHeight);
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => setMainH(el.clientHeight)) : null;
    ro?.observe(el);
    return () => ro?.disconnect();
  }, []);
  // Choose once on entering Activity. A stream append must not resize either
  // pane or reset the camera merely because the graph became denser.
  const projectionNodeCount = data.graph?.nodes.length ?? 0;
  const denseActivity = useMemo(() => workView === "activity" && projectionNodeCount >= 60, [caseId, operatorId, graphEpoch, workView]);
  const panelH = panelHeightForTab(prefs.panelHeight, mainH || 600, prefs.panelTab === "timeline" ? "investigator" : prefs.panelTab, denseActivity);
  const showInspector = sel !== null && inspOpen && !entityGone;
  const counts: Record<PanelTab, number | null> = {
    activity: activity ? activity.length : null,
    evidence: evidenceRows?.length ?? null,
    findings: findings ? findings.length : null,
    timeline: null,
    investigator: inv.runs ? inv.notes.length : null,
    collections: collectionRows?.length ?? null,
    endpoints: endpoints ? endpoints.items.length : null,
  };
  const panelToggleLabel = prefs.panelCollapsed ? "Show the lower panel (Ctrl+J)" : "Hide the lower panel (Ctrl+J)";
  const onTabKey = (e: ReactKeyboardEvent) => {
    const i = PANEL_TABS.indexOf(prefs.panelTab);
    const move = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
    if (!move) return;
    e.preventDefault();
    const next = PANEL_TABS[(i + move + PANEL_TABS.length) % PANEL_TABS.length];
    update({ panelTab: next, panelCollapsed: false });
    requestAnimationFrame(() => document.getElementById(`tab-${next}`)?.focus());
  };

  const investigatorValue: InvestigatorValue = {
    notes: inv.notes,
    model: aiModel,
    openItem: (s) => selectItem(s, true),
    openRun: (id) => selectItem({ kind: "run", id }, true),
  };
  const hostNotes = notesPerHost(replaying ? [] : inv.notes, replaying ? [] : findings ?? []);
  const relationshipControls = {
    ...relationshipLabels,
    selectedRelationshipId: relationship?.id,
    onInspectRelationship: (detail: RelationshipDetail) => {
      setRelationship(detail.id);
      setInspOpen(false);
    },
  };
  function openEvidence(id: string) {
    // A supporting evidence link need not be a node in the incident window.
    // In that case keep the graph in place and show the projected citation.
    if (page && !page.projection.nodes.some(n => n.id === nodeId("evidence", id))) {
      setRelationship(null);
      setSel({ kind: "evidence", id });
      setInspOpen(true);
    } else selectItem({ kind: "evidence", id }, true);
  }

  if (data.loadError) {
    return (
      <div className="ws-message">
        <ErrorLine message={data.loadError} />
        <a href="#/" className="btn">
          Go to the case list
        </a>
      </div>
    );
  }

  const canvas = section === "briefs" ? (
    <div className="ws-section" role="region" aria-label="Briefs">
      <Suspense fallback={<Skeleton rows={4} />}>
        <BriefsWorkspace caseId={caseId} page={briefPage} operatorId={operatorId} live={data.live} accessEpoch={String(data.briefsStamp)} />
      </Suspense>
    </div>
  ) : section ? (
    <div className="ws-section" role="region" aria-label={showText(TAB_WORDS[section])}>
      {table(section)}
    </div>
  ) : (
    <div className="ws-graph">
      {!replaying && decided === null && !data.listError && !data.graphError && (
        <div className="graph-note quiet" role="status">{data.graphNotice ?? "Loading the case..."}</div>
      )}
      {decided === "hosts" && overview && (
        <Suspense fallback={<div className="graph-note quiet">Loading the hosts...</div>}>
          <HostsOverviewView
            key={graphEpoch}
            {...relationshipControls}
            overview={overview}
            turns={turns}
            loading={!graphReady}
            selectedHostId={sel?.kind === "host" ? sel.id : null}
            onOpenHost={openHost}
            onOpenFinding={selectFinding}
            onOpenNoHost={openNoHost}
            notesByHost={hostNotes}
            view="hosts"
            onView={setChosen}
            notice={data.graph?.truncated ? `Showing the ${data.graph.nodes.length} most connected items of ${data.graph.nodes.length + data.graph.dropped_nodes}` : null}
          />
        </Suspense>
      )}
      {decided !== null && decided !== "hosts" && (
      <Suspense fallback={<div className="graph-note quiet">Loading the graph...</div>}>
        <GraphView
          key={graphEpoch}
          projectionNodeCount={projectionNodeCount}
          {...relationshipControls}
          model={drawing}
          slots={slots}
          selectedId={selectedId}
          fresh={replaying ? noFresh : fresh}
          loading={!graphReady}
          onSelectNode={onSelectNode}
          onSeen={markSeen}
          canFold={view === "activity" ? pages.size > 0 : expanded.size > 0}
          onFold={fold}
          filters={filters}
          onFilters={setFilters}
          activity={view === "activity" ? { focus, onFocus: changeFocus, find, points, onCollapse: collapse } : undefined}
          view={view}
          onView={setChosen}
          revealKey={revealKey}
          maximised={maximised}
          onToggleMaximise={() => setMaximised((v) => !v)}
          onCollect={replaying ? undefined : () => openPicker()}
          onAddEvidence={replaying ? undefined : () => fileInput.current?.click()}
        />
      </Suspense>
      )}
      {data.listError && (
        <div className="graph-note" role="alert">
          <ErrorLine message={data.listError} onRetry={data.refresh} />
        </div>
      )}
      {!data.listError && data.graphError && (
        <div className="graph-note" role="alert">
          <ErrorLine message={data.graphError} />
        </div>
      )}
    </div>
  );

  return (
    <InvestigatorContext.Provider value={investigatorValue}>
    <div className="workspace">
      <div className="ws-main" ref={mainRef}>
        {replaying && !query ? <section className="replay replay-row">
          <span role="alert">History unavailable or access changed. Return to live to refresh.</span>
          <button className="btn small primary" onClick={resume}>Return to live</button>
        </section> : !section && live.graph && <ReplayControls query={query} liveRevision={String(live.graph.version)}
          onChange={changeReplay} page={page} bounds={bounds} restoreFocus={restoreFocus}
          error={result?.query === query && !page} />}
        <div className="ws-canvas">
          {canvas}
          <UploadTray uploads={up.uploads} canRetry={replaying ? () => false : up.canRetry} onRetry={up.retry} onCancel={up.cancel} onDismiss={up.dismiss} />
          {dragging && (
            <div className="drop-overlay" role="status">
              <div>
                <Icon name="upload" size={28} />
                <p>Drop files to add them to this case</p>
              </div>
            </div>
          )}
        </div>
        {page && !maximised && <ReplayEvents page={page} onEvidence={openEvidence} />}
        {!section && !maximised && !replaying && (
          <>
            {!prefs.panelCollapsed && <Resizer orientation="horizontal" label="Resize the lower panel" value={panelH} min={PANEL_MIN} max={Math.max(PANEL_MIN, (mainH || 600) - CANVAS_MIN)} onChange={(v) => update({ panelHeight: v })} />}
            <section className="ws-panel" aria-label="Lower panel" style={prefs.panelCollapsed ? undefined : { height: panelH }}>
              <div className="panel-head">
                <div className="tabs" role="tablist" aria-label="Lower panel views" onKeyDown={onTabKey}>
                  {PANEL_TABS.map((t) => {
                    const active = prefs.panelTab === t;
                    return (
                      <button
                        key={t}
                        id={`tab-${t}`}
                        type="button"
                        role="tab"
                        className={active ? "tab active" : "tab"}
                        aria-selected={active}
                        aria-controls="panel-body"
                        tabIndex={active ? 0 : -1}
                        onClick={() => update({ panelTab: t, panelCollapsed: false })}
                      >
                        {TAB_WORDS[t]}
                        {counts[t] !== null && <span className="tab-count mono">{counts[t]}</span>}
                      </button>
                    );
                  })}
                </div>
                <span className="grow" />
                <button type="button" className="icon-btn" aria-label={showText(panelToggleLabel)} title={showText(panelToggleLabel)} aria-pressed={!prefs.panelCollapsed} onClick={() => update({ panelCollapsed: !prefs.panelCollapsed })}>
                  <Icon name="panel" />
                </button>
              </div>
              {!prefs.panelCollapsed && (
                <div id="panel-body" className="panel-body" role="tabpanel" aria-labelledby={`tab-${prefs.panelTab}`}>
                  {table(prefs.panelTab)}
                </div>
              )}
            </section>
          </>
        )}
      </div>
      {section !== "briefs" && ((showInspector && sel) || relationship) && (
        <>
          <Resizer orientation="vertical" label="Resize the inspector" value={prefs.inspectorWidth} min={INSPECTOR_MIN} max={INSPECTOR_MAX} onChange={(v) => update({ inspectorWidth: v })} />
          <div className="ws-insp" style={{ width: prefs.inspectorWidth }}>
            {relationship ? <RelationshipInspector detail={relationship} onEvidence={openEvidence} onClose={() => setRelationship(null)} />
            : replaying ? <ReplayInspector node={data.graph?.nodes.find(n => n.id === selectedNode)} page={page}
              evidenceId={sel?.kind === "evidence" ? sel.id : undefined} onClose={() => setInspOpen(false)} /> : sel && <Inspector
              selection={sel}
              data={data}
              guided={guided}
              onSelect={(s) => selectItem(s, true)}
              onClose={() => setInspOpen(false)}
              onCollect={(id) => openPicker(id)}
              confirmId={confirmId}
              onAskCancel={setConfirmId}
              onConfirmCancel={confirmCancel}
              onKeep={() => setConfirmId(null)}
              onShowInGraph={showInGraph}
              inv={inv}
              confirmStop={confirmStop}
              onAskStop={() => setConfirmStop(true)}
              onConfirmStop={confirmStopRun}
              onKeepRun={() => setConfirmStop(false)}
              onGoto={(s) => {
                window.location.hash = sectionHref(caseId, s);
              }}
            />}
          </div>
        </>
      )}
      <input
        ref={fileInput}
        type="file"
        multiple
        hidden
        aria-label="Choose files to add to the case"
        onChange={(e) => {
          if (e.target.files && !replaying) up.addFiles(e.target.files);
          e.target.value = "";
        }}
      />
      {!replaying && picking && (
        <EndpointPicker
          endpoints={endpoints}
          endpointsError={data.endpointsError}
          initialEndpointId={picking.endpointId}
          onStart={startCollection}
          onClose={() => setPicking(null)}
        />
      )}
      {kase && !replaying && (
        <Suspense fallback={null}>
          <ReachWorkspace caseId={caseId} operatorId={operatorId} caseOpen={kase.status !== "closed"} live={data.live}
            subscribeReach={data.subscribeReach} onEvidence={openReachEvidence} view={reachView} setView={setReachView} />
        </Suspense>
      )}
      {!loaded && !data.listError && <span className="sr" role="status">Loading the case</span>}
    </div>
    </InvestigatorContext.Provider>
  );
}
