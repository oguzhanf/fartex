import { describe, expect, it } from "vitest";
import { caseOf } from "../../devmock";
import { DEMO_SMALL_ENDPOINTS, demoCases, gedge, kase, sampleDoc } from "../fixtures";
import { relationshipLabel } from "../detect";
import { buildActivityModel } from "./activityModel";
import { layoutActivity } from "./activityLayout";
import { indexActivity, selectActivity, type Focus } from "./activityView";
import { buildGeometry } from "./geometry";
import { visibleRect } from "./camera";
import { buildHostOverview, hostLinkLabel } from "./hosts";
import { linkMap } from "./hostsMapLayout";
import { layoutSlots } from "./layout";
import { visibleIndices } from "./lod";
import { mockDoc, SPEC_BIG, SPEC_HUGE, SPEC_ONE_HOST, SPEC_SMALL } from "./mockDoc";
import { buildDocModel, buildModel, type GraphModel } from "./model";
import { relationshipLabels, relationshipText, shapeEdgeAt, shapeEnds } from "./relationshipLayout";
import { syntheticCase } from "./synthetic";

const severities = new Set(["critical", "high", "medium", "low", "info", "none"]);
const named = (model: GraphModel) => {
  const labels = buildGeometry(model, layoutSlots(model, new Map())).edges.map((edge) => edge.label);
  expect(labels).toHaveLength(model.edges.length);
  expect(labels.every((label) => label.trim() && label !== "unknown relation")).toBe(true);
};

describe("relationship labels on drawn edges", () => {
  it.each(["cards", "compact"] as const)("drops stale Activity indices while a trail relationship is focused in %s", (mode) => {
    const input = { kase: kase(), doc: sampleDoc() };
    const activity = buildDocModel(input, { view: "activity" });
    const previous = buildGeometry(activity, layoutSlots(activity, new Map()));
    const trail = buildDocModel(input, { view: "trail" });
    const geo = buildGeometry(trail, layoutSlots(trail, new Map()));
    expect(previous.edges.length).toBeGreaterThan(geo.edges.length);
    const labels = (cardEdges: number[]) => relationshipLabels({
      geo, view: { cx: 800, cy: 300, s: mode === "cards" ? 1 : 0.8 }, size: { w: 2400, h: 1400 },
      mode, shown: () => true, measure: (word) => word.length * 6, cardEdges, active: 0, priority: () => 0,
    });
    const current = labels([0, 1]);
    expect(current.map((label) => label.index)).toEqual([1]);
    expect(labels([0, geo.edges.length, 1])).toEqual(current);
  });

  it.each([
    ["small", mockDoc(SPEC_SMALL)],
    ["740 items", mockDoc(SPEC_HUGE)],
    ["60 hosts and 740 findings", mockDoc(SPEC_BIG)],
    ["one host", mockDoc(SPEC_ONE_HOST)],
    ["demo API fixture", sampleDoc()],
  ] as const)("labels every edge in %s", (_name, doc) => {
    const input = { kase: kase(), doc };
    named(buildDocModel(input, { view: "trail" }));
    named(buildDocModel(input, { view: "activity" }));
    const ix = indexActivity(doc);
    const focuses: Focus[] = [{ mode: "findings" }, { mode: "everything" }, ...ix.hosts.map((h): Focus => ({ mode: "host", hostId: h.id }))];
    for (const focus of focuses) {
      named(buildActivityModel(input, ix, selectActivity(ix, { focus, severities, expanded: new Map(), reveal: new Set() })));
    }
    const { rows, links } = buildHostOverview(doc);
    expect(links.every((link) => hostLinkLabel(link).trim() && hostLinkLabel(link) !== "unknown relation")).toBe(true);
    for (const w of [830, 1010]) {
      const map = linkMap(rows, links, { w, h: 300 });
      expect(map.chords.every((chord) => chord.label.trim())).toBe(true);
    }
  });

  it("labels folded and expanded demo trails", () => {
    for (const input of Object.values(demoCases())) {
      const demo = { ...input, endpoints: DEMO_SMALL_ENDPOINTS };
      const folded = buildModel(demo);
      named(folded);
      named(buildModel(demo, { expanded: new Set(folded.foldedInto.values()) }));
    }
    const demo = syntheticCase(300, { open: true });
    named(buildModel(demo.input, { expanded: demo.expanded }));
  });

  it("reads in source-to-target order and attributes activity to the log", () => {
    expect(relationshipLabel("collected_from")).toBe("is source for");
    expect(relationshipLabel("connected_from", undefined, "observed")).toBe("was source of connection to (log)");
    expect(relationshipLabel("ran_on", undefined, "inferred")).toBe("ran on (inferred)");
    expect(relationshipLabel("")).toBe("unknown relation");
    expect(relationshipLabel("toString")).toBe("unknown relation");
  });

  it("labels an unrecognized relationship explicitly when both ends are in the graph", () => {
    const doc = sampleDoc();
    const known = doc.edges.find((edge) => edge.kind === "ran_as")!;
    doc.edges.push(gedge("", known.target, known.source));
    const ix = indexActivity(doc);
    const view = selectActivity(ix, { focus: { mode: "findings" }, severities, expanded: new Map(), reveal: new Set() });
    expect(buildActivityModel({ kase: kase(), doc }, ix, view).edges.some((edge) => edge.label === "unknown relation")).toBe(true);
  });

  it("still picks a shape edge when the zoom threshold hides persistent labels", () => {
    const model = buildDocModel({ kase: kase(), doc: sampleDoc() }, { view: "trail" });
    const geo = buildGeometry(model, layoutSlots(model, new Map()));
    const [a, b] = shapeEnds(geo, 0);
    const point = { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 };
    const view = { cx: point.x, cy: point.y, s: 0.2 };
    const shown = () => true;
    expect(relationshipLabels({
      geo, view, size: { w: 830, h: 450 }, mode: "shapes", shown, measure: (word) => word.length * 7,
      cardEdges: [], active: undefined, priority: () => 0,
    })).toEqual([]);
    expect(shapeEdgeAt(geo, shown, point, view.s)).toBe(0);
  });

  it("puts the direction on compact labels when the arrowhead would be under a card", () => {
    const model = buildDocModel({ kase: kase(), doc: sampleDoc() }, { view: "activity" });
    const geo = buildGeometry(model, layoutSlots(model, new Map()));
    const login = geo.edges.findIndex((e) => e.label === "logged on to (log)");
    const connection = geo.edges.findIndex((e) => e.label === "connected to (log)");
    expect(relationshipText(geo, login, "compact")).toBe("← logged on to (log)");
    expect(relationshipText(geo, connection, "compact")).toBe("→ connected to (log)");
  });

  it("keeps CPU-side pan and view-switch work within budget on the full preview fixture", () => {
    const { doc, timeline } = caseOf("mock-huge")!;
    const input = { kase: kase(), doc };
    const ix = indexActivity(doc);
    expect([ix.hosts.length, ix.findings.length, timeline.length]).toEqual([60, 740, 6000]);
    const switchTo = (i: number) => {
      if (i % 3 === 0) {
        const model = buildDocModel(input, { view: "trail" });
        return buildGeometry(model, layoutSlots(model, new Map()));
      }
      const focus: Focus = i % 3 === 1 ? { mode: "everything" } : { mode: "host", hostId: ix.hosts[i].id };
      const view = selectActivity(ix, { focus, severities, expanded: new Map(), reveal: new Set() });
      const model = buildActivityModel(input, ix, view);
      return buildGeometry(model, layoutActivity(model, new Map()));
    };
    const geo = switchTo(1);
    const switchTimes: number[] = [];
    const panTimes: number[] = [];
    const measure = (word: string) => word.length * 7;
    let count = 0;
    let placed = 0;
    for (let i = 0; i < 45; i++) {
      const size = { w: i % 2 === 0 ? 830 : 1010, h: 450 };
      const point = geo.pts[i];
      const view = { cx: point.x + 120, cy: point.y, s: 0.32 };
      const start = performance.now();
      const visible = visibleIndices(geo.pts, visibleRect(view, size), 250, 52);
      const labels = relationshipLabels({ geo, shown: () => true, view, size, mode: "shapes", measure,
        cardEdges: [], active: undefined, priority: () => 0 });
      count += visible.length + labels.length;
      placed += labels.length;
      if (i >= 5) panTimes.push(performance.now() - start);
    }
    for (let i = 0; i < 15; i++) {
      const start = performance.now();
      count += switchTo(i).edges.length;
      if (i >= 3) switchTimes.push(performance.now() - start);
    }
    expect(count).toBeGreaterThan(0);
    expect(placed).toBeGreaterThan(0);
    const panP95 = panTimes.sort((a, b) => a - b)[Math.ceil(panTimes.length * 0.95) - 1];
    const slowestSwitch = Math.max(...switchTimes);
    console.info(`60 hosts / 740 findings / 6,000 timeline items, CPU only: pan p95 ${panP95.toFixed(2)} ms, slowest switch ${slowestSwitch.toFixed(2)} ms`);
    expect(panP95).toBeLessThan(17);
    expect(slowestSwitch).toBeLessThan(200);
  });
});
