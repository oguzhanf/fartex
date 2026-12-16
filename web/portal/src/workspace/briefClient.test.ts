import { expect, it, vi } from "vitest";
import { createBriefApi } from "./briefClient";

const revision = "9007199254740993";
const digest = "a".repeat(64);
const ref = { kind: "evidence", id: "source_1", revision, digest, locator: "" } as const;
const c = "case/a?";
const base = "/api/v1/cases/case%2Fa%3F/briefs";

it("M7 scopes support to the case, identity, revision and digest without a locator", async () => {
  const fetchFn = vi.fn(async (_url: RequestInfo | URL, _init?: RequestInit) => Response.json({ text: "Scoped" }));
  const api = createBriefApi({ fetchFn });
  expect(await api.citation(c, ref)).toEqual({ text: "Scoped" });
  expect(fetchFn).toHaveBeenCalledWith(`${base}/citations/evidence/source_1?revision=${revision}&digest=${digest}`,
    expect.objectContaining({ method: "GET", credentials: "same-origin", cache: "no-store" }));
  for (const change of [{ kind: ".." }, { id: "../records" }, { revision: "01" }, { digest: "a&extra=1" }]) {
    await expect(api.citation(c, { ...ref, ...change })).rejects.toThrow();
  }
  expect(fetchFn).toHaveBeenCalledTimes(1);
});

it("M7 binds requests to the displayed versions and uses the case transport for every command", async () => {
  const calls: unknown[] = [];
  const api = createBriefApi({ fetchFn: async (url, init) => {
    calls.push([init?.method, String(url), init?.body && JSON.parse(String(init.body))]);
    if (init?.method !== "GET") expect(new Headers(init?.headers).get("X-Fartex-Request")).toBe("1");
    return String(url).endsWith("/receipts") ? new Response(null, { status: 204 }) : Response.json({ work_revision: revision });
  } });
  const review = { claim_id: "claim", expected_work_revision: revision, expected_claim_revision: "7",
    action: "accept" as const, reason_code: "checked", checked_support: [ref] };
  const judgement = { claim_id: "claim", expected_work_revision: revision, claim_revision: "7",
    rationale: "checked", certainty: "judgement", support: [ref] };
  const promote = { expected_work_revision: revision, expected_record_revision: "0" };
  const record = { case_id: c, revision, digest };
  const preview = { record, kind: "executive_briefing" as const, audience_id: "internal", formats: ["txt" as const] };
  const approve = { preview_id: "preview", expected_version: revision, expected_binding_digest: digest };
  const schedule = { expected_revision: revision, audience_id: "internal", audience_revision: "1",
    starts_at: "2026-01-01T00:00:00Z", first_after_seconds: 60, every_seconds: 120, enabled: false };
  const trigger = { kind: "noticed", at: { earliest: null, latest: null, zone: "UTC", original_offset: "", precision: "unknown" }, basis: ref };
  const deadline = { decision_id: "decision", applicability: "pending" as const, rule: { id: "rule", revision } };
  const receipt = { recipient_id: "recipient", channel: "portal", status: "unknown" as const, idempotency_key: "key", at: schedule.starts_at };
  expect((await api.list(c)).work_revision).toBe(revision);
  await api.review(c, review);
  await api.judgement(c, judgement);
  await api.promote(c, promote);
  await api.preview(c, preview);
  await api.approve(c, approve);
  await api.schedule(c, "s/?", schedule);
  await api.trigger(c, trigger);
  await api.deadline(c, deadline);
  await api.receipt(c, "r/#1", receipt);
  expect(api.fileUrl(c, "r/#1", "txt")).toBe(base + "/releases/r%2F%231/files/txt");
  expect(calls).toEqual([
    ["GET", base, undefined], ["POST", base + "/reviews", review], ["POST", base + "/judgements", judgement],
    ["POST", base + "/records", promote], ["POST", base + "/previews", preview], ["POST", base + "/releases", approve],
    ["PUT", base + "/schedules/s%2F%3F", schedule], ["POST", base + "/triggers", trigger],
    ["POST", base + "/deadlines", deadline], ["POST", base + "/releases/r%2F%231/receipts", receipt],
  ]);
});
