import { describe, expect, it } from "vitest";
import { doc, entity, gedge, gnode, kase } from "../fixtures";
import { allFilters } from "./filter";
import { buildActivityModel } from "./activityModel";
import { indexActivity, selectActivity } from "./activityView";
import { buildGeometry } from "./geometry";
import { layoutActivity } from "./activityLayout";

// A host, a process on it (the path says so: inferred), and an account that logged on (observed).
const d = () =>
  doc(
    [
      gnode("finding:f1", { kind: "finding", label: "Rule A", severity: "high", certainty: "observed", ref: "F-0001", count: 1, host: { id: "h1", display: "HOST1" }, host_display: "HOST1" }),
      entity("h1", "host", "HOST1"),
      entity("p1", "process", "c:\\windows\\system32\\cmd.exe"),
      entity("a1", "account", "CORP\\alice"),
    ],
    [
      gedge("involves", "finding:f1", "entity:h1", { role: "host" }),
      gedge("involves", "finding:f1", "entity:p1", { role: "process" }),
      gedge("ran_on", "entity:p1", "entity:h1", { certainty: "inferred", count: 1 }),
      gedge("logged_on_to", "entity:a1", "entity:h1", { certainty: "observed", count: 2 }),
    ],
  );

describe("inferred edges", () => {
  const view = () => {
    const ix = indexActivity(d());
    return selectActivity(ix, { focus: { mode: "everything" }, severities: allFilters().severities, expanded: new Map(), reveal: new Set() });
  };

  it("carry their certainty into the view edge", () => {
    const e = view().edges;
    expect(e.find((x) => x.kind === "ran_on")?.certainty).toBe("inferred");
    expect(e.find((x) => x.kind === "logged_on_to")?.certainty).toBe("observed");
  });

  it("are labelled inferred in the word of the line, and observed lines are not", () => {
    const ix = indexActivity(d());
    const m = buildActivityModel({ kase: kase(), doc: d() }, ix, view());
    const ran = m.edges.find((x) => x.kind === "ran_on")!;
    const logged = m.edges.find((x) => x.kind === "logged_on_to")!;
    expect(ran.inferred).toBe(true);
    expect(ran.label).toContain("inferred");
    expect(logged.inferred).toBeFalsy();
    expect(logged.label).not.toContain("inferred");
  });

  it("reach the geometry that the drawing reads", () => {
    const ix = indexActivity(d());
    const m = buildActivityModel({ kase: kase(), doc: d() }, ix, view());
    const slots = layoutActivity(m, new Map());
    const geo = buildGeometry(m, slots);
    expect(geo.edges.filter((e) => e.inferred).length).toBe(1);
  });

  it("a merged line is inferred when any edge in it is inferred: certainty is never raised", () => {
    const dd = d();
    dd.edges.push(gedge("ran_on", "entity:p1", "entity:h1", { certainty: "observed", count: 1 }));
    dd.edges[dd.edges.length - 1] = { ...dd.edges[dd.edges.length - 1], id: "ran_on:second" };
    const ix = indexActivity(dd);
    const v = selectActivity(ix, { focus: { mode: "everything" }, severities: allFilters().severities, expanded: new Map(), reveal: new Set() });
    expect(v.edges.filter((x) => x.kind === "ran_on")).toHaveLength(1);
    expect(v.edges.find((x) => x.kind === "ran_on")?.certainty).toBe("inferred");
  });
});
