/**
 * The graph draws on a canvas, which cannot read CSS variables. This reads the
 * tokens from the page, and the graph reads them again when the colour scheme changes.
 */
import type { Tone } from "../tone";

export interface GraphTheme {
  canvas: string;
  surface: string;
  border: string;
  text: string;
  text2: string;
  accent: string;
  node: string;
  /** Edges at rest. */
  edge: string;
  gridDot: string;
  /** The colour of each kind of node, for the tile of a card and the marks of the minimap. */
  kinds: Record<"case" | "endpoint" | "collection" | "evidence" | "group" | "finding" | "host" | "account" | "process" | "file" | "address", string>;
  tones: Record<Tone, string>;
  font: string;
}

const FALLBACK: GraphTheme = {
  canvas: "#0d1118",
  surface: "#11151d",
  border: "#232a37",
  text: "#e6e9ef",
  text2: "#9aa4b5",
  accent: "#5b9dff",
  node: "#8a94a6",
  edge: "#55627a",
  gridDot: "#1d2531",
  kinds: {
    case: "#b49cff",
    endpoint: "#4cc3d9",
    collection: "#7d8cff",
    evidence: "#8a94a6",
    group: "#8a94a6",
    finding: "#8a94a6",
    host: "#d98ad6",
    account: "#d9a066",
    process: "#8cc8f0",
    file: "#b7c0d0",
    address: "#6fd6b8",
  },
  tones: { neutral: "#8a94a6", active: "#5b9dff", ok: "#3ecf8e", wait: "#e5a93d", bad: "#f0616d", critical: "#d63a40" },
  font: "system-ui, sans-serif",
};

export function readTheme(el: Element): GraphTheme {
  const cs = getComputedStyle(el);
  const v = (name: string, fallback: string) => cs.getPropertyValue(name).trim() || fallback;
  return {
    canvas: v("--canvas", FALLBACK.canvas),
    surface: v("--surface", FALLBACK.surface),
    border: v("--border", FALLBACK.border),
    text: v("--text", FALLBACK.text),
    text2: v("--text-2", FALLBACK.text2),
    accent: v("--accent", FALLBACK.accent),
    node: v("--node", FALLBACK.node),
    edge: v("--edge", FALLBACK.edge),
    gridDot: v("--grid-dot", FALLBACK.gridDot),
    kinds: {
      case: v("--kind-case", FALLBACK.kinds.case),
      endpoint: v("--kind-endpoint", FALLBACK.kinds.endpoint),
      collection: v("--kind-collection", FALLBACK.kinds.collection),
      evidence: v("--node", FALLBACK.kinds.evidence),
      group: v("--node", FALLBACK.kinds.group),
      finding: v("--node", FALLBACK.kinds.finding),
      host: v("--kind-host", FALLBACK.kinds.host),
      account: v("--kind-account", FALLBACK.kinds.account),
      process: v("--kind-process", FALLBACK.kinds.process),
      file: v("--kind-file", FALLBACK.kinds.file),
      address: v("--kind-address", FALLBACK.kinds.address),
    },
    tones: {
      neutral: v("--tone-neutral", FALLBACK.tones.neutral),
      active: v("--tone-active", FALLBACK.tones.active),
      ok: v("--tone-ok", FALLBACK.tones.ok),
      wait: v("--tone-wait", FALLBACK.tones.wait),
      bad: v("--tone-bad", FALLBACK.tones.bad),
      critical: v("--tone-critical", FALLBACK.tones.critical),
    },
    font: v("--font", FALLBACK.font),
  };
}
