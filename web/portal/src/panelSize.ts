/**
 * The height of the lower panel before the person chose one. It is in its own module (not in `layoutPrefs.ts`) because only
 * the case workspace needs it, and `layoutPrefs.ts` is in the first chunk of the portal.
 */
import { clampPanel, defaultPanelHeight, PANEL_MIN, type PanelTab } from "./layoutPrefs";

/**
 * The Investigator tab shows a run card (state, message, model, latest step, turns, tokens and time against the limits, Cancel
 * and its confirm) beside the notes. With the usual third of the column (282 px at 1440x900) the card did not fit and the notes
 * had room for one line. 400 px shows the card whole with the confirm (about 33 + 45 + 221 + 85 = 384 px) at any common size.
 */
export const INVESTIGATOR_PANEL_MIN = 400;

/** The panel height to draw: the chosen one, or a default for the tab. Never more than the column allows. */
export function panelHeightForTab(chosen: number | null, available: number, tab: PanelTab): number {
  if (chosen !== null) return clampPanel(chosen, available);
  const base = defaultPanelHeight(available);
  if (tab !== "investigator") return base;
  return Math.max(PANEL_MIN, Math.min(Math.max(base, INVESTIGATOR_PANEL_MIN), available - 160));
}
