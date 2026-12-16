import Graph from "graphology";
import Sigma from "sigma";
import { EdgeArrowProgram } from "sigma/rendering";
import type { NodeDisplayData, EdgeDisplayData } from "sigma/types";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type Dispatch, type KeyboardEvent as ReactKeyboardEvent, type SetStateAction } from "react";
import { useCommand } from "../commands";
import { UNKNOWN_RELATION } from "../detect";
import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { severityTone, type Tone } from "../tone";
import { IconButton } from "../ui";
import {
  BBOX_HALF,
  MAX_SCALE,
  MIN_SCALE,
  centerOn,
  minScaleFor,
  panBy,
  panIntoView,
  screenToWorld,
  viewToCamera,
  visibleRect,
  worldToScreen,
  zoomAt,
  autoView,
  avoidShift,
  openingView,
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
import { mixHex } from "./colors";
import { ALL_SEVERITIES, VIEW_KINDS, activeFilterCount, allFilters, collapseFilters, isFiltered, isVisible, matchNodes, type Filters } from "./filter";
import { createCoalescer } from "./frame";
import { buildGeometry, visibleEdges } from "./geometry";
import { dotStep, gridShift } from "./grid";
import { LABEL_FONT_PX, labelPriority, placeLabelsAt, type LabelBox, type LabelCandidate } from "./labels";
import { CARD_H, CARD_W, COL_W, columnHeaders, type Slot } from "./layout";
import { Legend } from "./Legend";
import { LOD, decideMode, halfFootprint, rampNext, rampTake, trackFresh, visibleIndices, type Mode } from "./lod";
import { Minimap, type MinimapHandle } from "./Minimap";
import type { GraphModel, GraphView, NodeKind, WorkView } from "./model";
import { ViewSwitch } from "./ViewSwitch";
import { neighbor, pathHighlight, relatedSet, type Dir } from "./paths";
import { headerForm } from "./header";
import { activeLabel, MIN_RELATIONSHIP_SCALE, relationshipAnchor, relationshipLabels, relationshipText, shapeEdgeAt, shapeEnds } from "./relationshipLayout";
import { RelationshipToggle, type RelationshipControls } from "./RelationshipTools";
import { compactLevel } from "./route";
import { createShapeProgram, RING_STYLE, SHAPE, type ShapeData } from "./shapes";
import { shapeScale } from "./shapeSize";
import { readTheme, type GraphTheme } from "./theme";

export interface GraphViewProps extends RelationshipControls {
  model: GraphModel;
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
  endpoint: "square",
  collection: "diamond",
  evidence: "circle",
  group: "circle",
  finding: "triangle",
  host: "wide",
  account: "pentagon",
  process: "cross",
  file: "tall",
  address: "slant",
};
const CERTAINTY_STYLE: Record<string, number> = {
  observed: RING_STYLE.solid,
  inferred: RING_STYLE.dashed,
  possible: RING_STYLE.dotted,
};
/** A new marker goes after the node has been in view this long. */
const FRESH_HOLD_MS = 6000;
/** Cards are drawn this far (in world units) outside the canvas, so that a pan does not show a gap. */
const CARD_MARGIN = 120;
const MAX_EDGES = 800;
const MAX_CARDS = 400;
/** How far from a shape a click or a hover still counts, in pixels. */
const HIT_PX = 14;
const DRAG_PX = 4;
/** Below this width of the canvas the map is folded into a button. */
const NARROW_PX = 640;
/** The search box never gets narrower than this before the filters are folded into a button. */
const SEARCH_MIN_PX = 170;
/** A graph with more nodes than this draws its labels when the view comes to rest. */
const LABELS_AT_REST_ABOVE = 800;
const MAX_LABELS = 90;
/** A graph for cards opens at this scale at the least: a little above the one where compact cards begin. */
const OPEN_FLOOR = LOD.compactEnterScale * 1.01;
/**
 * A graph of this many nodes or fewer opens with full cards (two-line titles, the whole name), even if it must be panned to
 * see all of it. Compact cards cut a title to what fits in a slot of the grid, and a case this small has no need for them.
 */
export const OPEN_FULL_MAX = 40;
const OPEN_FULL = LOD.cardsEnterScale * 1.02;

interface ViewState {
  model: GraphModel;
  theme: GraphTheme;
  selectedId: string | null;
  hovered: string | null;
  related: Set<string> | null;
  matches: Set<string> | null;
  /** The Activity view: the lines on the path of the selection, and the nodes and lines that the time range does not meet. */
  relatedEdges: ReadonlySet<string> | null;
  timeDim: ReadonlySet<string> | null;
  timeDimEdges: ReadonlySet<string> | null;
  /** Lines at rest are faint (the Activity view). */
  faint: boolean;
  filters: Filters;
  fresh: ReadonlySet<string>;
  mode: Mode;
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

function reduceNode(id: string, s: ViewState): Partial<NodeDisplayData> & ShapeData {
  const n = s.model.byId.get(id);
  const th = s.theme;
  if (!n || s.mode !== "shapes") return { hidden: true };
  const hidden = !isVisible(n, s.filters);
  const selected = id === s.selectedId;
  const hovered = id === s.hovered;
  const dim = (s.related !== null && !s.related.has(id)) || (s.matches !== null && !s.matches.has(id)) || s.timeDim?.has(id) === true;
  const tone: Tone = n.kind === "finding" ? severityTone(n.severity).tone : "neutral";
  let fill = n.kind === "finding" ? th.tones[tone] : th.kinds[n.kind];
  let ring: string | undefined;
  let style: number = RING_STYLE.solid;
  if (selected) {
    ring = th.accent;
  } else if (s.fresh.has(id)) {
    ring = th.accent;
    style = RING_STYLE.dotted;
  } else if (n.ring) {
    ring = th.tones[n.ring];
    if (n.pulse) style = RING_STYLE.pulse;
  } else if (n.kind === "finding" && n.certainty && n.certainty in CERTAINTY_STYLE) {
    ring = th.text;
    style = CERTAINTY_STYLE[n.certainty];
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
    zIndex: selected || hovered ? 3 : s.related?.has(id) ? 2 : n.attention ? 1 : 0,
    type: TYPE[n.kind],
  };
}

function reduceEdge(a: Record<string, unknown>, s: ViewState): Partial<EdgeDisplayData> {
  const th = s.theme;
  if (s.mode !== "shapes") return { hidden: true };
  if (a.label === UNKNOWN_RELATION) return { color: th.tones.wait, size: 1.5, zIndex: 1 };
  const src = a.src as string;
  const dst = a.dst as string;
  const id = a.eid as string;
  const base = s.faint ? dimmed(th.edge, th.canvas, 0.55) : th.edge;
  if (s.timeDimEdges?.has(id)) return { color: dimmed(th.edge, th.canvas, 0.8), size: 1 };
  if (s.related === null) return { color: base, size: 1 };
  if (s.relatedEdges) return s.relatedEdges.has(id) ? { color: th.accent, size: 1.8, zIndex: 2 } : { color: dimmed(th.edge, th.canvas, 0.75), size: 1 };
  if (src === s.selectedId || dst === s.selectedId) return { color: th.accent, size: 1.8, zIndex: 2 };
  if (s.related.has(src) && s.related.has(dst)) return { color: dimmed(th.accent, th.canvas, 0.35), size: 1.4, zIndex: 1 };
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
  /** More nodes than this page can label while the view moves. */
  big: boolean;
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
  const { model, slots, selectedId, fresh } = p;
  const stage = useRef<HTMLDivElement>(null);
  const host = useRef<HTMLDivElement>(null);
  const layer = useRef<HTMLDivElement>(null);
  const headsEl = useRef<HTMLDivElement>(null);
  const gridEl = useRef<HTMLDivElement>(null);
  const labelsEl = useRef<HTMLCanvasElement>(null);
  const relationshipHint = useRef<HTMLSpanElement>(null);
  const search = useRef<HTMLInputElement>(null);
  const tools = useRef<HTMLDivElement>(null);
  const chipsWrap = useRef<HTMLDivElement>(null);
  const toolsEnd = useRef<HTMLDivElement>(null);
  const popEl = useRef<HTMLDivElement>(null);
  const minimap = useRef<MinimapHandle | null>(null);
  const sigma = useRef<Sigma | null>(null);
  /** The graph for the renderer, when it is not installed yet. */
  const pendingGraph = useRef<(() => void) | null>(null);
  const flushGraph = useCallback((): boolean => {
    const f = pendingGraph.current;
    pendingGraph.current = null;
    f?.();
    return !!f;
  }, []);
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
    labels: () => void;
  } | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const { filters, onFilters: setFilters } = p;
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
  const [cards, setCards] = useState<{ nodes: number[]; edges: number[] }>({ nodes: [], edges: [] });
  const [hovered, setHovered] = useState<string | null>(null);
  const [edgeFocus, setEdgeFocus] = useState<string | null>(null);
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
  const matches = useMemo(() => (find ? (query.trim() === "" ? [] : find(query)) : matchNodes(model, query)), [model, query, find]);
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
  const anyPulse = useMemo(() => model.nodes.some((n) => n.pulse), [model]);
  const matchSet = useMemo(() => (query.trim() === "" ? null : new Set(matches)), [matches, query]);
  /** Which nodes pass the kind and severity filters, by index. */
  const mask = useMemo(() => {
    const m = new Uint8Array(geo.ids.length);
    geo.ids.forEach((id, i) => {
      const n = model.byId.get(id);
      m[i] = n && isVisible(n, filters) ? 1 : 0;
    });
    return m;
  }, [geo, model, filters]);
  const shown = useCallback((i: number) => mask[i] === 1, [mask]);
  const edgeIndex = useMemo(() => new Map(geo.edges.map((e, i) => [e.id, i])), [geo]);
  const relationships = useRef({ edgeIndex, edgeFocus, cardEdges: cards.edges, props: p });
  relationships.current = { edgeIndex, edgeFocus, cardEdges: cards.edges, props: p };
  const describeEdge = (id: string) => {
    const g = live.current.geo;
    const index = relationships.current.edgeIndex.get(id);
    if (index === undefined) return;
    const e = g.edges[index];
    const a = live.current.model.byId.get(g.ids[e.reversed ? e.dst : e.src]);
    const b = live.current.model.byId.get(g.ids[e.reversed ? e.src : e.dst]);
    if (a && b) return { id, label: e.label, source: showText(a.raw), target: showText(b.raw) };
  };
  const inspectEdge = (id: string) => {
    const detail = describeEdge(id);
    if (detail) relationships.current.props.onInspectRelationship(detail);
  };

  const state = useRef<ViewState>(null as unknown as ViewState);
  state.current = {
    model,
    theme: state.current?.theme ?? ({} as GraphTheme),
    selectedId,
    hovered,
    related,
    matches: matchSet as Set<string> | null,
    relatedEdges,
    timeDim: timeDim && range ? timeDim.nodes : null,
    timeDimEdges: timeDim && range ? timeDim.edges : null,
    faint: !!activity,
    filters,
    fresh,
    mode: modeRef.current ?? "shapes",
  };
  const live = useRef<Live>(null as unknown as Live);
  live.current = { model, geo, shown, heads, fresh, degree, big: model.nodes.length > LABELS_AT_REST_ABOVE };

  // Create the renderer once. A browser without WebGL gets a plain message, and the tables still work.
  useEffect(() => {
    const el = host.current;
    const st = stage.current;
    if (!el || !st) return;
    const th = readTheme(el);
    state.current.theme = th;
    setTheme(th);
    let r: Sigma;
    try {
      r = new Sigma(new Graph({ type: "directed", multi: false }), el, {
        allowInvalidContainer: true,
        defaultEdgeType: "arrow",
        edgeProgramClasses: { arrow: EdgeArrowProgram },
        nodeProgramClasses: {
          circle: createShapeProgram(SHAPE.circle),
          square: createShapeProgram(SHAPE.square),
          diamond: createShapeProgram(SHAPE.diamond),
          hexagon: createShapeProgram(SHAPE.hexagon),
          triangle: createShapeProgram(SHAPE.triangle),
          wide: createShapeProgram(SHAPE.wide),
          pentagon: createShapeProgram(SHAPE.pentagon),
          cross: createShapeProgram(SHAPE.cross),
          tall: createShapeProgram(SHAPE.tall),
          slant: createShapeProgram(SHAPE.slant),
        },
        defaultNodeType: "circle",
        // The graph places node and relationship labels together in its overlay.
        renderLabels: false,
        renderEdgeLabels: false,
        zIndex: true,
        // The camera is ours: every move goes through a view, and the renderer follows it.
        // No padding, no bounds on the ratio, and a fixed square frame (see camera.ts).
        stagePadding: 0,
        minCameraRatio: null,
        maxCameraRatio: null,
        minEdgeThickness: 1,
        zoomToSizeRatioFunction: (ratio: number) => {
          const size = sizeRef.current;
          const s = Math.min(size.w, size.h) / (ratio * 2 * BBOX_HALF);
          return 1 / shapeScale(s);
        },
        nodeReducer: (id, attrs) => ({ ...attrs, ...reduceNode(id, state.current) }) as NodeDisplayData,
        edgeReducer: (_id, a) => ({ ...a, ...reduceEdge(a, state.current) }) as EdgeDisplayData,
      });
    } catch (e) {
      setFailed(e instanceof Error ? e.message : "The graph could not start.");
      return;
    }
    sigma.current = r;
    r.setCustomBBox({ x: [-BBOX_HALF, BBOX_HALF], y: [-BBOX_HALF, BBOX_HALF] });

    let rest: ReturnType<typeof setTimeout> | undefined;
    let labelTimer: ReturnType<typeof setTimeout> | undefined;
    let labelRaf = 0;
    let anim = 0;
    let inView: Set<string> = new Set();
    const since = new Map<string, number>();
    let fitted = false;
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
      labelRaf = 0;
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
      for (const c of top) {
        const n = s.model.byId.get(c.id);
        if (!n) continue;
        c.w = measureText(n.label);
      }
      const placed = placeLabelsAt(top, size, { max: MAX_LABELS });
      const th = s.theme;
      ctx.textBaseline = "middle";
      for (const pl of placed) {
        const n = s.model.byId.get(pl.id);
        if (!n) continue;
        const t = textCache.get(n.label);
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
      const { edgeIndex, edgeFocus, cardEdges, props } = relationships.current;
      const pointerEdge = hoverEdge.current;
      const id = pointerEdge?.id ?? edgeFocus ?? props.selectedRelationshipId;
      const idx = id === undefined ? undefined : edgeIndex.get(id);
      const edge = idx === undefined ? undefined : g.edges[idx];
      const active = idx !== undefined && edge && show(edge.src) && show(edge.dst) && (m === "shapes" || cardEdges.includes(idx)) ? idx : undefined;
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
      const focusPoint = active === undefined ? null :
        (pointerEdge ? pointerEdge.point : relationshipAnchor(g, active, v, size, m));
      const focusWord = active === undefined ? "" : relationshipText(g, active, m);
      const focusBox = focusPoint && focusWord && (pointerEdge || edgeFocus !== null || props.labelsOn) ? activeLabel(focusWord, focusPoint, size, measureText) : null;
      if (props.labelsOn) {
        const occupied = placed.map((label) => label.box);
        if (focusBox) occupied.push(focusBox);
        for (const label of relationshipLabels({
          geo: g, shown: show, view: v, size, mode: m, measure: measureText, occupied, cardEdges, active,
          priority: (i) => s.relatedEdges?.has(g.edges[i].id) || (s.selectedId !== null && (g.ids[g.edges[i].src] === s.selectedId || g.ids[g.edges[i].dst] === s.selectedId)) ? 1 : 0,
        })) drawEdgeLabel(label.box, label.lines, false, g.edges[label.index].label === UNKNOWN_RELATION);
      }
      if (edge && active !== undefined) {
        ctx.strokeStyle = th.accent;
        if (m === "shapes") {
          const [a, b] = shapeEnds(g, active).map((pt) => worldToScreen(v, size, pt));
          ctx.lineWidth = 1.5;
          ctx.beginPath();
          ctx.moveTo(a.x, a.y);
          ctx.lineTo(b.x, b.y);
          ctx.stroke();
        } else {
          ctx.save();
          ctx.translate(size.w / 2 - v.s * v.cx, size.h / 2 - v.s * v.cy);
          ctx.scale(v.s, v.s);
          ctx.lineWidth = 2 / v.s;
          ctx.stroke(new Path2D(g.pathD(active, m === "cards" ? "edge" : "centre", compactLevel(v.s).bend)));
          ctx.restore();
        }
        if (focusBox) drawEdgeLabel(focusBox, [focusWord], true, edge.label === UNKNOWN_RELATION);
      }
    };
    const scheduleLabels = (moving: boolean) => {
      if (moving && live.current.big) {
        // A very large graph: no labels while the view moves, all of them when it comes to rest.
        clearLabels();
        clearTimeout(labelTimer);
        labelTimer = setTimeout(drawLabels, 90);
        return;
      }
      clearTimeout(labelTimer);
      if (!labelRaf) labelRaf = requestAnimationFrame(drawLabels);
    };

    // --- the one place where a view is written -------------------------------------
    // Reads nothing from the page: the size is the one that measure() took.
    const place = (v: View) => {
      const size = sizeRef.current;
      const lay = layer.current;
      const m = modeRef.current;
      if (lay) {
        lay.style.transform = `translate(${size.w / 2 - v.s * v.cx}px, ${size.h / 2 - v.s * v.cy}px) scale(${v.s})`;
        // A compact card divides by the scale to keep its size: only the compact cards read it.
        if (m === "compact" && v.s !== lastS) {
          lay.style.setProperty("--s", String(v.s));
          lastS = v.s;
        }
        if (m === "compact") {
          const lv = compactLevel(v.s);
          if (lv.level !== levelRef.current) {
            levelRef.current = lv.level;
            lay.style.setProperty("--cw", `${lv.width}px`);
            setLevel(lv.level);
          }
        }
        // While the view moves the layer is one texture that the compositor moves; it is drawn sharp again at rest.
        lay.style.willChange = "transform";
        clearTimeout(rest);
        rest = setTimeout(() => {
          lay.style.willChange = "";
        }, 200);
      }
      if (m === "shapes") r.getCamera().setState(viewToCamera(v, size));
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
          // A compact card is centred on the middle of its slot and is 132 px wide: the header starts at its left edge.
          const cw = compactLevel(v.s).width;
          const x = compact ? worldToScreen(v, size, { x: h.x + CARD_W / 2, y: 0 }).x - cw / 2 : worldToScreen(v, size, { x: h.x, y: 0 }).x;
          // A header is as wide as its column, so that two never overlap.
          // A column of several lanes has a header over all of them.
          const more = (h.lanes - 1) * COL_W * v.s;
          const w = compact ? Math.max(cw, COL_W * v.s - 4) + more : Math.min(CARD_W * v.s, COL_W * v.s - 10) + more;
          const form = headerForm(h.title, h.count, w, h.total);
          if (c.dataset.form !== form) c.dataset.form = form;
          c.hidden = form === "none" || x + w < 0 || x > size.w;
          c.style.transform = `translateX(${x}px)`;
          c.style.width = `${w}px`;
        }
      }
      minimap.current?.draw(v, size);
      if (relationshipHint.current) relationshipHint.current.dataset.zoomedOut = String(v.s < MIN_RELATIONSHIP_SCALE);
      scheduleLabels(true);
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
      if (next !== modeRef.current) {
        modeRef.current = next;
        state.current.mode = next;
        setMode(next);
        lastS = Number.NaN;
        if (next === "compact") {
          layer.current?.style.setProperty("--s", String(v.s));
          lastS = v.s;
        }
        if (next === "shapes") {
          flushGraph();
          r.getCamera().setState(viewToCamera(v, size));
        }
        have = 0;
        r.refresh({ skipIndexation: true });
        clearLabels();
        scheduleLabels(false);
        place(v);
      }
      if (live.current.fresh.size > 0) inView = new Set(inStrict.map((i) => g.ids[i]));
      if (next !== "shapes") {
        const wide = visibleRect(v, size, CARD_MARGIN);
        const all = visibleIndices(g.pts, wide, CARD_W, CARD_H).filter(show).slice(0, MAX_CARDS);
        const allEdges = visibleEdges(g, wide, show, MAX_EDGES);
        // How many cards this frame mounts: those that are there already, and a step more.
        const want = Math.max(have, rampNext(have, all.length));
        have = Math.min(want, all.length);
        const nodes = have >= all.length ? all : rampTake(all, g.pts, { x: v.cx, y: v.cy }, have);
        const edges = have >= all.length ? allEdges : allEdges.slice(0, Math.round((allEdges.length * have) / Math.max(1, all.length)));
        if (have < all.length) frame.push(viewRef.current);
        setCards((prev) => (same(prev.nodes, nodes) && same(prev.edges, edges) ? prev : { nodes, edges }));
      } else {
        setCards((prev) => (prev.nodes.length === 0 && prev.edges.length === 0 ? prev : { nodes: [], edges: [] }));
      }
    };
    // One write for each frame, however many moves came before it.
    const frame = createCoalescer<View>(
      (cb) => requestAnimationFrame(cb),
      (id) => cancelAnimationFrame(id),
      (v) => {
        place(v);
        compute();
      },
    );
    const wake = () => frame.push(viewRef.current);
    const apply = (want: View, now = false) => {
      const size = sizeRef.current;
      if (size.w === 0 || size.h === 0) {
        viewRef.current = want;
        return;
      }
      const lo = minScaleFor(live.current.geo.bounds, size, PAD);
      const v = want.s < lo ? { ...want, s: lo } : want;
      viewRef.current = v;
      frame.push(v);
      if (now) frame.flushNow();
    };
    const stopAnim = () => {
      if (anim) cancelAnimationFrame(anim);
      anim = 0;
    };
    const animateTo = (to: View, ms = 240) => {
      stopAnim();
      const from = viewRef.current;
      if (ms <= 0 || reducedMotion()) {
        apply(to, true);
        return;
      }
      const t0 = performance.now();
      const tick = (now: number) => {
        const t = Math.min(1, (now - t0) / ms);
        const e = easeOut(t);
        apply({ cx: from.cx + (to.cx - from.cx) * e, cy: from.cy + (to.cy - from.cy) * e, s: from.s * (to.s / from.s) ** e }, true);
        anim = t < 1 ? requestAnimationFrame(tick) : 0;
      };
      anim = requestAnimationFrame(tick);
    };
    const refit = (animate: boolean) => {
      const b = live.current.geo.bounds;
      const size = sizeRef.current;
      if (!b || size.w === 0) return;
      const v = opening(b, size);
      if (animate && fitted) animateTo(v, 220);
      else apply(v, true);
      fitted = true;
    };
    // A graph that is for cards must not open as shapes only because it is wide (six columns do not fit in 800 px at the scale of
    // compact cards): it opens at that scale, from the first column, or on the selected card. See openingView.
    const opening = (b: ReturnType<typeof buildGeometry>["bounds"] & object, size: Size): View => {
      const g = live.current.geo;
      const sel = state.current.selectedId;
      const i = sel === null ? undefined : g.index.get(sel);
      return openingView({
        bounds: b,
        size,
        pad: PAD,
        floor: g.ids.length <= OPEN_FULL_MAX ? OPEN_FULL : OPEN_FLOOR,
        // The findings are the last column, and what is read first: a small graph that has to be panned starts at them.
        anchor: live.current.model.activity || g.ids.length <= OPEN_FULL_MAX ? "right" : "left",
        cardable: g.ids.length <= LOD.compactEnterCount,
        selected: i === undefined ? null : { x: g.pts[i].x + CARD_W / 2, y: g.pts[i].y },
      });
    };
    const contentChanged = () => {
      if (userMoved.current) apply(viewRef.current, true);
      // A click on a card that brings in its neighbours changes the content: the view stays where it is.
      else if (fitted && fromGraph.current !== null) apply(viewRef.current, true);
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
    ctl.current = { apply, animateTo, refit, contentChanged, ensureVisible, wake, labels: () => scheduleLabels(false) };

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
    const edgeUnder = (target: EventTarget | null, pt: P) => {
      if (onFurniture(target)) return null;
      if (modeRef.current !== "shapes") return (target as Element | null)?.getAttribute?.("data-relationship-id") ?? null;
      const v = viewRef.current;
      const { geo, shown } = live.current;
      const i = shapeEdgeAt(geo, shown, screenToWorld(v, sizeRef.current, pt), v.s);
      return i < 0 ? null : geo.edges[i].id;
    };
    const setLineHover = (id: string | null, point?: P) => {
      if (id === (hoverEdge.current?.id ?? null)) return;
      hoverEdge.current = id && point ? { id, point } : null;
      scheduleLabels(false);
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
            const id = modeRef.current === "shapes" && !onFurniture(hoverTarget) ? shapeUnder(hoverAt) : null;
            const line = id === null ? edgeUnder(hoverTarget, hoverAt) : null;
            setLineHover(line, hoverAt);
            st.style.cursor = id || line ? "pointer" : "";
            if (id !== state.current.hovered) {
              state.current.hovered = id;
              setHovered(id);
              r.refresh({ skipIndexation: true });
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
      if ((e.target as HTMLElement).closest?.(".legend")) return;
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
      const node = modeRef.current === "shapes" ? shapeUnder(pt) : null;
      if (node !== null) {
        fromGraph.current = node;
        onSelect.current(node, { open: true });
        return;
      }
      const edge = edgeUnder(e.target, pt);
      if (edge !== null) { inspectEdge(edge); return; }
      fromGraph.current = null;
      onSelect.current(null, { open: false });
    };
    const onLeave = () => {
      hoverAt = null;
      setLineHover(null);
      if (state.current.hovered !== null) {
        state.current.hovered = null;
        setHovered(null);
        r.refresh({ skipIndexation: true });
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
      r.resize();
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
            true,
          );
        }
      } else if (before.w > 0) {
        // The person has taken the view: nothing jumps. The canvas grows or shrinks at the right and the bottom,
        // and what was at the top left stays there. A node that is open is kept in view.
        const v = viewRef.current;
        apply({ cx: v.cx + (now.w - before.w) / (2 * v.s), cy: v.cy + (now.h - before.h) / (2 * v.s), s: v.s }, true);
        const sel = state.current.selectedId;
        if (sel !== null) ensureVisible(sel);
      } else apply(viewRef.current, true);
      scheduleLabels(false);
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
      r.refresh({ skipIndexation: true });
      scheduleLabels(false);
    };
    mq?.addEventListener?.("change", onScheme);
    return () => {
      mq?.removeEventListener?.("change", onScheme);
      ro?.disconnect();
      clearInterval(freshTimer);
      clearTimeout(rest);
      clearTimeout(labelTimer);
      stopAnim();
      frame.cancel();
      if (labelRaf) cancelAnimationFrame(labelRaf);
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
      r.kill();
      sigma.current = null;
    };
  }, []);

  // Put the model into the renderer. The frame is fixed, so only the camera moves.
  useEffect(() => {
    const r = sigma.current;
    if (!r) return;
    const g = new Graph({ type: "directed", multi: true });
    for (const n of model.nodes) {
      const i = geo.index.get(n.id);
      if (i === undefined) continue;
      g.addNode(n.id, { x: geo.pts[i].x + CARD_W / 2, y: -geo.pts[i].y, label: n.label, type: TYPE[n.kind], size: SIZE[n.kind] });
    }
    for (const e of model.edges) {
      if (g.hasNode(e.source) && g.hasNode(e.target)) {
        g.addEdgeWithKey(e.id, e.source, e.target, { src: e.source, dst: e.target, eid: e.id, label: e.label, type: "arrow", size: 1 });
      }
    }
    // Each view opens fitted: a person who moved the other view has not moved this one.
    if (lastView.current !== p.view) {
      lastView.current = p.view;
      userMoved.current = false;
    }
    // A new focus is a new picture: it opens fitted too, wherever the person had moved the last one.
    const focusKey = activity ? (activity.focus.mode === "host" ? `host:${activity.focus.hostId}` : activity.focus.mode) : "";
    if (lastFocus.current !== focusKey) {
      lastFocus.current = focusKey;
      userMoved.current = false;
    }
    // The renderer draws nothing in the cards: it gets the graph after the first frame, unless the shapes need it now (see compute).
    const install = () => {
      r.setGraph(g);
      r.setCustomBBox({ x: [-BBOX_HALF, BBOX_HALF], y: [-BBOX_HALF, BBOX_HALF] });
      // A very large graph draws only its nodes while the view moves.
      r.setSetting("hideEdgesOnMove", model.nodes.length > 800);
    };
    pendingGraph.current = install;
    let later: ReturnType<typeof setTimeout> | undefined;
    if (modeRef.current === "shapes" || modeRef.current === null) flushGraph();
    ctl.current?.contentChanged();
    if ((pendingGraph as { current: (() => void) | null }).current !== null) {
      later = setTimeout(() => {
        if (flushGraph()) r.refresh();
      }, 120);
    } else r.refresh();
    return () => clearTimeout(later);
  }, [model, geo, p.view]);

  // Selection, filters, search and fresh markers change what is drawn, not where.
  useEffect(() => {
    sigma.current?.refresh({ skipIndexation: true });
    ctl.current?.wake();
    ctl.current?.labels();
  }, [selectedId, related, relatedEdges, timeDim, matches, query, filters, fresh, mask, hovered, theme]);
  useEffect(() => {
    ctl.current?.labels();
  }, [p.labelsOn, p.selectedRelationshipId, edgeFocus, cards.edges, geo]);
  useEffect(() => {
    setEdgeFocus(null);
  }, [filters, mode, p.view]);
  useEffect(() => {
    // A list refresh can rebuild the geometry between a bracket and Enter.
    // Keep the relationship by stable ID only while both ends remain shown.
    setEdgeFocus((id) => {
      if (id === null) return null;
      const edge = geo.edges[edgeIndex.get(id) ?? -1];
      return edge && shown(edge.src) && shown(edge.dst) ? id : null;
    });
    hoverEdge.current = null;
  }, [geo, edgeIndex, shown, mode]);

  // A selection made outside the graph moves the view to the node.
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

  // A ring pulses only while a collection really runs, and not for people who ask for less motion.
  useEffect(() => {
    if (!anyPulse || mode !== "shapes" || reducedMotion()) return;
    let raf = 0;
    let last = 0;
    const tick = (t: number) => {
      if (t - last > 66) {
        last = t;
        sigma.current?.scheduleRender();
      }
      raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [anyPulse, mode]);

  const fit = useCallback(() => {
    userMoved.current = false;
    ctl.current?.refit(true);
  }, []);
  const zoomBy = useCallback((factor: number) => {
    userMoved.current = true;
    const size = sizeRef.current;
    ctl.current?.animateTo(zoomAt(viewRef.current, size, factor, { x: size.w / 2, y: size.h / 2 }), 160);
  }, []);
  const zoomIn = useCallback(() => zoomBy(1.4), [zoomBy]);
  const zoomOut = useCallback(() => zoomBy(1 / 1.4), [zoomBy]);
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
      choose(id, true);
    },
    [choose],
  );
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
      const first = model.nodes.find((n) => isVisible(n, filters));
      if (first) target(first.id);
      return;
    }
    const next = neighbor(model, slots, selectedId, dir, (id) => {
      const n = model.byId.get(id);
      return !!n && isVisible(n, filters);
    });
    if (next) target(next);
  };
  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const t = e.target as HTMLElement;
    if (t.closest(".graph-ui, .legend")) return;
    const keys: Record<string, Dir> = { ArrowLeft: "left", ArrowRight: "right", ArrowUp: "up", ArrowDown: "down" };
    if (e.key === "[" || e.key === "]" || (e.key === "Enter" && edgeFocus !== null)) {
      e.preventDefault();
      const edges = mode === "shapes" ? visibleEdges(geo, visibleRect(viewRef.current, sizeRef.current), shown, Infinity) : cards.edges;
      const at = edgeFocus === null ? -1 : edges.indexOf(edgeIndex.get(edgeFocus) ?? -1);
      if (e.key === "Enter" && edgeFocus !== null) {
        if (at >= 0) inspectEdge(edgeFocus);
        else setEdgeFocus(null);
        return;
      }
      if (edges.length === 0) return;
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
  }, [model]);
  const selected = selectedId ? model.byId.get(selectedId) : undefined;
  const focusedRelationship = edgeFocus === null ? undefined : describeEdge(edgeFocus);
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
        <CardLayer
          ref={layer}
          model={model}
          geo={geo}
          mode={mode === "compact" ? "compact" : "cards"}
          bend={compactLevel(viewRef.current.s).bend}
          level={level}
          nodes={cards.nodes}
          edges={cards.edges}
          selectedId={selectedId}
          related={related}
          matches={matchSet}
          fresh={fresh}
          focusReq={focusReq}
          onPick={pick}
          onCollapse={activity?.onCollapse}
          relatedEdges={relatedEdges}
          dimNodes={range && timeDim ? timeDim.nodes : null}
          dimEdges={range && timeDim ? timeDim.edges : null}
          view={activity ? "activity" : "trail"}
        />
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
            The graph needs WebGL, and this browser did not start it. The tables show the same items, and every action still works.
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
        <div className="sr" aria-live="polite">
          {focusedRelationship
            ? `${focusedRelationship.source} — ${focusedRelationship.label} — ${focusedRelationship.target}.`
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
        </div>
        {model.edges.length > 0 && <span ref={relationshipHint} className="relationship-hint muted small" data-labels-on={p.labelsOn}>
          <span className="relationship-zoom">Zoom in to see relationship labels. </span>Hover a line or use [ and ] in the graph.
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
