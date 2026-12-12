/** Routing by location only. No router library. */

export type Route =
  | { name: "login" }
  | { name: "cases" }
  | { name: "case"; id: string }
  | { name: "unknown" };

/** Replace the address without a history entry, then tell listeners. */
export function replaceTo(path: string, hash: string): void {
  window.history.replaceState(null, "", path + hash);
  window.dispatchEvent(new Event("hashchange"));
}

export function caseHref(id: string): string {
  return `#/cases/${encodeURIComponent(id)}`;
}

/** Map `location.pathname` and `location.hash` to a screen. */
export function parseRoute(pathname: string, hash: string): Route {
  if (pathname === "/login" || hash.startsWith("#/login")) {
    return { name: "login" };
  }
  const h = hash.replace(/^#\/?/, "");
  if (h === "" || h === "cases") return { name: "cases" };
  const m = /^cases\/([^/]+)$/.exec(h);
  if (m) {
    try {
      return { name: "case", id: decodeURIComponent(m[1]) };
    } catch {
      return { name: "unknown" };
    }
  }
  return { name: "unknown" };
}

/**
 * Find a sign-in token in a fragment, a whole pasted link, or a bare token.
 * Returns null when the text holds none.
 */
export function parseToken(input: string): string | null {
  const text = input.trim();
  const m = /[#&?]token=([A-Za-z0-9_-]+)/.exec(text);
  if (m) return m[1];
  if (/^[A-Za-z0-9_-]{20,}$/.test(text)) return text;
  return null;
}
