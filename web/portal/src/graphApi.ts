import type { GraphDocNode } from "./api";

/** Decimal strings keep ledger revisions exact beyond Number.MAX_SAFE_INTEGER. */
export type Revision = string;
export type Certainty = "observed" | "inferred" | "possible";
export type ReviewState = "unreviewed" | "accepted" | "disputed" | "rejected" | "superseded";

export interface EvidenceLink {
  kind: string;
  objectId: string;
  evidenceId: string | null;
  locator: string | null;
}

export interface GraphTime {
  claimed: string;
  zone: string;
  basis: string;
  bestUtc: string | null;
  earliestUtc: string | null;
  latestUtc: string | null;
  observedAt: string;
  ingestedAt: string;
  precisionNs: string;
}

export interface GraphCoverage {
  sourceId: string;
  state: string;
  reasonCode: string;
  evidence: readonly EvidenceLink[];
}

export interface GraphAssertion {
  id: string;
  sourceId: string;
  targetId: string;
  predicate: string;
  label: string;
  certainty: Certainty;
  review: ReviewState;
  revision: Revision;
  recordedAt: string;
  time: GraphTime;
  evidence: readonly EvidenceLink[];
  reason: {
    ruleId: string;
    version: string;
    explanation: string;
    premises: readonly EvidenceLink[];
  } | null;
}

export interface GraphQuery {
  at?: Revision;
  focusId?: string;
  cursor?: string;
  whole?: boolean;
  limit?: number;
}

export interface GraphProjection {
  revision: Revision;
  scope: string;
  nodes: readonly GraphDocNode[];
  edges: readonly GraphAssertion[];
  coverage: readonly GraphCoverage[];
  caseStatus: string;
  nextCursor: string | null;
  knownFrom: string;
  recordedAt: string;
}

export interface GraphChanges {
  after: Revision;
  through: Revision;
  scope: string;
  reset: boolean;
  upsertNodes: readonly GraphDocNode[];
  upsertEdges: readonly GraphAssertion[];
  removeNodeIds: readonly string[];
  removeEdgeIds: readonly string[];
  coverage: readonly GraphCoverage[];
  caseStatus: string;
}
