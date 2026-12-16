import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { parseRoute, sectionHref } from "../route";
import { Rail } from "../shell/Rail";
import { ALL_REFRESH, planFor } from "./refreshPlan";
import { BriefNav, BriefState } from "./BriefsPanel";
import { briefViews } from "./BriefParts";
import { briefFailure } from "./briefClient";
import { ApiError } from "../api";

it("M7 gives every view one address, one current link and explicit local states", () => {
  expect(Object.keys(briefViews)).toEqual(["claims", "reports", "previews", "deadlines", "history"]);
  for (const page of Object.keys(briefViews) as (keyof typeof briefViews)[]) {
    const href = sectionHref("case/a?", "briefs", page);
    expect(href).toBe("#/cases/case%2Fa%3F/briefs/" + page);
    expect(parseRoute("/", href)).toEqual({ name: "case", id: "case/a?", section: "briefs", briefPage: page });
    expect(parseRoute("/", href + "/extra")).toEqual({ name: "unknown" });
    expect(parseRoute("/", href.replace("/briefs/", "/evidence/"))).toEqual({ name: "unknown" });
    const nav = renderToStaticMarkup(<BriefNav caseId="case/a?" page={page} />);
    expect(nav.match(/<a /g)).toHaveLength(5);
    expect(nav.match(/aria-current="page"/g)).toHaveLength(1);
    expect(nav).toContain('aria-current="page">' + briefViews[page].name + '</a>');
    for (const state of ["empty", "loading", "error", "denied"] as const) {
      const html = renderToStaticMarkup(<BriefState page={page} state={state} />);
      expect(html).toContain(briefViews[page].name);
      expect(html).toContain(state === "empty" ? briefViews[page].empty : state === "loading" ? "Loading" :
        state === "denied" ? "do not have access" : "could not be loaded");
      expect(html).not.toContain('role="grid"');
    }
  }
  for (const status of [403, 404]) expect(briefFailure(new ApiError(status, "", ""))).toBe("denied");
  expect(briefFailure(new ApiError(503, "", ""))).toBe("error");
});

it("M7 opens Briefs in the current case from either rail width", () => {
  const id = "case/a?";
  const href = "#/cases/case%2Fa%3F/briefs";
  expect(sectionHref(id, "briefs")).toBe(href);
  const route = parseRoute("/", href);
  expect(route).toEqual({ name: "case", id, section: "briefs" });
  expect(parseRoute("/", href + "/release")).toEqual({ name: "unknown" });
  const caseInfo = { id, ref: "C", title: "Case", status: "open", createdAt: "",
    evidence: 0, findings: 0, collections: 0, attention: 0 };
  for (const collapsed of [false, true]) {
    const html = renderToStaticMarkup(<Rail collapsed={collapsed} route={route} caseInfo={caseInfo}
      operator={null} onToggle={() => {}} onSignOut={() => {}} />);
    const current = html.match(/<a [^>]*aria-current="page"[^>]*>.*?<\/a>/g);
    expect(current).toHaveLength(1);
    expect(current?.[0]).toContain(`href="${href}"`);
    expect(current?.[0]).toContain(collapsed ? 'aria-label="Briefs"' : ">Briefs<");
  }
});

it("M7 invalidates only briefs on a brief event and includes them on access changes and reconnect", () => {
  expect(planFor("brief.invalidated")).toEqual({
    briefs: true, graph: false, evidence: false, collections: false, findings: false,
    investigations: false, endpoints: false, timeline: false, reach: false,
  });
  expect(planFor("brief.issued")).toEqual(planFor("brief.invalidated"));
  expect(planFor("reach.access_changed").briefs).toBe(true);
  expect(ALL_REFRESH.briefs).toBe(true);
  expect(planFor("finding.recorded").briefs).toBeFalsy();
});
