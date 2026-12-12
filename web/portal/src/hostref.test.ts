import { describe, expect, it } from "vitest";
import { hostText } from "./host";
import { buildDocModel } from "./graph/model";
import { indexActivity, searchAll, selectActivity } from "./graph/activityView";
import { allFilters } from "./graph/filter";
import { sampleDoc, kase, timelineItem } from "./fixtures";
import { timelineRowText } from "./workspace/timelineText";

describe("hostText", () => {
  it("reads the host object, then the text beside it", () => {
    expect(hostText({ host: { id: "h", display: "FS03" } })).toBe("FS03");
    expect(hostText({ host: null, host_display: "FS03" })).toBe("FS03");
    expect(hostText({ host: null })).toBeNull();
    expect(hostText({})).toBeNull();
  });
});

describe("the host of a finding is an object ({id, display}), never text", () => {
  it("is searchable in the timeline rows without printing [object Object]", () => {
    const t = timelineRowText(timelineItem(1, { record_id: 9007199254740993, record_id_text: "9007199254740993" }));
    expect(t).not.toContain("[object");
    expect(t).toContain("FS03.offsec.lan");
    // The text of the record id, not the JSON number that lost its last digit.
    expect(t).toContain("9007199254740993");
    expect(timelineRowText(timelineItem(2, { host: null, host_display: null }))).not.toContain("null");
  });

  it("is in the name that the graph model searches", () => {
    const m = buildDocModel({ kase: kase(), doc: sampleDoc(), collections: [], endpoints: [] }, { view: "activity", expanded: new Set() });
    const f = [...m.byId.values()].find((n) => n.kind === "finding");
    expect(f).toBeTruthy();
    for (const n of m.byId.values()) expect(n.name).not.toContain("[object");
  });

  it("is found by the search of the Activity view", () => {
    const ix = indexActivity(sampleDoc());
    expect(searchAll(ix, "fs03")).toContain("finding:f1");
    expect(searchAll(ix, "msedge")).toContain("finding:f2");
  });

  it("focuses a host by its id: a finding of another host with the same name text is not taken", () => {
    const d = sampleDoc();
    // A second finding names a host with the same display but another id.
    const f2 = d.nodes.find((n) => n.id === "finding:f2")!;
    f2.host = { id: "other", display: "FS03.offsec.lan" };
    const ix = indexActivity(d);
    const v = selectActivity(ix, { focus: { mode: "host", hostId: "entity:h1" }, severities: allFilters().severities, expanded: new Map(), reveal: new Set() });
    const ids = v.shown;
    expect(ids).toContain("finding:f1");
    expect(ids).not.toContain("finding:f2");
  });
});
