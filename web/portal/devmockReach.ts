/** Development server fixtures for the guided collection case (see devmock.ts). */
import type { Connect } from "vite";
import type { ReachDecision, ReachGapReason, ReachOutcome, ReachProposal, ReachRequest, ReachScope, ReachTarget } from "./src/api.ts";
import { showText } from "./src/text.ts";

type Res = Parameters<Connect.NextHandleFunction>[1];
export interface ReachMockRequest {
  headers: Record<string, string | string[] | undefined>;
  on(event: "data", cb: (chunk: Uint8Array) => void): unknown;
  on(event: "end" | "close", cb: () => void): unknown;
}

const SCENARIOS = ["none", "pending-human", "pending-investigator", "stale-preview", "self-approval", "approval-unavailable", "running", "done", "revoked", "access-withdrawn"] as const;
type Scenario = typeof SCENARIOS[number];

const standardOperator = { id: "op-mock", name: "mock operator" };
const alternateOperator = { id: "00000000-0000-4000-8000-000000000601", name: "mock approver" };
const externalOperator = "00000000-0000-4000-8000-000000000602";
const runId = "00000000-0000-4000-8000-000000000603";
const fixtureId = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
const date = (at: number) => new Date(at).toISOString();
const denied = "Current collection authority does not allow this action.";
const notFound = "The collection request was not found.";

function json(res: Res, body: unknown, status = 200) {
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
  res.end(JSON.stringify(body));
  return true;
}

const error = (res: Res, status: number, code: string, message: string) => json(res, { error: code, message }, status);

function readJson(req: ReachMockRequest, reply: (data: Record<string, unknown> | null) => void) {
  const decoder = new TextDecoder();
  let body = "";
  let bytes = 0;
  req.on("data", (chunk) => {
    bytes += chunk.byteLength;
    if (bytes <= 16_384) body += decoder.decode(chunk, { stream: true });
  });
  req.on("end", () => {
    let data: Record<string, unknown> | null = null;
    if (bytes <= 16_384) {
      try {
        const parsed: unknown = JSON.parse(body + decoder.decode() || "{}");
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) data = parsed as Record<string, unknown>;
      } catch { /* Malformed JSON has no request body. */ }
    }
    reply(data);
  });
}

function fixtureScope(): ReachScope {
  const hour = 3_600_000;
  const end = Math.floor(Date.now() / 60_000) * 60_000;
  return {
    target_id: "fixture-target", target_revision: 1, profile_id: "brokered:fixture-logs", profile_revision: 1, policy_revision: 1,
    operation: "read", purpose: "investigate", source: "Fixture logs", boundary: "Fixture log stream",
    window_start: date(end - hour), window_end: date(end), expires_at: date(end + hour),
    limits: { requests: 3, pages: 3, objects: 3, bytes: 4096, deadline_ns: 1_000_000_000, concurrent: 1 },
  };
}

const retention = 86_400_000_000_000;

/** Mock one case with the same HTTP lists, decision authority and SSE signals as the API. */
export function createReachMock(caseId: string) {
  const path = `cases/${caseId}`;
  let scenario: Scenario = "pending-human";
  let operator = standardOperator;
  let scope = fixtureScope();
  let requests: ReachRequest[] = [];
  let sequence = 0;
  let serial = 1000;
  const clients = new Set<Res>();
  let log: { id: number; frame: string }[] = [];

  function request(scope: ReachScope, reason: string, requester: string, run: string | null = null, at = Date.now()): ReachRequest {
    return {
      id: fixtureId(++serial), revision: 1, case_id: caseId, requester_id: requester, run_id: run,
      collection_id: null, state: "pending", at: date(at), scope, source_owner: "Fixture owner", reason,
      can_approve: false, can_deny: false, can_revoke: false,
      impact: "Collection can add source audit entries or load.",
      stop_behavior: "Stopping blocks further reads. An admitted read can still have effects. Preserved evidence remains.",
      job_status: null, outcome: null, coverage: null, evidence: [],
    };
  }

  function view(row: ReachRequest): ReachRequest {
    return { ...row, can_approve: row.state === "pending" && row.requester_id !== operator.id,
      can_deny: row.state === "pending", can_revoke: row.state === "approved" };
  }

  function publish(row: ReachRequest, state = row.state as string) {
    const id = ++sequence;
    const data = JSON.stringify({ request_id: row.id, collection_id: row.collection_id, state });
    const frame = `id: ${id}\nevent: reach.updated\ndata: ${data}\n\n`;
    log = [...log.slice(-99), { id, frame }];
    for (const client of clients) client.write(frame);
  }

  function disconnect() {
    const frame = "event: reach.access_changed\ndata: {}\n\n";
    for (const client of clients) client.end(frame);
    clients.clear();
  }

  function progress(row: ReachRequest) {
    row.state = "approved";
    row.collection_id ??= fixtureId(++serial);
    row.job_status = "running";
    row.evidence = [{ id: fixtureId(++serial), size_bytes: 827 }];
    row.coverage = { state: "partial", window_start: row.scope.window_start, window_end: row.scope.window_end, gaps: [] };
  }

  function finish(row: ReachRequest, outcome: ReachOutcome, gap?: ReachGapReason) {
    const { window_start, window_end } = row.scope;
    row.job_status = outcome === "failed" ? "failed" : "done";
    row.outcome = outcome;
    row.coverage = {
      state: outcome === "empty" ? "verified" : gap ? "partial" : "unknown",
      window_start: outcome === "unknown_coverage" ? null : window_start,
      window_end: outcome === "unknown_coverage" ? null : window_end,
      gaps: gap ? [{ window_start, window_end, reason: gap }] : [],
    };
    if (outcome !== "partial" && outcome !== "stopped") row.evidence = [];
  }

  function seed(name: Scenario) {
    const running = requests.find((row) => row.state === "approved" && row.job_status === "running");
    scenario = name;
    if (name === "revoked" && running) {
      running.state = "revoked";
      finish(running, "stopped", "unavailable");
      publish(running);
      return;
    }
    scope = fixtureScope();
    requests = [];
    log = [];
    if (name !== "none" && name !== "access-withdrawn") {
      const row = request(scope, "Inspect fixture records", name === "self-approval" ? operator.id : externalOperator,
        name === "pending-investigator" ? runId : null);
      requests.push(row);
      if (name === "pending-human") requests.push(request(scope, "Check the earlier fixture window", externalOperator, null, Date.now() - 60_000));
      if (name === "running" || name === "revoked") {
        progress(row);
        if (name === "revoked") {
          row.state = "revoked";
          finish(row, "stopped", "unavailable");
        }
      }
      if (name === "done") {
        const outcomes: [ReachOutcome, ReachGapReason?][] = [
          ["empty"], ["partial", "retention"], ["denied", "access-denied"], ["unsupported", "unavailable"],
          ["failed", "query-failed"], ["stopped", "truncated"], ["unknown_coverage"],
        ];
        requests = outcomes.map(([outcome, gap], index) => {
          const row = request(scope, `Fixture result for ${outcome.replace("_", " ")}`, externalOperator, null, Date.now() - index * 60_000);
          progress(row);
          finish(row, outcome, gap);
          if (outcome === "partial") row.coverage?.gaps.push({ window_start: scope.window_start, window_end: scope.window_end, reason: "verification-failed" });
          return row;
        });
      }
    }
    disconnect();
  }

  function revise(row: ReachRequest) {
    row.revision += 1;
    row.scope = { ...row.scope, target_revision: row.scope.target_revision + 1 };
    scope = { ...scope, target_revision: row.scope.target_revision };
    publish(row);
  }

  function proposal(data: Record<string, unknown> | null): ReachProposal | null {
    if (!data || Object.keys(data).some((key) => !["target_id", "profile_id", "window_start", "window_end", "reason"].includes(key))) return null;
    const { target_id, profile_id, window_start, window_end, reason } = data;
    if (typeof target_id !== "string" || typeof profile_id !== "string" || typeof window_start !== "string" || typeof window_end !== "string" ||
        (reason !== undefined && typeof reason !== "string")) return null;
    const utc = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?(?:Z|\+00:00)$/;
    if (!utc.test(window_start) || !utc.test(window_end) || !(Date.parse(window_start) < Date.parse(window_end))) return null;
    return { target_id, profile_id, window_start, window_end, reason };
  }

  function decide(res: Res, row: ReachRequest, action: ReachDecision, data: Record<string, unknown> | null) {
    if (!data || Object.keys(data).some((key) => action !== "approve" || key !== "revision")) {
      return error(res, 400, "bad_request", "Send the decision body for this collection request.");
    }
    if (action === "approve") {
      const stale = () => error(res, 409, "stale_preview", "The collection preview changed or is no longer pending. Reload the request before deciding.");
      if (!Number.isSafeInteger(data.revision) || Number(data.revision) <= 0) return error(res, 400, "bad_request", "Send the positive revision from the server's collection preview.");
      if (data.revision !== row.revision || row.state !== "pending") return stale();
      if (!view(row).can_approve) return error(res, 403, "reach_denied", denied);
      if (scenario === "approval-unavailable") return error(res, 503, "reach_approval_unavailable", "The collection approval key is unavailable. Ask the kit owner to configure it.");
      if (scenario === "stale-preview" && row.revision === 1) {
        revise(row);
        return stale();
      }
      row.state = "approved";
      row.collection_id = fixtureId(++serial);
      row.job_status = "queued";
      setTimeout(() => {
        if (requests.includes(row) && row.state === "approved" && row.job_status === "queued") progress(row);
      }, 700);
    } else if (action === "deny" && view(row).can_deny) {
      row.state = "denied";
    } else if (action === "revoke" && view(row).can_revoke) {
      row.state = "revoked";
      finish(row, "stopped", "unavailable");
    } else {
      return error(res, 403, "reach_denied", denied);
    }
    publish(row);
    return json(res, view(row));
  }

  seed(scenario);
  return {
    operator: () => operator,
    handle(method: string, rest: string, url: URL, req: ReachMockRequest, res: Res): boolean {
      if (method === "GET" && rest === "__mock/reach") {
        const name = url.searchParams.get("name");
        const viewer = url.searchParams.get("operator");
        if (viewer === "approver" || viewer === "requester") {
          operator = viewer === "approver" ? alternateOperator : standardOperator;
          disconnect();
        }
        if (name) {
          const chosen = SCENARIOS.find((item) => item === name);
          if (!chosen) return error(res, 400, "bad_request", "Choose a guided collection mock scenario.");
          seed(chosen);
        }
        if (url.searchParams.has("revise")) {
          const row = requests.find((item) => item.state === "pending");
          if (row) revise(row);
        }
        return json(res, { scenario, operator: operator.name });
      }
      const decision = new RegExp(`^${path}/reach-requests/([^/]+)/(approve|deny|revoke)$`).exec(rest);
      if (rest !== `${path}/collection-targets` && rest !== `${path}/reach-requests` && rest !== `${path}/events` && !decision) return false;
      if (scenario === "access-withdrawn") return error(res, 404, "not_found", "The case was not found.");
      if (method === "GET" && rest === `${path}/events`) {
        res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-store" });
        res.write(": mock\n\n");
        const last = Number(req.headers["last-event-id"] ?? url.searchParams.get("last_event_id")) || 0;
        if (last > 0) res.write("event: reach.access_changed\ndata: {}\n\n");
        for (const entry of log) if (entry.id > last) res.write(entry.frame);
        clients.add(res);
        const keepalive = setInterval(() => res.write(": keepalive\n\n"), 15_000);
        req.on("close", () => {
          clearInterval(keepalive);
          clients.delete(res);
        });
        return true;
      }
      if (method === "GET" && rest === `${path}/collection-targets`) {
        const target: ReachTarget = { ...scope, source_owner: "Fixture owner", expected_coverage: "Fixture records", retention_ns: retention, can_request: true, can_approve: true };
        return json(res, { items: scenario === "none" ? [] : [target] });
      }
      if (method === "GET" && rest === `${path}/reach-requests`) return json(res, { items: requests.map(view) });
      if (method !== "POST") return error(res, 405, "method_not_allowed", "This method is not allowed.");
      if (req.headers["x-fartex-request"] !== "1") return error(res, 403, "request_header", "The request header is required.");
      if (decision) {
        const row = requests.find((item) => item.id === decision[1]);
        if (!row) return error(res, 404, "not_found", notFound);
        readJson(req, (data) => decide(res, row, decision[2] as ReachDecision, data));
      } else if (rest === `${path}/reach-requests`) {
        readJson(req, (data) => {
          const body = proposal(data);
          if (!body) return error(res, 400, "bad_request", "Send a target, profile and ordered UTC window with up to six fractional digits. The reason is optional.");
          if (scenario === "none" || body.target_id !== scope.target_id || body.profile_id !== scope.profile_id ||
              Date.parse(body.window_start) < Date.parse(scope.window_start) || Date.parse(body.window_end) > Date.parse(scope.window_end) ||
              Date.now() >= Date.parse(scope.expires_at)) return error(res, 403, "reach_denied", denied);
          const row = request({ ...scope, window_start: body.window_start, window_end: body.window_end }, showText(body.reason ?? "", 1000), operator.id);
          requests = [row, ...requests.slice(0, 99)];
          publish(row);
          return json(res, view(row), 201);
        });
      } else {
        return error(res, 405, "method_not_allowed", "This method is not allowed.");
      }
      return true;
    },
  };
}
