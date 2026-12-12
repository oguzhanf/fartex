import { describe, expect, it } from "vitest";
import { techniqueText, mergeOccurrences } from "./format";

describe("techniqueText", () => {
  it("joins the ids and says how many more", () => {
    expect(techniqueText(["T1543.003"])).toEqual({ short: "T1543.003", full: "T1543.003" });
    expect(techniqueText(["T1", "T2", "T3", "T4", "T5"])).toEqual({ short: "T1, T2, T3 +2", full: "T1, T2, T3, T4, T5" });
  });
  it("is empty for none", () => {
    expect(techniqueText(undefined)).toEqual({ short: "", full: "" });
    expect(techniqueText([])).toEqual({ short: "", full: "" });
  });
});

describe("mergeOccurrences", () => {
  const o = (id: number) => ({ id, finding_id: "f", evidence_id: "e", channel: "System", event_id: 1, record_id: id, happened_at: null, fields: {} });
  it("appends a page and drops an occurrence that is already there", () => {
    // The detail holds 50 occurrences, the page of 100 starts at the beginning: the rows may repeat.
    const merged = mergeOccurrences([o(1), o(2), o(3)], [o(2), o(3), o(4)]);
    expect(merged.map((x) => x.id)).toEqual([1, 2, 3, 4]);
  });
});

import { eventTime, recordIdOf } from "./format";

describe("recordIdOf", () => {
  it("shows the text form: the number loses digits above 2^53", () => {
    expect(recordIdOf({ record_id: 18446744073709552000, record_id_text: "18446744073709551615" })).toBe("18446744073709551615");
    expect(recordIdOf({ record_id: 385052, record_id_text: "385052" })).toBe("385052");
  });
  it("falls back to the number for an older server, and to nothing", () => {
    expect(recordIdOf({ record_id: 5 })).toBe("5");
    expect(recordIdOf({ record_id: null })).toBe("");
  });
});

describe("eventTime", () => {
  it("is the time of the event", () => {
    expect(eventTime({ happened_at: "2021-11-03T08:15:14Z" })).toEqual({ kind: "time", iso: "2021-11-03T08:15:14Z" });
  });
  it("says that a time outside the range is a claim of the log, not a time", () => {
    expect(eventTime({ happened_at: null, time_as_claimed: "2099-01-01T00:00:00Z" })).toEqual({ kind: "claimed", text: "2099-01-01T00:00:00Z" });
  });
  it("has no time and no claim", () => {
    expect(eventTime({ happened_at: null, time_as_claimed: null })).toEqual({ kind: "none" });
    expect(eventTime({ happened_at: null })).toEqual({ kind: "none" });
  });
});
