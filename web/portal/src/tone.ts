/**
 * The one status vocabulary. A colour, a glyph and a word always mean the same
 * thing on every screen. Every state and every severity in the portal goes
 * through a function here, and is shown by the one `StatusPill` component.
 */
import type { StateLabel } from "./status";
import type { CollectorState } from "./api";
import { statusWords } from "./collectionWords";
import type { ModelState } from "./investigations";
import { runState } from "./runState";
import { showText } from "./text";

export type Tone = "neutral" | "active" | "ok" | "wait" | "bad" | "critical";

export const TONES: Tone[] = ["neutral", "active", "ok", "wait", "bad", "critical"];

/** Colour is never the only cue: each tone has its own glyph. */
export const TONE_GLYPH: Record<Tone, string> = {
  neutral: "○",
  active: "◐",
  ok: "●",
  wait: "◔",
  bad: "▲",
  critical: "◆",
};

export type BorderStyle = "solid" | "dashed" | "dotted";

export interface ToneInfo {
  tone: Tone;
  label: string;
  /** True only while something is really running. */
  pulse?: boolean;
  /** Certainty of a finding: solid observed, dashed inferred, dotted possible. */
  border?: BorderStyle;
}

const t = (tone: Tone, label: string, extra: Partial<ToneInfo> = {}): ToneInfo => ({
  tone,
  label,
  ...extra,
});

const has = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);

const COLLECTION: Record<string, Tone> = {
  queued: "neutral",
  waiting_endpoint: "wait",
  running: "active",
  transferring: "active",
  done: "ok",
  partial: "wait",
  failed: "bad",
  cancelled: "neutral",
  expired: "bad",
};

export function collectionTone(status: string): ToneInfo {
  if (!has(COLLECTION, status)) return t("neutral", showText(String(status)));
  return t(COLLECTION[status], statusWords(status), {
    pulse: status === "running" || status === "transferring",
  });
}

const CASE: Record<string, [Tone, string]> = {
  open: ["neutral", "Open"],
  contained: ["ok", "Contained"],
  closed: ["neutral", "Closed"],
};

export function caseTone(status: string): ToneInfo {
  return has(CASE, status) ? t(CASE[status][0], CASE[status][1]) : t("neutral", showText(String(status)));
}

const SEVERITY: Record<string, [Tone, string]> = {
  info: ["neutral", "Info"],
  low: ["neutral", "Low"],
  medium: ["wait", "Medium"],
  high: ["bad", "High"],
  critical: ["critical", "Critical"],
};

/** Severity uses the same map as state. Critical is the only solid fill. */
export function severityTone(severity: string | null | undefined): ToneInfo {
  if (severity === null || severity === undefined) return t("neutral", "Not rated");
  return has(SEVERITY, severity)
    ? t(SEVERITY[severity][0], SEVERITY[severity][1])
    : t("neutral", showText(String(severity)));
}

const CERTAINTY: Record<string, [string, BorderStyle]> = {
  observed: ["Observed", "solid"],
  inferred: ["Inferred", "dashed"],
  possible: ["Possible", "dotted"],
};

/** Certainty changes the border, not the colour (DG-10). */
export function certaintyTone(certainty: string | null | undefined): ToneInfo {
  if (certainty === null || certainty === undefined) return t("neutral", "Not stated");
  return has(CERTAINTY, certainty)
    ? t("neutral", CERTAINTY[certainty][0], { border: CERTAINTY[certainty][1] })
    : t("neutral", showText(String(certainty)));
}

export function liveTone(kind: "live" | "connecting" | "reconnecting" | "offline"): ToneInfo {
  switch (kind) {
    case "live":
      return t("active", "Live", { pulse: true });
    case "connecting":
      return t("neutral", "Connecting");
    case "reconnecting":
      return t("wait", "Reconnecting");
    case "offline":
      return t("bad", "Offline");
  }
}

export function serverTone(label: StateLabel): ToneInfo {
  switch (label) {
    case "Ready":
      return t("ok", "Ready");
    case "Starting":
      return t("wait", "Starting");
    case "Cannot reach the server":
      return t("bad", "Cannot reach the server");
  }
}

export function endpointTone(connected: boolean): ToneInfo {
  return connected ? t("ok", "Connected") : t("neutral", "Not connected");
}

export function serviceTone(c: CollectorState | null | undefined): ToneInfo {
  if (!c) return t("neutral", "Unknown");
  return c.reachable ? t("ok", "Reachable") : t("bad", "Not reachable");
}

export function modelTone(model: string): ToneInfo {
  return model === "not configured" || model === "" ? t("neutral", "Not configured") : t("ok", showText(model, 40));
}

/**
 * The AI model pill of the status strip, from the model status route. "Gateway unreachable" is shown when a model is
 * configured and the server says its gateway could not be reached at the last probe (the `gateway` field: the
 * investigator service probes it, because the api container cannot). It is also what the portal can say when the server
 * answers the route with a fault. With no model connected an idle gateway is not a problem, so it is never shown then.
 */
export function modelPill(m: ModelState): ToneInfo {
  if (m.kind === "loading") return t("neutral", "Checking");
  if (m.kind === "unreachable") return m.http ? t("bad", "Gateway unreachable") : t("neutral", "Unknown");
  const s = m.status;
  if (!s.configured) return t("neutral", "Not configured");
  if (s.gateway?.state === "unreachable") return t("bad", "Gateway unreachable");
  const name = showText(s.model ?? "model", 40);
  switch (s.qualification.state) {
    case "qualified":
      return t("ok", `${name} (qualified)`);
    case "qualified_with_limits":
      return t("wait", `${name} (qualified with limits)`);
    case "not_qualified":
      return t("bad", `${name} (not qualified)`);
    case "inconclusive":
      return t("wait", `${name} (inconclusive)`);
    default:
      return t("neutral", `${name}, not checked`);
  }
}

/** A run of the investigator, in the one tone map. Only a run that is running pulses. */
export function runTone(r: { status: string; stop_reason: string }): ToneInfo {
  switch (runState(r)) {
    case "queued":
      return t("neutral", "Queued");
    case "running":
      return t("active", "Running", { pulse: true });
    case "done":
      return t("ok", "Done");
    case "limit":
      return t("wait", "Limit reached");
    case "refused":
      return t("wait", "Refused");
    case "failed":
      return t("bad", "Failed");
    case "cancelled":
      return t("neutral", "Stopped by operator");
    case "stopped":
      return t("wait", "Stopped");
    default:
      return t("neutral", showText(String(r.status), 30));
  }
}

export function custodyRecordTone(ok: boolean): ToneInfo {
  return ok ? t("ok", "No inconsistency found") : t("bad", "Inconsistent");
}

export function custodyFileTone(state: "verified" | "failed" | "never"): ToneInfo {
  switch (state) {
    case "verified":
      return t("ok", "Matched its hash");
    case "failed":
      return t("bad", "Failed its hash check");
    case "never":
      return t("neutral", "Not checked yet");
  }
}

export type UploadState = "queued" | "uploading" | "finishing" | "done" | "duplicate" | "failed";

export function uploadTone(state: UploadState): ToneInfo {
  switch (state) {
    case "queued":
      return t("neutral", "Waiting");
    case "uploading":
      return t("active", "Uploading", { pulse: true });
    case "finishing":
      return t("active", "Storing", { pulse: true });
    case "done":
      return t("ok", "Added");
    case "duplicate":
      return t("neutral", "Already in case");
    case "failed":
      return t("bad", "Failed");
  }
}

/** The graph draws a ring for these tones only. */
export function ringTone(tone: Tone): "active" | "wait" | "bad" | null {
  return tone === "active" || tone === "wait" || tone === "bad" ? tone : null;
}

/**
 * Words for the strip, beside the AI model pill, when a model is configured but the server has no fresh heartbeat of
 * its gateway (the investigator service is down or has not probed yet). It is not a problem of the gateway, so it is
 * not a bad pill. Nothing is said when no model is connected, or when the server does not send the field.
 */
export function gatewayNote(m: ModelState): string | null {
  return m.kind === "ok" && m.status.configured && m.status.gateway?.state === "unknown" ? "gateway status unknown" : null;
}
