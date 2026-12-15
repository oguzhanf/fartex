// Provisional wire contract, awaiting owner. Only the TXT fixture is enabled.
export type Revision = string;
export type ProductKind = "executive_briefing" | "scheduled_update" |
  "executive_outbrief" | "medium_outbrief" | "extreme_outbrief";
export type ExportFormat = "txt";
export type ClaimIdentity = { id: string; revision: Revision };
export type RecordKey = { case_id: string; revision: Revision; digest: string };
export type Ref = { kind: string; id: string; revision: Revision; digest: string; locator: "" };
export type ReviewCommand = {
  claim_id: string; expected_work_revision: Revision; expected_claim_revision: Revision;
  action: "accept" | "edit" | "reject"; reason_code: string;
  checked_support: Ref[]; replacement?: DraftClaimInput;
};
export type DraftClaimInput = {
  text: string; qualifiers: string[]; certainty: string; support: Ref[];
  contrary: Ref[]; judgement_id?: string;
};
export type PromoteCommand = { expected_work_revision: Revision; expected_record_revision: Revision };
export type PreviewRequest = { record: RecordKey; kind: ProductKind; audience_id: string; formats: ExportFormat[] };
export type ApproveCommand = { preview_id: string; expected_version: Revision; expected_binding_digest: string };
export type JudgementCommand = {
  claim_id: string; expected_work_revision: Revision; claim_revision: Revision;
  rationale: string; certainty: string; support: Ref[];
};
export type TimeRange = { earliest: string | null; latest: string | null; zone: string; original_offset: string; precision: string };
export type RuleRef = { id: string; revision: Revision };
export type TriggerCommand = { kind: string; at: TimeRange; basis: Ref; supersedes_id?: string };
export type TriggerView = TriggerCommand & { id: string; recorded_at: string };
export type DeadlineCommand = {
  decision_id: string; applicability: "pending" | "applies" | "does_not_apply";
  exception_code?: string; rule: RuleRef; trigger_id?: string; supersedes_id?: string;
};
export type DeadlineView = {
  id: string; rule: RuleRef; trigger_id?: string; decision_id: string; state: string;
  reason_code: string; supersedes_id?: string; due: TimeRange; due_date?: string;
  latest_due_date?: string; calendar_revision: string; tz_revision: string;
};
export type ScheduleCommand = {
  expected_revision: Revision; audience_id: string; audience_revision: Revision;
  starts_at: string; first_after_seconds: number; every_seconds: number; enabled: boolean;
};
export type ScheduleView = Omit<ScheduleCommand, "expected_revision"> & {
  id: string; revision: Revision; next_due_at?: string; missed_slots: number;
};
export type ReceiptCommand = {
  recipient_id: string; channel: string; status: "confirmed" | "failed" | "unknown";
  idempotency_key: string; at: string; basis?: Ref;
};
export type ClaimView = ClaimIdentity & DraftClaimInput & {
  state: "pending" | "accepted" | "rejected"; allowed_actions: ReviewCommand["action"][];
};
export type ArtifactRef = {
  format: ExportFormat; content_digest: string; byte_digest: string; renderer_revision: string; size: number;
};
export type ProductView = {
  record: RecordKey; kind: ProductKind; cutoff: string; digest: string;
  template_revision: string; draft_mode: "plain" | "model_assisted";
  sections: { code: string; claims: ClaimView[] }[];
  update?: { previous_release_id?: string; next_due: string; entries: {
    kind: "added" | "changed" | "withdrawn" | "corrected";
    before?: ClaimIdentity; after?: ClaimIdentity; reason?: ClaimIdentity;
  }[] };
};
export type AudienceView = {
  id: string; revision: Revision; handling: string; channel: string;
  recipients: { id: string; display: string }[];
};
export type ReleasePreview = {
  id: string; version: Revision; binding_digest: string; expires_at: string;
  view: ProductView; audience: AudienceView; artifacts: ArtifactRef[]; can_approve: boolean;
};
export type ReleaseView = {
  id: string; version: Revision; view: ProductView; artifacts: ArtifactRef[]; issued_at: string;
  decision_id: string; approver_id: string; released_by: string; binding_digest: string;
  audience: AudienceView; supersedes_id?: string; delivery: { recipient_id: string; state: string }[];
};
export type BriefsView = {
  work_revision: Revision; record?: RecordKey; claims: ClaimView[]; products: ProductView[];
  audiences: AudienceView[]; previews: ReleasePreview[]; releases: ReleaseView[]; schedules: ScheduleView[]; deadlines: DeadlineView[];
};
export type BriefFileUrl = `/api/v1/cases/${string}/briefs/releases/${string}/files/${ExportFormat}`;
export type CitationView = { text: string };

export interface BriefApi {
  list(caseId: string): Promise<BriefsView>;
  citation(caseId: string, ref: Pick<Ref, "kind" | "id" | "revision" | "digest">): Promise<CitationView>;
  review(caseId: string, input: ReviewCommand): Promise<{ work_revision: Revision }>;
  judgement(caseId: string, input: JudgementCommand): Promise<Ref>;
  promote(caseId: string, input: PromoteCommand): Promise<{ key: RecordKey }>;
  preview(caseId: string, input: PreviewRequest): Promise<ReleasePreview>;
  approve(caseId: string, input: ApproveCommand): Promise<ReleaseView>;
  fileUrl(caseId: string, releaseId: string, format: ExportFormat): BriefFileUrl;
  schedule(caseId: string, scheduleId: string, input: ScheduleCommand): Promise<ScheduleView>;
  trigger(caseId: string, input: TriggerCommand): Promise<TriggerView>;
  deadline(caseId: string, input: DeadlineCommand): Promise<DeadlineView>;
  receipt(caseId: string, releaseId: string, input: ReceiptCommand): Promise<void>;
}
