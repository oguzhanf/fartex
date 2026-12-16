/**
 * The height of the lower panel before the person chose one. It is in its own module (not in `layoutPrefs.ts`) because only
 * the case workspace needs it, and `layoutPrefs.ts` is in the first chunk of the portal.
 */
import { clampPanel, defaultPanelHeight, type PanelTab } from "./layoutPrefs";

/**
 * The Investigator tab shows a run card (state, message, model, latest step, turns, tokens and time against the limits, Cancel
 * and its confirm) beside the notes. With the usual third of the column (282 px at 1440x900) the card did not fit and the notes
 * had room for one line. 400 px shows the card whole with the confirm (about 33 + 45 + 221 + 85 = 384 px) at any common size.
 */
export const INVESTIGATOR_PANEL_MIN = 400;

/** The panel height to draw: the chosen one, or a default for the tab. Never more than the column allows. */
export function panelHeightForTab(chosen: number | null, available: number, tab: PanelTab, denseActivity = false): number {
  if (chosen !== null) return clampPanel(chosen, available);
  const base = defaultPanelHeight(available);
  // Reserve up to 700px for the graph and controls, keeping the lower
  // Activity table scrollable and the normal splitter limits intact.
  if (denseActivity && tab === "activity") return clampPanel(Math.min(base, available - 700), available);
  return clampPanel(tab === "investigator" ? Math.max(base, INVESTIGATOR_PANEL_MIN) : base, available);
}
