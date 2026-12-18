import { ApiError, transport, type GraphDocNode } from "./api";
import type { LiveState, StreamEvent } from "./events";

/** Decimal strings keep ledger revisions exact beyond Number.MAX_SAFE_INTEGER. */
export type Revision = string;
export type Certainty = "observed" | "inferred" | "possible";
export type ReviewState = "unreviewed" | "accepted" | "disputed" | "rejected" | "superseded";

export interface EvidenceLink {
  kind: string;
  objectId: string;
  evidenceId: string | null;
  locator: string | null;
}

export interface GraphTime {
  claimed: string;
  zone: string;
  basis: string;
  bestUtc: string | null;
  earliestUtc: string | null;
  latestUtc: string | null;
  observedAt: string;
  ingestedAt: string;
  precisionNs: string;
}

export interface GraphCoverage {
  sourceId: string;
  state: string;
  reasonCode: string;
  evidence: readonly EvidenceLink[];
}

export interface GraphAssertion {
  id: string;
  sourceId: string;
  targetId: string;
  predicate: string;
  label: string;
  certainty: Certainty;
  review: ReviewState;
  revision: Revision;
  recordedAt: string;
  time: GraphTime;
  evidence: readonly EvidenceLink[];
  reason: {
    ruleId: string;
    version: string;
    explanation: string;
    premises: readonly EvidenceLink[];
  } | null;
}

export interface GraphQuery {
  at?: Revision;
  focusId?: string;
  cursor?: string;
  whole?: boolean;
  limit?: number;
}

export interface GraphProjection {
  revision: Revision;
  scope: string;
  nodes: readonly GraphDocNode[];
  edges: readonly GraphAssertion[];
  coverage: readonly GraphCoverage[];
  caseStatus: string;
  nextCursor: string | null;
  knownFrom: string;
  /** Empty if a delta advanced the revision without a recording timestamp. */
  recordedAt: string;
}

export type ReplayQuery = (
  | { mode: "revision"; knownAt: Revision }
  | { mode: "incident"; knownAt: Revision; from: string; through: string }
) & { cursor?: string; limit?: number };

export interface ReplayPage {
  projection: GraphProjection;
  unknownTime: readonly GraphAssertion[];
  nextCursor: string | null;
}

export interface GraphChanges {
  after: Revision;
  through: Revision;
  scope: string;
  reset: boolean;
  upsertNodes: readonly GraphDocNode[];
  upsertEdges: readonly GraphAssertion[];
  removeNodeIds: readonly string[];
  removeEdgeIds: readonly string[];
  coverage: readonly GraphCoverage[];
  caseStatus: string;
}

async function readGraph<T>(
  caseId: string, route: string, query: GraphQuery | ReplayQuery | { after: Revision; scope: string }, signal: AbortSignal,
): Promise<T> {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined) params.set(key, String(value));
  }
  const path = `/cases/${encodeURIComponent(caseId)}/graph/${route}`;
  const { request } = transport({ fetchFn: (url, init) => fetch(url, { ...init, signal }) });
  try {
    signal.throwIfAborted();
    return await request<T>("GET", params.size ? path + "?" + params : path);
  } finally {
    // A cancelled transport may still resolve (including during JSON decoding).
    signal.throwIfAborted();
  }
}

function checkLabels(edges: readonly GraphAssertion[]) {
  for (const edge of edges) {
    if (typeof edge.label !== "string" || !edge.label.trim()) throw new Error("Missing relationship label");
  }
}

function validRevision(value: Revision) {
  return typeof value === "string" && /^[1-9]\d*$/.test(value);
}

export async function fetchGraphProjection(caseId: string, query: GraphQuery, signal: AbortSignal) {
  const page = await readGraph<GraphProjection>(caseId, "projection", query, signal);
  if (!validRevision(page.revision) || (query.at !== undefined && page.revision !== query.at)) {
    throw new ApiError(409, "graph_reset", "The graph revision changed.");
  }
  checkLabels(page.edges);
  return page;
}

export async function fetchReplay(caseId: string, query: ReplayQuery, signal: AbortSignal): Promise<ReplayPage> {
  const page = await readGraph<ReplayPage>(caseId, "replay", query, signal);
  if (!validRevision(page.projection.revision) || page.projection.revision !== query.knownAt) {
    throw new ApiError(409, "graph_reset", "Replay checkpoint unavailable.");
  }
  checkLabels(page.projection.edges);
  checkLabels(page.unknownTime);
  return page;
}

export async function fetchGraphChanges(caseId: string, after: Revision, scope: string, signal: AbortSignal) {
  const changes = await readGraph<GraphChanges>(caseId, "changes", { after, scope }, signal);
  checkLabels(changes.upsertEdges);
  return changes;
}

export async function fetchGraphAssertion(caseId: string, id: string, at: Revision, signal: AbortSignal) {
  const edge = await readGraph<GraphAssertion>(caseId, "assertions/" + encodeURIComponent(id), { at }, signal);
  checkLabels([edge]);
  return edge;
}

// Only the last page of an unfocused read supplies a receipt. Keep the
// accumulated rows private until it arrives. Endpoints can repeat on pages.
async function snapshot(caseId: string, signal: AbortSignal): Promise<GraphProjection> {
  const nodes = new Map<string, GraphDocNode>();
  const edges = new Map<string, GraphAssertion>();
  const coverage: GraphCoverage[] = [];
  const seen = new Set<string>();
  let page = await fetchGraphProjection(caseId, {}, signal);
  for (;;) {
    for (const node of page.nodes) nodes.set(node.id, node);
    for (const edge of page.edges) edges.set(edge.id, edge);
    coverage.push(...page.coverage);
    const cursor = page.nextCursor;
    if (cursor === null) break;
    if (!cursor || seen.has(cursor)) throw new Error("Invalid graph cursor");
    seen.add(cursor);
    page = await fetchGraphProjection(caseId, { at: page.revision, cursor }, signal);
  }
  if (!page.scope?.trim()) throw new Error("Missing graph scope");
  const result = { ...page, nodes: [...nodes.values()], edges: [...edges.values()], coverage };
  if (!hasEndpoints(result)) throw new Error("Missing graph endpoint");
  return result;
}

function hasEndpoints(graph: GraphProjection) {
  const ids = new Set(graph.nodes.map(node => node.id));
  return graph.edges.every(edge => ids.has(edge.sourceId) && ids.has(edge.targetId));
}

function patchRows<T extends { id: string }>(rows: readonly T[], remove: readonly string[], upsert: readonly T[]) {
  const byId = new Map(rows.map(row => [row.id, row]));
  for (const id of remove) byId.delete(id);
  for (const row of upsert) byId.set(row.id, row);
  return [...byId.values()];
}

function applyChanges(base: GraphProjection, changes: GraphChanges): GraphProjection | null {
  if (changes.reset || changes.after !== base.revision || !changes.scope?.trim()
    || !validRevision(changes.through) || BigInt(changes.through) < BigInt(base.revision)) return null;
  const result = {
    ...base,
    recordedAt: changes.through === base.revision ? base.recordedAt : "",
    revision: changes.through,
    scope: changes.scope,
    nodes: patchRows(base.nodes, changes.removeNodeIds, changes.upsertNodes),
    edges: patchRows(base.edges, changes.removeEdgeIds, changes.upsertEdges),
    coverage: changes.coverage,
    caseStatus: changes.caseStatus,
  };
  return hasEndpoints(result) ? result : null;
}

/**
 * Lazy consumer of the existing case stream. Forward the selected binding's
 * four stream callbacks alongside other listeners. A live connection starts
 * or resumes the graph. When attaching to an already live stream call refresh().
 * Select again on case or actor switch, close on unmount. Null clears the view.
 */
export function createGraphClient(
  publish: (graph: GraphProjection | null) => void,
  onError: (error: unknown) => void,
) {
  let closeCurrent: (() => void) | undefined;

  function select(caseId: string) {
    closeCurrent?.();
    let closed = false;
    let graph: GraphProjection | null = null;
    let queued = false;
    let pending: AbortController | undefined;

    function clear() {
      pending?.abort();
      pending = undefined;
      queued = false;
      graph = null;
      publish(null);
    }

    function close() {
      if (closed) return;
      closed = true;
      clear();
    }
    closeCurrent = close;

    async function refresh() {
      if (closed) return;
      pending?.abort();
      queued = false;
      pending = new AbortController();
      const { signal } = pending;
      try {
        let next: GraphProjection | null = null;
        try {
          if (graph) {
            const delta = await fetchGraphChanges(caseId, graph.revision, graph.scope, signal);
            if (signal.aborted) return;
            next = applyChanges(graph, delta);
          } else {
            next = await snapshot(caseId, signal);
          }
        } catch (error) {
          if (!(error instanceof ApiError && error.status === 409 && error.code === "graph_reset")) throw error;
        }
        if (signal.aborted) return;
        if (!next) {
          graph = null;
          publish(null);
          next = await snapshot(caseId, signal);
        }
        if (signal.aborted) return;
        graph = next;
        publish(graph);
      } catch (error) {
        if (signal.aborted) return;
        if (error instanceof ApiError && [401, 403, 404].includes(error.status)) close();
        else clear();
        onError(error);
      } finally {
        if (pending?.signal === signal) {
          pending = undefined;
          if (queued) void refresh();
        }
      }
    }

    return {
      refresh, close,
      onUnauthorized: close,
      onAccessDenied: close,
      onState(state: LiveState) {
        if (state.kind === "live") void refresh();
      },
      onEvent(event: StreamEvent) {
        if (closed) return;
        if (event.type === "session.ended") close();
        if (event.type === "reach.access_changed") {
          // Registered reconnects also send this notice before replay.
          clear();
          void refresh();
        }
        if (event.type === "graph.changed") {
          // Replay can outpace a paged read. Finish it, then catch up once.
          if (pending) queued = true;
          else void refresh();
        }
      },
    };
  }
  return { select };
}
