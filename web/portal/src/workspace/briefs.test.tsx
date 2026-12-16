import { renderToStaticMarkup as render } from "react-dom/server";
import { expect, it, vi } from "vitest";
import type { BriefsView, ClaimView, ProductKind, Ref, ReleasePreview, ReleaseView } from "./briefApi";
import { BriefReview, SupportButton, reviewCommand } from "./BriefReview";
import { BriefRelease, ReleaseDetails, approvalFor } from "./BriefRelease";
import { BriefReports } from "./BriefReports";
import { NotificationDeadlines, byUrgency } from "./NotificationDeadlines";
import { readCitation } from "./BriefsPanel";
import { briefLabel, Id } from "./BriefParts";

const evidence: Ref = { kind: "evidence", id: "sample", revision: "7", digest: "e".repeat(64), locator: "" };
const judgement: Ref = { ...evidence, kind: "judgement", id: "assessment", digest: "a".repeat(64) };
const claim: ClaimView = {
  id: "shared-claim", revision: "2", text: "Service delays", qualifiers: ["Extent uncertain"],
  certainty: "possible", state: "pending", support: [evidence], contrary: [], allowed_actions: ["edit", "reject", "accept"],
};
const record = { case_id: "example", revision: "92", digest: "d".repeat(64) };
const kinds: ProductKind[] = ["executive_briefing", "scheduled_update", "executive_outbrief", "medium_outbrief", "extreme_outbrief"];
const products: BriefsView["products"] = kinds.map(kind => ({
  record, kind, cutoff: "2026-01-04T00:00:00Z", template_revision: "8", digest: "c".repeat(64),
  draft_mode: "plain", sections: [{ code: "impact", claims: [{ ...claim, state: "accepted", allowed_actions: [] }] }],
  update: kind === "scheduled_update" ? {
    previous_release_id: "prior-issue", next_due: "2026-01-04T03:00:00Z",
    entries: [{ kind: "corrected", before: { id: "old-claim", revision: "1" }, after: claim }],
  } : undefined,
}));
const preview: ReleasePreview = {
  id: "staged", version: "9007199254740993", binding_digest: "b".repeat(64), expires_at: "2099-02-01T00:00:00Z",
  view: products[0], can_approve: true,
  audience: { id: "executives", revision: "9", channel: "portal", handling: "internal", recipients: [{ id: "recipient", display: "Director" }] },
  artifacts: [{ format: "txt", content_digest: "f".repeat(64), byte_digest: "0".repeat(64), renderer_revision: "1", size: 42 }],
};
const release: ReleaseView = {
  ...preview, id: "issued", issued_at: "2026-01-04T00:30:00Z", supersedes_id: "earlier-release",
  decision_id: "decision", approver_id: "approver", released_by: "issuer", delivery: [{ recipient_id: "recipient", state: "unknown" }],
};
const view: BriefsView = {
  work_revision: "123", record, claims: [claim, { ...claim, id: "other", state: "rejected" },
    { ...claim, id: "accepted", state: "accepted", support: [judgement], judgement_id: judgement.id }],
  products, audiences: [preview.audience], previews: [preview], releases: [release], schedules: [], deadlines: [],
};

it("M7 shows the reviewed certainty in claims and reports and preserves it on text edits", () => {
  for (const [certainty, label] of [["uncertain", "Uncertain"], ["reported", "Reported"], ["confirmed", "Confirmed"], ["judgement", "Judgement"]]) {
    const item = { ...claim, certainty };
    expect(briefLabel(certainty)).toBe(label);
    expect(render(<BriefReview view={{ ...view, claims: [item] }} decide={vi.fn()} openSupport={vi.fn()} />)).toContain(label);
    const product = { ...products[0], sections: [{ code: "impact", claims: [item] }] };
    expect(render(<BriefReports products={[product]} schedules={[]} openSupport={vi.fn()} />)).toContain(label);
    if (certainty !== "judgement") expect(reviewCommand(view, item, "edit", "Changed").replacement?.certainty).toBe(certainty);
  }
});

it("M7 reviews each claim with scoped support and invalidates an edited approval", async () => {
  const markup = render(<BriefReview view={view} decide={vi.fn()} openSupport={vi.fn()} />);
  for (const label of ["Pending", "Edited", "Accepted", "Rejected", "Possible", "Extent uncertain", "Open evidence"]) {
    expect(markup.replace(/<[^>]+>/g, "")).toContain(label);
  }
  expect(render(<BriefReview view={{ ...view, claims: [view.claims[2]] }} decide={vi.fn()} openSupport={vi.fn()} />)).toContain("Open judgement");
  const citation = vi.fn(async () => ({ text: "Visible support" }));
  for (const ref of [evidence, judgement]) {
    const openSupport = (r: Ref) => readCitation({ citation }, record.case_id, r);
    await SupportButton({ refValue: ref, openSupport }).props.onClick();
    expect(citation).toHaveBeenLastCalledWith("example", { kind: ref.kind, id: ref.id, revision: ref.revision, digest: ref.digest });
  }
  expect(citation).toHaveBeenCalledTimes(2);
  expect(reviewCommand(view, claim, "edit", "Changed")).toMatchObject({
    expected_work_revision: "123", expected_claim_revision: "2", claim_id: claim.id, action: "edit",
    replacement: { text: "Changed", qualifiers: claim.qualifiers, support: [evidence] },
  });
  expect(reviewCommand(view, { ...claim, contrary: [judgement] }, "accept").checked_support).toEqual([evidence, judgement]);
  expect(render(<BriefReview view={{ ...view, claims: [{ ...claim, allowed_actions: [] }] }} decide={vi.fn()} openSupport={vi.fn()} />))
    .not.toMatch(/>Accept<|>Edit<|>Reject</);
  const details = render(<ReleaseDetails item={preview} />);
  expect(details).toContain('aria-label="Copy preview version"');
  expect(details).toContain("900719…740993");
  const visible = details.replace(/<details.*?<\/details>/gs, "").replace(/<[^>]+>/g, "");
  expect(visible.match(/Executive briefing/g)).toHaveLength(1);
  expect(visible).not.toContain(preview.version);
  const longClaim = { ...claim, text: "A".repeat(4096) + "Visible tail" };
  expect(render(<ReleaseDetails item={{ ...preview, view: { ...preview.view,
    sections: [{ code: "impact", claims: [longClaim] }] } }} />)).toContain("Visible tail");
  for (const value of [preview.binding_digest, preview.version, preview.expires_at, "Director", "portal", "TXT", "0".repeat(64), "f".repeat(64)]) {
    expect(details).toContain(value);
  }
  const approve = vi.fn(async () => release);
  expect(render(<BriefRelease preview={preview} accessEpoch="one" current={false} approve={approve} />)).not.toContain("Review preview");
  const current = { preview, accessEpoch: "one", workRevision: "123", current: true };
  for (const change of [{ accessEpoch: "two" }, { workRevision: "124" }, { current: false },
    { preview: { ...preview, can_approve: false } }, { preview: { ...preview, binding_digest: "other" } },
    { preview: { ...preview, version: "2" } }, { preview: { ...preview, expires_at: "2020-01-01T00:00:00Z" } }]) {
    const gate = approvalFor(current);
    expect(gate.matches({ ...current, ...change })).toBe(false);
    await gate.submit({ ...current, ...change }, approve);
  }
  expect(approve).not.toHaveBeenCalled();
  const gate = approvalFor(current);
  await Promise.all([gate.submit(current, approve), gate.submit(current, approve)]);
  expect(approve).toHaveBeenCalledTimes(1);
  expect(approve).toHaveBeenCalledWith({ preview_id: "staged", expected_version: "9007199254740993", expected_binding_digest: "b".repeat(64) });
});

it("M7 explains disabled Accept until every current reference has opened", () => {
  const review = (checked: Ref[], support: Ref[] = [evidence]) => render(<BriefReview
    view={{ ...view, claims: [{ ...claim, support, contrary: [judgement] }] }} checked={checked}
    openSupport={vi.fn()} decide={vi.fn()} />);
  for (const checked of [[], [evidence], [judgement], [evidence, { ...judgement, digest: evidence.digest }],
    [judgement, { ...evidence, revision: "8" }]]) {
    const html = review(checked);
    expect(html).toMatch(/<button[^>]*disabled=""[^>]*aria-describedby="accept-reason"[^>]*>Accept/);
    expect(html).toContain("Open all supporting and contrary evidence before accepting.");
  }
  expect(review([judgement, evidence])).toMatch(/<button[^>]*class="btn primary" aria-describedby="accept-reason">Accept/);
  expect(review([judgement], [])).toContain("A supporting reference is required");
});

it("M7 requires explicit human labels for every known wire code", () => {
  // Exercise the actual fixture codes as well as string fields outside the
  // TypeScript enums, so a newly introduced fixture value needs a label too.
  const claimCodes = (c: ClaimView) => [c.state, c.certainty, ...c.allowed_actions, ...[...c.support, ...c.contrary].map(r => r.kind)];
  const expected = [
    ...view.claims.flatMap(claimCodes),
    ...view.products.flatMap(p => [p.kind, p.draft_mode, ...p.sections.flatMap(s => [s.code, ...s.claims.flatMap(claimCodes)]),
      ...(p.update?.entries ?? []).map(e => e.kind)]),
    ...[...view.previews, ...view.releases].flatMap(r => [r.audience.channel, r.audience.handling, ...r.artifacts.map(a => a.format)]),
    ...view.releases.flatMap(r => r.delivery.map(d => d.state)),
    "accept", "reject", "edit", "declined", "checked", "reworded", "downloaded", "unreported", "applies", "minute", "second",
    ...kinds, "plain", "model_assisted", "added", "changed", "withdrawn", "corrected",
    "impact", "posture", "decision", "next_update", "changes", "status", "blockers", "next_due", "milestones",
    "residual_risk", "scope", "chronology", "improvement_owners", "provenance", "alternatives", "gaps",
    "evidence", "judgement", "observed", "reported", "possible", "inferred", "portal", "internal", "txt",
    "unknown", "available", "unavailable", "confirmed", "failed", "pending", "accepted", "rejected",
    "overdue", "due", "estimate", "date_only", "exception", "does_not_apply", "fulfilled", "day", "date", "range", "exact",
    "deadline_elapsed", "pending_applicability", "trigger_range", "missing_applicability", "missing_trigger",
    "incomplete_bounds", "confirmation_required", "insufficient_precision", "missing_timezone", "ambiguous_time",
    "missing_calendar", "calendar_exhausted", "missing_cutoff", "unlikely_risk", "late_reason", "response_notice",
    "follow_up", "initial_notice", "gdpr_notice", "nis2_early", "nis2_notice", "nis2_trust_notice", "nis2_final",
    "nis2_progress", "nis2_after_handling", "nis2_requested", "sec_determination", "sec_filing", "sec_delay", "sec_amendment",
  ];
  for (const code of expected) {
    expect(briefLabel(code), code).toMatch(/^[A-Z][^_]+$/);
    expect(briefLabel(code), code).not.toBe(code);
  }
  for (const code of ["new_unmapped_code", "constructor", "__proto__"]) expect(briefLabel(code)).toBeUndefined();
});

it("M7 keeps the full raw projection, distinct opaque IDs and safe copy actions", () => {
  const id = "00000000-0000-4000-8000-000000000047";
  const html = render(<BriefReview view={{ ...view, claims: [{ ...claim, id, text: "x".repeat(4096) + "Full ending" }] }}
    openSupport={vi.fn()} decide={vi.fn()} />);
  const raw = html.slice(html.indexOf('<pre class="raw-block'));
  expect(raw).toContain("Full ending");
  expect(raw).toContain(id);
  expect(raw).toContain(view.work_revision);
  expect(html).toContain("000000…000047");
  expect(html).toContain("Copy claim ID");
  expect(render(<Id name="claim" value="invalid\u202E" />)).not.toContain("<button");
});

it("M7 shows all product depths, issued delta baseline and uncertain deadlines", () => {
  const reports = render(<BriefReports products={products} schedules={[]} openSupport={vi.fn()} />);
  for (const name of ["Executive briefing", "Scheduled update", "Executive outbrief", "Medium outbrief", "Extreme outbrief",
    "Extent uncertain", "Possible", "Open evidence", "2026-01-04 00:00:00 UTC", "Deterministic"]) expect(reports).toContain(name);
  expect(reports.match(/class="brief-product"/g)).toHaveLength(1);
  expect(reports).not.toContain("prior-issue");
  for (const product of products) {
    const article = render(<BriefReports products={[product]} schedules={[]} openSupport={vi.fn()} />);
    for (const value of ["shared-claim", "Extent uncertain", "Possible", "Open evidence"]) expect(article).toContain(value);
  }
  const delta = render(<BriefReports products={[products[1]]} schedules={[]} openSupport={vi.fn()} />);
  for (const value of ["prior-issue", "Corrected", "old-claim", "2026-01-04 03:00:00 UTC"]) expect(delta).toContain(value);
  const history = render(<ReleaseDetails item={release} />);
  for (const label of ["earlier-release", "Unknown", "Director", "approver", "Copy release ID"]) expect(history).toContain(label);
  expect(history.replace(/<details.*?<\/details>/gs, "").replace(/<[^>]+>/g, "")).not.toMatch(/[a-f0-9]{64}|9007199254740993/);
});

it("M7 sorts server urgency before due time, keeping ranges, date-only values and uncertainty", () => {
  const lane = { id: "pending", rule: { id: "initial_notice", revision: "9" }, decision_id: "decision", state: "pending",
    reason_code: "pending_applicability", calendar_revision: "1", tz_revision: "2",
    due: { earliest: null, latest: null, zone: "Pacific/Auckland", original_offset: "+13:00", precision: "unknown" } };
  const interval = { ...lane, id: "interval", state: "estimate", reason_code: "trigger_range", supersedes_id: "prior-clock",
    due: { ...lane.due, precision: "range", earliest: "2026-03-01T01:00:00Z", latest: "2026-03-01T02:00:00Z" } };
  const days = { ...lane, id: "days", state: "date_only", due_date: "2026-02-03", latest_due_date: "2026-02-04" };
  const late = { ...interval, id: "late", state: "overdue", reason_code: "deadline_elapsed" };
  const earlier = { ...interval, id: "earlier", due: { ...interval.due, earliest: "2026-02-27T01:00:00Z" } };
  const rows = [lane, interval, late, earlier, { ...lane, id: "closed", state: "fulfilled" }];
  expect([...rows].sort(byUrgency).map(r => r.id)).toEqual(["late", "earlier", "interval", "pending", "closed"]);
  const clocks = render(<NotificationDeadlines deadlines={rows} />);
  for (const value of ["tracking aid", "Overdue", "The deadline has passed.", "Pacific/Auckland", "+13:00", "prior-clock",
    "Due between 2026-03-01 14:00:00 and 15:00:00", "2026-03-01 14:00–15:00"]) expect(clocks).toContain(value);
  expect(render(<NotificationDeadlines deadlines={[lane]} />)).toContain("Due time not yet determined");
  expect(render(<NotificationDeadlines deadlines={[earlier]} />)).toContain("Due between 2026-02-27 14:00:00 and 2026-03-01 15:00:00");
  const dates = render(<NotificationDeadlines deadlines={[days]} />);
  expect(dates).toContain("Due between 2026-02-03 and 2026-02-04");
  expect(dates).not.toContain("2026-02-03T");
});

it("M7 renders hostile brief fields as inert text", () => {
  const hostile = '<img src=x onerror=alert(1)><a href="https://invalid.example">click</a>\u202E';
  const product = { ...products[0], sections: [{ code: hostile, claims: [{ ...claim, text: hostile, qualifiers: [hostile] }] }] };
  const markup = render(<>
    <BriefReview view={{ ...view, claims: [{ ...claim, text: hostile }] }} decide={vi.fn()} openSupport={vi.fn()} />
    <BriefReports products={[product]} schedules={[]} openSupport={vi.fn()} />
    <ReleaseDetails item={{ ...preview, view: product, audience: { ...preview.audience, handling: hostile } }} />
  </>);
  expect(markup).toContain("&lt;img");
  expect(markup.match(/class="esc">U\+202E/g)?.length).toBeGreaterThanOrEqual(8);
  expect(markup).not.toMatch(/\u202E|<(?:img|a|iframe|script)\b/i);
});
