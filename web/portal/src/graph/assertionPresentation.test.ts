import { expect, it } from "vitest";
import type { EvidenceLink, GraphAssertion } from "../graphApi";
import { presentAssertion } from "./assertionPresentation";

// internal/api/graph_projection_db_test.go TestM4GraphPredicateLabels
const captions = {
  possible_alias: "may be the same as", logged_on_to: "logged on to",
  ran_on: "ran on", started: "started", ran_as: "ran as", runs_as: "runs as",
  wrote: "wrote", connected_to: "connected to", connects_to: "connects to",
  connected_from: "was source of connection to", is_member_of: "is a member of",
  collected_from: "is source for", produced: "produced", supports: "supports",
  involves: "involves", holds: "holds", records: "records", group: "groups",
  groups: "groups", grouped_with: "is grouped with",
};

// The standalone portal Docker stage copies only web/portal. In a checkout
// (or with the two files mounted) also compare directly with the Go catalogue.
const sources = import.meta.glob<string>("../../../../internal/ledger/{graph,graph_projection}.go",
  { eager: true, query: "?raw", import: "default" });
if (Object.keys(sources).length) {
  it("matches the Go graphCaptions vocabulary including provenance constants", () => {
    const go = Object.values(sources).join("\n");
    const constants = new Map(Array.from(go.matchAll(/\b(Edge\w+)\s*=\s*"([^"]+)"/g), m => [m[1], m[2]]));
    const table = go.split("var graphCaptions = map[string]string{")[1].split("}")[0];
    const pairs = table.matchAll(/(?:"([^"]+)"|(Edge\w+)):\s*"([^"]+)"/g);
    expect(Object.fromEntries(Array.from(pairs, m => [m[1] ?? constants.get(m[2]), m[3]]))).toEqual(captions);
  });
}

const ref: EvidenceLink = { kind: "evidence", objectId: "e", evidenceId: "e", locator: "item" };
const edge: GraphAssertion = {
  id: "1", sourceId: "evidence:e", targetId: "finding:f", predicate: "supports", label: "",
  certainty: "possible", review: "accepted", revision: "1", recordedAt: "",
  time: { claimed: "", zone: "", basis: "", bestUtc: null, earliestUtc: null,
    latestUtc: null, observedAt: "", ingestedAt: "", precisionNs: "0" },
  evidence: [ref], reason: { ruleId: "r", version: "1", explanation: "Shared input", premises: [ref] },
};

it("labels every drawable relationship and encodes certainty without color", () => {
  for (const [predicate, label] of Object.entries(captions)) {
    for (const [certainty, style, certaintyText] of [
      ["observed", "solid", "Observed"], ["inferred", "dashed", "Inferred"], ["possible", "dotted", "Possible"],
    ] as const) {
      const input = Object.freeze({ ...edge, predicate, certainty });
      expect(presentAssertion(input)).toEqual({
        label: predicate.startsWith("group") ? label + " (1)" : label,
        style, certaintyText, evidence: [ref], reason: edge.reason,
      });
      expect([input.sourceId, input.targetId]).toEqual(["evidence:e", "finding:f"]);
    }
  }
});

it("preserves a bundle count independently of support count", () => {
  expect(presentAssertion({ ...edge, predicate: "groups", label: "groups (17)" }).label).toBe("groups (17)");
  expect(presentAssertion({ ...edge, label: "supports (4)" }).label).toBe("supports (4)");
});

it("retains authorized object citations without inventing evidence IDs", () => {
  for (const kind of ["collection", "brokered_object", "finding"]) {
    const citation = { kind, objectId: "o", evidenceId: null, locator: null };
    expect(presentAssertion({ ...edge, evidence: [citation] }).evidence).toEqual([citation]);
  }
});

it("states missing or inaccessible support and removes unusable premises", () => {
  const hidden = { ...ref, evidenceId: null };
  for (const evidence of [[], [hidden], [{ ...ref, objectId: " " }], [ref, hidden]]) {
    const result = presentAssertion({ ...edge, evidence, reason: null });
    expect(result.evidence).toEqual([]);
    expect(result.reason?.explanation).toMatch(/unavailable/i);
    expect(result.certaintyText).toBe("Possible");
  }
  const result = presentAssertion({ ...edge, evidence: [], reason: { ...edge.reason!, premises: [hidden] } });
  expect(result.reason?.premises).toEqual([]);
  expect(result.reason?.explanation).toContain("Shared input");
  expect(result.reason?.explanation).toMatch(/unavailable/i);
});

it("shows unknown predicates as bounded plain text with visible controls", () => {
  for (const predicate of ["constructor", "__proto__", "future_relation", " ", ""]) {
    const label = presentAssertion({ ...edge, predicate, label: "runs as" }).label;
    expect(label.trim()).toBeTruthy();
    expect(label).toContain(predicate.trim());
    expect(label).not.toBe("runs as");
  }
  const predicate = "<b>\u202e\0" + "\u2066".repeat(1000);
  const { label } = presentAssertion({ ...edge, predicate });
  expect(label).toContain("<b>[U+202E][U+0000]");
  expect(label).not.toMatch(/[\u202e\0\u2066]/);
  expect(label.length).toBeLessThanOrEqual(160);
  expect(label.endsWith("…")).toBe(true);
});
