import { describe, expect, it, vi } from "vitest";
import { createKeymap, type KeyInput } from "../keymap";
import { createReachApi } from "./reachApi";
import { validateReachProposal } from "./reachPresentation";

const caseId = "00000000-0000-4000-8000-000000000001";
const requestId = "00000000-0000-4000-8000-000000000002";
const evidenceId = "00000000-0000-4000-8000-000000000003";
const base = `/api/v1/cases/${caseId}`;
const now = new Date("2026-12-13T13:05:00Z");
const start = "2026-12-13T12:30:00";
const end = "2026-12-13T13:00:00";

const choice = {
  target_id: "fixture-target",
  target_revision: 1,
  profile_id: "brokered:fixture-logs",
  profile_revision: 1,
  policy_revision: 1,
  operation: "read",
  purpose: "investigate",
  source: "Fixture logs",
  boundary: "Fixture log stream",
  window_start: "2026-12-13T12:00:00Z",
  window_end: "2026-12-13T13:00:00Z",
  expires_at: "2026-12-13T14:00:00Z",
  limits: { requests: 3, pages: 3, objects: 3, bytes: 4096, deadline_ns: 1e9, concurrent: 1 },
  source_owner: "Fixture owner",
  expected_coverage: "Fixture records",
  retention_ns: 86_400_000_000_000,
  can_request: true,
  can_approve: false,
};

function key(key: string, tag = "BODY"): KeyInput {
  return { key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, target: { tag, editable: false }, now: 0 };
}

describe("guided collection", () => {
  it("M2 guided collection works without a model", async () => {
    const keys = createKeymap();
    expect(keys.handle(key("r"))).toEqual({ type: "guidedCollection" });
    expect(keys.handle(key("r", "INPUT"))).toBeNull();

    const pending = { id: requestId, state: "pending", revision: 1, evidence: [] };
    const running = { ...pending, state: "approved", job_status: "running", evidence: [{ id: evidenceId, size_bytes: 7 }] };
    const revoked = { ...running, state: "revoked", job_status: "done", outcome: "stopped" };
    let visible: typeof pending | typeof running = pending;
    const fetchFn = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      switch (`${init?.method ?? "GET"} ${url}`) {
        case `GET ${base}/collection-targets`:
          return Response.json({ items: [choice] });
        case `POST ${base}/reach-requests`:
          return Response.json(pending, { status: 201 });
        case `GET ${base}/reach-requests`:
          return Response.json({ items: [visible] });
        case `POST ${base}/reach-requests/${requestId}/approve`:
          visible = running;
          return Response.json({ ...pending, state: "approved", job_status: "queued" });
        case `POST ${base}/reach-requests/${requestId}/revoke`:
          visible = revoked;
          return Response.json(revoked);
        default:
          throw new Error(`Unexpected request: ${init?.method} ${url}`);
      }
    });
    const api = createReachApi({ fetchFn });
    const [target] = await api.listReachTargets(caseId);
    const proposal = validateReachProposal(target, start, end, "Inspect fixture records", now);
    expect(proposal.error).toBeUndefined();
    if (!proposal.body) throw new Error(proposal.error);

    const requested = await api.createReachRequest(caseId, proposal.body);
    expect(requested).toMatchObject({ state: "pending", revision: 1 });
    expect(proposal.body).toMatchObject({ target_id: choice.target_id, profile_id: choice.profile_id, reason: "Inspect fixture records" });
    for (const [bound, expected] of [[proposal.body.window_start, start], [proposal.body.window_end, end]]) {
      expect(bound).toMatch(/Z$/);
      expect(Date.parse(bound)).toBe(Date.parse(`${expected}Z`));
    }

    const [preview] = await api.listReachRequests(caseId);
    await api.decideReachRequest(caseId, preview.id, "approve", preview.revision);
    expect(keys.handle(key("Escape"))).toEqual({ type: "escape" });
    expect(keys.handle(key("r"))).toEqual({ type: "guidedCollection" });
    const [progress] = await api.listReachRequests(caseId);
    expect(progress).toMatchObject({ job_status: "running", evidence: [{ id: evidenceId, size_bytes: 7 }] });
    const stopped = await api.decideReachRequest(caseId, progress.id, "revoke");
    expect(stopped).toMatchObject({ state: "revoked", outcome: "stopped", evidence: progress.evidence });

    const posts = fetchFn.mock.calls.filter(([, init]) => init?.method === "POST");
    expect(posts.map(([, init]) => new Headers(init?.headers).get("X-Fartex-Request"))).toEqual(["1", "1", "1"]);
    expect(posts.map(([, init]) => JSON.parse(String(init?.body)))).toEqual([proposal.body, { revision: 1 }, {}]);
  });

  it("validates the delegated UTC window and reason before submitting", () => {
    expect(validateReachProposal(undefined, start, end, "", now).error).toBeTruthy();
    expect(validateReachProposal({ ...choice, can_request: false }, start, end, "", now).error).toBeTruthy();
    expect(validateReachProposal(choice, start, start, "", now).error).toBeTruthy();
    expect(validateReachProposal(choice, "2026-12-13T11:59:59", end, "", now).error).toBeTruthy();
    expect(validateReachProposal(choice, start, "2026-12-13T13:00:01", "", now).error).toBeTruthy();
    expect(validateReachProposal(choice, start, end, "", new Date(choice.expires_at)).error).toBeTruthy();
    expect(validateReachProposal({ ...choice, retention_ns: 1e9 }, start, end, "", now).error).toMatch(/retention/i);
    expect(validateReachProposal(choice, `${start}+01:00`, end, "", now).error).toMatch(/UTC/);
    expect(validateReachProposal(choice, start, end, "é".repeat(501), now).error).toBeTruthy();
    expect(validateReachProposal(choice, start, end, "", now).body).toBeDefined();
    expect(validateReachProposal(choice, `${start}.123456+00:00`, end, "", now).body?.window_start).toBe(`${start}.123456Z`);
  });
});
