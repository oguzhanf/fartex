/**
 * Words and small rules for detection results: the analysis pill of an evidence item, the first
 * line of a finding, rule credits, links, and the plain words of the activity edges.
 * Text that comes from the server and from evidence is shown through `showText`.
 */
import type { Analysis, EvidenceItem } from "./api";
import { showText } from "./text";
import type { ToneInfo } from "./tone";

export const plural = (n: number, word: string): string => `${n} ${word}${n === 1 ? "" : "s"}`;

const count = (n: number) => (n === 0 ? "no findings" : plural(n, "finding"));

/** The pill of an analysis state. Null when the server did not say (an older server). */
export function analysisInfo(a: Analysis | undefined | null): ToneInfo | null {
  if (!a) return null;
  switch (a.status) {
    case "running":
      return { tone: "active", label: "Analysing", pulse: true };
    case "queued":
      return { tone: "wait", label: "Waiting to be analysed" };
    case "done":
      return { tone: "ok", label: `Analysed: ${count(a.findings)}` };
    case "partial":
      return { tone: "wait", label: `Partly analysed: ${count(a.findings)}` };
    case "failed":
      return { tone: "bad", label: "Analysis failed" };
    case "not_event_log":
      return { tone: "neutral", label: "Not an event log" };
    case "not_analysed":
      return { tone: "neutral", label: "Not analysed yet" };
    default:
      return { tone: "neutral", label: showText(String(a.status), 40) };
  }
}

/** Whether "Analyse again" is offered: an event log that is not waiting or running. */
export function canAnalyseAgain(e: EvidenceItem): boolean {
  if (!e.event_log || !e.analysis) return false;
  return ["not_analysed", "done", "partial", "failed"].includes(e.analysis.status);
}

/** The address as the browser reads it, when it is an http or https address without credentials. Else null. */
export function safeLink(raw: string): string | null {
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return null;
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  if (u.hostname === "" || u.username !== "" || u.password !== "") return null;
  return u.href;
}

/** The credit that the Sigma licence asks for. The caller shows it through `Safe`. */
export function ruleCredit(authors: readonly string[] | undefined | null): string {
  const names = (authors ?? []).filter((a) => a.trim() !== "");
  return names.length > 0 ? `Rule by ${names.join(", ")}, Sigma rules, DRL 1.1` : "Rule from the Sigma rules, DRL 1.1";
}

/** The first line of a finding: what rule matched and where. It states a match, not an attack. */
export function findingLead(f: { title: string; host: string | null; evidenceName: string | null; count: number }): string {
  let t = `Rule matched: ${f.title}`;
  if (f.host) t += `, on ${f.host}`;
  if (f.count > 0) t += `, ${plural(f.count, "event")}`;
  if (f.evidenceName) t += ` in ${f.evidenceName}`;
  return `${t}.`;
}

const EDGE: Record<string, string> = {
  collected_from: "collected from",
  produced: "produced",
  supports: "supports",
  involves: "involves",
  logged_on_to: "logged on to",
  ran_on: "ran on",
  started: "started",
  ran_as: "ran as",
  wrote: "wrote",
  connected_to: "connected to",
  connected_from: "connection from",
};

/** The plain words of an edge kind. `role` is the role of an `involves` edge. */
export function edgeWord(kind: string, role?: string): string {
  if (!Object.prototype.hasOwnProperty.call(EDGE, kind)) return showText(kind, 40);
  if (kind === "involves" && role) return `involves the ${showText(role, 20)}`;
  return EDGE[kind];
}

export const UNKNOWN_RELATION = "unknown relation";

/** A graph label reads from source to target. Activity records come from event logs. */
export function relationshipLabel(kind: string, role?: string, certainty?: string | null): string {
  switch (kind) {
    case "collected_from": return "is source for";
    case "holds": return "holds";
    case "records": return "records";
    case "produced":
    case "supports":
    case "involves": return edgeWord(kind, role);
    case "connected_from":
    case "connected_to":
    case "logged_on_to":
    case "ran_on":
    case "ran_as":
    case "started":
    case "wrote": {
      const verb = kind === "connected_from" ? "was source of connection to" : edgeWord(kind);
      return `${verb} (${certainty === "inferred" ? "inferred" : "log"})`;
    }
    default: return UNKNOWN_RELATION;
  }
}

/** The pill that an evidence card shows. Null for a file that was never analysed: a pill on every file would be noise. */
export function analysisShortInfo(status: string | undefined | null): ToneInfo | null {
  switch (status) {
    case "running":
      return { tone: "active", label: "Analysing", pulse: true };
    case "queued":
      return { tone: "wait", label: "Waiting" };
    case "done":
      return { tone: "ok", label: "Analysed" };
    case "partial":
      return { tone: "wait", label: "Partly analysed" };
    case "failed":
      return { tone: "bad", label: "Analysis failed" };
    default:
      return null;
  }
}
