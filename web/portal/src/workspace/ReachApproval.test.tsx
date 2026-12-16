import { Children, isValidElement, type ReactNode } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { ReachDecision, ReachRequest } from "../api";
import { buildActivity } from "../activity";
import { collectionColumns, evidenceColumns } from "./tables";
import { SseParser } from "../events";
import { guidedRows, reachAccessDenied, reachNotice, withoutRevokedReach } from "./reachAccess";
import { createReachApi } from "./reachApi";
import { ReachApproval, ReachDecisionActions, ReachRequestDetails } from "./ReachApproval";
import { coverageSummary, gapWords, previewIsCurrent, reachState, reachStateWords } from "./reachPresentation";
import { ALL_REFRESH, planFor } from "./refreshPlan";

const caseId = "00000000-0000-4000-8000-000000000001";
const requestId = "00000000-0000-4000-8000-000000000002";
const evidenceId = "00000000-0000-4000-8000-000000000003";
const window_start = "2026-12-13T12:30:00Z";
const window_end = "2026-12-13T13:00:00Z";
const expires_at = "2026-12-13T14:00:00Z";
const now = new Date("2026-12-13T13:05:00Z");

const pending: ReachRequest = {
  id: requestId,
  revision: 1,
  case_id: caseId,
  requester_id: "00000000-0000-4000-8000-000000000004",
  run_id: null,
  collection_id: null,
  state: "pending",
  at: "2026-12-13T13:01:00Z",
  scope: {
    target_id: "fixture-target",
    target_revision: 1,
    profile_id: "brokered:fixture-logs",
    profile_revision: 1,
    policy_revision: 1,
    operation: "read",
    purpose: "investigate",
    source: "Fixture logs",
    boundary: "Fixture log stream",
    window_start,
    window_end,
    expires_at,
    limits: { requests: 3, pages: 3, objects: 3, bytes: 4096, deadline_ns: 1e9, concurrent: 1 },
  },
  source_owner: "Fixture owner",
  reason: "Inspect fixture records",
  can_approve: true,
  can_deny: true,
  can_revoke: false,
  impact: "Collection can add source audit entries or load.",
  stop_behavior: "Stopping blocks further reads. An admitted read can still have effects. Preserved evidence remains.",
  job_status: null,
  outcome: null,
  coverage: null,
  evidence: [],
};

describe("guided results in the case workspace", () => {
  const finished: ReachRequest = {
    ...pending, state: "approved", collection_id: "job-1", job_status: "done", outcome: "partial",
    coverage: { state: "partial", window_start, window_end, gaps: [{ reason: "retention", window_start, window_end }] },
    evidence: [{ id: evidenceId, size_bytes: 201 }],
  };
  const ctx = { collections: [], fresh: new Set<string>(), onSelect: vi.fn() };
  const kase = { id: caseId, ref: "C-1", status: "open" as const, title: "Fixture", created_at: window_start };
  it("counts the guided job and verified receipt, without inventing an endpoint or file metadata", () => {
    const guided = guidedRows(caseId, [pending, finished]);
    expect(guided.collections.map((r) => r.id)).toEqual(["job-1"]);
    expect(guided.evidence.map((r) => r.id)).toEqual([evidenceId]);
    const jobs = renderToStaticMarkup(<>{collectionColumns(ctx).map((c) => <span key={c.key}>{c.render(guided.collections[0])}</span>)}</>);
    expect(jobs).toContain("Fixture logs");
    expect(jobs).toContain("Done");
    expect(jobs).toContain("Partial coverage");
    expect(jobs).toContain("Outside source retention");
    const items = renderToStaticMarkup(<>{evidenceColumns(ctx).map((c) => <span key={c.key}>{c.render(guided.evidence[0])}</span>)}</>);
    expect(items).toContain("Verified collection item");
    expect(items).toContain("201 B");
    expect(items).not.toMatch(/Added by hand|SHA-256/);
  });
  it("shows current status at request time with a selectable link to the guided job", () => {
    const guided = guidedRows(caseId, [{ ...finished, scope: { ...finished.scope, target_id: "fixture-partial" } }]);
    const rows = buildActivity({ kase, collections: [], findings: [], evidence: [], guided: guided.collections });
    expect(rows).toHaveLength(2);
    expect(rows[0]).toMatchObject({ at: finished.at, selection: { kind: "collection", id: "job-1" } });
    expect(rows[0].tone.label).toBe("Done");
    expect(rows[0].text).toBe("Guided · Partial coverage · 1 verified · fixture-partial");
    expect(coverageSummary(finished)).toBe("Partial coverage · Outside source retention");
  });
  it("does not call a revocation a source failure or repeat the state pill", () => {
    const revoked: ReachRequest = { ...pending, state: "revoked", collection_id: "job-2", job_status: "failed",
      scope: { ...pending.scope, target_id: "fixture-cancel" } };
    const guided = guidedRows(caseId, [revoked]);
    const [activity] = buildActivity({ kase, collections: [], findings: [], evidence: [], guided: guided.collections });
    expect(activity.tone.label).toBe("Revoked");
    expect(activity.text).toBe("Guided · fixture-cancel");
    expect(coverageSummary(revoked)).toBe("");
  });
  it("drops results from another case, a revoked request or withdrawn access", () => {
    for (const rows of [[{ ...finished, case_id: "other" }], withoutRevokedReach([finished], finished.id), null]) {
      expect(guidedRows(caseId, rows)).toEqual({ collections: [], evidence: [] });
    }
  });
});

type ButtonProps = {
  children: ReactNode;
  onClick: () => void;
  disabled?: boolean;
  "aria-expanded"?: boolean;
  "aria-controls"?: string;
};

function actionButtons(tree: ReactNode): ButtonProps[] {
  return Children.toArray(tree).flatMap((node) => {
    if (!isValidElement<ButtonProps>(node)) return [];
    return node.type === "button" ? [node.props] : actionButtons(node.props.children);
  });
}

describe("collection approval", () => {
  it("shows restored requests as cancelled even after expiry, without offering a decision", () => {
    const request: ReachRequest = { ...pending, state: "cancelled", can_approve: false, can_deny: false };
    const label = "Cancelled after restore — request again";
    expect(reachStateWords(reachState(request, new Date(expires_at)))).toBe(label);
    const html = renderToStaticMarkup(
      <ReachApproval caseId={caseId} caseOpen operatorId={request.requester_id} request={request} stale={false}
        accessEpoch={1} previewGuard={() => ({ epoch: 1, blocked: false })}
        onRefresh={vi.fn()} onChange={vi.fn()} onEvidence={vi.fn()} />,
    );
    expect(html).toContain(label);
    expect(html).toContain('data-tone="neutral"');
    expect(html).not.toMatch(/Approve|Deny|Revoke|Review decision|role="alert"|failed/i);
  });
  it("M2 stale preview requires a new decision", async () => {
    let preview = { id: pending.id, revision: pending.revision, epoch: 1 };
    let current = pending;
    let epoch = 1;
    let confirming: ReachDecision | null = null;
    const changed: ReachRequest = { ...pending, revision: 2, scope: { ...pending.scope, target_revision: 2 } };
    const [update] = new SseParser().feed(`id: 31\nevent: reach.updated\ndata: ${JSON.stringify({ request_id: requestId, collection_id: null, state: "pending" })}\n\n`);
    expect(planFor(update.type)).toMatchObject({ reach: true });
    expect(ALL_REFRESH).toMatchObject({ reach: true });
    const fetchFn = vi.fn(async (_url: RequestInfo | URL, init?: RequestInit) => init?.method === "POST"
      ? Response.json({ ...changed, state: "approved" })
      : Response.json({ items: [changed] }));
    const api = createReachApi({ fetchFn });
    let approval: Promise<ReachRequest> | undefined;
    const actions = () => ReachDecisionActions({
      actions: ["approve", "deny"],
      canAct: () => previewIsCurrent(preview, current, epoch),
      confirming,
      busy: false,
      confirmId: "fixture-confirm",
      onAsk: (decision) => { confirming = decision; },
      onConfirm: () => {
        if (confirming && previewIsCurrent(preview, current, epoch)) {
          approval = api.decideReachRequest(caseId, preview.id, confirming, preview.revision);
        }
      },
      onCancel: () => { confirming = null; },
    });

    function button(label: string) {
      const found = actionButtons(actions()).find(({ children }) => children === label);
      if (!found) throw new Error(`Missing action: ${label}`);
      return found;
    }

    expect(button("Approve")["aria-expanded"]).toBe(false);
    button("Approve").onClick();
    expect(button("Approve")["aria-expanded"]).toBe(true);
    expect(button("Approve")["aria-controls"]).toBe("fixture-confirm");
    expect(renderToStaticMarkup(actions())).toContain('aria-labelledby="fixture-confirm-question"');
    expect(button("Yes, approve").disabled).toBe(false);
    expect(fetchFn).not.toHaveBeenCalled();

    const notice = reachNotice(update.type, update.data);
    expect(notice).toEqual({ type: "update", requestId, revoked: false });
    if (notice?.type === "update" && notice.requestId === preview.id) epoch += 1;
    expect(button("Yes, approve").disabled).toBe(true); // Before the reload returns.
    button("Yes, approve").onClick(); // Even an already queued confirmation cannot send the old revision.
    [current] = await api.listReachRequests(caseId);
    expect(current.revision).toBe(2);
    expect(previewIsCurrent(preview, current, preview.epoch)).toBe(false);
    expect(button("Yes, approve").disabled).toBe(true);
    button("Yes, approve").onClick();
    expect(fetchFn.mock.calls.some(([, init]) => init?.method === "POST")).toBe(false);

    button("Back (Esc)").onClick();
    preview = { id: current.id, revision: current.revision, epoch };
    expect(actionButtons(actions()).some(({ children }) => children === "Yes, approve")).toBe(false);
    expect(fetchFn.mock.calls.some(([, init]) => init?.method === "POST")).toBe(false);
    button("Approve").onClick();
    button("Yes, approve").onClick();
    await expect(approval).resolves.toMatchObject({ state: "approved" });

    const posts = fetchFn.mock.calls.filter(([, init]) => init?.method === "POST");
    expect(posts).toHaveLength(1);
    expect(posts[0][0]).toBe(`/api/v1/cases/${caseId}/reach-requests/${requestId}/approve`);
    expect(JSON.parse(String(posts[0][1]?.body))).toEqual({ revision: 2 });
  });

  it.each(["deny", "revoke"] as const)("requires a second action to %s a collection", (decision) => {
    const onAsk = vi.fn();
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    const props = { actions: [decision], canAct: () => true, busy: false, confirmId: "fixture-confirm", onAsk, onConfirm, onCancel };
    const [ask] = actionButtons(ReachDecisionActions({ ...props, confirming: null }));
    ask.onClick();
    expect(onAsk).toHaveBeenCalledWith(decision);
    expect(onConfirm).not.toHaveBeenCalled();
    const buttons = actionButtons(ReachDecisionActions({ ...props, confirming: decision }));
    buttons.find(({ children }) => children === `Yes, ${decision}`)?.onClick();
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("M2 renders source text safely and clears revoked access", async () => {
    const onEvidence = vi.fn();
    const remote = `https:${"//remote.invalid/collect"}`;
    const hostile: ReachRequest = {
      ...pending,
      state: "approved",
      job_status: "done",
      outcome: "partial",
      scope: { ...pending.scope, source: `Hostile logs\u202E<img src="${remote}">` },
      source_owner: "Owner\u200D<script>alert(1)</script>",
      reason: `[fixture](${remote})`,
      coverage: { state: "partial", window_start, window_end, gaps: [{ reason: "retention", window_start, window_end }] },
      evidence: [{ id: evidenceId, size_bytes: 7 }],
    };
    const empty: ReachRequest = { ...pending, id: `${pending.id}-empty`, state: "approved", job_status: "done", outcome: "empty", coverage: { state: "verified", window_start, window_end, gaps: [] } };
    const denied: ReachRequest = { ...pending, id: `${pending.id}-denied`, state: "approved", job_status: "done", outcome: "denied" };
    let visible: ReachRequest[] | null = [hostile, empty, denied];
    const render = () => renderToStaticMarkup(<>
      {visible?.map((request) => <ReachRequestDetails key={request.id} request={request} onEvidence={onEvidence} />)}
    </>);
    const before = render();
    expect(before).toContain("&lt;img");
    expect(before).toContain("&lt;script&gt;");
    expect(before).toContain("U+202E");
    expect(before).toContain("U+200D");
    expect(before).toContain(evidenceId);
    expect(before).not.toMatch(/[\u202E\u200D]|<\/?(?:img|script)\b|\b(?:href|src)="https?:/i);
    expect(before).toMatch(/partial coverage/i);
    expect(before).toMatch(/empty within verified coverage/i);
    expect(before).toMatch(/access denied/i);
    expect(before).not.toMatch(/no findings/i);

    const parser = new SseParser();
    const [revocation] = parser.feed(`id: 32\nevent: reach.updated\ndata: ${JSON.stringify({ request_id: requestId, collection_id: null, state: "revoked" })}\n\n`);
    const revoked = reachNotice(revocation.type, revocation.data);
    expect(revoked).toEqual({ type: "update", requestId, revoked: true });
    if (revoked?.type === "update" && revoked.revoked) visible = withoutRevokedReach(visible, revoked.requestId);
    expect(render()).not.toMatch(/Hostile logs|remote\.invalid/);
    expect(render()).not.toContain(evidenceId);
    expect(render()).toMatch(/empty within verified coverage/i);

    const [withdrawal] = parser.feed("event: reach.access_changed\ndata: {}\n\n");
    expect(planFor(withdrawal.type)).toMatchObject({ reach: true });
    expect(reachNotice(withdrawal.type, withdrawal.data)).toEqual({ type: "access" });
    for (const [status, error] of [[403, "reach_denied"], [404, "not_found"]] as const) {
      visible = [hostile];
      const api = createReachApi({ fetchFn: async () => Response.json({ error, message: "Collection access withdrawn" }, { status }) });
      try {
        visible = await api.listReachRequests(caseId);
        throw new Error("Expected access to be withdrawn");
      } catch (refused) {
        expect(refused).toMatchObject({ status, code: error });
        if (reachAccessDenied(refused)) visible = null;
      }
      expect(render()).toBe("");
    }
  });

  it("maps every visible collection state to plain words", () => {
    const cases = [
      [pending, now, "Pending decision"],
      [{ ...pending, state: "approved" }, now, "Approved"],
      [{ ...pending, state: "approved", job_status: "running" }, now, "Running"],
      [{ ...pending, state: "approved", job_status: "done", outcome: "complete" }, now, "Done"],
      [{ ...pending, state: "approved", job_status: "done", outcome: "stopped" }, now, "Stopped"],
      [{ ...pending, state: "denied" }, now, "Denied"],
      [{ ...pending, state: "revoked" }, now, "Revoked"],
      [pending, new Date(expires_at), "Expired"],
      [{ ...pending, state: "approved", job_status: "failed", outcome: "failed" }, now, "Failed"],
    ] satisfies [ReachRequest, Date, string][];
    for (const [request, clock, words] of cases) {
      expect(reachStateWords(reachState(request, clock))).toBe(words);
    }
  });

  it("gives each coverage gap a distinct label and a safe next step", () => {
    const cases = {
      empty: "Empty within verified coverage",
      partial: "Partial coverage",
      denied: "Access denied",
      unsupported: "Unsupported",
      failed: "Collection failed",
      stopped: "Collection stopped",
      unknown_coverage: "Unknown coverage",
    };
    const nextSteps = new Set<string>();
    for (const [kind, label] of Object.entries(cases)) {
      const words = gapWords(kind);
      expect(words.label).toBe(label);
      expect(words.next.trim()).not.toBe("");
      expect(`${words.label} ${words.next}`).not.toMatch(/no findings/i);
      nextSteps.add(words.next);
    }
    expect(nextSteps.size).toBe(Object.keys(cases).length);
  });
});
