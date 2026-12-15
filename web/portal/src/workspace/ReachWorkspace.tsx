import { lazy, Suspense, useCallback, useEffect, useRef, useState, type Dispatch, type SetStateAction, type KeyboardEvent, type ReactNode } from "react";
import { createPortal } from "react-dom";
import type { ReachEvidence, ReachRequest } from "../api";
import { useCommand, useModal } from "../commands";
import type { LiveState } from "../events";
import { Icon } from "../Icons";
import { shell } from "../shellStore";
import { showText } from "../text";
import { createRefetcher, type Refetcher } from "../throttle";
import { Safe, Skeleton, Time, useNow } from "../ui";
import { reachAccessDenied, withoutRevokedReach, type ReachNotice } from "./reachAccess";
import { reachApi } from "./reachApi";
import type { CaseData } from "./useCaseData";

const GuidedCollection = lazy(() => import("./GuidedCollection").then((m) => ({ default: m.GuidedCollection })));
const REFRESH_GAP_MS = 300;
const PROGRESS_POLL_MS = 5000;

interface Props {
  caseId: string;
  operatorId: string;
  caseOpen: boolean;
  live: LiveState;
  subscribeReach: CaseData["subscribeReach"];
  onEvidence: (receipt: ReachEvidence | null) => void;
  view: RequestView;
  setView: Dispatch<SetStateAction<RequestView>>;
}

export interface RequestView {
  rows: ReachRequest[] | null;
  fetchedAt: Date | null;
  error: string | null;
}

function DecisionPanel({ onClose, children }: { onClose: () => void; children: ReactNode }) {
  useModal();
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!box.current?.contains(document.activeElement)) box.current?.focus();
  });

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onClose();
    }
    if (event.key !== "Tab") return;
    const controls = Array.from(event.currentTarget.querySelectorAll<HTMLElement>(
      "button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex='0']",
    )).filter((element) => element.offsetParent !== null);
    const first = controls[0];
    const last = controls.at(-1);
    const focus = event.shiftKey && (document.activeElement === first || document.activeElement === box.current) ? last
      : !event.shiftKey && document.activeElement === last ? first : undefined;
    if (focus) {
      event.preventDefault();
      focus.focus();
    }
  };

  return (
    <div className="overlay" onMouseDown={(event) => event.target === event.currentTarget && onClose()}>
      <div className="dialog" id="guided-collection-panel" ref={box} tabIndex={-1} role="dialog" aria-modal="true" aria-labelledby="guided-collection-title" onKeyDown={onKeyDown}>
        <header className="dialog-head">
          <h2 id="guided-collection-title">Guided collection</h2>
          <button type="button" className="btn" onClick={onClose}>Close (Esc)</button>
        </header>
        <div className="dialog-body">{children}</div>
      </div>
    </div>
  );
}

/** Keeps the header and evidence receipt current while the collection panel is closed. */
export default function ReachWorkspace({ caseId, operatorId, caseOpen, live, subscribeReach, onEvidence, view, setView }: Props) {
  const now = useNow();
  const [accessEpoch, setAccessEpoch] = useState(0);
  const [open, setOpen] = useState(false);
  const [openRequestId, setOpenRequestId] = useState<string | null>(null);
  const action = useRef<HTMLButtonElement>(null);
  const origin = useRef<HTMLElement | null>(null);
  const rows = useRef<ReachRequest[] | null>(null);
  const receipt = useRef<{ requestId: string; id: string } | null>(null);
  const refetch = useRef<Refetcher | null>(null);
  // The stream callback writes this synchronously, before a keyboard or click handler can send a decision.
  const fence = useRef({
    sequence: 0,
    all: 0,
    byRequest: new Map<string, number>(),
    checking: new Set<string>(),
    checkingAll: true,
    disconnected: false,
    accessEpoch: 0,
    denied: false,
  });
  const previewGuard = useCallback((id: string) => {
    const current = fence.current;
    return {
      epoch: Math.max(current.all, current.byRequest.get(id) ?? 0),
      blocked: current.disconnected || current.checkingAll || current.checking.has(id),
    };
  }, []);

  const forgetReceipt = useCallback(() => {
    if (!receipt.current) return;
    receipt.current = null;
    onEvidence(null);
  }, [onEvidence]);
  const clearAccess = useCallback((denied: boolean) => {
    const current = fence.current;
    if (denied && current.denied) return;
    current.denied = denied;
    current.all = ++current.sequence;
    current.checkingAll = true;
    setAccessEpoch(++current.accessEpoch);
    rows.current = null;
    forgetReceipt();
    setOpenRequestId(null);
    setView({ rows: null, fetchedAt: null, error: denied ? "You no longer have access to guided collection in this case." : null });
  }, [forgetReceipt, setView]);

  const handleNotice = useCallback((notice: ReachNotice) => {
    const current = fence.current;
    if (notice.type === "access") {
      clearAccess(false);
    } else if (notice.type === "reconnect" || notice.type === "disconnect") {
      current.disconnected = notice.type === "disconnect";
      current.all = ++current.sequence;
      current.checkingAll = true;
    } else {
      current.byRequest.set(notice.requestId, ++current.sequence);
      current.checking.add(notice.requestId);
      if (notice.revoked) {
        rows.current = withoutRevokedReach(rows.current, notice.requestId);
        if (receipt.current?.requestId === notice.requestId) forgetReceipt();
      }
    }
    setView((previous) => ({ ...previous, rows: rows.current }));
    refetch.current?.request();
  }, [clearAccess, forgetReceipt, setView]);
  const retry = useCallback(() => refetch.current?.request(), []);
  const denyAccess = useCallback(() => clearAccess(true), [clearAccess]);

  useEffect(() => {
    let alive = true;
    const reader = createRefetcher(async () => {
      const current = fence.current;
      const sequence = current.sequence;
      try {
        const list = await reachApi.listReachRequests(caseId);
        if (!alive || current.sequence !== sequence) return;
        const next = new Map(list.map((row) => [row.id, row]));
        for (const old of rows.current ?? []) {
          const row = next.get(old.id);
          if (!row || row.revision !== old.revision || row.state !== old.state ||
              row.can_approve !== old.can_approve || row.can_deny !== old.can_deny || row.can_revoke !== old.can_revoke) {
            current.byRequest.set(old.id, ++current.sequence);
          }
        }
        const selected = receipt.current;
        if (selected && !next.get(selected.requestId)?.evidence.some((item) => item.id === selected.id)) forgetReceipt();
        current.denied = false;
        current.checkingAll = false;
        current.checking.clear();
        rows.current = list;
        setView({ rows: list, fetchedAt: new Date(), error: null });
      } catch (error) {
        if (!alive || current.sequence !== sequence) return;
        if (reachAccessDenied(error)) clearAccess(true);
        else setView((previous) => ({ ...previous, error: error instanceof Error ? error.message : "Could not load collection requests." }));
      }
    }, { minGapMs: REFRESH_GAP_MS });
    refetch.current = reader;
    const unsubscribe = subscribeReach(handleNotice);
    reader.request();
    return () => {
      alive = false;
      unsubscribe();
      reader.cancel();
      refetch.current = null;
    };
  }, [caseId, clearAccess, forgetReceipt, handleNotice, subscribeReach, setView]);

  const pending = view.rows?.filter((row) => row.state === "pending" && Date.parse(row.scope.expires_at) > now.getTime()) ?? [];
  const oldest = pending.at(-1);
  const shouldPoll = open || pending.length > 0 || !!view.rows?.some((row) => row.state === "approved" &&
    (row.job_status === null || row.job_status === "queued" || row.job_status === "running"));
  useEffect(() => {
    if (!shouldPoll) return;
    const timer = setInterval(() => refetch.current?.request(), PROGRESS_POLL_MS);
    return () => clearInterval(timer);
  }, [shouldPoll]);

  const show = () => {
    origin.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    setOpenRequestId(oldest?.id ?? null);
    setOpen(true);
    refetch.current?.request();
  };
  const close = () => {
    setOpen(false);
    requestAnimationFrame(() => (origin.current?.isConnected ? origin.current : action.current)?.focus());
  };
  useCommand("guidedCollection", show);
  useEffect(() => {
    shell.setPaletteItems("guidedCollection", [{
      id: "act-guided-collection",
      group: "Actions",
      title: "Open guided collection",
      hint: "r",
      keywords: ["request", "approve", "pending decisions", "evidence"],
      run: () => action.current?.click(),
    }]);
    return () => shell.setPaletteItems("guidedCollection", null);
  }, []);

  const changed = useCallback((row: ReachRequest, whenAccess: number) => {
    const current = fence.current;
    if (!refetch.current || whenAccess !== current.accessEpoch || row.case_id !== caseId) return;
    if (row.state === "revoked") {
      handleNotice({ type: "update", requestId: row.id, revoked: true });
      return;
    }
    // Refetch both the changed record and its current authority, and fence any earlier list response.
    handleNotice({ type: "update", requestId: row.id, revoked: false });
    setOpenRequestId(row.id);
  }, [caseId, handleNotice]);
  const showEvidence = useCallback((id: string) => {
    for (const row of rows.current ?? []) {
      const item = row.evidence.find((entry) => entry.id === id);
      if (!item) continue;
      receipt.current = { requestId: row.id, id };
      onEvidence(item);
      setOpen(false);
      requestAnimationFrame(() => document.getElementById("guided-evidence-receipt")?.focus());
      return;
    }
  }, [onEvidence]);

  const slot = document.getElementById("case-guided-collection");
  return (
    <>
      {slot && createPortal(
        <button type="button" ref={action} className={oldest ? "btn guided-pending" : "btn"} aria-haspopup="dialog" aria-expanded={open} aria-controls={open ? "guided-collection-panel" : undefined}
          title={showText(oldest ? `Next decision for ${oldest.scope.source}` : "Open guided collection (r)", 100)} onClick={show}>
          <Icon name="collection" size={14} />
          {oldest ? <>
            <span>{pending.length} pending · <Safe text={oldest.scope.source || oldest.scope.target_id} max={24} /></span>
            <span><Time iso={oldest.at} relative={false} /> UTC</span>
          </> : "Guided collection"} <kbd>r</kbd>
        </button>,
        slot,
      )}
      {open && (
        <DecisionPanel onClose={close}>
          <Suspense fallback={<Skeleton rows={4} />}>
            <GuidedCollection caseId={caseId} operatorId={operatorId} caseOpen={caseOpen} requests={view.rows} stale={live.kind !== "live" || !!view.error}
              reconnecting={live.kind === "connecting" || live.kind === "reconnecting"}
              fetchedAt={view.fetchedAt} loadError={view.error} accessEpoch={accessEpoch} previewGuard={previewGuard}
              openRequestId={openRequestId} onOpenRequest={setOpenRequestId} onChange={changed} onEvidence={showEvidence}
              onRefresh={retry} onAccessDenied={denyAccess} />
          </Suspense>
        </DecisionPanel>
      )}
    </>
  );
}
