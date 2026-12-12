import { useCallback, useEffect, useRef, useState } from "react";
import { api, type EntityDetail, type EntityFindingRow, type EntityNeighbour } from "../api";
import { mergeById } from "./entityPaging";

const message = (e: unknown, fallback: string) => (e instanceof Error && e.message ? e.message : fallback);

export interface EntityDetailState {
  /** The entity as the server gives it, or null until it has arrived. */
  detail: EntityDetail | null;
  findings: EntityFindingRow[];
  neighbours: EntityNeighbour[];
  /** The next page of each list, or null when it is all loaded. */
  moreFindings: boolean;
  moreNeighbours: boolean;
  /** True while a page is on its way. */
  busy: { findings: boolean; neighbours: boolean };
  error: string | null;
  /** Set when a page after the first one failed. */
  moreError: string | null;
  loadMoreFindings: () => void;
  loadMoreNeighbours: () => void;
  retry: () => void;
}

/**
 * One entity from `GET /entities/{id}`: its findings and its neighbours, each list with its own cursor.
 * The first page loads at once and again when `stamp` changes (the graph moved); a page that was loaded by hand stays.
 */
export function useEntityDetail(entityId: string, stamp: number | string | null): EntityDetailState {
  const [detail, setDetail] = useState<EntityDetail | null>(null);
  const [findings, setFindings] = useState<EntityFindingRow[]>([]);
  const [neighbours, setNeighbours] = useState<EntityNeighbour[]>([]);
  const [fNext, setFNext] = useState<string | null>(null);
  const [nNext, setNNext] = useState<string | null>(null);
  const [busy, setBusy] = useState({ findings: false, neighbours: false });
  const [error, setError] = useState<string | null>(null);
  const [moreError, setMoreError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  // Which entity the state belongs to: an answer for another one is dropped.
  const current = useRef(entityId);
  current.current = entityId;
  const paged = useRef({ findings: false, neighbours: false });
  const loadedFor = useRef<string | null>(null);

  useEffect(() => {
    let dead = false;
    if (loadedFor.current !== entityId) {
      loadedFor.current = entityId;
      paged.current = { findings: false, neighbours: false };
      setDetail(null);
      setFindings([]);
      setNeighbours([]);
      setFNext(null);
      setNNext(null);
      setMoreError(null);
    }
    api
      .getEntity(entityId)
      .then((d) => {
        if (dead) return;
        setDetail(d);
        setError(null);
        setFindings((prev) => (paged.current.findings ? mergeById(prev, d.findings.items, (r) => r.id) : d.findings.items));
        setNeighbours((prev) => (paged.current.neighbours ? mergeById(prev, d.neighbours.items, (r) => r.edge_id) : d.neighbours.items));
        if (!paged.current.findings) setFNext(d.findings.next_cursor);
        if (!paged.current.neighbours) setNNext(d.neighbours.next_cursor);
      })
      .catch((e: unknown) => {
        if (!dead) setError(message(e, "Could not load this item."));
      });
    return () => {
      dead = true;
    };
  }, [entityId, stamp, attempt]);

  const loadMoreFindings = useCallback(() => {
    if (!fNext || busy.findings) return;
    const at = entityId;
    setBusy((b) => ({ ...b, findings: true }));
    setMoreError(null);
    api
      .getEntity(entityId, { findings: fNext })
      .then((d) => {
        if (current.current !== at) return;
        paged.current.findings = true;
        setFindings((prev) => mergeById(prev, d.findings.items, (r) => r.id));
        setFNext(d.findings.next_cursor);
        setBusy((b) => ({ ...b, findings: false }));
      })
      .catch((e: unknown) => {
        if (current.current !== at) return;
        setMoreError(message(e, "Could not load more findings."));
        setBusy((b) => ({ ...b, findings: false }));
      });
  }, [entityId, fNext, busy.findings]);

  const loadMoreNeighbours = useCallback(() => {
    if (!nNext || busy.neighbours) return;
    const at = entityId;
    setBusy((b) => ({ ...b, neighbours: true }));
    setMoreError(null);
    api
      .getEntity(entityId, { neighbours: nNext })
      .then((d) => {
        if (current.current !== at) return;
        paged.current.neighbours = true;
        setNeighbours((prev) => mergeById(prev, d.neighbours.items, (r) => r.edge_id));
        setNNext(d.neighbours.next_cursor);
        setBusy((b) => ({ ...b, neighbours: false }));
      })
      .catch((e: unknown) => {
        if (current.current !== at) return;
        setMoreError(message(e, "Could not load more connected items."));
        setBusy((b) => ({ ...b, neighbours: false }));
      });
  }, [entityId, nNext, busy.neighbours]);

  return {
    detail,
    findings,
    neighbours,
    moreFindings: fNext !== null,
    moreNeighbours: nNext !== null,
    busy,
    error,
    moreError,
    loadMoreFindings,
    loadMoreNeighbours,
    retry: () => setAttempt((n) => n + 1),
  };
}
