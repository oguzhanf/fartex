import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { AnalysisProgressView, DisplayText, EventClock, EventRecord } from "../analysisApi";
import codepoints from "../hostile-codepoints.json";
import { AnalysisProgress, CoverageStatus } from "./AnalysisProgress";
import { ClockDetails, EventDetails, canPivotEvidence } from "./EventInspector";
import { EventClockCell, EventResultText } from "./EventSearch";
import { chronology, clockFacts, utcText } from "./eventChronology";

const CASE = "12345678-1234-1234-1234-123456789abc";
const EVIDENCE = "12345678-1234-1234-1234-123456789def";
const text = (s: string): DisplayText => ({ parts: [{ text: s }], truncated: false });
const clock = (earliest_utc: string | null, latest_utc: string | null, best_utc = earliest_utc): EventClock => ({
  earliest_utc, latest_utc, best_utc, unknown: !earliest_utc || !latest_utc, precision_ns: 1000,
  claimed: text("01:30"), zone: text("-04:00"), basis: text("source"), observed_at: null, ingested_at: null,
});
const record = (id: string, time: EventClock): EventRecord => ({
  id, time, source_id: text("test-source"), parser_version: "1", schema_version: "1", mapping_version: "1",
  class_uid: 1001, ref: { case_id: CASE, evidence_id: EVIDENCE, sha256: "a".repeat(64), size: 42, format: "evtx", locator: "record:1" },
  fields: { message: text("example") }, fields_truncated: false,
});
const utc = (seconds: string) => `2026-11-01T05:30:${seconds}Z`;
const noAction = () => {};
const progress: AnalysisProgressView = {
  state: "partial", pending: 1, deferred: 0, active: 2, failed: 0, covered: 5,
  oldest_pending_at: utc("00"), last_covered_at: utc("10"), reason: null,
};

describe("analysis chronology and coverage", () => {
  it("uses explicit UTC and preserves both claimed offsets across the DST fallback", () => {
    expect(utcText("2026-11-01T01:30:00-04:00")).toBe("2026-11-01 05:30:00 UTC");
    expect(utcText("2026-11-01T01:30:00-05:00")).toBe("2026-11-01 06:30:00 UTC");
    expect(utcText("2026-11-01T01:30:00")).toBeNull();
    const time = { ...clock(utc("00"), utc("02"), utc("01")), claimed: text("2026-11-01 01:30:01"), zone: text("-04:00") };
    const html = renderToStaticMarkup(createElement(ClockDetails, { time }));
    for (const value of ["Estimate", "05:30:01 UTC", "05:30:00 UTC", "05:30:02 UTC", "-04:00", "2026-11-01 01:30:01"]) {
      expect(html).toContain(value);
    }
  });

  it("carries inclusive, transitive overlap across cursor pages and sorts out-of-order arrivals", () => {
    const a = record("a", clock(utc("02"), utc("06"), utc("05")));
    const b = record("b", clock(utc("06"), utc("10"), utc("08")));
    const c = record("c", clock(utc("01"), utc("02"), utc("02")));
    const d = record("d", clock(utc("11"), utc("12"), utc("11")));
    expect(chronology([a, b]).map(({ group }) => group)).toEqual([1, 1]);
    const result = chronology([a, b, d, c]); // c arrived on the later page
    expect(result.map(({ event, group }) => [event.id, group])).toEqual([["c", 1], ["a", 1], ["b", 1], ["d", null]]);
    const html = renderToStaticMarkup(createElement(EventClockCell, { time: a.time, group: 1 }));
    expect(html).toContain("Order uncertain");
  });

  it("retains nanosecond bounds and never claims exact time for an unresolved clock", () => {
    const a = record("a", clock(utc("00.000000001"), utc("00.000000002")));
    const b = record("b", clock(utc("00.000000003"), utc("00.000000004")));
    expect(chronology([b, a]).map(({ event, group }) => [event.id, group])).toEqual([["a", null], ["b", null]]);
    const html = renderToStaticMarkup(createElement(EventClockCell, { time: a.time, group: null }));
    expect(html).toContain("Clock uncertain");
    expect(html).toContain("05:30:00.000000001 UTC");
    expect(html).toContain("05:30:00.000000002 UTC");
  });

  it("shows unknown time separately and preserves a lone bound", () => {
    const a = record("a", clock(utc("01"), utc("02")));
    const b = record("b", { ...clock(null, utc("05"), utc("04")), unknown: true });
    expect(chronology([b, a]).map(({ event }) => event.id)).toEqual(["a", "b"]);
    expect(clockFacts(b.time).kind).toBe("unknown");
    const html = renderToStaticMarkup(createElement(ClockDetails, { time: b.time }));
    expect(html).toContain("Unknown time");
    expect(html).toContain("05:30:05 UTC");
    expect(html).toContain("Earliest bound unavailable");
  });

  it.each([
    [progress, "Partial coverage"],
    [{ ...progress, state: "pending", deferred: 3 }, "3 deferred"],
    [{ ...progress, state: "unavailable", failed: 4 }, "4 failed"],
    [{ ...progress, reason: "coverage_limit" }, "Coverage limit reached"],
  ] as const)("labels coverage and queue state explicitly", (view, label) => {
    const html = renderToStaticMarkup(createElement(AnalysisProgress, { progress: view, now: new Date(utc("50")) }));
    expect(html).toContain(label);
    expect(html).toContain("1 pending");
    expect(html).toContain("2 active");
    expect(html).toContain("5 covered");
    expect(html).toContain("50 s");
    expect(html).toContain("05:30:10 UTC");
  });

  it("calls an empty page confirmed only with complete, known coverage", () => {
    const base = { state: "complete" as const, unknown: false, parsed: 0, fallback: 0, skipped: 0, verified_ranges: [], reason_codes: [],
      verified_ranges_total: 0, reason_codes_total: 0, truncated: false };
    const html = (coverage: typeof base | (Omit<typeof base, "state"> & { state: "partial" | "pending" | "unavailable" })) =>
      renderToStaticMarkup(createElement(CoverageStatus, { coverage, empty: true, more: false, count: 0, total: 0 }));
    expect(html(base)).toContain("No matching events");
    for (const coverage of [{ ...base, unknown: true }, { ...base, state: "partial" }, { ...base, state: "pending" }, { ...base, state: "unavailable" }] as const) {
      expect(html(coverage)).not.toContain("No matching events");
      expect(html(coverage)).toContain("Empty result unconfirmed");
    }
    expect(renderToStaticMarkup(createElement(CoverageStatus, { coverage: base, count: 100, total: 201, more: true })))
      .toContain("100 of 201 events loaded · More available");
  });

  it("distinguishes coverage truncation from the portal cap without guessing from list lengths", () => {
    const coverage = { state: "partial" as const, unknown: true, parsed: 0, fallback: 0, skipped: 0,
      verified_ranges: Array(1024).fill({ from_utc: "", to_utc: "" }), verified_ranges_total: 1024,
      reason_codes: ["source_gap"], reason_codes_total: 1, truncated: false };
    const full = renderToStaticMarkup(createElement(CoverageStatus, { coverage, count: 1, total: 1, more: false }));
    expect(full).not.toContain("truncated");
    const capped = renderToStaticMarkup(createElement(CoverageStatus, {
      coverage: { ...coverage, verified_ranges_total: 1200, reason_codes_total: 8, truncated: true },
      count: 2000, total: 2300, more: false, capped: true,
    }));
    expect(capped).toContain("2000 of 2300 events loaded · Results truncated at the portal limit");
    expect(capped).toContain("1024 of 1200 verified ranges");
    expect(capped).toContain("1 of 8 reason codes");
    expect(capped).toContain("Coverage details truncated");
  });

  it("renders the hostile corpus in event fields, keys, clock metadata, locators and references as inert text", () => {
    const controls = codepoints.map(([first, last]) => String.fromCodePoint(first, last)).join("");
    const hostile = (label: string) => `<img src="https://example.invalid/${label}"> \\u202e ${controls}`;
    const item = record(hostile("event-id"), {
      ...clock(utc("01"), utc("02")),
      claimed: text(hostile("claim")), zone: text(hostile("zone")), basis: text(hostile("basis")),
      best_utc: hostile("estimate"), earliest_utc: hostile("earliest"), latest_utc: hostile("latest"),
      observed_at: hostile("observed"), ingested_at: hostile("ingested"),
    });
    item.source_id = text(hostile("source"));
    item.parser_version = hostile("parser");
    item.schema_version = hostile("schema");
    item.mapping_version = hostile("mapping");
    item.ref = {
      case_id: hostile("case"), evidence_id: hostile("evidence-id"), sha256: hostile("hash"),
      format: hostile("format"), locator: hostile("locator"), size: 42,
    };
    const fields = ["message", "host", "hostname", "host_name", "channel", "event_code", "record_id", "user_name",
      "process_name", "service_name", "status", "event", "time_lane", "resource_type"];
    item.fields = { ...Object.fromEntries(fields.map((name) => [name, text(hostile(name))])), [hostile("key")]: text(hostile("value")) };
    item.other_fields = [{ name: text(hostile("other-key")), value: text(hostile("other-value")) }];
    item.ocsf = { parts: [{ text: hostile("ocsf") }, { esc: "U+202E" }, { esc: hostile("escape") }], truncated: true };
    item.fields_truncated = true;
    const html = renderToStaticMarkup(createElement(EventDetails, { event: item, caseId: CASE, onEvidence: noAction }));
    for (const label of [
      "event-id", "claim", "zone", "basis", "source", "parser", "schema", "mapping", "evidence-id", "hash",
      "format", "locator", ...fields, "key", "value", "other-key", "other-value", "ocsf", "escape",
    ]) expect(html).toContain(`&lt;img src=&quot;https://example.invalid/${label}&quot;&gt;`);
    for (const char of controls) {
      const cp = char.codePointAt(0)!;
      expect(html).toContain(`class="esc">U+${cp.toString(16).toUpperCase().padStart(4, "0")}</span>`);
      expect(html).not.toContain(char);
    }
    expect(html).toContain("Fields truncated");
    expect(html).toContain("Text truncated");
    expect(html).toContain("Unknown time");
    expect(html).not.toMatch(/example\.invalid\/(estimate|earliest|latest|observed|ingested)/);
    expect(html).not.toMatch(/<img|href=|src=("|')|style=|Open evidence/);
    const row = renderToStaticMarkup(createElement(EventResultText, { event: item }));
    expect(row).toContain("&lt;img");
    expect(row).toContain('class="esc">U+202E');
    expect(row).not.toMatch(/<img|href=|src=("|')|style=|\u202e/);
    const queue = renderToStaticMarkup(createElement(AnalysisProgress, {
      progress: { ...progress, reason: hostile("queue-reason") }, now: new Date(utc("50")),
    }));
    expect(queue).toContain("Partial coverage");
    expect(queue).not.toContain("queue-reason");
  });

  it("offers a named keyboard evidence pivot only for a matching case and a valid evidence ID", () => {
    const item = record("a", clock(utc("01"), utc("02")));
    expect(canPivotEvidence(item, CASE)).toBe(true);
    expect(canPivotEvidence(item, EVIDENCE)).toBe(false);
    expect(canPivotEvidence({ ...item, ref: { ...item.ref, evidence_id: "javascript:alert(1)" } }, CASE)).toBe(false);
    const html = renderToStaticMarkup(createElement(EventDetails, { event: item, caseId: CASE, onEvidence: noAction }));
    expect(html).toMatch(/<button[^>]*type="button"[^>]*>Open evidence<\/button>/);
  });
});
