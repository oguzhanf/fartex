import { useEffect, useRef, useState, type ReactNode } from "react";
import { api } from "../api";
import { accessDenied, attentionTracker, invalidatesReview, loadAttention, pending, pollDelay, reviewHref } from "../attention";
import { fetchAttentionPreview, type AttentionItem } from "../attentionApi";
import { useModal } from "../commands";
import { sectionHref } from "../route";
import { useShell } from "../shellStore";
import { formatUtc, showText } from "../text";
import { createRefetcher } from "../throttle";
import { Safe } from "../ui";
import { reachApi } from "../workspace/reachApi";

const names = { approval: "Approval", contradiction: "Contradiction", blocked_agent: "Blocked agent" };

export function NeedsAttention({ items, onOpen, stale, more }: {
  items: readonly AttentionItem[];
  stale?: boolean;
  more?: boolean;
  onOpen: (item: AttentionItem) => void;
}) {
  const top = items[0];
  return top ? (
    <button type="button" className="decision" disabled={stale} onClick={() => onOpen(top)}>
      <strong>Needs attention</strong>
      {!stale && <span className="decision-live">Live</span>}
      <span>{names[top.kind]}</span>
      <Safe text={top.title} max={160} className="decision-title" />
      {top.dueAt && <span className="muted small">Due {formatUtc(top.dueAt)}</span>}
      {items.length > 1 && <span className="muted small">{more && "At least "}+{items.length - 1} more</span>}
      {!stale && <span className="decision-action">Review →</span>}
    </button>
  ) : <></>;
}

interface Scope { caseId: string | null; operatorId: string }

export default function Attention(props: Scope) {
  const [selected, select] = useState<AttentionItem | null>(null);
  useEffect(() => {
    if (selected && selected.caseId !== props.caseId) select(null);
  }, [props.caseId]);
  return <Queue key={JSON.stringify(props.caseId)} {...props} selected={selected} select={select} />;
}

function Queue({ caseId, operatorId, selected, select }: Scope & {
  selected: AttentionItem | null;
  select: (item: AttentionItem | null) => void;
}) {
  const [rows, setRows] = useState<AttentionItem[] | null>(null);
  const [alerts, announce] = useState<AttentionItem[]>([]);
  const [more, setMore] = useState(false);
  const [failed, fail] = useState(false);
  const retryRead = useRef<(() => void) | null>(null);
  const [refresh, retry] = useState(0);
  const live = useShell().strip.live?.kind;
  const fence = useRef(0);
  const [epoch, setEpoch] = useState(0);

  useEffect(() => {
    const prefix = caseId && api.eventsUrl(caseId) + ":attention:";
    let update = attentionTracker();
    let ctl: AbortController | undefined;
    let previous = "", unchanged = 0;
    let timer: ReturnType<typeof setTimeout>;
    function schedule() {
      clearTimeout(timer);
      timer = setTimeout(reader.request, pollDelay(unchanged, document.hidden));
    }
    function visibility() {
      if (document.hidden) schedule();
      else reader.request();
    }
    let connected = true;
    function invalidate(clear = false) {
      ctl?.abort();
      ctl = undefined;
      setEpoch(++fence.current);
      if (clear) setRows(null);
      announce([]);
      if (clear) select(null);
      previous = "";
      unchanged = 0;
    }
    function lost() {
      connected = false;
      // Keep the cross-case navigation target. Failure unmounts the dialog,
      // and the new epoch forces a fresh preview before confirmation.
      invalidate();
      fail(true);
    }
    function sync() {
      connected = true;
      invalidate();
      reader.request();
    }
    function access() {
      update = attentionTracker();
      invalidate(true);
      connected = true;
      reader.request();
    }
    async function read() {
      if (!connected) return;
      ctl = new AbortController();
      const { signal } = ctl;
      try {
        let page = await loadAttention(caseId, signal);
        if (signal.aborted) return;
        const { recheck } = update(page.items, Date.now(), { preview: true });
        // Neither aggregate reads nor evidence visibility changes guarantee
        // an access event. Keep completed case approvals behind their fence.
        const returning = caseId === null ? recheck : recheck.filter(item => item.kind === "contradiction");
        if (!page.stale && returning.length) {
          page = await loadAttention(caseId, signal);
          if (signal.aborted) return;
        }
        const { visible, changes } = update(page.items, Date.now(), {
          confirmed: page.stale ? [] : returning, preview: page.stale, more: page.more,
        });
        if (page.stale) { invalidate(); select(null); }
        const snapshot = JSON.stringify(page);
        unchanged = snapshot === previous ? unchanged + 1 : 0;
        previous = snapshot;
        fail(page.stale);
        if (!page.stale || visible.length) {
          setRows(visible);
          setMore(page.more);
        }
        setEpoch(fence.current);
        if (!page.stale && changes.length) announce(changes);
      } catch (error) {
        if (signal.aborted) return;
        invalidate(accessDenied(error));
        select(null);
        fail(true);
      } finally {
        if (ctl?.signal === signal) ctl = undefined;
        if (retryRead.current === reader.request) schedule();
      }
    }
    const reader = createRefetcher(read, { minGapMs: 250 });
    // Retry within this scope so retired decision revisions stay suppressed.
    retryRead.current = reader.request;
    const handlers = { lost, sync, access, change: reader.request };
    if (prefix) for (const [name, handler] of Object.entries(handlers)) window.addEventListener(prefix + name, handler);
    reader.request();
    // Deadline changes need no event. The case list has no individual streams.
    document.addEventListener("visibilitychange", visibility);
    return () => {
      retryRead.current = null;
      ctl?.abort();
      reader.cancel();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", visibility);
      if (prefix) for (const [name, handler] of Object.entries(handlers)) window.removeEventListener(prefix + name, handler);
    };
  }, [caseId, refresh, select]);

  useEffect(() => {
    if (!alerts.length) return;
    const timer = setTimeout(() => announce([]), 5000);
    return () => clearTimeout(timer);
  }, [alerts]);

  useEffect(() => {
    if (!rows) return;
    const expiry = rows.reduce((when, item) => item.dueAt ? Math.min(when, Date.parse(item.dueAt)) : when, Infinity);
    if (!Number.isFinite(expiry)) return;
    const timer = setTimeout(() => setRows(rows.filter(item => pending(item, Date.now()))),
      Math.min(2147483647, Math.max(0, expiry - Date.now())));
    return () => clearTimeout(timer);
  }, [rows]);

  const target = selected && rows?.find(item => selected.caseId === caseId && selected.id === item.id &&
    selected.targetId === item.targetId && selected.revision === item.revision && selected.kind === item.kind);
  useEffect(() => {
    if (rows && selected && !target && selected.caseId === caseId) select(null);
  }, [rows, selected, target, caseId, select]);
  function close() { select(null); }
  function reload() { close(); retry(value => value + 1); }

  return <section className="attention" aria-label="Needs attention">
    {failed && <div className="decision-unavailable muted small">
      <span role="status">{rows?.length ? "Stale" : "Decisions unavailable"}</span>
      <button type="button" className="linkish" onClick={() => { close(); retryRead.current?.(); }}>Retry</button>
    </div>}
    <NeedsAttention items={rows ?? []} stale={failed} more={more} onOpen={item => {
      if (!pending(item, Date.now())) return;
      select(item);
      const href = reviewHref(item, caseId);
      if (href) window.location.hash = href;
    }} />
    {alerts.map(alert => rows?.some(row => row.caseId === alert.caseId && row.id === alert.id && row.revision === alert.revision && row.interrupt) &&
      <span key={JSON.stringify([alert.caseId, alert.id, alert.revision])} className="decision-alert" role="alert">Time critical · <Safe text={alert.title} max={120} /></span>)}
    {!failed && target && live === "live" && <Review key={epoch} item={target} operatorId={operatorId}
      current={() => fence.current === epoch && pending(target, Date.now())} close={close} reload={reload} />}
  </section>;
}

function Review({ item, operatorId, current, close, reload }: {
  item: AttentionItem;
  operatorId: string;
  current: () => boolean;
  close: () => void;
  reload: () => void;
}) {
  useModal();
  const dialog = useRef<HTMLDialogElement>(null);
  const [body, setBody] = useState<ReactNode>(<p>Checking the decision…</p>);
  useEffect(() => {
    const box = dialog.current!;
    box.showModal();
    const ctl = new AbortController();
    const { caseId, targetId, revision } = item;
    const valid = () => !ctl.signal.aborted && current();
    // Fence the exact request synchronously before any confirmation can
    // submit. Other case activity only schedules an authoritative reread.
    const channel = api.eventsUrl(caseId) + ":attention:change";
    function changed(event: Event) {
      const { type, data } = (event as CustomEvent<{ type: string; data: string }>).detail;
      if (!invalidatesReview(item, type, data)) return;
      ctl.abort();
      close();
    }
    window.addEventListener(channel, changed);
    async function detail() {
      if (item.kind === "approval") {
        const { ReachApproval } = await import("../workspace/ReachApproval");
        const [kase, requests] = await Promise.all([api.getCase(caseId), reachApi.listReachRequests(caseId)]);
        if (!valid() || kase.id !== caseId || kase.status === "closed") return;
        const row = requests.find(r => r.case_id === caseId && r.id === targetId)
          ?? await fetchAttentionPreview(item, ctl.signal);
        if (String(row.revision) !== revision || !row.can_approve ||
            row.requester_id === operatorId || row.state !== "pending") return;
        return <ReachApproval request={row} caseId={caseId} caseOpen operatorId={operatorId} stale={false}
          accessEpoch={0} previewGuard={id => ({ epoch: 0, blocked: id !== targetId || !valid() })}
          onChange={reload} onRefresh={reload} onEvidence={close} />;
      }
      if (item.kind === "contradiction") {
        const { fetchGraphAssertion } = await import("../graphApi");
        const edge = await fetchGraphAssertion(caseId, targetId, revision, ctl.signal);
        if (edge.id !== targetId || edge.revision !== revision || edge.review !== "disputed") return;
        const { RelationshipInspector } = await import("../graph/RelationshipTools");
        const { presentRelationship } = await import("../graph/assertionPresentation");
        return <RelationshipInspector detail={{ id: edge.id, source: showText(edge.sourceId), target: showText(edge.targetId),
          label: showText(edge.label), presentation: presentRelationship(edge) }} onClose={close} />;
      }
      const { createRosterApi } = await import("../workspace/rosterApi");
      const result = await createRosterApi().list(caseId, () => !valid());
      // The roster's own revision tracks edits. The decision uses the immutable handoff time.
      const row = result.items.find(r => r.id === targetId && r.handoff?.blocked_at === item.openedAt);
      if (row?.status !== "paused" || row.handoff?.next_action !== "review") return;
      const { AgentDetails } = await import("../workspace/AgentRoster");
      const { InvestigatorContext } = await import("../workspace/investigatorContext");
      return <InvestigatorContext.Provider value={{
        notes: [], model: { kind: "loading" }, openRun: close,
        openItem: target => {
          if (!valid()) return;
          close();
          window.location.hash = sectionHref(caseId, target.kind === "finding" ? "findings" : "evidence");
        },
      }}>
        <AgentDetails row={row} busy act={reload} />
      </InvestigatorContext.Provider>;
    }
    const unavailable = <p>This decision is no longer available.</p>;
    void detail().then(view => { if (valid()) setBody(view ?? unavailable); })
      .catch(() => { if (valid()) setBody(unavailable); });
    return () => {
      window.removeEventListener(channel, changed);
      ctl.abort();
      box.close();
    };
  }, [item.id, item.revision, operatorId]);
  return <dialog ref={dialog} className="dialog decision-review" aria-labelledby="decision-heading" onCancel={close}>
    <header className="dialog-head">
      <h2 id="decision-heading">Review {names[item.kind].toLowerCase()}</h2>
      <button className="btn" type="button" onClick={close}>Close (Esc)</button>
    </header>
    <div className="dialog-body">{body}</div>
  </dialog>;
}
