/** The words of the notice after "Analyse again". Every server message passes through showText. */
import { ApiError, type AnalyseReply } from "../api";
import { showText } from "../text";

export function analyseNotice(r: AnalyseReply): string {
  if (r.message) return showText(r.message, 300);
  return r.queued ? "Analysis queued." : "Nothing new was queued.";
}

export function analyseErrorNotice(e: unknown): string {
  if (e instanceof ApiError && e.status === 422 && e.code === "not_event_log") {
    return showText(e.message || "This file is not a Windows event log, so it was not analysed.", 300);
  }
  return e instanceof Error && e.message ? showText(e.message, 300) : "Could not start the analysis.";
}
