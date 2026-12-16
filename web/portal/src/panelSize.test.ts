import { describe, expect, it } from "vitest";
import { clampPanel, defaultPanelHeight, PANEL_MIN } from "./layoutPrefs";
import { INVESTIGATOR_PANEL_MIN, panelHeightForTab } from "./panelSize";

// The column that holds the canvas and the lower panel: about 830 px at a 1440x900 window, 1010 px at 1920x1080.
const COLUMN_900 = 830;
const COLUMN_1080 = 1010;
// What the Investigator tab needs below its own tab row: the bar with the Investigate button (45 px), the run card
// (221 px as measured: state, message, model, latest step, four meters, link) and the Cancel confirm (about 85 px).
const BAR = 45;
const TAB_ROW = 33;
const RUN_CARD = 221;
const CONFIRM = 85;

describe("panelHeightForTab: the height of the lower panel until the person sets one", () => {
  it("gives dense Activity room without replacing a manual height or changing other tabs", () => {
    const lower = panelHeightForTab(null, COLUMN_900, "activity", true);
    expect(lower).toBeGreaterThanOrEqual(PANEL_MIN);
    expect(COLUMN_900 - lower).toBeGreaterThanOrEqual(700);
    expect(panelHeightForTab(310, COLUMN_900, "activity", true)).toBe(310);
    expect(panelHeightForTab(null, COLUMN_900, "evidence", true)).toBe(defaultPanelHeight(COLUMN_900));
  });

  it("is the usual default for every tab but the Investigator", () => {
    for (const tab of ["activity", "evidence", "findings", "timeline", "collections", "endpoints"] as const) {
      expect(panelHeightForTab(null, COLUMN_900, tab)).toBe(defaultPanelHeight(COLUMN_900));
      expect(panelHeightForTab(null, COLUMN_1080, tab)).toBe(defaultPanelHeight(COLUMN_1080));
    }
  });

  it("is tall enough on the Investigator tab to show the whole run card (1440x900 and 1920x1080)", () => {
    for (const column of [COLUMN_900, COLUMN_1080]) {
      const h = panelHeightForTab(null, column, "investigator");
      expect(h).toBeGreaterThanOrEqual(TAB_ROW + BAR + RUN_CARD + CONFIRM);
      expect(h).toBeGreaterThanOrEqual(INVESTIGATOR_PANEL_MIN);
    }
  });

  it("leaves the canvas at least as much room as the panel at 1440x900", () => {
    const h = panelHeightForTab(null, COLUMN_900, "investigator");
    expect(COLUMN_900 - h).toBeGreaterThan(h);
  });

  it("never takes more room than the column allows, whatever the tab", () => {
    for (const column of [200, 300, 400, 500, 830]) {
      const h = panelHeightForTab(null, column, "investigator");
      expect(h).toBe(Math.min(h, Math.max(PANEL_MIN, column - 300)));
    }
  });

  it("leaves room for graph controls and two cards above a maximised Timeline at 1280x800", () => {
    const column = 800 - 44 - 26;
    const h = panelHeightForTab(5000, column, "timeline");
    expect(column - h - 40 - 40 - 4).toBeGreaterThanOrEqual(200);
    expect(h).toBeGreaterThanOrEqual(400);
  });

  it("keeps the height the person chose, on every tab", () => {
    expect(panelHeightForTab(150, COLUMN_900, "investigator")).toBe(150);
    expect(panelHeightForTab(500, COLUMN_900, "activity")).toBe(500);
    expect(panelHeightForTab(5000, COLUMN_900, "investigator")).toBe(clampPanel(5000, COLUMN_900));
  });
});
