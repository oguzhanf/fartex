import { describe, expect, it } from "vitest";
import type { Citation, InvestigationNote, InvestigationRun, InvestigationStep, ModelStatus } from "./api";
import {
  canInvestigate,
  citationTarget,
  elapsedSeconds,
  formatCount,
  formatTimer,
  formatTook,
  isActive,
  NO_MODEL_REASON,
  MODEL_NOT_RECORDED,
  noteAuthor,
  noteWarning,
  notesCiting,
  notesPerHost,
  NOTE_LABEL,
  READING_LABEL,
  RUN_LIMITS,
  runIsStale,
  runMessage,
  runModel,
  runState,
  stepRows,
  usageOf,
  type ModelState,
} from "./investigations";

const run = (o: Partial<InvestigationRun> = {}): InvestigationRun => ({
  id: "11111111-1111-4111-8111-111111111111",
  case_id: "22222222-2222-4222-8222-222222222222",
  role: "lead_investigator",
  status: "queued",
  stop_reason: "",
  message: "",
  requested_by: "operator",
  graph_version_read: null,
  tokens_in: 0,
  tokens_out: 0,
  turns: 0,
  model_family: null,
  model_id: null,
  stop_requested_at: null,
  created_at: "2026-12-12T08:02:00Z",
  started_at: null,
  finished_at: null,
  active: true,
  ...o,
});

const model = (o: Partial<ModelStatus> = {}): ModelStatus => ({
  configured: true,
  family: "openai_compatible",
  model: "demo/model",
  host: "models.example:8443",
  stays_on_network: false,
  data_notice: "Case data is sent to models.example:8443.",
  qualification: { state: "qualified", label: "qualified", limits: [], reasons: [], checked_at: "2026-12-12T08:01:00Z" },
  connect_hint: null,
  label: "demo/model (qualified)",
  ...o,
});
const ok = (m: ModelStatus): ModelState => ({ kind: "ok", status: m });

describe("runState: the seven states an analyst sees", () => {
  it("names queued and running", () => {
    expect(runState(run({ status: "queued" }))).toBe("queued");
    expect(runState(run({ status: "running", active: true }))).toBe("running");
  });
  it("names done and failed", () => {
    expect(runState(run({ status: "done", active: false }))).toBe("done");
    expect(runState(run({ status: "failed", stop_reason: "gateway_down", active: false }))).toBe("failed");
  });
  it("tells a limit from a refusal from an operator stop, though all three are `stopped`", () => {
    const s = (stop_reason: string) => runState(run({ status: "stopped", stop_reason, active: false }));
    for (const r of ["turn_limit", "input_token_limit", "output_token_limit", "time_limit", "context_limit"]) expect(s(r), r).toBe("limit");
    expect(s("refused")).toBe("refused");
    expect(s("filtered")).toBe("refused");
    expect(s("operator_stop")).toBe("cancelled");
  });
  it("shows an unknown stop reason as a plain stop, not as a failure", () => {
    expect(runState(run({ status: "stopped", stop_reason: "something_new", active: false }))).toBe("stopped");
  });
  it("shows an unknown status as itself, never as running", () => {
    expect(runState(run({ status: "weird", active: false }))).toBe("unknown");
  });
});

describe("runMessage", () => {
  it("uses the words of the server first", () => {
    expect(runMessage(run({ status: "stopped", stop_reason: "turn_limit", message: "The investigation reached its limit of 40 turns and stopped." }))).toBe("The investigation reached its limit of 40 turns and stopped.");
  });
  it("has plain words of its own when the server sent none", () => {
    expect(runMessage(run({ status: "queued" }))).toMatch(/waiting/i);
    expect(runMessage(run({ status: "running" }))).toMatch(/reading the case/i);
    expect(runMessage(run({ status: "done" }))).toMatch(/finished/i);
    expect(runMessage(run({ status: "stopped", stop_reason: "operator_stop" }))).toMatch(/stopped by operator/i);
    expect(runMessage(run({ status: "failed" }))).toMatch(/failed/i);
  });
  it("explains a run that the investigator ended when it restarted (failed, interrupted)", () => {
    expect(runMessage(run({ status: "failed", stop_reason: "interrupted" }))).toMatch(/interrupted/i);
  });
  it("shows a stop answer that already ended the run as ended, not as running", () => {
    // POST /investigations/{id}/stop can return the run ended: stopped, operator_stop, finished_at set, active false.
    const ended = run({ status: "stopped", stop_reason: "operator_stop", active: false, finished_at: "2026-12-12T08:03:00Z", stop_requested_at: "2026-12-12T08:03:00Z" });
    expect(runState(ended)).toBe("cancelled");
    expect(isActive(ended)).toBe(false);
    expect(runMessage(ended)).not.toMatch(/stop was requested/i);
  });
  it("says that a stop is being applied while the run is still active", () => {
    expect(runMessage(run({ status: "running", stop_requested_at: "2026-12-12T08:03:00Z" }))).toMatch(/stop was requested/i);
  });
});

describe("usageOf: tokens and turns against the limits", () => {
  it("states the limits of the investigator", () => {
    expect(RUN_LIMITS).toEqual({ turns: 40, inputTokens: 400_000, outputTokens: 40_000, seconds: 1200 });
  });
  it("gives the share of each limit, up to 1", () => {
    const u = usageOf(run({ turns: 10, tokens_in: 100_000, tokens_out: 50_000 }));
    expect(u.turns).toMatchObject({ used: 10, max: 40, frac: 0.25 });
    expect(u.tokensIn.frac).toBe(0.25);
    expect(u.tokensOut.frac).toBe(1);
  });
  it("marks a limit that is reached", () => {
    expect(usageOf(run({ turns: 40 })).turns.reached).toBe(true);
    expect(usageOf(run({ turns: 39 })).turns.reached).toBe(false);
  });
  it("copes with nothing used", () => {
    expect(usageOf(run()).turns.frac).toBe(0);
  });
});

describe("elapsedSeconds", () => {
  const now = new Date("2026-12-12T08:02:30Z");
  it("is null before the run started", () => {
    expect(elapsedSeconds(run(), now)).toBeNull();
  });
  it("runs on with the clock while the run is active", () => {
    expect(elapsedSeconds(run({ status: "running", started_at: "2026-12-12T08:02:10Z" }), now)).toBe(20);
  });
  it("stops at the finish time when the run ended", () => {
    expect(elapsedSeconds(run({ status: "done", active: false, started_at: "2026-12-12T08:00:00Z", finished_at: "2026-12-12T08:01:05Z" }), now)).toBe(65);
  });
  it("never goes below zero", () => {
    expect(elapsedSeconds(run({ status: "running", started_at: "2026-12-12T09:00:00Z" }), now)).toBe(0);
  });
});

describe("canInvestigate: the action and the plain reason when it is off", () => {
  it("says what to run when no model is configured", () => {
    const r = canInvestigate(ok(model({ configured: false, model: null })), [], false);
    expect(r).toEqual({ ok: false, reason: "No AI model is configured. Run `fartex model set` on the server." });
    expect(NO_MODEL_REASON).toBe("No AI model is configured. Run `fartex model set` on the server.");
  });
  it("is on with a configured model, whatever its qualification", () => {
    for (const state of ["not_checked", "qualified", "qualified_with_limits", "not_qualified", "inconclusive"]) {
      expect(canInvestigate(ok(model({ qualification: { state, label: state, limits: [], reasons: [], checked_at: null } })), [], false).ok, state).toBe(true);
    }
  });
  it("is off while a run is queued or running", () => {
    const r = canInvestigate(ok(model()), [run({ status: "running" })], false);
    expect(r.ok).toBe(false);
    expect(r.reason).toMatch(/already (queued|running)/i);
    expect(canInvestigate(ok(model()), [run({ status: "queued" })], false).ok).toBe(false);
  });
  it("is on again when the runs are all over", () => {
    expect(canInvestigate(ok(model()), [run({ status: "done", active: false })], false).ok).toBe(true);
  });
  it("is off while the start request is on its way", () => {
    expect(canInvestigate(ok(model()), [], true).ok).toBe(false);
  });
  it("is off, with a reason, while the model status is unknown", () => {
    expect(canInvestigate({ kind: "loading" }, [], false).ok).toBe(false);
    const r = canInvestigate({ kind: "unreachable", http: true }, [], false);
    expect(r.ok).toBe(false);
    expect(r.reason).toMatch(/model status/i);
  });
});

describe("the notes", () => {
  const cite = (c: Partial<Citation> & Pick<Citation, "kind" | "id" | "label">): Citation => ({ href: "/api/v1/x", ...c });
  const note = (o: Partial<InvestigationNote> = {}): InvestigationNote => ({
    id: "n1",
    case_id: "c",
    run_id: "11111111-1111-4111-8111-111111111111",
    seq: 1,
    text: "The event log contains a matching record.",
    certainty: "observed",
    citations: [],
    model_family: "anthropic",
    model_id: "claude-opus-5-5",
    created_at: "2026-12-12T08:02:02Z",
    ...o,
  });

  it("labels a note as the model's reading, written by an AI, with the model of its run and the run", () => {
    expect(NOTE_LABEL).toBe("Investigator's account (AI)");
    expect(READING_LABEL).toBe("The model's reading");
    const who = noteAuthor(note());
    expect(who).toContain("AI model");
    expect(who).toContain("claude-opus-5-5 (anthropic)");
    expect(who).toContain("11111111");
  });
  it("shows model not recorded for a note with no model, and never the model that is connected now", () => {
    const who = noteAuthor(note({ model_family: null, model_id: null, run_id: "22222222-2222-4222-8222-222222222222" }));
    expect(who).toContain("AI model");
    expect(who).toContain(MODEL_NOT_RECORDED);
    expect(who).toContain("22222222");
    // Half a record is no record: both parts or none.
    expect(noteAuthor(note({ model_family: "anthropic", model_id: null }))).toContain(MODEL_NOT_RECORDED);
    expect(noteAuthor(note({ model_family: null, model_id: "claude-opus-5-5" }))).toContain(MODEL_NOT_RECORDED);
    expect(MODEL_NOT_RECORDED).toBe("model not recorded");
  });
  it("keeps the model of the note when the model that is connected changes", () => {
    const written = note({ model_family: "anthropic", model_id: "claude-opus-5-5" });
    const before = noteAuthor(written);
    // The connected model changes: the note, which holds its own model, reads the same. noteAuthor takes the note
    // and nothing about the connected model, so it cannot show another name.
    const nowConnected = model({ family: "openai_compatible", model: "demo/new-model", label: "demo/new-model (qualified)" });
    expect(nowConnected.model).toBe("demo/new-model");
    expect(noteAuthor(written)).toBe(before);
    expect(noteAuthor(written)).not.toContain("demo/new-model");
    // A note of a run made under a model that was never recorded does not borrow the connected one either.
    expect(noteAuthor(note({ model_family: null, model_id: null }))).not.toContain("demo/new-model");
    expect(runModel(run({ model_family: null, model_id: null }))).toBe(MODEL_NOT_RECORDED);
  });
  it("names the model of a run with its family, and says plainly when there is none", () => {
    expect(runModel(run({ model_family: "openai_compatible", model_id: "demo/model" }))).toBe("demo/model (openai_compatible)");
    expect(runModel(run())).toBe(MODEL_NOT_RECORDED);
    expect(runModel(note({ model_family: "a", model_id: "m" }))).toBe("m (a)");
    // The model id and the family come from the server as text: control and direction characters are made visible.
    expect(runModel(run({ model_family: "anthropic", model_id: "claude‮-x" }))).not.toContain("‮");
    expect(runModel(run({ model_family: "anthropic", model_id: "m".repeat(300) })).length).toBeLessThan(160);
  });
  it("warns on every note when the model failed its qualification check", () => {
    const unqualified = ok(model({ qualification: { state: "not_qualified", label: "not qualified", limits: [], reasons: [], checked_at: null } }));
    expect(noteWarning(unqualified)).toMatch(/did not pass/i);
    expect(noteWarning(ok(model()))).toBeNull();
    expect(noteWarning({ kind: "loading" })).toBeNull();
  });
  it("does not warn about a model that did not write the note", () => {
    // The check belongs to the model that is connected now (demo/model). A note of another model is not covered by it.
    const unqualified = ok(model({ model: "demo/model", family: "openai_compatible", qualification: { state: "not_qualified", label: "not qualified", limits: [], reasons: [], checked_at: null } }));
    expect(noteWarning(unqualified, note({ model_family: "anthropic", model_id: "claude-opus-5-5" }))).toBeNull();
    expect(noteWarning(unqualified, note({ model_family: "openai_compatible", model_id: "demo/model" }))).toMatch(/did not pass/i);
    // A note with no recorded model keeps the warning: it cannot be shown to be from another model.
    expect(noteWarning(unqualified, note({ model_family: null, model_id: null }))).toMatch(/did not pass/i);
  });
  describe("citationTarget", () => {
    it("opens a finding", () => {
      expect(citationTarget(cite({ kind: "finding", id: "f1", label: "F-0001 X", ref: "F-0001" }))).toEqual({ open: { kind: "finding", id: "f1" } });
    });
    it("opens the parent finding of an occurrence", () => {
      expect(citationTarget(cite({ kind: "occurrence", id: "42", label: "F-0001 occurrence", finding_id: "f1" }))).toEqual({ open: { kind: "finding", id: "f1" }, occurrence: "42" });
    });
    it("opens evidence", () => {
      expect(citationTarget(cite({ kind: "evidence", id: "e1", label: "Security.evtx" }))).toEqual({ open: { kind: "evidence", id: "e1" } });
    });
    it("opens an entity by its kind", () => {
      expect(citationTarget(cite({ kind: "entity", id: "h1", label: "HOST1", entity_kind: "host" }))).toEqual({ open: { kind: "host", id: "h1" } });
    });
    it("is not a link when the item is not available (href null)", () => {
      const t = citationTarget({ kind: "evidence", id: "e9", label: "Item no longer available", href: null });
      expect("open" in t).toBe(false);
    });
    it("is not a link for a kind it does not know, or an entity of an unknown kind", () => {
      expect("open" in citationTarget(cite({ kind: "mystery", id: "1", label: "x" }))).toBe(false);
      expect("open" in citationTarget(cite({ kind: "entity", id: "1", label: "x", entity_kind: "weird" }))).toBe(false);
    });
    it("never uses the href as a link target", () => {
      const t = citationTarget(cite({ kind: "finding", id: "f1", label: "F", href: "javascript:alert(1)" }));
      expect(JSON.stringify(t)).not.toContain("javascript");
    });
  });

  describe("notesCiting: the notes on one finding's detail", () => {
    const ns = [
      note({ id: "a", citations: [cite({ kind: "finding", id: "f1", label: "F-0001" })] }),
      note({ id: "b", citations: [cite({ kind: "occurrence", id: "42", label: "o", finding_id: "f1" })] }),
      note({ id: "c", citations: [cite({ kind: "finding", id: "f2", label: "F-0002" })] }),
      note({ id: "d", citations: [] }),
    ];
    it("finds the notes that cite the finding or one of its occurrences", () => {
      expect(notesCiting(ns, "f1").map((n) => n.id)).toEqual(["a", "b"]);
    });
    it("finds nothing for a finding no note cites", () => {
      expect(notesCiting(ns, "f9")).toEqual([]);
    });
  });

  describe("notesPerHost: the count on a row of the hosts overview", () => {
    const findings = [
      { id: "f1", host: { id: "h1", display: "A" } },
      { id: "f2", host: { id: "h2", display: "B" } },
      { id: "f3", host: null },
    ];
    it("counts a note once for each host it reaches, by finding, by occurrence or by the host itself", () => {
      const ns = [
        note({ id: "a", citations: [cite({ kind: "finding", id: "f1", label: "x" }), cite({ kind: "occurrence", id: "1", label: "y", finding_id: "f1" })] }),
        note({ id: "b", citations: [cite({ kind: "finding", id: "f1", label: "x" }), cite({ kind: "entity", id: "h2", label: "B", entity_kind: "host" })] }),
        note({ id: "c", citations: [cite({ kind: "finding", id: "f3", label: "x" })] }),
      ];
      const m = notesPerHost(ns, findings);
      expect(m.get("h1")).toBe(2);
      expect(m.get("h2")).toBe(1);
      expect(m.size).toBe(2);
    });
    it("ignores an account that is not a host", () => {
      const m = notesPerHost([note({ citations: [cite({ kind: "entity", id: "h1", label: "x", entity_kind: "account" })] })], findings);
      expect(m.size).toBe(0);
    });
  });
});

describe("stepRows: the live trace", () => {
  const at = (s: number) => new Date(Date.parse("2026-12-12T08:02:00Z") + s * 1000).toISOString();
  const step = (o: Partial<InvestigationStep> & Pick<InvestigationStep, "seq" | "kind">): InvestigationStep => ({
    run_id: "r",
    summary: "",
    payload: {},
    payload_bytes: 2,
    tokens_in: 0,
    tokens_out: 0,
    at: at(0),
    ...o,
  });
  const r = run({ status: "running", started_at: at(0) });

  it("gives each step a word, the time since the step before, and what it was about", () => {
    const rows = stepRows(r, [
      step({ seq: 1, kind: "model_turn", summary: "Model turn 1: 1 tool calls, 900 input and 40 output tokens.", tokens_in: 900, tokens_out: 40, at: at(2) }),
      step({ seq: 2, kind: "tool_call", summary: "Call: get_finding", payload: { kind: "tool_use", id: "c1", name: "get_finding", arguments: { id: "f1", limit: 5, text: "hidden" } }, at: at(2) }),
      step({ seq: 3, kind: "tool_result", summary: "get_finding(id=f1) returned 1204 bytes", at: at(3.5) }),
    ]);
    expect(rows.map((x) => x.word)).toEqual(["Model turn", "Tool call", "Tool result"]);
    expect(rows[0].tookMs).toBe(2000);
    expect(rows[1].tookMs).toBe(0);
    expect(rows[2].tookMs).toBe(1500);
    expect(rows[1].tool).toBe("get_finding");
    expect(rows[1].on).toBe("id=f1, limit=5");
    expect(rows[0].tokens).toBe("900 in, 40 out");
    expect(rows[2].tool).toBe("get_finding");
  });
  it("takes the tool of a result from its summary", () => {
    const rows = stepRows(r, [step({ seq: 1, kind: "tool_result", summary: "list_findings(severity=high) returned 90 bytes", at: at(1) })]);
    expect(rows[0].tool).toBe("list_findings");
    expect(rows[0].on).toBe("severity=high");
  });
  it("marks an error step as bad and a note step by its tone", () => {
    const rows = stepRows(r, [step({ seq: 1, kind: "error", summary: "x", at: at(1) }), step({ seq: 2, kind: "note", summary: "Note 1 recorded (observed, 1 citations).", at: at(2) })]);
    expect(rows[0].tone).toBe("bad");
    expect(rows[1].tone).toBe("ok");
  });
  it("shows an unknown kind as plain text", () => {
    expect(stepRows(r, [step({ seq: 1, kind: "odd", at: at(1) })])[0].word).toBe("odd");
  });
  it("copes with a payload that was cut", () => {
    const rows = stepRows(r, [step({ seq: 1, kind: "tool_call", summary: "Call: x", payload: { truncated: true, bytes: 40000 }, payload_bytes: 40000, at: at(1) })]);
    expect(rows[0].on).toBe("");
  });
  it("keeps the order of the steps", () => {
    const rows = stepRows(r, [step({ seq: 2, kind: "note", at: at(2) }), step({ seq: 1, kind: "model_turn", at: at(1) })]);
    expect(rows.map((x) => x.seq)).toEqual([1, 2]);
  });
});

describe("runIsStale: never show a stale `running`", () => {
  const now = new Date("2026-12-12T08:10:00Z");
  const running = run({ status: "running" });
  it("is not stale when the stream is live and the run was read lately", () => {
    expect(runIsStale(running, { liveKind: "live", fetchedAt: new Date("2026-12-12T08:09:58Z"), now })).toBe(false);
  });
  it("is stale while the stream is down: the run may have ended unseen", () => {
    expect(runIsStale(running, { liveKind: "reconnecting", fetchedAt: new Date("2026-12-12T08:09:58Z"), now })).toBe(true);
    expect(runIsStale(running, { liveKind: "offline", fetchedAt: new Date("2026-12-12T08:09:58Z"), now })).toBe(true);
  });
  it("is stale when the run has not been read for 20 seconds, whatever the stream says", () => {
    expect(runIsStale(running, { liveKind: "live", fetchedAt: new Date("2026-12-12T08:09:30Z"), now })).toBe(true);
  });
  it("is never stale for a run that has ended", () => {
    expect(runIsStale(run({ status: "done", active: false }), { liveKind: "offline", fetchedAt: null, now })).toBe(false);
  });
  it("is stale when the run was never read", () => {
    expect(runIsStale(running, { liveKind: "live", fetchedAt: null, now })).toBe(true);
  });
});

describe("the small formats of the run view", () => {
  it("writes elapsed time as minutes and seconds", () => {
    expect(formatTimer(0)).toBe("0:00");
    expect(formatTimer(72)).toBe("1:12");
    expect(formatTimer(1200)).toBe("20:00");
    expect(formatTimer(3725)).toBe("62:05");
    expect(formatTimer(-4)).toBe("0:00");
  });
  it("writes the time of a step", () => {
    expect(formatTook(0)).toBe("+0 ms");
    expect(formatTook(120)).toBe("+120 ms");
    expect(formatTook(800)).toBe("+800 ms");
    expect(formatTook(1500)).toBe("+1.5 s");
    expect(formatTook(12500)).toBe("+12.5 s");
    expect(formatTook(75000)).toBe("+1:15");
    expect(formatTook(null)).toBe("");
  });
  it("writes tokens with thousands separators", () => {
    expect(formatCount(400000)).toBe("400,000");
    expect(formatCount(0)).toBe("0");
  });
});
