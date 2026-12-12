import type { HostRef } from "./api";

/**
 * The name of the host of a finding, an occurrence or a graph node, as text, or null when there is none.
 * The API gives `host` as an object `{id, display}` and the same name as `host_display`. Never write the object into a string.
 */
export function hostText(x: { host?: HostRef | null; host_display?: string | null }): string | null {
  const d = x.host?.display ?? x.host_display ?? null;
  return d !== null && d !== "" ? d : null;
}
