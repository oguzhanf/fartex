import type { EvidenceLink, GraphAssertion } from "../graphApi";
import { partsToText, showParts } from "../text";

export interface RelationshipPresentation {
  label: string;
  style: "solid" | "dashed" | "dotted";
  certaintyText: "Observed" | "Inferred" | "Possible";
  evidence: readonly EvidenceLink[];
  reason: GraphAssertion["reason"];
}

// Read from source to target, as in ledger.GraphPredicateLabel.
const captions = new Map(Object.entries({
  possible_alias: "may be the same as", logged_on_to: "logged on to",
  ran_on: "ran on", started: "started", ran_as: "ran as", runs_as: "runs as",
  wrote: "wrote", connected_to: "connected to", connects_to: "connects to",
  connected_from: "was source of connection to", is_member_of: "is a member of",
  collected_from: "is source for", produced: "produced", supports: "supports",
  involves: "involves", holds: "holds", records: "records", group: "groups",
  groups: "groups", grouped_with: "is grouped with",
}));

const certainty = {
  observed: { style: "solid", certaintyText: "Observed" },
  inferred: { style: "dashed", certaintyText: "Inferred" },
  possible: { style: "dotted", certaintyText: "Possible" },
} as const;

type DisplayAssertion = Pick<GraphAssertion, "predicate" | "label" | "certainty" | "evidence" | "reason">;

function caption({ predicate, label }: DisplayAssertion) {
  const text = captions.get(predicate);
  if (!text) {
    // Bound the expanded text too, without clipping an escape token.
    let name = "";
    for (const part of showParts(predicate, 64)) {
      const piece = partsToText([part]);
      if (name.length + piece.length > 144) {
        name += "…";
        break;
      }
      name += piece;
    }
    return name.trim() ? "relates to · " + name.trim() : "relates to";
  }
  // The wire has no count field. A single grouping assertion represents
  // one relationship. A bundle can carry an explicit count in its caption.
  const count = label.startsWith(text) && /^ \([1-9]\d{0,14}\)$/.test(label.slice(text.length));
  if (count) return label;
  return predicate.startsWith("group") ? text + " (1)" : text;
}

// Visibility is enforced by the projection. Object-only provenance joins
// deliberately have no evidence ID. Never synthesize one from the object ID.
function usable(link: EvidenceLink) {
  if (!link.objectId.trim() || !link.kind.trim()) return false;
  return !!link.evidenceId?.trim() || (link.evidenceId === null &&
    ["collection", "finding", "brokered_object"].includes(link.kind));
}

export function presentAssertion(edge: DisplayAssertion): RelationshipPresentation {
  return presentRelationship({ ...edge, label: caption(edge) });
}

// Shared host links have a local, undirected caption but use the same
// certainty and support rules as directed assertions.
export function presentRelationship(edge: Omit<DisplayAssertion, "predicate">): RelationshipPresentation {
  let { evidence, reason } = edge;
  if (!evidence.length || !evidence.every(usable) || reason?.premises.some(p => !usable(p))) {
    evidence = [];
    const explanation = evidenceNotice(reason?.explanation);
    reason = { ruleId: reason?.ruleId ?? "", version: reason?.version ?? "", explanation, premises: [] };
  }
  return { label: edge.label, ...certainty[edge.certainty], evidence, reason };
}

function evidenceNotice(explanation?: string) {
  return [explanation, "Supporting evidence unavailable."].filter(Boolean).join(" ");
}
