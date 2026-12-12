/**
 * Development only (see devmock.ts): a made-up investigator for the mock case `mock-ai`. It copies the JSON of the
 * API contract of M1d ("API contract as built", docs/plans/M1d-model-gateway-and-investigator.md): the model status,
 * runs, steps, notes, citations and the three `agent.*` events of the case stream. Nothing of it is in the bundle.
 *
 * The scenario is chosen with a plain GET (dev only):
 *   /__mock/scenario?name=none|not_checked|qualified|unqualified|gateway_down|gateway_unknown|unreachable|running|done|limit|failed|interrupted
 */
import type { Connect } from "vite";

type Res = Parameters<Connect.NextHandleFunction>[1];
/** The part of a request that is used here (no node types in this project). */
export interface AiReq {
  headers: Record<string, string | string[] | undefined>;
  on(event: string, cb: () => void): unknown;
}

export interface AiCase {
  id: string;
  /** What a note can cite. All ids are the ones the mock case answers for. */
  findings: { id: string; ref: string; title: string }[];
  host: { id: string; label: string };
  host2: { id: string; label: string };
  evidence: { id: string; name: string };
}

interface Run {
  id: string;
  case_id: string;
  role: string;
  status: string;
  stop_reason: string;
  message: string;
  requested_by: string;
  graph_version_read: number | null;
  tokens_in: number;
  tokens_out: number;
  turns: number;
  model_family: string | null;
  model_id: string | null;
  stop_requested_at: string | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
  active: boolean;
}
interface Step {
  run_id: string;
  seq: number;
  kind: string;
  summary: string;
  payload: unknown;
  payload_bytes: number;
  tokens_in: number;
  tokens_out: number;
  at: string;
}
interface Note {
  id: string;
  case_id: string;
  run_id: string;
  seq: number;
  text: string;
  certainty: string;
  citations: Record<string, unknown>[];
  model_family: string | null;
  model_id: string | null;
  created_at: string;
}
type Scenario = "none" | "not_checked" | "qualified" | "unqualified" | "gateway_down" | "gateway_unknown" | "unreachable" | "running" | "done" | "limit" | "failed" | "interrupted";

const iso = (ms: number) => new Date(ms).toISOString();
const uuid = () => crypto.randomUUID();

function modelStatus(s: Scenario) {
  // The health of the gateway as the investigator service last found it (the field `gateway` of GET /model).
  const gateway = { state: s === "gateway_down" ? "unreachable" : s === "gateway_unknown" ? "unknown" : "reachable", checked_at: s === "gateway_unknown" ? null : new Date(Date.now() - 4000).toISOString() };
  const base = {
    subscription_notice: "Only API credentials work. A consumer or team chat subscription cannot be used.",
  };
  if (s === "none") {
    return {
      configured: false,
      family: null,
      model: null,
      host: null,
      stays_on_network: false,
      data_notice: "No model is connected, so no case data leaves this deployment.",
      qualification: { state: "not_checked", label: "not checked", limits: [], reasons: [], checked_at: null },
      ...base,
      connect_hint: "To connect a model, run: fartex model set",
      label: "not configured",
      gateway,
    };
  }
  const q =
    s === "not_checked"
      ? { state: "not_checked", label: "not checked", limits: [], reasons: [], checked_at: null }
      : s === "unqualified"
        ? { state: "not_qualified", label: "not qualified", limits: [], reasons: ["The model did not follow the tool contract in 3 of 8 probes."], checked_at: "2026-12-12T08:01:00Z" }
        : { state: "qualified", label: "qualified", limits: [], reasons: [], checked_at: "2026-12-12T08:01:00Z" };
  const suffix = s === "not_checked" ? "" : s === "unqualified" ? " (not qualified)" : " (qualified)";
  return {
    configured: true,
    family: "openai_compatible",
    model: "demo/model",
    host: "models.example:8443",
    stays_on_network: false,
    data_notice: "Case data is sent to models.example:8443.",
    qualification: q,
    ...base,
    connect_hint: null,
    label: `demo/model${suffix}`,
    gateway,
  };
}

const TOOLS: { name: string; args: Record<string, unknown>; bytes: number; what: string }[] = [
  { name: "case_summary", args: {}, bytes: 1180, what: "case_summary()" },
  { name: "list_findings", args: { limit: 20 }, bytes: 6420, what: "list_findings(limit=20)" },
  { name: "get_finding", args: { id: "f0" }, bytes: 1890, what: "get_finding(id=f0)" },
  { name: "list_occurrences", args: { finding_id: "f0", limit: 20 }, bytes: 8230, what: "list_occurrences(finding_id=f0, limit=20)" },
  { name: "get_entity", args: { id: "h0" }, bytes: 940, what: "get_entity(id=h0)" },
  { name: "neighbours", args: { entity_id: "h0", limit: 20 }, bytes: 3120, what: "neighbours(entity_id=h0, limit=20)" },
  { name: "timeline", args: { since: "2026-12-11T22:00:00Z", limit: 20 }, bytes: 9760, what: "timeline(since=2026-12-11T22:00:00Z, limit=20)" },
  { name: "list_evidence", args: {}, bytes: 2210, what: "list_evidence()" },
];

export function createAiMock(c: AiCase) {
  let scenario: Scenario = "none";
  let runs: Run[] = [];
  const steps = new Map<string, Step[]>();
  let notes: Note[] = [];
  let log: { id: number; event: string; data: unknown }[] = [];
  let nextEvent = 1;
  const clients = new Set<Res>();
  let timers: ReturnType<typeof setTimeout>[] = [];

  const emit = (event: string, data: unknown) => {
    const e = { id: nextEvent++, event, data };
    log.push(e);
    for (const r of clients) r.write(`id: ${e.id}\nevent: ${e.event}\ndata: ${JSON.stringify(e.data)}\n\n`);
  };
  const runEvent = (r: Run) => emit("agent.run", { run_id: r.id, status: r.status, stop_reason: r.stop_reason, turns: r.turns, tokens_in: r.tokens_in, tokens_out: r.tokens_out });

  const later = (ms: number, fn: () => void) => {
    const t = setTimeout(fn, ms);
    timers.push(t);
  };

  function addStep(r: Run, kind: string, summary: string, payload: unknown, tin: number, tout: number, at = Date.now(), quiet = false) {
    const list = steps.get(r.id) ?? [];
    steps.set(r.id, list);
    const s: Step = { run_id: r.id, seq: list.length + 1, kind, summary, payload, payload_bytes: JSON.stringify(payload).length, tokens_in: tin, tokens_out: tout, at: iso(at) };
    list.push(s);
    r.tokens_in += tin;
    r.tokens_out += tout;
    if (!quiet) emit("agent.step", { run_id: r.id, seq: s.seq, kind: kind, summary });
    return s;
  }

  const cites = (kind: "finding" | "host" | "evidence" | "gone" | "occ", i = 0): Record<string, unknown> => {
    const f = c.findings[i % c.findings.length];
    switch (kind) {
      case "finding":
        return { kind: "finding", id: f.id, label: `${f.ref} ${f.title}`, href: `/api/v1/findings/${f.id}`, ref: f.ref };
      case "occ":
        return { kind: "occurrence", id: "3", label: `${f.ref} occurrence`, href: `/api/v1/findings/${f.id}/occurrences`, finding_id: f.id, finding_ref: f.ref };
      case "host":
        return { kind: "entity", id: c.host.id, label: c.host.label, href: `/api/v1/entities/${c.host.id}`, entity_kind: "host" };
      case "evidence":
        return { kind: "evidence", id: c.evidence.id, label: c.evidence.name, href: `/api/v1/evidence/${c.evidence.id}` };
      default:
        return { kind: "evidence", id: uuid(), label: "Item no longer available", href: null };
    }
  };

  const NOTE_TEXTS: { text: string; certainty: string; cites: Parameters<typeof cites>[] }[] = [
    { text: `A rule matched on ${c.host.label}: a Word process started an encoded PowerShell command. The matching record is cited.`, certainty: "observed", cites: [["finding", 0], ["occ", 0]] },
    { text: `The account that ran it also appears on ${c.host2.label} within the hour. The two findings share that account, which fits a move between the hosts, but the records do not show how it moved.`, certainty: "inferred", cites: [["finding", 1], ["host"], ["finding", 2]] },
    { text: "An event log was cleared on the second host after the first rule match. The log that held the earlier records is cited; one cited item has since been removed from the case.", certainty: "possible", cites: [["evidence"], ["gone"]] },
    // Text from a model is never markup. This one tries every kind of it, and a right-to-left override.
    { text: "<img src=x onerror=alert(1)> [open this](javascript:alert(1)) ![pixel](http://example.invalid/p.png) **not bold** ‮gpj.exe \u0007bell", certainty: "possible", cites: [["finding", 3]] },
  ];

  function addNote(r: Run, i: number, at = Date.now(), quiet = false) {
    const t = NOTE_TEXTS[i % NOTE_TEXTS.length];
    const n: Note = { id: uuid(), case_id: c.id, run_id: r.id, seq: notes.filter((x) => x.run_id === r.id).length + 1, text: t.text, certainty: t.certainty, citations: t.cites.map((a) => cites(...a)), model_family: r.model_family, model_id: r.model_id, created_at: iso(at) };
    notes.push(n);
    addStep(r, "note", `Note ${n.seq} recorded (${n.certainty}, ${n.citations.length} citations).`, { text: t.text }, 0, 0, at, quiet);
    if (!quiet) emit("agent.note", { run_id: r.id, note_id: n.id, seq: n.seq, certainty: n.certainty });
  }

  function newRun(over: Partial<Run>): Run {
    const now = Date.now();
    const r: Run = {
      id: uuid(),
      case_id: c.id,
      role: "lead_investigator",
      status: "queued",
      stop_reason: "",
      message: "",
      requested_by: "operator",
      graph_version_read: null,
      tokens_in: 0,
      tokens_out: 0,
      turns: 0,
      model_family: scenario === "none" ? null : "openai_compatible",
      model_id: scenario === "none" ? null : "demo/model",
      stop_requested_at: null,
      created_at: iso(now),
      started_at: null,
      finished_at: null,
      active: true,
      ...over,
    };
    runs.unshift(r);
    return r;
  }
  const finish = (r: Run, status: string, reason: string, message: string, quiet = false) => {
    r.status = status;
    r.stop_reason = reason;
    r.message = message;
    r.finished_at = iso(Date.now());
    r.active = false;
    if (!quiet) runEvent(r);
  };

  /** A finished run, written into the past without events. */
  function seedFinished(startedAgoMin: number, tools: number, noteCount: number, end: { status: string; reason: string; message: string }, turnsOver?: number, tokensOver?: [number, number], model?: [string | null, string | null]) {
    const t0 = Date.now() - startedAgoMin * 60000;
    const r = newRun({ created_at: iso(t0 - 800), started_at: iso(t0), status: "running", graph_version_read: 1 });
    if (model) [r.model_family, r.model_id] = model;
    let at = t0;
    for (let i = 0; i < tools; i++) {
      const tl = TOOLS[i % TOOLS.length];
      at += 2600;
      r.turns++;
      addStep(r, "model_turn", `Turn ${r.turns}`, { stop_reason: "tool_use" }, 2400 + i * 310, 90 + i * 12, at, true);
      at += 400;
      addStep(r, "tool_call", `Call: ${tl.name}`, { name: tl.name, arguments: tl.args }, 0, 0, at, true);
      at += 700 + i * 90;
      addStep(r, "tool_result", `${tl.what} returned ${tl.bytes} bytes`, { bytes: tl.bytes }, 0, 0, at, true);
      if (i === 2 || i === 4 || i === 6 || i === 7) if (notes.filter((n) => n.run_id === r.id).length < noteCount) addNote(r, notes.filter((n) => n.run_id === r.id).length, at + 300, true);
    }
    while (notes.filter((n) => n.run_id === r.id).length < noteCount) addNote(r, notes.filter((n) => n.run_id === r.id).length, at + 500, true);
    if (turnsOver) r.turns = turnsOver;
    if (tokensOver) [r.tokens_in, r.tokens_out] = tokensOver;
    if (end.status === "failed") addStep(r, "error", end.message, { code: end.reason }, 0, 0, at + 900, true);
    finish(r, end.status, end.reason, end.message, true);
    r.finished_at = iso(at + 1500);
  }

  /** A run in progress: it works through tools and ends after `turns` turns. */
  function drive(r: Run, endless: boolean, turns: number) {
    let i = r.turns;
    const tick = () => {
      if (!r.active) return;
      if (r.stop_requested_at) {
        later(1100, () => {
          if (!r.active) return;
          finish(r, "stopped", "operator_stop", "Stopped on request.");
        });
        return;
      }
      if (!endless && i >= turns) {
        addStep(r, "model_turn", `Turn ${r.turns + 1}`, { stop_reason: "end_turn" }, 4200, 310);
        r.turns++;
        finish(r, "done", "", "The investigation is finished.");
        return;
      }
      const tl = TOOLS[i % TOOLS.length];
      r.turns++;
      addStep(r, "model_turn", `Turn ${r.turns}`, { stop_reason: "tool_use" }, 2400 + i * 310, 90 + i * 12);
      runEvent(r);
      later(500, () => {
        if (!r.active) return;
        addStep(r, "tool_call", `Call: ${tl.name}`, { name: tl.name, arguments: tl.args }, 0, 0);
        later(900 + (i % 3) * 400, () => {
          if (!r.active) return;
          addStep(r, "tool_result", `${tl.what} returned ${tl.bytes} bytes`, { bytes: tl.bytes }, 0, 0);
          if (i === 2 || i === 4 || i === 6 || i === 7) addNote(r, notes.filter((n) => n.run_id === r.id).length);
          i++;
          later(900, tick);
        });
      });
    };
    tick();
  }

  function seed(name: Scenario) {
    for (const t of timers) clearTimeout(t);
    timers = [];
    runs = [];
    notes = [];
    steps.clear();
    log = [];
    nextEvent = 1;
    scenario = name;
    if (name === "done" || name === "unqualified") {
      // The older run first: the newest is put at the head of the list.
      seedFinished(95, 12, 1, { status: "stopped", reason: "turn_limit", message: "The investigation reached its limit of 40 turns." }, 40, [186000, 9100], ["anthropic", "claude-opus-5-5"]);
      seedFinished(52, 8, 4, { status: "done", reason: "", message: "The investigation is finished." }, undefined, undefined, [null, null]);
    } else if (name === "limit") {
      seedFinished(30, 10, 2, { status: "stopped", reason: "input_token_limit", message: "The investigation reached its limit of input tokens." }, 31, [400000, 14000]);
    } else if (name === "failed") {
      seedFinished(12, 3, 0, { status: "failed", reason: "gateway_down", message: "The model gateway could not be reached." });
    } else if (name === "interrupted") {
      seedFinished(20, 4, 1, { status: "failed", reason: "interrupted", message: "The investigation was interrupted when the investigator restarted." });
    } else if (name === "running") {
      const t0 = Date.now() - 74000;
      const r = newRun({ created_at: iso(t0 - 800), started_at: iso(t0), status: "running", graph_version_read: 1 });
      let at = t0;
      for (let i = 0; i < 4; i++) {
        const tl = TOOLS[i % TOOLS.length];
        at += 4200;
        r.turns++;
        addStep(r, "model_turn", `Turn ${r.turns}`, { stop_reason: "tool_use" }, 2400 + i * 310, 90 + i * 12, at, true);
        addStep(r, "tool_call", `Call: ${tl.name}`, { name: tl.name, arguments: tl.args }, 0, 0, at + 400, true);
        addStep(r, "tool_result", `${tl.what} returned ${tl.bytes} bytes`, { bytes: tl.bytes }, 0, 0, at + 1500, true);
        if (i === 2) addNote(r, 0, at + 1900, true);
      }
      drive(r, true, 0);
    }
  }

  const send = (res: Res, body: unknown, status = 200) => {
    res.statusCode = status;
    res.setHeader("content-type", "application/json");
    res.setHeader("cache-control", "no-store");
    res.end(JSON.stringify(body));
  };
  const err = (res: Res, status: number, error: string, message: string) => send(res, { error, message }, status);

  const page = <T>(items: T[], cursor: string | null, size: number, key: (x: T) => number) => {
    const after = cursor ? Number(cursor) : -Infinity;
    const rest = items.filter((x) => key(x) > after);
    const out = rest.slice(0, size);
    return { items: out, next_cursor: rest.length > size ? String(key(out[out.length - 1])) : null };
  };

  seed("none");

  return {
    /** Routes of the investigator. Returns false when the path is not one of them. */
    handle(method: string, rest: string, url: URL, req: AiReq, res: Res): boolean {
      if (rest === "__mock/scenario") {
        const name = (url.searchParams.get("name") ?? "none") as Scenario;
        seed(name);
        // A scenario of runs needs a model; the ones about the model say how it looks.
        send(res, { scenario: name });
        return true;
      }
      if (rest === "model") {
        if (scenario === "unreachable") return err(res, 503, "unavailable", "The model service is not reachable."), true;
        const view = scenario === "none" ? "none" : scenario === "done" || scenario === "running" || scenario === "limit" || scenario === "failed" || scenario === "interrupted" ? "qualified" : scenario;
        send(res, modelStatus(view as Scenario));
        return true;
      }
      if (rest === `cases/${c.id}/investigations`) {
        if (method === "POST") {
          if (scenario === "none" || scenario === "unreachable") return err(res, 409, "model_not_configured", "Connect a model before starting an investigation. Run: fartex model set"), true;
          const active = runs.find((r) => r.active);
          if (active) return send(res, active), true;
          const r = newRun({});
          runEvent(r);
          later(800, () => {
            if (!r.active) return;
            r.status = "running";
            r.started_at = iso(Date.now());
            r.graph_version_read = 1;
            runEvent(r);
            if (r.active) drive(r, false, 8);
          });
          send(res, r, 201);
          return true;
        }
        send(res, page(runs, url.searchParams.get("cursor"), 50, (r) => -Date.parse(r.created_at) - runs.indexOf(r) / 1000));
        return true;
      }
      const det = /^investigations\/([^/]+)$/.exec(rest);
      if (det) {
        const r = runs.find((x) => x.id === det[1]);
        if (!r) return err(res, 404, "not_found", "No such investigation."), true;
        const all = steps.get(r.id) ?? [];
        send(res, { run: r, steps: page(all, url.searchParams.get("cursor"), 50, (s) => s.seq), notes: notes.filter((n) => n.run_id === r.id).slice(0, 500) });
        return true;
      }
      const stop = /^investigations\/([^/]+)\/stop$/.exec(rest);
      if (stop) {
        const r = runs.find((x) => x.id === stop[1]);
        if (!r) return err(res, 404, "not_found", "No such investigation."), true;
        if (!r.active) return err(res, 409, "investigation_not_active", "This investigation has already ended."), true;
        r.stop_requested_at ??= iso(Date.now());
        // Nobody works on a queued run: it ends at once, and the answer already shows it ended. A running run is stopped by its worker.
        if (r.status === "queued") finish(r, "stopped", "operator_stop", "Stopped by the operator before the investigation began.");
        send(res, r);
        return true;
      }
      if (rest === `cases/${c.id}/notes`) {
        send(res, page(notes, url.searchParams.get("cursor"), 50, (n) => notes.indexOf(n)));
        return true;
      }
      if (rest === `cases/${c.id}/events`) {
        res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-store" });
        const header = (req.headers["last-event-id"] as string | undefined) ?? url.searchParams.get("last_event_id") ?? "";
        const last = Number(header) || 0;
        res.write(": mock\n\n");
        for (const e of log) if (e.id > last) res.write(`id: ${e.id}\nevent: ${e.event}\ndata: ${JSON.stringify(e.data)}\n\n`);
        clients.add(res);
        const ka = setInterval(() => res.write(": keepalive\n\n"), 15000);
        req.on("close", () => {
          clearInterval(ka);
          clients.delete(res);
        });
        return true;
      }
      return false;
    },
  };
}
