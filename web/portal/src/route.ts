/** Routing by location only. No router library. */

export type CaseSection = "workspace" | "evidence" | "findings" | "collections" | "briefs";
const briefPages = ["claims", "reports", "previews", "deadlines", "history"] as const;
export type BriefPage = typeof briefPages[number];

export type Route =
  | { name: "login" }
  | { name: "cases" }
  | { name: "case"; id: string; section?: Exclude<CaseSection, "workspace">; briefPage?: BriefPage }
  | { name: "dev-graph"; n: number }
  | { name: "unknown" };

/** Replace the address without a history entry, then tell listeners. */
export function replaceTo(path: string, hash: string): void {
  window.history.replaceState(null, "", path + hash);
  window.dispatchEvent(new Event("hashchange"));
}

export function caseHref(id: string): string {
  return `#/cases/${encodeURIComponent(id)}`;
}

/** The address of a section of a case. The workspace is the case address itself. */
export function sectionHref(id: string, section: CaseSection, page?: BriefPage): string {
  return section === "workspace" ? caseHref(id) : `${caseHref(id)}/${section}` + (section === "briefs" && page ? "/" + page : "");
}

const SECTIONS = new Set(["evidence", "findings", "collections", "briefs"]);
export const DEV_GRAPH_DEFAULT = 5000;
const DEV_GRAPH_MIN = 20;
const DEV_GRAPH_MAX = 20000;

function devGraphCount(query: string): number {
  const raw = new URLSearchParams(query).get("n");
  const n = raw !== null && /^\d{1,7}$/.test(raw) ? Number(raw) : DEV_GRAPH_DEFAULT;
  return Math.min(DEV_GRAPH_MAX, Math.max(DEV_GRAPH_MIN, n));
}

/** Map `location.pathname` and `location.hash` to a screen. */
export function parseRoute(pathname: string, hash: string): Route {
  if (pathname === "/login" || hash.startsWith("#/login")) {
    return { name: "login" };
  }
  const full = hash.replace(/^#\/?/, "");
  const q = full.indexOf("?");
  const h = q < 0 ? full : full.slice(0, q);
  const query = q < 0 ? "" : full.slice(q + 1);
  if (h === "" || h === "cases") return { name: "cases" };
  if (h === "dev/graph") return { name: "dev-graph", n: devGraphCount(query) };
  const m = /^cases\/([^/]+)(?:\/([^/]+)(?:\/([^/]+))?)?$/.exec(h);
  if (m) {
    let id: string;
    try {
      id = decodeURIComponent(m[1]);
    } catch {
      return { name: "unknown" };
    }
    if (m[2] === undefined) return { name: "case", id };
    if (m[3]) {
      const briefPage = briefPages.find(page => page === m[3]);
      return m[2] === "briefs" && briefPage ? { name: "case", id, section: "briefs", briefPage } : { name: "unknown" };
    }
    if (SECTIONS.has(m[2])) {
      return { name: "case", id, section: m[2] as Exclude<CaseSection, "workspace"> };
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

/**
 * The graph demo is for development and for a build made with `VITE_DEMO=1`.
 * A production build treats its address as a page that does not exist.
 */
export function allowDemo(route: Route, demo: boolean): Route {
  return route.name === "dev-graph" && !demo ? { name: "unknown" } : route;
}
