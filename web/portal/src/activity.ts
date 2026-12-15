/** The activity list of a case, built from the lists the API gives. */
import type { CaseItem, Collection, EvidenceItem, Finding } from "./api";
import { collectionTone, severityTone, type ToneInfo } from "./tone";
import { concatParts, partsToText, showParts, type TextPart } from "./text";
import type { NodeKind } from "./graph/model";
import type { GuidedJob } from "./workspace/reachAccess";
import { coverageLabel, reachState, reachTone } from "./workspace/reachPresentation";

export interface Selection {
  /** A node of the graph, or `run`: one investigation of the AI model, which the graph does not show. */
  kind: Exclude<NodeKind, "group"> | "run";
  id: string;
}

export interface ActivityRow {
  id: string;
  at: string;
  /** What happened, as plain text with names already escaped (`[U+202E]`): for filtering and sorting. */
  text: string;
  /** The same words as parts, so that each escape shows as a token. */
  parts: TextPart[];
  tone: ToneInfo;
  selection: Selection;
}

export interface ActivityInput {
  kase: CaseItem | null;
  collections: Collection[];
  evidence: EvidenceItem[];
  findings: Finding[];
  guided?: GuidedJob[];
}

const MAX_ROWS = 300;
const NEUTRAL: ToneInfo = { tone: "neutral", label: "" };

/** A row from strings and parts. */
const row = (r: Omit<ActivityRow, "text" | "parts">, ...pieces: (string | readonly TextPart[])[]): ActivityRow => {
  const parts = concatParts(...pieces);
  return { ...r, text: partsToText(parts), parts };
};

export function buildActivity({ kase, collections, evidence, findings, guided = [] }: ActivityInput): ActivityRow[] {
  if (!kase) return [];
  const rows: ActivityRow[] = [
    row({ id: `case:${kase.id}:opened`, at: kase.created_at, tone: NEUTRAL, selection: { kind: "case", id: kase.id } }, "Case ", showParts(kase.ref, 40), " opened"),
  ];
  for (const c of collections) {
    const host = showParts(c.endpoint_hostname || c.endpoint_id, 60);
    rows.push(row({ id: `collection:${c.id}:requested`, at: c.requested_at, tone: NEUTRAL, selection: { kind: "collection", id: c.id } }, "Collection ", showParts(c.profile, 40), " requested on ", host));
    if (c.finished_at) {
      const tone = collectionTone(c.status);
      rows.push(row({ id: `collection:${c.id}:finished`, at: c.finished_at, tone, selection: { kind: "collection", id: c.id } }, "Collection on ", host, `: ${tone.label}`));
    }
  }
  // The guided API supplies the request time and current state, not a completion timestamp.
  for (const { id, request } of guided) {
    const state = reachState(request, new Date());
    const tone = reachTone(state);
    const count = request.evidence.length;
    const coverage = state === "done" || state === "running" || (state === "revoked" && count > 0) ? coverageLabel(request) : "";
    const summary = ["Guided", coverage, count ? `${count} verified` : ""].filter(Boolean).join(" · ");
    rows.push(row({ id: `guided:${id}`, at: request.at, tone, selection: { kind: "collection", id } },
      `${summary} · `, showParts(request.scope.target_id || request.scope.source, 60)));
  }
  for (const e of evidence) {
    rows.push(row({ id: `evidence:${e.id}:added`, at: e.added_at, tone: NEUTRAL, selection: { kind: "evidence", id: e.id } }, "Evidence added: ", showParts(e.original_name, 80)));
  }
  for (const f of findings) {
    rows.push(row({ id: `finding:${f.id}:recorded`, at: f.created_at, tone: severityTone(f.severity), selection: { kind: "finding", id: f.id } }, "Finding recorded: ", showParts(f.title, 80)));
  }
  return rows
    .sort((a, b) => {
      const d = Date.parse(b.at) - Date.parse(a.at);
      return d !== 0 && !Number.isNaN(d) ? d : a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
    })
    .slice(0, MAX_ROWS);
}
