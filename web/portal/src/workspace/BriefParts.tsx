import { useRef, useState, type ReactNode } from "react";
import type { BriefPage } from "../route";
import { DataTable, type Column } from "../tables/DataTable";
import { showText } from "../text";
import { Safe } from "../ui";
import { HashChip } from "../uiWork";
import { StatusPill } from "../StatusPill";
import type { Tone } from "../tone";
import type { ClaimView, DeadlineCommand, ExportFormat, ProductView, ReceiptCommand, Ref, ReviewCommand } from "./briefApi";

export const briefViews = {
  claims: { name: "Claim review", empty: "No claims to review." },
  reports: { name: "Reports", empty: "No report drafts available." },
  previews: { name: "Release previews", empty: "No previews available." },
  deadlines: { name: "Notification deadlines", empty: "No deadline data available." },
  history: { name: "Release history", empty: "No issued releases available." },
} satisfies Record<BriefPage, { name: string; empty: string }>;

type WireCode = ProductView["kind" | "draft_mode"] | NonNullable<ProductView["update"]>["entries"][number]["kind"]
  | ClaimView["state"] | ReceiptCommand["status"] | ReviewCommand["action"] | DeadlineCommand["applicability"] | ExportFormat;

// The DTO has closed enums and extensible strings. Keep the known codes explicit,
// and never mistake an unexpected state for a successful review or delivery.
const labels = {
  executive_briefing: "Executive briefing", scheduled_update: "Scheduled update",
  executive_outbrief: "Executive outbrief", medium_outbrief: "Medium outbrief", extreme_outbrief: "Extreme outbrief",
  plain: "Deterministic draft", model_assisted: "Model-assisted draft",
  impact: "Impact", posture: "Current posture", decision: "Decisions", next_update: "Next update",
  changes: "Changes", status: "Current status", blockers: "Blockers", next_due: "Next due",
  milestones: "Milestones", residual_risk: "Residual risk", scope: "Scope", chronology: "Chronology",
  improvement_owners: "Improvement owners", provenance: "Provenance", alternatives: "Alternatives", gaps: "Coverage gaps",
  added: "Added", changed: "Changed", withdrawn: "Withdrawn", corrected: "Corrected",
  accept: "Accept", edit: "Edit", reject: "Reject", checked: "Checked", declined: "Declined", reworded: "Reworded",
  pending: "Pending", accepted: "Accepted", rejected: "Rejected", evidence: "Evidence", judgement: "Judgement",
  uncertain: "Uncertain", reported: "Reported", observed: "Observed", possible: "Possible", inferred: "Inferred", likely: "Likely",
  finding: "Finding", deadline: "Deadline", event: "Event", analyst: "Analyst", source: "Source",
  available: "Available", unavailable: "Unavailable", confirmed: "Confirmed", failed: "Failed", unknown: "Unknown",
  retrieved: "Retrieved", downloaded: "Downloaded", unreported: "Unreported", portal: "Portal", internal: "Internal", txt: "TXT",
  response_notice: "Response notice", follow_up: "Follow-up", initial_notice: "Initial notice",
  gdpr_notice: "GDPR notice", nis2_early: "NIS2 early warning", nis2_notice: "NIS2 notice", nis2_trust_notice: "NIS2 trust service notice",
  nis2_final: "NIS2 final report", nis2_progress: "NIS2 progress report", nis2_after_handling: "NIS2 follow-up after handling",
  nis2_requested: "NIS2 requested report", sec_determination: "SEC materiality determination", sec_filing: "SEC filing",
  sec_delay: "SEC delay", sec_amendment: "SEC amendment", unlikely_risk: "Risk considered unlikely", late_reason: "Reason for delay",
  due: "Due", overdue: "Overdue", estimate: "Estimated", date_only: "Date only", exception: "Exception",
  does_not_apply: "Does not apply", fulfilled: "Fulfilled", applies: "Applies",
  date: "Date only", day: "Day only", exact: "Exact time", range: "Time range", minute: "Nearest minute", second: "Nearest second",
  missing_applicability: "Applicability pending", pending_applicability: "Applicability pending", missing_trigger: "Trigger not recorded",
  incomplete_bounds: "Trigger time is incomplete", confirmation_required: "Confirmation required",
  insufficient_precision: "Trigger time is too imprecise", missing_timezone: "Time zone unknown",
  ambiguous_time: "Local time is ambiguous", missing_calendar: "Calendar missing", calendar_exhausted: "Beyond calendar coverage",
  missing_cutoff: "Cutoff time unknown", trigger_range: "Trigger time is a range", deadline_elapsed: "The deadline has passed.",
} satisfies Record<WireCode, string> & Record<string, string>;

export function briefLabel(code: string): string | undefined {
  return Object.hasOwn(labels, code) ? labels[code as keyof typeof labels] : undefined;
}

export function words(code: string) {
  return briefLabel(code) ?? (/^[a-z][a-z0-9_-]*$/.test(code)
    ? code[0].toUpperCase() + code.slice(1).replace(/[_-]+/g, " ") : code);
}

const tones: Partial<Record<keyof typeof labels, Tone>> = {
  pending: "wait", accepted: "ok", rejected: "bad", overdue: "bad", due: "wait", estimate: "wait", date_only: "wait",
  fulfilled: "ok", exception: "wait", available: "active", confirmed: "ok", failed: "bad", unavailable: "bad",
  retrieved: "ok", downloaded: "ok", unknown: "wait",
};

export function Badge({ code }: { code: string }) {
  const label = briefLabel(code);
  const tone = label && tones[code as keyof typeof labels] || "neutral";
  return <StatusPill info={{ tone, label: label || "Unrecognized state" }} />;
}

export function Id({ value, name }: { value: string; name: string }) {
  return <HashChip hash={value} name={name + " ID"} identifier />;
}

export type OpenSupport = (ref: Ref) => void;
export type Citation = { content: ReactNode; close: () => void };
export function SupportButton({ refValue, openSupport, number = 1 }: { refValue: Ref; openSupport: OpenSupport; number?: number }) {
  return <button type="button" className="linkish" onClick={() => openSupport(refValue)}>
    Open {briefLabel(refValue.kind)?.toLowerCase() ?? "reference"} {number}
  </button>;
}

export function BriefState({ page, state }: { page: BriefPage; state: "empty" | "loading" | "error" | "denied" }) {
  const { name, empty } = briefViews[page];
  return <div className="brief-state" role={state === "denied" || state === "error" ? "alert" : "status"}>
    <h2>{name}</h2>
    <p>{state === "empty" ? empty : state === "loading" ? "Loading…" : state === "denied"
      ? "You do not have access to this view or it is no longer available."
      : "This view could not be loaded. Refresh briefs to try again."}</p>
  </div>;
}

type ListProps<T> = {
  page: BriefPage; rows: T[]; columns: Column<T>[]; rowKey: (row: T) => string; text: (row: T) => string;
  children: (row: T) => ReactNode; tools?: ReactNode; onChange?: () => void; citation?: Citation;
};

export function BriefList<T>({ page, rows, columns, rowKey, text, children, tools, onChange, citation }: ListProps<T>) {
  const [selection, setSelection] = useState<string>();
  const inspector = useRef<HTMLElement>(null);
  const name = briefViews[page].name;
  const row = rows.find(r => rowKey(r) === selection) ?? rows[0];
  if (!row) return <BriefState page={page} state="empty" />;
  const key = rowKey(row);
  return <div className="brief-split">
    <DataTable label={name} rows={rows} columns={columns} rowKey={rowKey} text={text} tools={tools}
      empty={briefViews[page].empty} selectedKey={key} onSelect={(r, { open }) => {
        if (rowKey(r) !== key) {
          citation?.close();
          onChange?.();
          setSelection(rowKey(r));
          if (inspector.current) inspector.current.scrollTop = 0;
        }
        if (open) inspector.current?.focus();
      }} />
    <aside className="brief-inspector" ref={inspector} aria-label={showText(name + " details")} tabIndex={-1}>
      {citation?.content}
      <div key={key}>{children(row)}</div>
    </aside>
  </div>;
}

export function BriefHead({ kind, name, children }: { kind: string; name: string; children?: ReactNode }) {
  return <header className="insp-head">
    <div className="insp-kind">{kind}</div>
    <h2 className="insp-name"><Safe text={name} /></h2>
    <div className="insp-meta">{children}</div>
  </header>;
}
