import { describe, expect, it } from "vitest";
import {
  DEFAULT_PREFS,
  INSPECTOR_MAX,
  INSPECTOR_MIN,
  PANEL_MIN,
  PANEL_TABS,
  clampInspector,
  clampPanel,
  defaultPanelHeight,
  loadPrefs,
  panelHeightFor,
  parsePrefs,
  savePrefs,
  type PrefsStorage,
} from "./layoutPrefs";

function memory(initial?: string): PrefsStorage & { value: string | null } {
  const s = {
    value: initial ?? null,
    getItem: () => s.value,
    setItem: (_k: string, v: string) => {
      s.value = v;
    },
  };
  return s;
}

describe("clamps", () => {
  it("keeps the inspector between 380 and 560 px", () => {
    expect(INSPECTOR_MIN).toBe(380);
    expect(INSPECTOR_MAX).toBe(560);
    expect(clampInspector(100)).toBe(380);
    expect(clampInspector(9000)).toBe(560);
    expect(clampInspector(450)).toBe(450);
    expect(clampInspector(Number.NaN)).toBe(DEFAULT_PREFS.inspectorWidth);
  });
  it("keeps the panel between its minimum and what the window allows", () => {
    expect(clampPanel(10, 800)).toBe(PANEL_MIN);
    expect(clampPanel(700, 800)).toBe(800 - 300);
    expect(clampPanel(300, 800)).toBe(300);
    expect(clampPanel(300, 200)).toBe(PANEL_MIN);
  });
});

describe("parsePrefs", () => {
  it("returns the defaults for nothing or for junk", () => {
    expect(parsePrefs(null)).toEqual(DEFAULT_PREFS);
    expect(parsePrefs("{not json")).toEqual(DEFAULT_PREFS);
    expect(parsePrefs("[1,2]")).toEqual(DEFAULT_PREFS);
  });
  it("reads good values and repairs bad ones", () => {
    const p = parsePrefs(
      JSON.stringify({ railCollapsed: true, panelHeight: 5, panelCollapsed: "yes", inspectorWidth: 9999, panelTab: "evidence" }),
    );
    expect(p.railCollapsed).toBe(true);
    expect(p.panelHeight).toBe(PANEL_MIN);
    expect(p.panelCollapsed).toBe(false);
    expect(p.inspectorWidth).toBe(INSPECTOR_MAX);
    expect(p.panelTab).toBe("evidence");
  });
  it("ignores an unknown tab", () => {
    expect(parsePrefs(JSON.stringify({ panelTab: "<b>" })).panelTab).toBe(DEFAULT_PREFS.panelTab);
  });
});

describe("loadPrefs and savePrefs", () => {
  it("round-trips through storage", () => {
    const s = memory();
    savePrefs({ ...DEFAULT_PREFS, railCollapsed: true, inspectorWidth: 500 }, s);
    const p = loadPrefs(s);
    expect(p.railCollapsed).toBe(true);
    expect(p.inspectorWidth).toBe(500);
  });
  it("stores layout only", () => {
    const s = memory();
    savePrefs(DEFAULT_PREFS, s);
    expect(Object.keys(JSON.parse(s.value!)).sort()).toEqual([
      "inspectorWidth",
      "panelCollapsed",
      "panelHeight",
      "panelTab",
      "railCollapsed",
    ]);
  });
  it("survives storage that throws or is missing", () => {
    const bad: PrefsStorage = {
      getItem: () => {
        throw new Error("denied");
      },
      setItem: () => {
        throw new Error("denied");
      },
    };
    expect(loadPrefs(bad)).toEqual(DEFAULT_PREFS);
    expect(() => savePrefs(DEFAULT_PREFS, bad)).not.toThrow();
    expect(loadPrefs(undefined)).toEqual(DEFAULT_PREFS);
  });
});

describe("the default lower panel", () => {
  it("has no chosen height until the person resizes it", () => {
    expect(DEFAULT_PREFS.panelHeight).toBeNull();
  });
  it("is about a third of the column, and tall enough to read on a 1080p screen", () => {
    // The column that holds the canvas and the panel: the window less the context bar and the status strip.
    expect(defaultPanelHeight(1010)).toBeGreaterThanOrEqual(320);
    expect(defaultPanelHeight(1010)).toBeLessThanOrEqual(400);
    expect(defaultPanelHeight(830)).toBeGreaterThanOrEqual(260);
    expect(defaultPanelHeight(830)).toBeLessThan(defaultPanelHeight(1010));
  });
  it("never leaves the graph less than 60 percent of a small column, and never goes below the minimum", () => {
    expect(defaultPanelHeight(500)).toBeLessThanOrEqual(500 * 0.4 + 1);
    expect(defaultPanelHeight(300)).toBe(PANEL_MIN);
    expect(defaultPanelHeight(0)).toBe(PANEL_MIN);
    expect(defaultPanelHeight(Number.NaN)).toBe(PANEL_MIN);
  });
  it("is capped on a very tall screen", () => {
    expect(defaultPanelHeight(2400)).toBe(440);
  });
  it("uses the default until a height is chosen, then the chosen height", () => {
    expect(panelHeightFor(null, 1010)).toBe(defaultPanelHeight(1010));
    expect(panelHeightFor(333, 1010)).toBe(333);
    expect(panelHeightFor(900, 600)).toBe(600 - 300);
    expect(panelHeightFor(null, 0)).toBe(PANEL_MIN);
  });
  it("remembers a height that the person chose", () => {
    const s = memory();
    savePrefs({ ...DEFAULT_PREFS, panelHeight: 333 }, s);
    expect(loadPrefs(s).panelHeight).toBe(333);
  });
  it("remembers that none was chosen", () => {
    const s = memory();
    savePrefs({ ...DEFAULT_PREFS, panelTab: "evidence" }, s);
    expect(loadPrefs(s).panelHeight).toBeNull();
  });
  it("does not take the old fixed default of 200 px, saved with every other choice, as a choice", () => {
    expect(parsePrefs(JSON.stringify({ panelHeight: 200, panelTab: "findings" })).panelHeight).toBeNull();
    expect(parsePrefs(JSON.stringify({ panelHeight: 201 })).panelHeight).toBe(201);
  });
});

describe("the investigator tab", () => {
  it("is in the lower panel after the timeline, and is remembered", () => {
    expect(PANEL_TABS).toContain("investigator");
    expect(PANEL_TABS.indexOf("investigator")).toBe(PANEL_TABS.indexOf("timeline") + 1);
    expect(parsePrefs(JSON.stringify({ panelTab: "investigator" })).panelTab).toBe("investigator");
  });
});

describe("the timeline tab", () => {
  it("sits after the findings tab", () => {
    expect(PANEL_TABS).toContain("timeline");
    expect(PANEL_TABS.indexOf("timeline")).toBe(PANEL_TABS.indexOf("findings") + 1);
  });
  it("is remembered as the chosen tab", () => {
    const m = memory();
    savePrefs({ ...DEFAULT_PREFS, panelTab: "timeline" }, m);
    expect(loadPrefs(m).panelTab).toBe("timeline");
    expect(parsePrefs(JSON.stringify({ panelTab: "timeline" })).panelTab).toBe("timeline");
  });
});
