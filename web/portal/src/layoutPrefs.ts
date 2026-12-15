/**
 * Layout preferences: rail, lower panel and inspector sizes. They are the only
 * thing the portal keeps in the browser. No token and no case data goes here.
 */

export const RAIL_WIDE = 216;
export const RAIL_NARROW = 48;
export const INSPECTOR_MIN = 380;
export const INSPECTOR_MAX = 560;
export const PANEL_MIN = 120;
/** Two 40px toolbars, the splitter and room for lane headings and two full cards. */
export const CANVAS_MIN = 300;

export const PANEL_TABS = ["activity", "evidence", "findings", "timeline", "investigator", "collections", "endpoints"] as const;
export type PanelTab = (typeof PANEL_TABS)[number];

export interface LayoutPrefs {
  railCollapsed: boolean;
  /** The height the person chose, or null: then the default for the window applies (see `panelHeightFor`). */
  panelHeight: number | null;
  panelCollapsed: boolean;
  inspectorWidth: number;
  panelTab: PanelTab;
}

export const DEFAULT_PREFS: LayoutPrefs = {
  railCollapsed: false,
  panelHeight: null,
  panelCollapsed: false,
  inspectorWidth: 420,
  panelTab: "activity",
};

export const STORAGE_KEY = "fartex.layout.v1";

export interface PrefsStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

const num = (v: unknown) => (typeof v === "number" && Number.isFinite(v) ? v : null);

export function clampInspector(w: number): number {
  if (!Number.isFinite(w)) return DEFAULT_PREFS.inspectorWidth;
  return Math.min(INSPECTOR_MAX, Math.max(INSPECTOR_MIN, Math.round(w)));
}

/** The tallest default panel, so that a very tall screen still gives the graph most of the room. */
const PANEL_DEFAULT_MAX = 440;
/** The share of the column that the lower panel takes until the person resizes it. */
const PANEL_DEFAULT_SHARE = 0.34;

/**
 * The height of the lower panel before the person chose one: about a third of the column that holds the canvas and the panel
 * (343 px at 1080p, 282 px at 900p), never below the minimum and never above 440 px.
 */
export function defaultPanelHeight(available: number): number {
  if (!Number.isFinite(available) || available <= 0) return PANEL_MIN;
  return Math.min(PANEL_DEFAULT_MAX, Math.max(PANEL_MIN, Math.round(available * PANEL_DEFAULT_SHARE)));
}

/** The height to draw: the chosen one, kept inside the column, or else the default for the column. */
export function panelHeightFor(chosen: number | null, available: number): number {
  return chosen === null ? defaultPanelHeight(available) : clampPanel(chosen, available);
}

/** `available` is the height of the column that holds the canvas and the panel. */
export function clampPanel(h: number, available: number): number {
  if (!Number.isFinite(h)) return defaultPanelHeight(available);
  const max = Math.max(PANEL_MIN, available - CANVAS_MIN);
  return Math.min(max, Math.max(PANEL_MIN, Math.round(h)));
}

export function parsePrefs(raw: string | null): LayoutPrefs {
  if (!raw) return { ...DEFAULT_PREFS };
  let v: unknown;
  try {
    v = JSON.parse(raw);
  } catch {
    return { ...DEFAULT_PREFS };
  }
  if (!v || typeof v !== "object" || Array.isArray(v)) return { ...DEFAULT_PREFS };
  const o = v as Record<string, unknown>;
  const height = num(o.panelHeight);
  const width = num(o.inspectorWidth);
  return {
    railCollapsed: o.railCollapsed === true,
    // Earlier versions saved their fixed 200 px with every other choice: that is no choice of the person.
    panelHeight: height === null || height === 200 ? null : Math.max(PANEL_MIN, Math.round(height)),
    panelCollapsed: o.panelCollapsed === true,
    inspectorWidth: width === null ? DEFAULT_PREFS.inspectorWidth : clampInspector(width),
    panelTab: (PANEL_TABS as readonly unknown[]).includes(o.panelTab)
      ? (o.panelTab as PanelTab)
      : DEFAULT_PREFS.panelTab,
  };
}

function browserStorage(): PrefsStorage | undefined {
  try {
    return typeof window !== "undefined" ? window.localStorage : undefined;
  } catch {
    return undefined;
  }
}

export function loadPrefs(storage: PrefsStorage | undefined = browserStorage()): LayoutPrefs {
  if (!storage) return { ...DEFAULT_PREFS };
  try {
    return parsePrefs(storage.getItem(STORAGE_KEY));
  } catch {
    return { ...DEFAULT_PREFS };
  }
}

export function savePrefs(prefs: LayoutPrefs, storage: PrefsStorage | undefined = browserStorage()): void {
  if (!storage) return;
  try {
    storage.setItem(
      STORAGE_KEY,
      JSON.stringify({
        railCollapsed: prefs.railCollapsed,
        panelHeight: prefs.panelHeight,
        panelCollapsed: prefs.panelCollapsed,
        inspectorWidth: prefs.inspectorWidth,
        panelTab: prefs.panelTab,
      }),
    );
  } catch {
    /* storage is full or blocked: the layout is simply not remembered */
  }
}
