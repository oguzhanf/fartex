/**
 * The investigator, as the portal shows it: the state of a run in plain words, its use of the limits, the live trace,
 * and the notes with their citations. Pure functions, so that they can be tested. Nothing here reads the network.
 *
 * Honesty rules. A note is the model's reading of the case, written by an AI model. It is never a verdict, and it
 * never replaces the words of a finding ("Rule matched"). Its text is model output: it is shown as plain text only.
 */
import type { Citation, InvestigationNote, InvestigationRun, InvestigationStep, ModelStatus } from "./api";
import type { Selection } from "./activity";
import { showText } from "./text";
import type { Tone } from "./tone";

/** The kinds of entity of the graph. Not imported from the graph model: that module imports the tone map, which imports this one. */
const ENTITY_KINDS = ["host", "account", "process", "file", "address"] as const;
type EntityKind = (typeof ENTITY_KINDS)[number];
const isEntityKind = (k: string): k is EntityKind => (ENTITY_KINDS as readonly string[]).includes(k);

/** The limits of one run, as the investigator enforces them (M1d plan, Global Constraints). The portal only shows them. */
export const RUN_LIMITS = { turns: 40, inputTokens: 400_000, outputTokens: 40_000, seconds: 20 * 60 } as const;

export const NOTE_LABEL = "Investigator's account (AI)";
export const READING_LABEL = "The model's reading";
export const NO_MODEL_REASON = "No AI model is configured. Run `fartex model set` on the server.";

/** What the portal knows about the model: still loading, read, or not readable. */
export type ModelState = { kind: "loading" } | { kind: "ok"; status: ModelStatus } | { kind: "unreachable"; http: boolean };

// The run state lives in `runState.ts` (the tone map of the first screen needs it, and nothing else of this module).
import { runState, type RunState } from "./runState";
export { runState, type RunState };

export const isActive = (r: Pick<InvestigationRun, "status">): boolean => r.status === "queued" || r.status === "running";

const FALLBACK: Record<RunState, string> = {
  queued: "The investigation is waiting for the investigator to pick it up.",
  running: "The investigator is reading the case.",
  done: "The investigation finished.",
  limit: "The investigation reached one of its limits and stopped. The notes written so far are kept.",
  refused: "The model declined to continue, so the investigation stopped. The notes written so far are kept.",
  failed: "The investigation failed. The notes written so far are kept.",
  cancelled: "Stopped by operator. The notes written so far are kept.",
  stopped: "The investigation stopped. The notes written so far are kept.",
  unknown: "The state of this investigation is not known to this portal.",
};

/** The plain sentence for a run: the server's own words first. */
export function runMessage(r: InvestigationRun): string {
  if (isActive(r) && r.stop_requested_at) return "A stop was requested. The investigator applies it at its next step.";
  if (r.message) return r.message;
  if (r.status === "failed" && r.stop_reason === "interrupted") return "The investigation was interrupted, because the investigator restarted while it ran. The notes written so far are kept.";
  return FALLBACK[runState(r)];
}

export interface Meter {
  used: number;
  max: number;
  /** The share of the limit, between 0 and 1. */
  frac: number;
  reached: boolean;
}
const meter = (used: number, max: number): Meter => {
  const u = Number.isFinite(used) && used > 0 ? used : 0;
  return { used: u, max, frac: Math.min(1, u / max), reached: u >= max };
};

/** Turns and tokens against the limits. The portal shows tokens, never a price. */
export function usageOf(r: Pick<InvestigationRun, "turns" | "tokens_in" | "tokens_out">) {
  return {
    turns: meter(r.turns, RUN_LIMITS.turns),
    tokensIn: meter(r.tokens_in, RUN_LIMITS.inputTokens),
    tokensOut: meter(r.tokens_out, RUN_LIMITS.outputTokens),
  };
}

/** Seconds since the run started: to `now` while it is active, to its finish time when it ended. Null before it started. */
export function elapsedSeconds(r: InvestigationRun, now: Date): number | null {
  if (!r.started_at) return null;
  const from = Date.parse(r.started_at);
  if (Number.isNaN(from)) return null;
  const end = isActive(r) || !r.finished_at ? now.getTime() : Date.parse(r.finished_at);
  const to = Number.isNaN(end) ? now.getTime() : end;
  return Math.max(0, Math.round((to - from) / 1000));
}

/** Whether the Investigate action is on. When it is off, `reason` says why in plain words. */
export function canInvestigate(model: ModelState, runs: readonly InvestigationRun[], starting: boolean): { ok: boolean; reason: string | null } {
  if (model.kind === "loading") return { ok: false, reason: "Checking whether an AI model is configured." };
  if (model.kind === "unreachable") return { ok: false, reason: "The AI model status could not be read. Try again in a moment." };
  if (!model.status.configured) return { ok: false, reason: NO_MODEL_REASON };
  if (starting) return { ok: false, reason: "Starting the investigation." };
  const active = runs.find(isActive);
  if (active) return { ok: false, reason: `An investigation is already ${active.status === "queued" ? "queued" : "running"} on this case.` };
  return { ok: true, reason: null };
}

// --- notes -----------------------------------------------------------------------------------------

const shortId = (id: string) => id.slice(0, 8);

export const MODEL_NOT_RECORDED = "model not recorded";

/**
 * The model that wrote a run or a note, as the server recorded it when the run began: "claude-opus-5-5 (anthropic)".
 * It is the model of that run and never the model that is connected now, which can be another one. A run or a note that
 * has no record (it was made before the server kept it, or the gateway did not say) shows "model not recorded".
 * Both parts or none: half a record is no record. The text comes from the server and is made safe to show.
 */
export function runModel(x: { model_family?: string | null; model_id?: string | null }): string {
  if (typeof x.model_family !== "string" || typeof x.model_id !== "string" || !x.model_family || !x.model_id) return MODEL_NOT_RECORDED;
  return `${showText(x.model_id, 80)} (${showText(x.model_family, 40)})`;
}

/** "Written by the AI model claude-opus-5-5 (anthropic), run 11111111". The model is the one that wrote this note. */
export function noteAuthor(note: Pick<InvestigationNote, "run_id" | "model_family" | "model_id">): string {
  return `Written by the AI model ${runModel(note) === MODEL_NOT_RECORDED ? `(${MODEL_NOT_RECORDED})` : runModel(note)}, run ${shortId(note.run_id)}`;
}

/**
 * The line that a note carries when the connected model failed its qualification check. The check belongs to the model
 * that is connected now, so a note that another model wrote (its own record names a different model) does not get it.
 * A note with no record keeps the line: it cannot be shown to be from another model.
 */
export function noteWarning(model: ModelState, note?: Pick<InvestigationNote, "model_family" | "model_id">): string | null {
  if (model.kind === "ok" && model.status.qualification.state === "not_qualified") {
    const recorded = note && typeof note.model_family === "string" && typeof note.model_id === "string";
    if (recorded && (note.model_family !== model.status.family || note.model_id !== model.status.model)) return null;
    return "The connected model did not pass its qualification check. Treat this note with extra care.";
  }
  return null;
}

export type CitationTarget = { open: Selection; occurrence?: string } | { unavailable: string };

/**
 * Where a citation leads. The `href` of a citation is an API path: it is never followed. A citation with no `href` is an
 * item that is not available in this case, and is shown as plain text.
 */
export function citationTarget(c: Citation): CitationTarget {
  if (c.href === null || c.href === undefined) return { unavailable: "This item is not available in the case any more." };
  switch (c.kind) {
    case "finding":
      return { open: { kind: "finding", id: c.id } };
    case "occurrence":
      return c.finding_id ? { open: { kind: "finding", id: c.finding_id }, occurrence: c.id } : { unavailable: "The finding of this event is not known." };
    case "evidence":
      return { open: { kind: "evidence", id: c.id } };
    case "entity":
      return c.entity_kind && isEntityKind(c.entity_kind) ? { open: { kind: c.entity_kind, id: c.id } } : { unavailable: "This kind of item cannot be opened here." };
    default:
      return { unavailable: "This kind of item cannot be opened here." };
  }
}

const findingOf = (c: Citation): string | null => (c.kind === "finding" ? c.id : c.kind === "occurrence" ? (c.finding_id ?? null) : null);

/** The notes that cite this finding, or one of its events. */
export function notesCiting(notes: readonly InvestigationNote[], findingId: string): InvestigationNote[] {
  return notes.filter((n) => n.citations.some((c) => findingOf(c) === findingId));
}

/** How many notes reach each host: by a finding on it, an event of such a finding, or the host itself. A note counts once for a host. */
export function notesPerHost(notes: readonly InvestigationNote[], findings: readonly { id: string; host?: { id: string } | null }[]): Map<string, number> {
  const hostOf = new Map<string, string>();
  for (const f of findings) if (f.host?.id) hostOf.set(f.id, f.host.id);
  const out = new Map<string, number>();
  for (const n of notes) {
    const hosts = new Set<string>();
    for (const c of n.citations) {
      const f = findingOf(c);
      const h = f ? hostOf.get(f) : c.kind === "entity" && c.entity_kind === "host" ? c.id : undefined;
      if (h) hosts.add(h);
    }
    for (const h of hosts) out.set(h, (out.get(h) ?? 0) + 1);
  }
  return out;
}

// --- steps -----------------------------------------------------------------------------------------

export interface StepRow {
  seq: number;
  kind: string;
  /** "Model turn", "Tool call", "Tool result", "Note", "Error", or the kind as it came. */
  word: string;
  tone: Tone;
  summary: string;
  /** The tool, for a call or a result. */
  tool: string;
  /** What it was asked: `id=f1, limit=5`. Empty when not known. */
  on: string;
  /** The time since the step before (or since the start for the first step), in milliseconds. */
  tookMs: number | null;
  tokens: string;
  at: string;
}

const KIND: Record<string, [string, Tone]> = {
  model_turn: ["Model turn", "active"],
  tool_call: ["Tool call", "neutral"],
  tool_result: ["Tool result", "neutral"],
  note: ["Note", "ok"],
  error: ["Error", "bad"],
};

const has = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);

/** `id=f1, limit=5` from the arguments of a call. A long text argument (the text of a note) is left out. */
function argsText(payload: unknown): string {
  if (!payload || typeof payload !== "object") return "";
  const a = (payload as { arguments?: unknown }).arguments;
  if (!a || typeof a !== "object" || Array.isArray(a)) return "";
  const parts: string[] = [];
  for (const k of Object.keys(a).sort()) {
    const v = (a as Record<string, unknown>)[k];
    if (k === "text") continue;
    if (typeof v === "number" || typeof v === "boolean") parts.push(`${k}=${v}`);
    else if (typeof v === "string") parts.push(`${k}=${v.length > 40 ? v.slice(0, 39) + "…" : v}`);
  }
  return parts.join(", ");
}

const RESULT = /^([A-Za-z0-9_.-]{1,64})\((.*)\) returned \d+ bytes/;

export function stepRows(run: Pick<InvestigationRun, "started_at">, steps: readonly InvestigationStep[]): StepRow[] {
  const sorted = [...steps].sort((a, b) => a.seq - b.seq);
  let prev = run.started_at ? Date.parse(run.started_at) : NaN;
  return sorted.map((s) => {
    const t = Date.parse(s.at);
    const tookMs = Number.isNaN(t) || Number.isNaN(prev) ? null : Math.max(0, t - prev);
    if (!Number.isNaN(t)) prev = t;
    const [word, tone] = has(KIND, s.kind) ? KIND[s.kind] : [String(s.kind), "neutral" as Tone];
    let tool = "";
    let on = "";
    if (s.kind === "tool_call") {
      const p = s.payload as { name?: unknown } | null;
      tool = p && typeof p.name === "string" ? p.name : s.summary.replace(/^Call:\s*/, "");
      on = argsText(s.payload);
    } else if (s.kind === "tool_result") {
      const m = RESULT.exec(s.summary);
      if (m) {
        tool = m[1];
        on = m[2];
      }
    }
    const tokens = s.tokens_in > 0 || s.tokens_out > 0 ? `${s.tokens_in} in, ${s.tokens_out} out` : "";
    return { seq: s.seq, kind: s.kind, word, tone, summary: s.summary, tool, on, tookMs, tokens, at: s.at };
  });
}

// --- freshness -------------------------------------------------------------------------------------

/** A run that is read this long ago may have ended since. */
export const RUN_STALE_MS = 20_000;

/**
 * Whether the portal must not claim that an active run is still active. While the stream is down, or when the run was not
 * read lately, a run that says `running` may have ended: the view says so and loads the run again. A run that ended is final.
 */
export function runIsStale(r: Pick<InvestigationRun, "status">, o: { liveKind: string; fetchedAt: Date | null; now: Date }): boolean {
  if (!isActive(r)) return false;
  if (o.liveKind !== "live") return true;
  if (o.fetchedAt === null) return true;
  return o.now.getTime() - o.fetchedAt.getTime() > RUN_STALE_MS;
}

// --- small formats ---------------------------------------------------------------------------------

/** `1:12` for 72 seconds: the elapsed time of a run, against its limit of `20:00`. */
export function formatTimer(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** The time since the step before: `+120 ms`, `+0.8 s`, `+1:15`. */
export function formatTook(ms: number | null): string {
  if (ms === null) return "";
  if (ms < 1000) return `+${Math.round(ms)} ms`;
  if (ms < 60000) return `+${(ms / 1000).toFixed(1)} s`;
  return `+${formatTimer(ms / 1000)}`;
}

/** `400,000`: tokens and counts, always with an English separator. */
export function formatCount(n: number): string {
  return Math.max(0, Math.trunc(Number.isFinite(n) ? n : 0)).toLocaleString("en-US");
}
