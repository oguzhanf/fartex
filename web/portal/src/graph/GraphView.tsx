import { createRenderer, type Dot } from "./cyRenderer";
import { bundleGraph, openingCards } from "./bundles";
import { nearestRoute, type Pair } from "./gutter";
import { routePairs } from "./liveGraph";
import { foldActivityLinks, foldControlBox } from "./relationshipFolding";
import { BundleDrawer } from "./BundleDrawer";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type Dispatch, type KeyboardEvent as ReactKeyboardEvent, type SetStateAction } from "react";
import { useCommand } from "../commands";
import { UNKNOWN_RELATION } from "../detect";
import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { severityTone, type Tone } from "../tone";
import { IconButton } from "../ui";
import {
  MAX_SCALE,
  MIN_SCALE,
  centerOn,
  createButtonZoom,
  horizontalScale,
  spreadActivityRows,
  minScaleFor,
  panBy,
  panIntoView,
  screenToWorld,
  visibleRect,
  worldToScreen,
  zoomAt,
  autoView,
  avoidShift,
  openingView,
  openSmallTrail,
  safeRect,
  PAD,
  type P,
  type Size,
  type View,
} from "./camera";
import { ActivityBar, DENSE_ABOVE } from "./ActivityControls";
import type { Focus } from "./activityView";
import { dimmedBy, type Span, type TimePoint } from "./timebrush";
import { KIND_ICON } from "./card";
import { CardLayer } from "./Cards";
import { mixHex, relationshipStroke } from "./colors";
import { ALL_SEVERITIES, VIEW_KINDS, activeFilterCount, allFilters, collapseFilters, isFiltered, isVisible, matchNodes, type Filters } from "./filter";
import { createCoalescer } from "./frame";
import { buildGeometry, visibleEdges } from "./geometry";
import { dotStep, gridShift } from "./grid";
import { LABEL_FONT_PX, labelPriority, placeLabelsAt, type LabelBox, type LabelCandidate } from "./labels";
import { CARD_H, CARD_W, COL_W, ROW_H, columnHeaders, type Slot } from "./layout";
import { Legend } from "./Legend";
import { LOD, decideMode, halfFootprint, rampNext, rampTake, trackFresh, visibleIndices, type Mode } from "./lod";
import { Minimap, type MinimapHandle } from "./Minimap";
import type { GraphModel, GraphView, NodeKind, WorkView } from "./model";
import { ViewSwitch } from "./ViewSwitch";
import { neighbor, pathHighlight, relatedSet, type Dir } from "./paths";
import { headerForm } from "./header";
import { RelationshipToggle, type RelationshipControls } from "./RelationshipTools";
import { lineStatus, RelationshipTip } from "./RelationshipFeedback";
import { compactLevel } from "./route";
import { shapeScale } from "./shapeSize";
import { readTheme, type GraphTheme } from "./theme";

export interface GraphViewProps extends RelationshipControls {
  model: GraphModel;
  projectionNodeCount?: number;
  slots: ReadonlyMap<string, Slot>;
  /** The selected node's id. */
  selectedId: string | null;
  /** Node ids that arrived after the first load and have not been seen. */
  fresh: ReadonlySet<string>;
  loading: boolean;
  /** `open` is true for a click or Enter, false for an arrow key. */
  onSelectNode: (id: string | null, o: { open: boolean }) => void;
  /** A new node has been looked at: in view for some seconds. */
  onSeen: (id: string) => void;
  /** Whether some group is open, so that a fold button is useful. */
  canFold: boolean;
  onFold: () => void;
  /** Which of the two views the canvas shows. The model is built for it. */
  view: GraphView;
  onView: (v: WorkView) => void;
  /** Counts up each time a person asks to see the selected node ("Show in graph"): the view moves to it, also when it is selected already. */
  revealKey?: number;
  /** The graph has the whole height of the workspace. */
  maximised: boolean;
  onToggleMaximise: () => void;
  onCollect?: () => void;
  onAddEvidence?: () => void;
  /** The kind and severity filters. They are held above the graph, because the severity chips also shape the Activity view. */
  filters: Filters;
  onFilters: Dispatch<SetStateAction<Filters>>;
  /** The Activity view only. */
  activity?: ActivityProps;
}

/** What the Activity view needs besides the model: the focus, a search over every item, the time points, and the group buttons. */
export interface ActivityProps {
  focus: Focus;
  onFocus: (f: Focus) => void;
  /** Ids of the items that match a search, folded ones included. */
  find: (query: string) => string[];
  /** What the time brush counts. */
  points: readonly TimePoint[];
  /** Close what was opened of a group. */
  onCollapse: (groupId: string) => void;
}

const KIND_WORD: Record<Exclude<NodeKind, "group">, string> = {
  case: "Case",
  endpoint: "Endpoints",
  collection: "Collections",
  evidence: "Evidence",
  finding: "Findings",
  host: "Hosts",
  account: "Accounts",
  process: "Processes",
  file: "Files",
  address: "Addresses",
};
const SIZE: Record<NodeKind, number> = { case: 11, endpoint: 9, collection: 9, evidence: 6, group: 10, finding: 9, host: 9, account: 9, process: 9, file: 9, address: 9 };
const TYPE: Record<NodeKind, string> = {
  case: "hexagon",
  endpoint: "rectangle",
  collection: "diamond",
  evidence: "ellipse",
  group: "ellipse",
  finding: "triangle",
  host: "round-rectangle",
  account: "pentagon",
  process: "cross",
  file: "barrel",
  address: "rhomboid",
};
const RING_STYLE = { solid: 0, dashed: 1, dotted: 2 } as const;
const CERTAINTY_STYLE: Record<string, number> = {
  observed: RING_STYLE.solid,
  inferred: RING_STYLE.dashed,
  possible: RING_STYLE.dotted,
};
/** A new marker goes after the node has been in view this long. */
const FRESH_HOLD_MS = 6000;
/** Cards are drawn this far (in world units) outside the canvas, so that a pan does not show a gap. */
const CARD_MARGIN = 120;
const MAX_CARDS = 400;
/** How far from a shape a click or a hover still counts, in pixels. */
const HIT_PX = 14;
const DRAG_PX = 4;
/** Below this width of the canvas the map is folded into a button. */
const NARROW_PX = 640;
/** The search box never gets narrower than this before the filters are folded into a button. */
const SEARCH_MIN_PX = 170;
const MAX_LABELS = 90;
/** A graph for cards opens at this scale at the least: a little above the one where compact cards begin. */
const OPEN_FLOOR = LOD.compactEnterScale * 1.01;
/**
 * Prefer full cards for a small trail when the rows fit at that scale.
 */
export const OPEN_FULL_MAX = 40;

// Both the DOM layer and the router reserve the same caption lane.
function compactWidth(v: View, activity: boolean) {
  const available = Math.floor(COL_W * horizontalScale(v)) - 104;
  const cap = !activity && (v.spread ?? 1) > 1 ? 214 : compactLevel(v.s).width;
  return Math.min(cap, Math.max(activity ? 100 : 132, available));
}

interface ViewState {
  model: GraphModel;
  bundles: ReturnType<typeof bundleGraph>["bundles"];
  theme: GraphTheme;
  selectedId: string | null;
  hovered: string | null;
  related: Set<string> | null;
  matches: Set<string> | null;
  /** The Activity view: the lines on the path of the selection, and the nodes and lines that the time range does not meet. */
  relatedEdges: ReadonlySet<string> | null;
  timeDim: ReadonlySet<string> | null;
  timeDimEdges: ReadonlySet<string> | null;
  filters: Filters;
  fresh: ReadonlySet<string>;
}

interface FoldControl extends P {
  source: string;
  label: string;
  width: number;
}

const mixCache = new Map<string, string>();
function dimmed(color: string, canvas: string, t: number): string {
  const k = `${color}|${canvas}|${t}`;
  let v = mixCache.get(k);
  if (v === undefined) {
    v = mixHex(color, canvas, t);
    if (mixCache.size > 500) mixCache.clear();
    mixCache.set(k, v);
  }
  return v;
}

function reduceNode(id: string, s: ViewState) {
  const n = s.model.byId.get(id);
  const th = s.theme;
  if (!n) return null;
  const hidden = !s.bundles.has(id) && !isVisible(n, s.filters);
  const selected = id === s.selectedId;
  const hovered = id === s.hovered;
  const dim = (s.related !== null && !s.related.has(id)) || (s.matches !== null && !s.matches.has(id)) || s.timeDim?.has(id) === true;
  const tone: Tone = n.kind === "finding" ? severityTone(n.severity).tone : "neutral";
  let fill = n.kind === "finding" ? th.tones[tone] : th.kinds[n.kind];
  let ring: string | undefined;
  let style: number = RING_STYLE.solid;
  if (n.kind === "finding" && n.certainty && Object.hasOwn(CERTAINTY_STYLE, n.certainty)) {
    style = CERTAINTY_STYLE[n.certainty];
    ring = selected || s.fresh.has(id) ? th.accent : th.text;
  } else if (selected) {
    ring = th.accent;
  } else if (s.fresh.has(id)) {
    ring = th.accent;
    style = RING_STYLE.dotted;
  } else if (n.ring) {
    ring = th.tones[n.ring];
  } else if (n.kind === "group") {
    ring = th.text2;
    style = RING_STYLE.dotted;
  }
  if (dim) {
    fill = dimmed(fill, th.canvas, 0.8);
    if (ring) ring = dimmed(ring, th.canvas, 0.8);
  }
  return {
    hidden,
    color: fill,
    ringColor: ring,
    ringStyle: style,
    size: SIZE[n.kind] * (selected || hovered ? 1.3 : 1),
    type: TYPE[n.kind],
  };
}

function reduceEdge(a: { src: string; dst: string; eid: string; label: string }, s: ViewState) {
  const th = s.theme;
  if (a.label === UNKNOWN_RELATION) return { color: th.tones.wait, size: 1.5 };
  const { src, dst, eid: id } = a;
  const base = th.text2;
  if (s.timeDimEdges?.has(id)) return { color: dimmed(th.edge, th.canvas, 0.8), size: 1 };
  if (s.related === null) return { color: base, size: 1 };
  if (s.relatedEdges) return s.relatedEdges.has(id) ? { color: th.accent, size: 1.8 } : { color: dimmed(th.edge, th.canvas, 0.75), size: 1 };
  if (src === s.selectedId || dst === s.selectedId) return { color: th.accent, size: 1.8 };
  if (s.related.has(src) && s.related.has(dst)) return { color: dimmed(th.accent, th.canvas, 0.35), size: 1.4 };
  return { color: dimmed(th.edge, th.canvas, 0.6), size: 1 };
}


const reducedMotion = () => typeof window !== "undefined" && !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
const easeOut = (t: number) => 1 - (1 - t) ** 3;

/** What the controller reads at each move: the latest props, without a new effect for each change. */
interface Live {
  model: GraphModel;
  geo: ReturnType<typeof buildGeometry>;
  shown: (i: number) => boolean;
  heads: ReturnType<typeof columnHeaders>;
  fresh: ReadonlySet<string>;
  /** How many edges each node has. */
  degree: ReadonlyMap<string, number>;
}

/** The kind and severity chips, the "only endpoints in this case" chip and "Show all". Used in the toolbar and in the Filters popover. */
function FilterChips(p: {
  filters: Filters;
  counts: Record<string, number>;
  onToggleKind: (k: Exclude<NodeKind, "group">) => void;
  onToggleSeverity: (s: string) => void;
  onShowAll: () => void;
  /** The kinds of the view, in the order of its columns. */
  kinds: readonly Exclude<NodeKind, "group">[];
}) {
  const { filters, counts } = p;
  return (
    <>
      <div className="chips" role="group" aria-label="Show these kinds">
        {p.kinds.map((k) => (
          <button
            key={k}
            type="button"
            className="chip-toggle"
            aria-pressed={filters.kinds.has(k)}
            aria-label={showText(`${KIND_WORD[k]}, ${counts[k] ?? 0}`)}
            title={showText(`${KIND_WORD[k]}: ${counts[k] ?? 0}`)}
            onClick={() => p.onToggleKind(k)}
          >
            <Icon name={KIND_ICON[k]} size={14} />
            <span className="mono">{counts[k] ?? 0}</span>
          </button>
        ))}
      </div>
      {filters.kinds.has("finding") && (
        <div className="chips" role="group" aria-label="Show these severities">
          {ALL_SEVERITIES.map((s) => (
            <button key={s} type="button" className="chip-toggle plain" aria-pressed={filters.severities.has(s)} onClick={() => p.onToggleSeverity(s)}>
              <StatusPill compact info={severityTone(s === "none" ? null : s)} />
            </button>
          ))}
        </div>
      )}
      {isFiltered(filters) && (
        <button type="button" className="btn small" onClick={p.onShowAll}>
          Show all
        </button>
      )}
    </>
  );
}

export default function GraphView(p: GraphViewProps) {
  const stage = useRef<HTMLDivElement>(null);
  const host = useRef<HTMLDivElement>(null);
  const layer = useRef<HTMLDivElement>(null);
  const headsEl = useRef<HTMLDivElement>(null);
  const gridEl = useRef<HTMLDivElement>(null);
  const labelsEl = useRef<HTMLCanvasElement>(null);
  const [pairCount, setPairCount] = useState(0);
  const [expandedSource, setExpandedSource] = useState<string | null>(null);
  const [folds, setFolds] = useState<{ count: number; controls: FoldControl[] }>({ count: 0, controls: [] });
  const [markers, setMarkers] = useState<ReadonlyMap<string, number>>(new Map());
  const [tipPoint, setTipPoint] = useState<P>();
  const [moreBelow, setMoreBelow] = useState(false);
  const search = useRef<HTMLInputElement>(null);
  const tools = useRef<HTMLDivElement>(null);
  const chipsWrap = useRef<HTMLDivElement>(null);
  const toolsEnd = useRef<HTMLDivElement>(null);
  const popEl = useRef<HTMLDivElement>(null);
  const minimap = useRef<MinimapHandle | null>(null);
  const userMoved = useRef(false);
  const fromGraph = useRef<string | null>(null);
  const focusReq = useRef<string | null>(null);
  const suppressClick = useRef(false);
  const viewRef = useRef<View>({ cx: 0, cy: 0, s: 1 });
  const sizeRef = useRef<Size>({ w: 0, h: 0 });
  const modeRef = useRef<Mode | null>(null);
  const chipsWidth = useRef(0);
  const ctl = useRef<{
    apply: (v: View) => void;
    animateTo: (v: View, ms?: number) => void;
    refit: (animate: boolean) => void;
    contentChanged: () => void;
    ensureVisible: (id: string) => void;
    wake: () => void;
  } | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const { filters, onFilters: setFilters } = p;
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const [drawerId, setDrawerId] = useState<string | null>(null);
  const { model, slots, bundles, ownerByMember, ownerByEdge } = useMemo(
    () => bundleGraph(p.model, p.slots, filters, expanded), [p.model, p.slots, filters, expanded],
  );
  const drawer = drawerId && !expanded.has(drawerId) ? bundles.get(drawerId) : undefined;
  const drawerWidth = useRef(0);
  useLayoutEffect(() => {
    drawerWidth.current = stage.current?.querySelector<HTMLElement>(".bundle-drawer")?.offsetWidth ?? 0;
    ctl.current?.wake();
  }, [drawer]);
  const selectedId = p.selectedId ? ownerByMember.get(p.selectedId) ?? p.selectedId : null;
  const priorCounts = useRef({ filters, counts: new Map<string, number>() });
  const [changed, setChanged] = useState<ReadonlySet<string>>(() => new Set());
  useEffect(() => {
    const counts = new Map<string, number>();
    for (const [id, bundle] of bundles) counts.set(id, bundle.members.length);
    const before = priorCounts.current;
    priorCounts.current = { filters, counts };
    setChanged(old => {
      const next = new Set<string>();
      for (const [id, count] of counts) {
        const added = before.filters === filters && count > (before.counts.get(id) ?? count);
        if (!expanded.has(id) && id !== drawerId && (old.has(id) || added)) next.add(id);
      }
      return next.size === old.size && [...next].every(id => old.has(id)) ? old : next;
    });
    if (drawerId && !bundles.has(drawerId)) setDrawerId(null);
  }, [bundles, drawerId, expanded, filters]);
  const fresh = useMemo(() => new Set([...p.fresh, ...changed]), [p.fresh, changed]);
  const activity = p.activity;
  const [range, setRange] = useState<Span | null>(null);
  const [query, setQuery] = useState("");
  const [matchIdx, setMatchIdx] = useState(0);
  const [legend, setLegend] = useState(false);
  const [theme, setTheme] = useState<GraphTheme | null>(null);
  const [mode, setMode] = useState<Mode>("shapes");
  const [level, setLevel] = useState(0);
  const levelRef = useRef(0);
  const lastView = useRef<GraphView>(p.view);
  const lastFocus = useRef("");
  const [cards, setCards] = useState<number[]>([]);
  const [hovered, setHovered] = useState<string | null>(null);
  const [edgeFocus, setEdgeFocus] = useState<string | null>(null);
  const [hoverId, setHoverId] = useState<string | null>(null);
  const hoverEdge = useRef<{ id: string; point: P } | null>(null);
  const [narrow, setNarrow] = useState(false);
  const [foldFilters, setFoldFilters] = useState(false);
  const [popOpen, setPopOpen] = useState(false);

  const onSelect = useRef(p.onSelectNode);
  onSelect.current = p.onSelectNode;
  const onSeen = useRef(p.onSeen);
  onSeen.current = p.onSeen;

  const geo = useMemo(() => buildGeometry(model, slots), [model, slots]);
  const heads = useMemo(() => columnHeaders(model, slots), [model, slots]);
  const find = activity?.find;
  const matches = useMemo(() => (find ? (query.trim() === "" ? [] : find(query)) : matchNodes(p.model, query)), [p.model, query, find]);
  // The Activity view lights the selection, its direct neighbours and the paths to the findings that name it; the Trail, the whole reach.
  const hl = useMemo(() => (activity && selectedId && model.byId.has(selectedId) ? pathHighlight(model, selectedId) : null), [activity, model, selectedId]);
  const related = useMemo(() => (hl ? hl.nodes : selectedId && model.byId.has(selectedId) ? relatedSet(model, selectedId) : null), [hl, model, selectedId]);
  const relatedEdges = hl ? hl.edges : null;
  const timeDim = useMemo(() => (activity ? dimmedBy(model.nodes, model.edges, range) : null), [activity, model, range]);
  const degree = useMemo(() => {
    const d = new Map<string, number>();
    for (const e of model.edges) {
      d.set(e.source, (d.get(e.source) ?? 0) + 1);
      d.set(e.target, (d.get(e.target) ?? 0) + 1);
    }
    return d;
  }, [model]);
  const matchSet = useMemo(() => (query.trim() === "" ? null : new Set(matches.map(id => ownerByMember.get(id) ?? id))), [matches, query, ownerByMember]);
  /** Which nodes pass the kind and severity filters, by index. */
  const mask = useMemo(() => {
    const m = new Uint8Array(geo.ids.length);
    geo.ids.forEach((id, i) => {
      const n = model.byId.get(id);
      m[i] = n && (bundles.has(id) || isVisible(n, filters)) ? 1 : 0;
    });
    return m;
  }, [geo, model, filters, bundles]);
  const shown = useCallback((i: number) => mask[i] === 1, [mask]);
  const edgeIndex = useMemo(() => new Map(geo.edges.map((e, i) => [e.id, i])), [geo]);
  const accessibleEdges = useMemo(() => model.edges.map(e => {
    const index = edgeIndex.get(e.id);
    if (index === undefined || !shown(geo.edges[index].src) || !shown(geo.edges[index].dst)) return null;
    // Even fully escaped endpoint names must leave room for the predicate
    // and certainty in the bounded accessible name.
    const source = showText(model.byId.get(e.source)?.raw ?? "", 180);
    const target = showText(model.byId.get(e.target)?.raw ?? "", 180);
    const name = `${source} ${e.label} ${target} · ${e.presentation?.certaintyText ?? "Not stated"}`;
    const marker = markers.get(e.id);
    return <span key={e.id} role="listitem" data-marker={marker} aria-label={showText(name, 4096)}
      aria-description={showText(marker ? `Marker ${marker}` : "") || undefined}>{e.label}</span>;
  }), [model, geo, edgeIndex, shown, markers]);
  const relationships = useRef({ edgeIndex, edgeFocus, props: p, ownerByEdge, slots, expandedSource });
  relationships.current = { edgeIndex, edgeFocus, props: p, ownerByEdge, slots, expandedSource };
  const describeEdge = (id: string) => {
    const g = live.current.geo;
    const index = relationships.current.edgeIndex.get(id);
    if (index === undefined) return;
    const e = g.edges[index];
    const a = live.current.model.byId.get(g.ids[e.reversed ? e.dst : e.src]);
    const b = live.current.model.byId.get(g.ids[e.reversed ? e.src : e.dst]);
    if (a && b) return { id, presentation: live.current.model.edges[index].presentation, label: e.label, source: showText(a.raw), target: showText(b.raw) };
  };
  const inspectEdge = (id: string) => {
    const group = relationships.current.ownerByEdge.get(id);
    if (group) {
      setDrawerId(group);
      return;
    }
    const detail = describeEdge(id);
    if (detail) relationships.current.props.onInspectRelationship(detail);
  };

  const state = useRef<ViewState>(null as unknown as ViewState);
  state.current = {
    model,
    bundles,
    theme: state.current?.theme ?? ({} as GraphTheme),
    selectedId,
    hovered,
    related,
    matches: matchSet as Set<string> | null,
    relatedEdges,
    timeDim: timeDim && range ? timeDim.nodes : null,
    timeDimEdges: timeDim && range ? timeDim.edges : null,
    filters,
    fresh,
  };
  const live = useRef<Live>(null as unknown as Live);
  live.current = { model, geo, shown, heads, fresh, degree };

  // Create the renderer once. A browser without Canvas gets a plain message, and the tables still work.
  useEffect(() => {
    const el = host.current;
    const st = stage.current;
    if (!el || !st) return;
    const th = readTheme(el);
    state.current.theme = th;
    let renderer: ReturnType<typeof createRenderer>;
    let hits: Pair[] = [];
    let routeKey = "";
    let lastMarkers = new Map<string, number>();
    let lastTip: P | undefined;
    try {
      setTheme(th);
      renderer = createRenderer();
    } catch (e) {
      setFailed(e instanceof Error ? e.message : "The graph could not start.");
      return;
    }

    let rest: ReturnType<typeof setTimeout> | undefined;
    let anim = 0;
    let inView: Set<string> = new Set();
    const since = new Map<string, number>();
    let fitted = false;
    let lastPairCount = 0;
    let foldKey = "";
    let lastS = Number.NaN;
    let stageRect = st.getBoundingClientRect();
    const dpr = () => Math.min(2, window.devicePixelRatio || 1);

    // --- labels of the shapes: the most important first, and none on top of another -----
    const textCache = new Map<string, { text: string; w: number }>();
    let textFont = "";
    const clearLabels = () => {
      const cv = labelsEl.current;
      const ctx = cv?.getContext("2d");
      if (cv && ctx) {
        ctx.setTransform(1, 0, 0, 1, 0, 0);
        ctx.clearRect(0, 0, cv.width, cv.height);
      }
    };
    const drawLabels = () => {
      const cv = labelsEl.current;
      const ctx = cv?.getContext("2d");
      if (!cv || !ctx) return;
      clearLabels();
      const m = modeRef.current ?? "shapes";
      const size = sizeRef.current;
      const v = viewRef.current;
      const { geo: g, shown: show, degree: deg } = live.current;
      const s = state.current;
      const f = dpr();
      ctx.setTransform(f, 0, 0, f, 0, 0);
      const font = `500 ${LABEL_FONT_PX}px ${s.theme.font}`;
      if (font !== textFont) {
        textFont = font;
        textCache.clear();
      }
      ctx.font = font;
      ctx.direction = "ltr";
      ctx.textAlign = "left";
      const measureText = (text: string) => {
        let t = textCache.get(text);
        if (!t) {
          t = { text, w: Math.ceil(ctx.measureText(text).width) };
          if (textCache.size > 4000) textCache.clear();
          textCache.set(text, t);
        }
        return t.w;
      };
      const rad = shapeScale(v.s);
      const cand: LabelCandidate[] = [];
      for (const i of m === "shapes" ? visibleIndices(g.pts, visibleRect(v, size, 0), CARD_W, CARD_H) : []) {
        if (!show(i)) continue;
        const id = g.ids[i];
        const n = s.model.byId.get(id);
        if (!n) continue;
        const selected = id === s.selectedId;
        const prio = labelPriority({
          selected,
          hovered: id === s.hovered,
          matched: s.matches?.has(id) ?? false,
          related: s.related?.has(id) ?? false,
          severity: n.kind === "finding" ? (n.severity ?? null) : null,
          pulse: !!n.pulse,
          degree: deg.get(id) ?? 0,
        });
        const sc = worldToScreen(v, size, { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y });
        cand.push({ id, x: sc.x, y: sc.y, r: SIZE[n.kind] * rad * (selected || id === s.hovered ? 1.3 : 1), w: 0, priority: prio });
      }
      // Measure the text of the strongest candidates only: with thousands in view, the rest cannot be placed anyway.
      cand.sort((a, b) => b.priority - a.priority);
      const top = cand.slice(0, 420);
      const names = new Map<string, string>();
      for (const c of top) {
        const n = s.model.byId.get(c.id);
        if (!n) continue;
        const text = measureText(n.label) > 180 ? showText(n.raw, 18) : n.label;
        names.set(c.id, text);
        c.w = measureText(text);
      }
      const { edgeFocus, props, slots, expandedSource } = relationships.current;
      const active = hoverEdge.current?.id ?? edgeFocus ?? props.selectedRelationshipId;
      const dots: Dot[] = [];
      const occupied: LabelBox[] = [{ x0: 0, y0: 0, x1: size.w, y1: 34 }];
      if (drawerWidth.current) occupied.push({ x0: size.w - drawerWidth.current, y0: 0, x1: size.w, y1: size.h });
      const cards = new Map<number, LabelBox>();
      const inFrame = (i: number) => {
        const { x, y } = worldToScreen(v, size, { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y });
        return x >= 0 && x <= size.w - drawerWidth.current && y >= 34 && y <= size.h;
      };
      // An expanded fan can have thousands of off-screen targets. Only route
      // between visible endpoints, with no quota on their relationships.
      const indices = visibleEdges(g, visibleRect(v, size), i => show(i) && inFrame(i), g.edges.length);
      const needed = new Set(visibleIndices(g.pts, visibleRect(v, size), CARD_W, CARD_H).filter(show));
      for (const i of indices) {
        needed.add(g.edges[i].src);
        needed.add(g.edges[i].dst);
      }
      for (const i of needed) {
        const id = g.ids[i];
        const n = reduceNode(id, s);
        if (!n || n.hidden) continue;
        const position = worldToScreen(v, size, { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y });
        const width = m === "shapes" ? n.size * rad * 2 : m === "compact" ? compactWidth(v, !!s.model.activity) : CARD_W * v.s;
        const height = m === "shapes" ? width : m === "compact" ? 26 : CARD_H * v.s;
        const { x, y } = position;
        const box = { x0: x - width / 2, x1: x + width / 2, y0: y - height / 2, y1: y + height / 2 };
        occupied.push(box);
        cards.set(i, box);
        dots.push({ id: "n" + id, position, width, height, color: m === "shapes" ? n.color : s.theme.canvas,
          shape: m === "shapes" ? n.type : "round-rectangle",
          border: m === "shapes" ? n.ringColor ?? n.color : s.theme.canvas,
          pattern: n.ringStyle === 2 ? "dotted" : n.ringStyle === 1 ? "dashed" : "solid" });
      }
      const { rows, foldedIds } = foldActivityLinks(indices.map(i => s.model.edges[i]), slots,
        props.view, props.projectionNodeCount ?? 0, expandedSource);
      const controls: FoldControl[] = [];
      for (const [source, row] of rows) {
        const box = cards.get(g.index.get(source)!);
        const tab = box && foldControlBox(box, size, occupied);
        if (!tab) continue;
        controls.push({ source, label: row.label, x: tab.x0, y: tab.y0, width: tab.x1 - tab.x0 });
        occupied.push(tab);
      }
      const key = JSON.stringify([foldedIds.size, controls]);
      if (key !== foldKey) {
        foldKey = key;
        setFolds({ count: foldedIds.size, controls });
      }
      const placed = placeLabelsAt(top, size, { max: MAX_LABELS, occupied });
      occupied.push(...placed.map(p => p.box));
      const candidates = indices.flatMap(index => {
        const e = g.edges[index];
        const a = cards.get(e.reversed ? e.dst : e.src), b = cards.get(e.reversed ? e.src : e.dst);
        if (!a || !b || e.src === e.dst || foldedIds.has(e.id)) return [];
        const w = measureText(e.label);
        const priority = relationships.current.ownerByEdge.has(e.id) ? 2 : 0;
        const span = Math.abs(g.pts[e.src].x - g.pts[e.dst].x) / COL_W;
        return [{ id: e.id, source: a, target: b, priority, label: e.label, w, span }];
      });
      // Cache just the latest geometry for this mounted case. Hover, bracket
      // focus, certainty colours and the label toggle only change the paint.
      const nextKey = JSON.stringify([props.view, size, occupied, candidates]);
      if (routeKey !== nextKey) {
        hits = routePairs(candidates, size, occupied, true, props.view);
        routeKey = nextKey;
      }
      const pairs = hits;
      if (pairs.length !== lastPairCount) {
        lastPairCount = pairs.length;
        setPairCount(lastPairCount);
      }
      const numbered = new Map<string, number>();
      for (const pair of pairs) {
        if (props.labelsOn && pair.marker) numbered.set(pair.id, pair.marker);
      }
      if (numbered.size !== lastMarkers.size || [...numbered].some(([id, n]) => lastMarkers.get(id) !== n)) {
        lastMarkers = numbered;
        setMarkers(numbered);
      }
      const focused = edgeFocus && pairs.find(pair => pair.id === edgeFocus);
      const point = hoverEdge.current?.point ?? (focused ? {
        x: (focused.box.x0 + focused.box.x1) / 2, y: (focused.box.y0 + focused.box.y1) / 2,
      } : undefined);
      if (point?.x !== lastTip?.x || point?.y !== lastTip?.y) {
        lastTip = point;
        setTipPoint(point);
      }
      const lines = pairs.map(({ id, path, trunk, arrowHalfHeight }) => {
        const i = relationships.current.edgeIndex.get(id)!;
        const e = g.edges[i];
        const style = reduceEdge({ src: g.ids[e.src], dst: g.ids[e.dst], eid: e.id, label: e.label }, s);
        const pattern = s.model.edges[i].presentation?.style ?? "solid";
        return { path, trunk, arrowHalfHeight, ...relationshipStroke(pattern, style, s.theme.text, active === id ? s.theme.accent : undefined) };
      });
      ctx.setTransform(1, 0, 0, 1, 0, 0);
      renderer.paint(ctx, dots, lines, f);
      ctx.setTransform(f, 0, 0, f, 0, 0);
      ctx.font = font;
      ctx.textAlign = "left";
      const th = s.theme;
      ctx.textBaseline = "middle";
      for (const pl of placed) {
        const n = s.model.byId.get(pl.id);
        if (!n) continue;
        const t = textCache.get(names.get(n.id) ?? n.label);
        if (!t) continue;
        const b = pl.box;
        const dim = (s.related !== null && !s.related.has(pl.id)) || (s.matches !== null && !s.matches.has(pl.id));
        ctx.globalAlpha = 0.86;
        ctx.fillStyle = th.canvas;
        ctx.beginPath();
        ctx.roundRect(b.x0, b.y0, b.x1 - b.x0, b.y1 - b.y0, 3);
        ctx.fill();
        ctx.globalAlpha = dim ? 0.6 : 1;
        ctx.fillStyle = dim ? th.text2 : th.text;
        ctx.fillText(t.text, b.x0 + 3, (b.y0 + b.y1) / 2 + 0.5);
      }
      ctx.globalAlpha = 1;
      const drawEdgeLabel = (box: LabelBox, lines: readonly string[], hot: boolean, unknown: boolean) => {
        ctx.fillStyle = th.canvas;
        ctx.beginPath();
        ctx.roundRect(box.x0, box.y0, box.x1 - box.x0, box.y1 - box.y0, 3);
        ctx.fill();
        if (hot) {
          ctx.strokeStyle = th.accent;
          ctx.lineWidth = 1;
          ctx.stroke();
        }
        ctx.fillStyle = unknown ? th.tones.wait : th.text;
        lines.forEach((line, i) => ctx.fillText(line, (box.x0 + box.x1 - measureText(line)) / 2, (box.y0 + box.y1) / 2 + (i - (lines.length - 1) / 2) * 13));
      };
      for (const { id, box, caption, marker } of pairs) {
        if (!props.labelsOn || !caption) continue;
        if (marker) {
          ctx.fillStyle = active === id ? th.accent : th.text;
          ctx.beginPath();
          ctx.roundRect(box.x0, box.y0, box.x1 - box.x0, box.y1 - box.y0, 9);
          ctx.fill();
          ctx.fillStyle = th.canvas;
          ctx.font = `500 11px ${th.font}`;
          ctx.textAlign = "center";
          ctx.fillText(String(marker), (box.x0 + box.x1) / 2, (box.y0 + box.y1) / 2);
          ctx.textAlign = "left";
          ctx.font = font;
        } else drawEdgeLabel(box, [caption], active === id, caption === UNKNOWN_RELATION);
      }
    };

    // --- the one place where a view is written -------------------------------------
    // Reads nothing from the page: the size is the one that measure() took.
    const place = (v: View) => {
      const size = sizeRef.current;
      const lay = layer.current;
      const m = modeRef.current;
      const sx = horizontalScale(v);
      if (lay) {
        lay.style.transform = `translate(${size.w / 2 - sx * v.cx}px, ${size.h / 2 - v.s * v.cy}px) scale(${sx}, ${v.s})`;
        // A compact card divides by the scale to keep its size: only the compact cards read it.
        if (m === "compact" && v.s !== lastS) {
          lay.style.setProperty("--s", String(v.s));
          lastS = v.s;
        }
        if (m === "compact") {
          const width = compactWidth(v, !!live.current.model.activity);
          const level = Math.max(0, Math.floor((width - 132) / 12));
          lay.style.setProperty("--sx", String(sx));
          lay.style.setProperty("--cw", `${width}px`);
          if (level !== levelRef.current) {
            levelRef.current = level;
            setLevel(level);
          }
        }
        // While the view moves the layer is one texture that the compositor moves; it is drawn sharp again at rest.
        lay.style.willChange = "transform";
        clearTimeout(rest);
        rest = setTimeout(() => {
          lay.style.willChange = "";
        }, 200);
      }
      // The dot grid: one element, moved with a transform. The size of its tile changes only with the scale.
      const grid = gridEl.current;
      if (grid) {
        const step = dotStep(v.s);
        const o = worldToScreen(v, size, { x: 0, y: 0 });
        if (grid.dataset.step !== String(step)) {
          grid.dataset.step = String(step);
          grid.style.backgroundSize = `${step}px ${step}px`;
        }
        grid.style.transform = `translate(${gridShift(o.x, step)}px, ${gridShift(o.y, step)}px)`;
      }
      // The column headers stay at the top and follow the columns sideways.
      const he = headsEl.current;
      if (he) {
        const list = live.current.heads;
        const compact = m === "compact";
        for (let i = 0; i < he.children.length; i++) {
          const c = he.children[i] as HTMLElement;
          const h = list[i];
          if (!h) continue;
          // The header starts at the left edge of the centred card.
          const cw = compactWidth(v, !!live.current.model.activity);
          const x = compact ? worldToScreen(v, size, { x: h.x + CARD_W / 2, y: 0 }).x - cw / 2 : worldToScreen(v, size, { x: h.x, y: 0 }).x;
          // A header is as wide as its column, so that two never overlap.
          // A column of several lanes has a header over all of them.
          const more = (h.lanes - 1) * COL_W * sx;
          const w = compact ? Math.max(cw, COL_W * sx - 4) + more : Math.min(CARD_W * v.s, COL_W * sx - 10) + more;
          const form = headerForm(h.title, h.count, w, h.total);
          if (c.dataset.form !== form) c.dataset.form = form;
          c.hidden = form === "none" || x + w < 0 || x > size.w;
          c.style.transform = `translateX(${x}px)`;
          c.style.width = `${w}px`;
        }
      }
      minimap.current?.draw(v, size);
    };

    // The cards come a few at a time after the view enters compact or full cards: one frame that mounts four hundred of them
    // took about 300 ms in the browser (style and layout of the new cards).
    let have = 0;
    const compute = () => {
      const v = viewRef.current;
      const size = sizeRef.current;
      const { geo: g, shown: show } = live.current;
      if (size.w === 0) return;
      const strict = visibleRect(v, size, 0);
      const inStrict = visibleIndices(g.pts, strict, CARD_W, CARD_H).filter(show);
      const next = decideMode({ scale: v.s, count: inStrict.length }, modeRef.current);
      const half = halfFootprint(next, v.s);
      setMoreBelow(g.pts.some((pt, i) => show(i) && pt.y + half.h / v.s > strict.y1 + 0.5 &&
        pt.x + CARD_W / 2 >= strict.x0 && pt.x + CARD_W / 2 <= strict.x1));
      if (next !== modeRef.current) {
        modeRef.current = next;
        setMode(next);
        lastS = Number.NaN;
        if (next === "compact") {
          layer.current?.style.setProperty("--s", String(v.s));
          lastS = v.s;
        }
        have = 0;
        place(v);
      }
      if (live.current.fresh.size > 0) inView = new Set(inStrict.map((i) => g.ids[i]));
      if (next !== "shapes") {
        const wide = visibleRect(v, size, CARD_MARGIN);
        const all = visibleIndices(g.pts, wide, CARD_W, CARD_H).filter(show).slice(0, MAX_CARDS);
        // How many cards this frame mounts: those that are there already, and a step more.
        const want = Math.max(have, rampNext(have, all.length));
        have = Math.min(want, all.length);
        const nodes = have >= all.length ? all : rampTake(all, g.pts, { x: v.cx, y: v.cy }, have);
        if (have < all.length) frame.push(viewRef.current);
        setCards((prev) => (same(prev, nodes) ? prev : nodes));
      } else {
        setCards((prev) => (prev.length === 0 ? prev : []));
      }
    };
    // One write for each frame, however many moves came before it.
    const frame = createCoalescer<View>(
      (cb) => requestAnimationFrame(cb),
      (id) => cancelAnimationFrame(id),
      (v) => {
        place(v);
        compute();
        drawLabels();
      },
    );
    const wake = () => frame.push(viewRef.current);
    const apply = (want: View) => {
      const size = sizeRef.current;
      if (size.w === 0 || size.h === 0) {
        viewRef.current = want;
        return;
      }
      const lo = minScaleFor(live.current.geo.bounds, size, PAD);
      const v = want.s < lo ? { ...want, s: lo } : want;
      viewRef.current = v;
      frame.push(v);
    };
    const stopAnim = () => {
      if (anim) cancelAnimationFrame(anim);
      anim = 0;
    };
    const animateTo = (to: View, ms = 240) => {
      stopAnim();
      const from = viewRef.current;
      if (ms <= 0 || reducedMotion()) {
        apply(to);
        return;
      }
      const t0 = performance.now();
      const tick = (now: number) => {
        const t = Math.min(1, (now - t0) / ms);
        if (t === 1) {
          anim = 0;
          apply(to);
          return;
        }
        const e = easeOut(t);
        const spread = (from.spread ?? 1) * (1 - e) + (to.spread ?? 1) * e;
        apply({ cx: from.cx + (to.cx - from.cx) * e, cy: from.cy + (to.cy - from.cy) * e, s: from.s * (to.s / from.s) ** e, spread });
        anim = requestAnimationFrame(tick);
      };
      anim = requestAnimationFrame(tick);
    };
    const refit = (animate: boolean) => {
      const b = live.current.geo.bounds;
      const size = sizeRef.current;
      if (!b || size.w === 0) return;
      const v = opening(b, size);
      if (animate && fitted) animateTo(v, 220);
      else apply(v);
      fitted = true;
    };
    // A graph that is for cards must not open as shapes only because it is wide (six columns do not fit in 800 px at the scale of
    // compact cards): it opens at that scale, from the first column, or on the selected card. See openingView.
    const opening = (b: ReturnType<typeof buildGeometry>["bounds"] & object, size: Size): View => {
      const g = live.current.geo;
      const sel = state.current.selectedId;
      const i = sel === null ? undefined : g.index.get(sel);
      const { count, cardable } = openingCards(live.current.model.nodes, live.current.shown, state.current.bundles);
      const trail = !live.current.model.activity;
      // Adjacent counted fans need a wider caption lane than full cards
      // leave. Compact cards also let a tall fan open with more rows visible.
      const adjacentGroup = trail && g.edges.some(e => (relationships.current.ownerByEdge.has(e.id) || / \(\d+\)$/.test(e.label)) &&
        Math.abs(g.pts[e.src].x - g.pts[e.dst].x) <= COL_W);
      const selected = i === undefined ? null : { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y };
      if (trail && cardable && count <= OPEN_FULL_MAX) return openSmallTrail(b, size, selected, adjacentGroup);
      const v = openingView({
        bounds: b,
        size,
        pad: trail ? { ...PAD, x: 16, left: 16 } : PAD,
        floor: OPEN_FLOOR,
        maxScale: adjacentGroup ? 0.9 : undefined,
        // The findings are the last column, and what is read first: a small graph that has to be panned starts at them.
        anchor: live.current.model.activity || count <= OPEN_FULL_MAX ? "right" : "left",
        cardable,
        selected,
      });
      // Fitting a tall Activity column must not squeeze out the caption
      // gutter when the canvas has room for the full compact-card pitch.
      if (!trail && cardable) {
        v.spread = Math.max(1, Math.min(205 / COL_W, (size.w - 32) / (b.x1 - b.x0)) / v.s);
        return spreadActivityRows(v, b, size);
      }
      return v;
    };
    const contentChanged = () => {
      if (userMoved.current) apply(viewRef.current);
      // A click on a card that brings in its neighbours changes the content: the view stays where it is.
      else if (fitted && fromGraph.current !== null) apply(viewRef.current);
      else refit(true);
    };
    // The smallest move that brings the node into the part of the canvas that content may use (see PAD). Eased; none for reduced motion.
    const ensureVisible = (id: string) => {
      const g = live.current.geo;
      const i = g.index.get(id);
      const size = sizeRef.current;
      if (i === undefined || size.w === 0) return;
      const v = viewRef.current;
      const c = { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y };
      const half = halfFootprint(modeRef.current ?? "cards", v.s);
      if (modeRef.current === "compact") half.w = compactWidth(v, !!live.current.model.activity) / 2;
      // A card that is in view stays where it is, even next to the edge; one that is not goes in with some air around it.
      let to: View | null = panIntoView(v, size, PAD, c, half, 0) ? panIntoView(v, size, PAD, c, half, 16) : null;
      // And it never stays under the map.
      const box = minimap.current?.box() ?? null;
      if (box) {
        const sh = avoidShift(worldToScreen(to ?? v, size, c), half, box, safeRect(size, PAD));
        if (sh.dx !== 0 || sh.dy !== 0) to = panBy(to ?? v, sh.dx, sh.dy);
      }
      if (to) animateTo(to, 220);
    };
    ctl.current = { apply, animateTo, refit, contentChanged, ensureVisible, wake };

    // --- input: pan, zoom, pinch, click, hover ---------------------------------------
    const pointers = new Map<number, P>();
    let drag: { start: P; last: P; moved: boolean } | null = null;
    let pinch: { dist: number; centre: P } | null = null;
    let hoverRaf = 0;
    let hoverAt: P | null = null;
    let hoverTarget: EventTarget | null = null;
    // The box of the canvas is read when it can have changed (a size change, a press), not at every move.
    const rel = (e: { clientX: number; clientY: number }): P => ({ x: e.clientX - stageRect.left, y: e.clientY - stageRect.top });
    const onFurniture = (t: EventTarget | null) => !!(t as HTMLElement | null)?.closest?.(".graph-ui, .legend, .graph-note");
    const shapeUnder = (pt: P) => {
      const v = viewRef.current;
      const w = screenToWorld(v, sizeRef.current, pt);
      const { geo, shown } = live.current;
      const n = geo.nodeAt(w.x, w.y, HIT_PX / Math.max(v.s, 0.02));
      return n >= 0 && shown(n) ? geo.ids[n] : null;
    };
    const hitAt = (target: EventTarget | null, pt: P) => {
      if (onFurniture(target)) return { node: null, line: null };
      // A painted marker takes precedence over the extra hit padding around
      // nearby shapes. Hidden captions must not steal hits from another path.
      for (let i = relationships.current.props.labelsOn ? hits.length - 1 : -1; i >= 0; i--) {
        const { id, box, caption } = hits[i];
        if (caption && pt.x >= box.x0 && pt.x <= box.x1 && pt.y >= box.y0 && pt.y <= box.y1 &&
          relationships.current.edgeIndex.has(id)) return { node: null, line: id };
      }
      const node = modeRef.current === "shapes" ? shapeUnder(pt) : null;
      if (node !== null) return { node, line: null };
      const id = nearestRoute(hits, pt);
      return { node, line: id && relationships.current.edgeIndex.has(id) ? id : null };
    };
    const setLineHover = (id: string | null, point?: P) => {
      if (id === (hoverEdge.current?.id ?? null)) return;
      hoverEdge.current = id && point ? { id, point } : null;
      setHoverId(id);
      wake();
    };
    const mark = () => {
      userMoved.current = true;
      stopAnim();
      setLineHover(null);
    };
    const onDown = (e: PointerEvent) => {
      if (onFurniture(e.target) || (e.pointerType === "mouse" && e.button !== 0)) return;
      stageRect = st.getBoundingClientRect();
      const pt = rel(e);
      pointers.set(e.pointerId, pt);
      if (pointers.size === 1) drag = { start: pt, last: pt, moved: false };
      else if (pointers.size === 2) {
        const [a, b] = [...pointers.values()];
        pinch = { dist: Math.hypot(a.x - b.x, a.y - b.y) || 1, centre: { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 } };
        drag = null;
      }
    };
    const onMove = (e: PointerEvent) => {
      const pt = rel(e);
      if (pointers.has(e.pointerId)) pointers.set(e.pointerId, pt);
      if (pinch && pointers.size >= 2) {
        const [a, b] = [...pointers.values()];
        const dist = Math.hypot(a.x - b.x, a.y - b.y) || 1;
        const centre = { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
        mark();
        let v = panBy(viewRef.current, centre.x - pinch.centre.x, centre.y - pinch.centre.y);
        v = zoomAt(v, sizeRef.current, dist / pinch.dist, centre);
        pinch = { dist, centre };
        suppressClick.current = true;
        apply(v);
        return;
      }
      if (drag && pointers.has(e.pointerId)) {
        if (!drag.moved && Math.hypot(pt.x - drag.start.x, pt.y - drag.start.y) > DRAG_PX) {
          drag.moved = true;
          try {
            st.setPointerCapture(e.pointerId);
          } catch {
            /* the pointer is already gone */
          }
          st.classList.add("panning");
        }
        if (drag.moved) {
          mark();
          apply(panBy(viewRef.current, pt.x - drag.last.x, pt.y - drag.last.y));
        }
        drag.last = pt;
        return;
      }
      if (e.pointerType === "mouse") {
        hoverAt = pt;
        hoverTarget = e.target;
        if (!hoverRaf) {
          hoverRaf = requestAnimationFrame(() => {
            hoverRaf = 0;
            if (!hoverAt) return;
            const { node: id, line } = hitAt(hoverTarget, hoverAt);
            setLineHover(line, hoverAt);
            st.style.cursor = id || line ? "pointer" : "";
            if (id !== state.current.hovered) {
              state.current.hovered = id;
              setHovered(id);
            }
          });
        }
      }
    };
    const onUp = (e: PointerEvent) => {
      pointers.delete(e.pointerId);
      if (pointers.size < 2) pinch = null;
      if (drag && pointers.size === 0) {
        if (drag.moved) {
          suppressClick.current = true;
          setTimeout(() => {
            suppressClick.current = false;
          }, 0);
        }
        drag = null;
        st.classList.remove("panning");
      }
    };
    const onWheel = (e: WheelEvent) => {
      if ((e.target as HTMLElement).closest?.(".legend, .bundle-drawer")) return;
      e.preventDefault();
      const dy = e.deltaMode === 1 ? e.deltaY * 16 : e.deltaY;
      mark();
      apply(zoomAt(viewRef.current, sizeRef.current, Math.exp(-dy * (e.ctrlKey ? 0.01 : 0.0015)), rel(e)));
    };
    const onDouble = (e: MouseEvent) => {
      if ((e.target as HTMLElement).closest?.(".gcard, .graph-ui, .legend, .graph-note, .relationship-hit")) return;
      mark();
      animateTo(zoomAt(viewRef.current, sizeRef.current, 1.8, rel(e)), 160);
    };
    const onClick = (e: MouseEvent) => {
      if (suppressClick.current) return;
      if ((e.target as HTMLElement).closest?.(".gcard, .graph-ui, .legend, .graph-note")) return;
      const pt = rel(e);
      const { node, line } = hitAt(e.target, pt);
      if (node !== null) {
        if (state.current.bundles.has(node)) {
          setDrawerId(node);
          return;
        }
        fromGraph.current = node;
        onSelect.current(node, { open: true });
        return;
      }
      if (line !== null) { inspectEdge(line); return; }
      fromGraph.current = null;
      onSelect.current(null, { open: false });
    };
    const onLeave = () => {
      hoverAt = null;
      setLineHover(null);
      if (state.current.hovered !== null) {
        state.current.hovered = null;
        setHovered(null);
      }
      st.style.cursor = "";
    };
    const onEnter = () => {
      stageRect = st.getBoundingClientRect();
    };
    st.addEventListener("pointerdown", onDown);
    st.addEventListener("pointermove", onMove);
    st.addEventListener("pointerup", onUp);
    st.addEventListener("pointercancel", onUp);
    st.addEventListener("pointerleave", onLeave);
    st.addEventListener("pointerenter", onEnter);
    st.addEventListener("wheel", onWheel, { passive: false });
    st.addEventListener("dblclick", onDouble);
    st.addEventListener("click", onClick);

    // --- size ---------------------------------------------------------------------------
    const measure = () => {
      const before = sizeRef.current;
      stageRect = st.getBoundingClientRect();
      sizeRef.current = { w: st.clientWidth, h: st.clientHeight };
      const now = sizeRef.current;
      const cv = labelsEl.current;
      if (cv) {
        const f = dpr();
        cv.width = Math.max(1, Math.round(now.w * f));
        cv.height = Math.max(1, Math.round(now.h * f));
      }
      setNarrow(now.w > 0 && now.w < NARROW_PX);
      if (now.w === 0) return;
      if (!userMoved.current) {
        // The default view is the whole graph. When the canvas changes (the inspector opens, the panel is resized) it fits again,
        // except that a graph that shows cards keeps them (see autoView) and stays centred on the selection.
        const b = live.current.geo.bounds;
        if (!b || !fitted || before.w === 0) refit(false);
        else {
          const g = live.current.geo;
          const sel = state.current.selectedId;
          const i = sel === null ? undefined : g.index.get(sel);
          apply(
            autoView({
              fit: opening(b, now),
              floor: LOD.compactLeaveScale * 1.03,
              wasCards: modeRef.current !== null && modeRef.current !== "shapes",
              selected: i === undefined ? null : { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y },
              size: now,
              pad: PAD,
            }),
          );
        }
      } else if (before.w > 0) {
        // The person has taken the view: nothing jumps. The canvas grows or shrinks at the right and the bottom,
        // and what was at the top left stays there. A node that is open is kept in view.
        const v = viewRef.current;
        apply(panBy(v, (before.w - now.w) / 2, (before.h - now.h) / 2));
        const sel = state.current.selectedId;
        if (sel !== null) ensureVisible(sel);
      } else apply(viewRef.current);
    };
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(measure) : null;
    ro?.observe(st);
    measure();

    // A new marker goes when the node has been in view for a while.
    const freshTimer = setInterval(() => {
      if (live.current.fresh.size === 0) return;
      for (const id of trackFresh(since, live.current.fresh, inView, Date.now(), FRESH_HOLD_MS)) onSeen.current(id);
    }, 1000);

    const mq = window.matchMedia?.("(prefers-color-scheme: light)");
    const onScheme = () => {
      const t = readTheme(el);
      state.current.theme = t;
      setTheme(t);
      wake();
    };
    mq?.addEventListener?.("change", onScheme);
    return () => {
      mq?.removeEventListener?.("change", onScheme);
      ro?.disconnect();
      clearInterval(freshTimer);
      clearTimeout(rest);
      stopAnim();
      frame.cancel();
      if (hoverRaf) cancelAnimationFrame(hoverRaf);
      st.removeEventListener("pointerdown", onDown);
      st.removeEventListener("pointermove", onMove);
      st.removeEventListener("pointerup", onUp);
      st.removeEventListener("pointercancel", onUp);
      st.removeEventListener("pointerleave", onLeave);
      st.removeEventListener("pointerenter", onEnter);
      st.removeEventListener("wheel", onWheel);
      st.removeEventListener("dblclick", onDouble);
      st.removeEventListener("click", onClick);
      ctl.current = null;
      renderer.destroy();
    };
  }, []);

  // Put the model into the renderer. The frame is fixed, so only the camera moves.
  useEffect(() => {
    const focusKey = activity ? (activity.focus.mode === "host" ? `host:${activity.focus.hostId}` : activity.focus.mode) : "";
    // Only deliberate view and focus switches request an opening fit.
    userMoved.current = lastView.current === p.view && lastFocus.current === focusKey;
    lastView.current = p.view;
    lastFocus.current = focusKey;
    ctl.current?.contentChanged();
  }, [model, geo, p.view]);

  // Selection, filters, search and fresh markers change what is drawn, not where.
  useEffect(() => {
    ctl.current?.wake();
  }, [selectedId, related, relatedEdges, timeDim, matches, query, filters, fresh, mask, hovered, theme, p.labelsOn, p.selectedRelationshipId, edgeFocus, geo, expandedSource, p.projectionNodeCount]);
  useEffect(() => {
    setEdgeFocus(null);
    setExpandedSource(null);
  }, [filters, p.view]);
  useEffect(() => {
    // A list refresh can rebuild the geometry between a bracket and Enter.
    // Keep the relationship by stable ID only while both ends remain shown.
    setEdgeFocus((id) => {
      if (id === null) return null;
      const edge = geo.edges[edgeIndex.get(id) ?? -1];
      return edge && shown(edge.src) && shown(edge.dst) ? id : null;
    });
    hoverEdge.current = null;
    setHoverId(null);
  }, [geo, edgeIndex, shown, mode]);

  // A selection made outside the graph moves the view to the node.
  useEffect(() => {
    const group = p.selectedId && ownerByMember.get(p.selectedId);
    if (group) setExpanded(old => new Set(old).add(group));
    // An explicit collapse or a live append must not reveal the member again.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [p.selectedId, p.revealKey]);
  useEffect(() => {
    if (!selectedId) return;
    if (fromGraph.current === selectedId) return;
    ctl.current?.ensureVisible(selectedId);
  }, [selectedId]);

  // "Show in graph": bring the selected node into view, whether or not the selection changed.
  const reveal = p.revealKey ?? 0;
  useEffect(() => {
    if (reveal === 0) return;
    fromGraph.current = null;
    if (selectedId) ctl.current?.ensureVisible(selectedId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reveal]);

  const fit = useCallback(() => {
    userMoved.current = false;
    ctl.current?.refit(true);
  }, []);
  const stepZoom = useMemo(createButtonZoom, []);
  const zoomBy = useCallback((direction: "in" | "out") => {
    userMoved.current = true;
    ctl.current?.animateTo(stepZoom(viewRef.current, sizeRef.current, direction), 160);
  }, [stepZoom]);
  const zoomIn = useCallback(() => zoomBy("in"), [zoomBy]);
  const zoomOut = useCallback(() => zoomBy("out"), [zoomBy]);
  const focusSearch = useCallback(() => {
    search.current?.focus();
    search.current?.select();
  }, []);
  useCommand("fit", fit);
  useCommand("zoomIn", zoomIn);
  useCommand("zoomOut", zoomOut);
  useCommand("focusSearch", focusSearch);
  const { onView } = p;
  useCommand("viewTrail", () => onView("trail"));
  useCommand("viewActivity", () => onView("activity"));

  const choose = useCallback((id: string | null, open: boolean) => {
    fromGraph.current = id;
    onSelect.current(id, { open });
  }, []);
  const pick = useCallback(
    (id: string) => {
      if (suppressClick.current) return;
      if (state.current.bundles.has(id)) {
        setDrawerId(id);
        return;
      }
      choose(id, true);
    },
    [choose],
  );
  const returnToGroup = (id: string) => {
    setDrawerId(null);
    focusReq.current = id;
    requestAnimationFrame(() => {
      ctl.current?.ensureVisible(id);
      stage.current?.querySelector<HTMLElement>(`.gcard[data-id="${CSS.escape(id)}"] .gcard-main`)?.focus({ preventScroll: true });
    });
  };
  const openBundles = [...expanded].filter(id => bundles.has(id));
  const expandGroup = (id: string, member?: string) => {
    setDrawerId(null);
    setExpanded(old => new Set(old).add(id));
    const first = member ?? bundles.get(id)?.members[0].node.id;
    if (first) {
      focusReq.current = first;
      fromGraph.current = null;
      if (member) {
        p.onSelectNode(member, { open: true });
        requestAnimationFrame(() => ctl.current?.ensureVisible(first));
      } else {
        // An explicit expansion starts at the top of the lane, leaving room
        // below the first member for the next rows without shrinking cards.
        const v = viewRef.current;
        const slot = slots.get(first)!;
        const cy = slot.row * ROW_H - CARD_H / 2 + (sizeRef.current.h / 2 - PAD.top) / v.s;
        ctl.current?.animateTo({ ...v, cy }, 160);
      }
    }
  };
  const move = (dir: Dir, fromCard: boolean) => {
    const target = (id: string) => {
      // A group card is not selected (that would open it): the keyboard only goes to it.
      if (model.byId.get(id)?.kind === "group") {
        ctl.current?.ensureVisible(id);
        requestAnimationFrame(() => stage.current?.querySelector<HTMLElement>(`.gcard[data-id="${CSS.escape(id)}"] .gcard-main`)?.focus({ preventScroll: true }));
        return;
      }
      if (fromCard) focusReq.current = id;
      choose(id, false);
      // The view follows the keyboard.
      if (ctl.current) ctl.current.ensureVisible(id);
    };
    if (!selectedId) {
      const first = model.nodes.find((n) => bundles.has(n.id) || isVisible(n, filters));
      if (first) target(first.id);
      return;
    }
    const next = neighbor(model, slots, selectedId, dir, (id) => {
      const n = model.byId.get(id);
      return !!n && (bundles.has(id) || isVisible(n, filters));
    });
    if (next) target(next);
  };
  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const t = e.target as HTMLElement;
    if (t.closest(".graph-ui, .legend") && !(t.closest(".relationship-fold") &&
      (e.key === "[" || e.key === "]" || (e.key === "Enter" && edgeFocus !== null)))) return;
    const keys: Record<string, Dir> = { ArrowLeft: "left", ArrowRight: "right", ArrowUp: "up", ArrowDown: "down" };
    if (e.key === "[" || e.key === "]" || (e.key === "Enter" && edgeFocus !== null)) {
      e.preventDefault();
      const edges = geo.edges.flatMap((edge, i) => shown(edge.src) && shown(edge.dst) ? [i] : []);
      const at = edgeFocus === null ? -1 : edges.indexOf(edgeIndex.get(edgeFocus) ?? -1);
      if (e.key === "Enter" && edgeFocus !== null) {
        if (at >= 0) inspectEdge(edgeFocus);
        else setEdgeFocus(null);
        return;
      }
      if (edges.length === 0) return;
      hoverEdge.current = null;
      setHoverId(null);
      const step = e.key === "]" ? 1 : -1;
      const next = at < 0 ? (step === 1 ? 0 : edges.length - 1) : (at + step + edges.length) % edges.length;
      setEdgeFocus(geo.edges[edges[next]]?.id ?? null);
    } else if (e.key === "Escape" && edgeFocus !== null && p.selectedRelationshipId === undefined) {
      e.preventDefault();
      setEdgeFocus(null);
    } else if (keys[e.key]) {
      e.preventDefault();
      setEdgeFocus(null);
      move(keys[e.key], !!t.closest(".gcard"));
    } else if ((e.key === "Backspace" || e.key === "Delete") && activity && t.closest(".gcard.group")) {
      // Close what was opened of the group.
      e.preventDefault();
      const id = t.closest<HTMLElement>(".gcard.group")?.dataset.id;
      if (id) activity.onCollapse(id);
    } else if (e.key === "Enter" && selectedId && !t.closest(".gcard")) {
      e.preventDefault();
      choose(selectedId, true);
    }
  };

  const toggleKind = useCallback(
    (k: Exclude<NodeKind, "group">) =>
      setFilters((f) => {
        const kinds = new Set(f.kinds);
        if (kinds.has(k)) kinds.delete(k);
        else kinds.add(k);
        return { ...f, kinds };
      }),
    [],
  );
  const toggleSeverity = useCallback(
    (s: string) =>
      setFilters((f) => {
        const severities = new Set(f.severities);
        if (severities.has(s)) severities.delete(s);
        else severities.add(s);
        return { ...f, severities };
      }),
    [],
  );
  const showAll = useCallback(() => setFilters(allFilters()), []);

  const counts = useMemo(() => {
    const model = p.model;
    const c: Record<string, number> = {};
    // The Activity view counts what is in the scope of the focus, not what is drawn.
    if (model.activity) {
      for (const [k, v] of Object.entries(model.activity.totals)) c[k] = v.total;
      return c;
    }
    for (const n of model.nodes) {
      const k = n.kind === "group" ? "evidence" : n.kind;
      c[k] = (c[k] ?? 0) + (n.kind === "group" ? (n.count ?? 1) : 1);
    }
    return c;
  }, [p.model]);
  const selected = selectedId ? model.byId.get(selectedId) : undefined;
  const focusedRelationship = edgeFocus === null ? undefined : describeEdge(edgeFocus);
  const preview = hoverId === null ? focusedRelationship : describeEdge(hoverId);
  // Empty: nothing but the case and the endpoints that are enrolled. The note says how to start.
  const empty = !p.loading && model.nodes.every((n) => n.kind === "case" || n.kind === "endpoint");
  const viewKinds = VIEW_KINDS[p.view];
  const filterCount = activeFilterCount(filters, viewKinds);

  // --- the toolbar stays on one row: when the chips do not fit, they go into the Filters button ---
  useLayoutEffect(() => {
    const el = tools.current;
    if (!el) return;
    const evaluate = () => {
      const cs = getComputedStyle(el);
      const gap = parseFloat(cs.columnGap) || 8;
      const room = el.clientWidth - (parseFloat(cs.paddingLeft) || 0) - (parseFloat(cs.paddingRight) || 0);
      // While the chips are shown, measure them; while they are folded, the last width is used.
      if (chipsWrap.current) chipsWidth.current = chipsWrap.current.offsetWidth;
      const end = toolsEnd.current?.offsetWidth ?? 0;
      // The view switch sits before the search box; with the spacer there are four gaps.
      const views = el.querySelector<HTMLElement>(".graph-views")?.offsetWidth ?? 0;
      const needed = SEARCH_MIN_PX + views + 4 * gap + chipsWidth.current + end;
      setFoldFilters((cur) => collapseFilters({ available: room, needed, collapsed: cur }));
    };
    evaluate();
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(evaluate) : null;
    ro?.observe(el);
    return () => ro?.disconnect();
  }, [filters.kinds, p.canFold, p.view, foldFilters, p.maximised]);
  useEffect(() => {
    if (!foldFilters) setPopOpen(false);
  }, [foldFilters]);
  useEffect(() => {
    if (!popOpen) return;
    const down = (e: PointerEvent) => {
      const t = e.target as HTMLElement;
      if (popEl.current?.contains(t) || t.closest?.(".graph-filters-btn")) return;
      setPopOpen(false);
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        setPopOpen(false);
        tools.current?.querySelector<HTMLElement>(".graph-filters-btn")?.focus();
      }
    };
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("keydown", key, true);
    return () => {
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("keydown", key, true);
    };
  }, [popOpen]);

  const onMinimap = useCallback((w: P) => {
    userMoved.current = true;
    ctl.current?.apply(centerOn(viewRef.current, w));
  }, []);
  const footprint = useCallback((v: View) => halfFootprint(modeRef.current ?? "shapes", v.s), []);
  const registerMinimap = useCallback((h: MinimapHandle | null) => {
    minimap.current = h;
    if (h) h.draw(viewRef.current, sizeRef.current);
  }, []);

  const chips = (
    <FilterChips
      filters={filters}
      counts={counts}
      onToggleKind={toggleKind}
      onToggleSeverity={toggleSeverity}
      onShowAll={showAll}
      kinds={viewKinds}
    />
  );
  const maxLabel = p.maximised ? "Show the lower panel again (Shift+F)" : "Give the graph the whole height (Shift+F)";

  return (
    <div className="graph" data-mode={mode}>
      <div ref={tools} className="graph-tools" role="toolbar" aria-label="Graph tools">
        <ViewSwitch view={p.view} onView={onView} />
        <label className="filter graph-search">
          <Icon name="search" size={14} />
          <input
            ref={search}
            type="text"
            value={query}
            autoComplete="off"
            spellCheck={false}
            placeholder="Find by name, hash start or ref  ( / )"
            aria-label="Find in the graph by name, hash start or ref"
            onChange={(e) => {
              setQuery(e.target.value);
              setMatchIdx(0);
            }}
            onKeyDown={(e) => {
              if (e.key === "Escape") {
                e.preventDefault();
                e.stopPropagation();
                setQuery("");
                (e.target as HTMLElement).blur();
              } else if (e.key === "Enter" && matches.length > 0) {
                e.preventDefault();
                const id = matches[matchIdx % matches.length];
                setMatchIdx((i) => i + 1);
                const group = ownerByMember.get(id);
                if (group) { expandGroup(group, id); return; }
                fromGraph.current = null;
                p.onSelectNode(id, { open: true });
              }
            }}
          />
          {query.trim() !== "" && <span className="muted mono">{matches.length === 0 ? "no match" : `${matches.length}`}</span>}
        </label>
        {foldFilters ? (
          <div className="graph-filters">
            <button
              type="button"
              className="btn small graph-filters-btn"
              aria-expanded={popOpen}
              aria-haspopup="true"
              aria-label={showText(filterCount > 0 ? `Filters, ${filterCount} active` : "Filters")}
              onClick={() => setPopOpen((v) => !v)}
            >
              <Icon name="filter" size={14} /> Filters
              {filterCount > 0 && <span className="graph-filters-count mono">{filterCount}</span>}
            </button>
            {popOpen && (
              <div ref={popEl} className="graph-filters-pop" role="group" aria-label="Filters">
                {chips}
              </div>
            )}
          </div>
        ) : (
          <div ref={chipsWrap} className="graph-chips">
            {chips}
          </div>
        )}
        <span className="grow" />
        <div ref={toolsEnd} className="graph-tools-end">
          <RelationshipToggle labelsOn={p.labelsOn} toggleLabels={p.toggleLabels} />
          {p.canFold && (
            <button type="button" className="btn small" onClick={p.onFold}>
              <Icon name="group" size={14} /> Fold groups
            </button>
          )}
          <IconButton icon="maximise" label={maxLabel} pressed={p.maximised} onClick={p.onToggleMaximise} />
        </div>
      </div>

      {activity && model.activity && (
        <ActivityBar
          focus={activity.focus}
          hosts={model.activity.hosts}
          onFocus={activity.onFocus}
          shown={model.activity.shownItems}
          total={model.activity.totalItems}
          points={activity.points}
          range={range}
          onRange={setRange}
        />
      )}

      <div ref={stage} className="graph-stage" onKeyDownCapture={onKeyDown} onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget)) setEdgeFocus(null);
      }}>
        <div ref={gridEl} className="graph-grid" aria-hidden="true" />
        <div
          ref={host}
          className="graph-host"
          tabIndex={mode === "shapes" ? 0 : -1}
          role="group"
          aria-label="Case graph. Bracket keys focus relationships. Arrow keys move along connections. Enter opens the inspector."
        />
        <canvas ref={labelsEl} className="graph-labels" aria-hidden="true" />
        {preview && <RelationshipTip anchor={stage} point={tipPoint}
          text={`${preview.label} · ${preview.presentation?.certaintyText ?? "Not stated"}`} />}
        <CardLayer
          ref={layer}
          model={model}
          bundles={bundles}
          geo={geo}
          mode={mode === "compact" ? "compact" : "cards"}
          level={level}
          nodes={cards}
          selectedId={selectedId}
          related={related}
          matches={matchSet}
          fresh={fresh}
          focusReq={focusReq}
          onPick={pick}
          onCollapse={activity?.onCollapse}
          dimNodes={range && timeDim ? timeDim.nodes : null}
          view={activity ? "activity" : "trail"}
        />
        {folds.controls.map(({ source, label, x, y, width }) => {
          const node = model.byId.get(source);
          if (!node || !activity) return null;
          const open = expandedSource === source;
          const text = open ? label.replace("+", "−") : label;
          const name = `${open ? "Collapse" : "Expand"} ${text} · ${node.raw}`;
          return <button key={source} type="button" className="graph-ui relationship-fold" data-source={source}
            aria-expanded={open} aria-label={showText(name)} title={showText(name)} style={{ left: x, top: y, width }}
            onPointerDown={e => e.preventDefault()}
            onFocus={() => { setEdgeFocus(null); setExpandedSource(source); }}
            onClick={e => {
              // Suppress the pointer's implicit focus above, then focus and
              // commit one toggle using the state from before the press.
              e.currentTarget.focus({ preventScroll: true });
              setExpandedSource(open ? null : source);
            }}
            onKeyDown={e => {
              if (e.key === "Escape") {
                e.stopPropagation();
                setExpandedSource(null);
                setEdgeFocus(null);
              }
            }}>{width === 26 ? text.split(" ")[0] : text}</button>;
        })}
        <div ref={headsEl} className="graph-heads" aria-hidden="true">
          {heads.map((h) => (
            <span key={h.col} className="graph-head" data-form="full">
              <Icon name={h.icon} size={13} />
              <span className="graph-head-title">{h.title}</span>
              <span className="mono">
                {h.count}
                {h.total !== undefined && <span className="graph-head-of"> of {h.total}</span>}
              </span>
            </span>
          ))}
        </div>
        {failed && (
          <div className="graph-note" role="alert">
            The graph renderer could not start. The tables show the same items, and every action still works.
          </div>
        )}
        {p.loading && !failed && <div className="graph-note quiet">Loading the case...</div>}
        {model.notice && (
          <div className="graph-notice" role="status">
            {showText(model.notice)}
          </div>
        )}
        {activity?.focus.mode === "everything" && model.activity && model.activity.totalItems > DENSE_ABOVE && (
          <div className="graph-notice" role="status">
            {`Showing all ${model.activity.totalItems} items. This is dense; use the Findings focus to start from what matters.`}
          </div>
        )}
        {empty && !failed && (
          <div className="graph-note empty">
            <p>Collected files, endpoints and findings appear here as they arrive.</p>
            <div className="row">
              {p.onCollect && (
                <button type="button" className="btn primary" onClick={p.onCollect}>
                  <Icon name="collection" size={14} /> Collect from an endpoint (c)
                </button>
              )}
              {p.onAddEvidence && (
                <button type="button" className="btn" onClick={p.onAddEvidence}>
                  <Icon name="upload" size={14} /> Add evidence (u)
                </button>
              )}
            </div>
          </div>
        )}
        {legend && <Legend onClose={() => setLegend(false)} />}
        {drawer && <BundleDrawer
          key={drawer.id}
          bundle={drawer}
          model={p.model}
          onClose={() => returnToGroup(drawer.id)}
          onExpand={member => expandGroup(drawer.id, member)}
          onInspect={edge => {
            setDrawerId(null);
            p.onInspectRelationship({
              id: edge.id, presentation: edge.presentation, label: edge.label,
              source: showText(p.model.byId.get(edge.source)?.raw ?? ""),
              target: showText(p.model.byId.get(edge.target)?.raw ?? ""),
            });
          }}
        />}
        <div className="sr" role="list" aria-label="Relationships">
          {accessibleEdges}
        </div>
        <div className="sr" aria-live="polite">
          {focusedRelationship
            ? `${focusedRelationship.source} — ${focusedRelationship.label} — ${focusedRelationship.target} · ${focusedRelationship.presentation?.certaintyText ?? "Not stated"}.`
            : selected ? `Selected ${selected.kind} ${selected.label}.` : ""}
        </div>
      </div>
      {/* The dock: the zoom buttons at the left and the map at the right have a strip of their own under the canvas, so that neither is ever over a card. */}
      <div className="graph-foot">
        <div className="graph-zoom graph-ui" role="group" aria-label="Zoom">
          <IconButton icon="zoomIn" label="Zoom in (+)" onClick={zoomIn} />
          <IconButton icon="zoomOut" label="Zoom out (-)" onClick={zoomOut} />
          <IconButton icon="fit" label="Fit the whole graph in view (f)" onClick={fit} />
          <IconButton icon="legend" label="Legend: shapes and tones" pressed={legend} onClick={() => setLegend((v) => !v)} />
          {openBundles.length > 0 && <button type="button" className="btn small" onClick={() => {
            setExpanded(new Set());
            returnToGroup(openBundles[0]);
          }}>{openBundles.length === 1 ? "Collapse group" : "Collapse groups"}</button>}
        </div>
        {model.edges.length > 0 && <span className="relationship-hint muted small" data-labels-on={p.labelsOn}>
          {preview && <strong>{preview.label} · {preview.presentation?.certaintyText ?? "Not stated"} · </strong>}
          {moreBelow && <strong>↓ More below · </strong>}
          {lineStatus(pairCount, markers.size, folds.count)} · Labels {p.labelsOn ? "on" : "off"} · Use [ and ] to browse relationships.
        </span>}
        {theme && <Minimap geo={geo} model={model} theme={theme} shown={shown} narrow={narrow} footprint={footprint} register={registerMinimap} onMove={onMinimap} />}
      </div>
      <span className="sr">{showText("The graph and the tables show the same items.")}</span>
    </div>
  );
}

function same(a: readonly number[], b: readonly number[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return false;
  return true;
}

export { MAX_SCALE, MIN_SCALE };
