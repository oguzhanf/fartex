import { useEffect, useRef, useState } from "react";
import type { LiveState } from "../events";
import { sectionHref, type BriefPage } from "../route";
import { Safe } from "../ui";
import { HashChip } from "../uiWork";
import { formatUtc, showText } from "../text";
import type { BriefApi, BriefsView, ProductKind, Ref } from "./briefApi";
import { briefFailure } from "./briefClient";
import { BriefReview } from "./BriefReview";
import { BriefReports, FullText } from "./BriefReports";
import { BriefRelease, ReleaseDetails } from "./BriefRelease";
import { Badge, BriefList, BriefState, Id, briefViews, words } from "./BriefParts";
import { NotificationDeadlines } from "./NotificationDeadlines";
import "./briefs.css";

export { BriefState } from "./BriefParts";

type PanelProps = { caseId: string; page?: BriefPage; api: BriefApi; live: LiveState; accessEpoch: string; operatorId?: string };

export function BriefNav({ caseId, page }: { caseId: string; page: BriefPage }) {
  return <nav className="tabs brief-nav" aria-label="Brief sections">
    {(Object.keys(briefViews) as BriefPage[]).map(key =>
      <a key={key} href={sectionHref(caseId, "briefs", key)} className={key === page ? "tab active" : "tab"}
        aria-current={key === page ? "page" : undefined}>{briefViews[key].name}</a>)}
  </nav>;
}

export function readCitation(api: Pick<BriefApi, "citation">, caseId: string, { kind, id, revision, digest }: Ref) {
  return api.citation(caseId, { kind, id, revision, digest });
}

export function BriefsPanel(props: PanelProps) {
  // A new case, live session or entitlement epoch discards even in-flight responses and open forms.
  const { caseId, operatorId, accessEpoch, live } = props;
  return <div className="briefs-panel">
    <BriefSession key={JSON.stringify([caseId, operatorId, accessEpoch, live.kind])} {...props} />
  </div>;
}

function BriefSession(props: PanelProps) {
  const { caseId, api, live, page = "claims" } = props;
  const [generation, setGeneration] = useState(0);
  const [view, setView] = useState<BriefsView>();
  const [failure, setFailure] = useState<ReturnType<typeof briefFailure>>();
  const [notice, setNotice] = useState("");
  const busy = useRef(false);
  const [saving, setSaving] = useState(false);
  const online = live.kind === "live";
  useEffect(() => {
    if (!online) return;
    let valid = true;
    api.list(caseId).then(result => {
      if (valid) setView(result);
    }, error => { if (valid) setFailure(briefFailure(error)); });
    return () => { valid = false; };
  }, [api, caseId, online, generation]);

  function refresh(message = "") {
    setView(undefined);
    setFailure(undefined);
    setNotice(message);
    setGeneration(n => n + 1);
  }

  async function save<T,>(action: () => Promise<T>): Promise<T> {
    if (busy.current) throw new Error("Busy");
    busy.current = true;
    setSaving(true);
    setView(undefined);
    try {
      const result = await action();
      refresh("Saved. Checking for changes.");
      return result;
    } catch (error) {
      setFailure(briefFailure(error));
      setNotice("The change could not be verified. Check the current revision before trying again.");
      throw error;
    } finally {
      busy.current = false;
      setSaving(false);
    }
  }


  return <>
    <header className="brief-header">
      <h2>Briefs</h2>
      <span className="muted">Defaults provisional, awaiting owner · Auto-release off · TXT only</span>
      <span className="grow" />
      <button type="button" className="btn small" disabled={!online || saving} onClick={() => refresh()}>Refresh briefs</button>
    </header>
    <BriefNav caseId={caseId} page={page} />
    {notice && !view && <p className="brief-notice" role="status">{notice}</p>}
    {!online ? <p className="brief-notice" role="status">Briefs paused until the case reconnects.</p> :
      failure ? <BriefState page={page} state={failure} /> :
      !view ? <BriefState page={page} state="loading" /> :
      <Snapshot key={page + generation} {...props} page={page} view={view} save={save}
        unavailable={error => { setView(undefined); setFailure(briefFailure(error)); }} />}
  </>;
}

type SnapshotProps = PanelProps & {
  view: BriefsView;
  save: <T>(action: () => Promise<T>) => Promise<T>;
  unavailable: (error: unknown) => void;
};

function Snapshot({ page, view, caseId, operatorId, api, accessEpoch, save, unavailable }: SnapshotProps) {
  const [support, setSupport] = useState<{ ref: Ref; text?: string }>();
  const [checked, setChecked] = useState<Ref[]>([]);
  const [audience, setAudience] = useState("");
  const [kind, setKind] = useState<ProductKind>();
  const selected = audience ? view.audiences[Number(audience)] : undefined;
  const request = useRef(0);
  useEffect(() => () => { request.current++; }, []);
  const inspector = useRef<HTMLElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const record = view.record;
  const reviewer = view.claims.some(c => c.allowed_actions.length > 0);
  const ready = reviewer && !view.claims.some(c => c.state === "pending") && view.claims.some(c => c.state === "accepted");
  const products = view.products.filter(p => record && p.record.case_id === caseId &&
    p.record.revision === record.revision && p.record.digest === record.digest);

  function openSupport(ref: Ref) {
    const ticket = ++request.current;
    opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    setSupport({ ref });
    readCitation(api, caseId, ref).then(({ text }) => {
      if (request.current !== ticket) return;
      setSupport({ ref, text });
      setChecked(list => [...list, ref]);
      inspector.current?.focus();
    }, error => { if (request.current === ticket) unavailable(error); });
  }
  function closeSupport() {
    request.current++;
    setSupport(undefined);
    opener.current?.focus();
  }
  const citation = support && {
    close: closeSupport,
    content: <aside className="brief-citation" aria-label="Claim support" tabIndex={-1} ref={inspector}
      onKeyDown={e => { if (e.key === "Escape") { e.stopPropagation(); closeSupport(); } }}>
      <div className="brief-line">
        <h3>Claim support</h3><span className="grow" />
        <button type="button" className="btn small" onClick={closeSupport}>Close support</button>
      </div>
      <div className="brief-line">
        <Safe text={words(support.ref.kind)} />
        <Id name="reference" value={support.ref.id} />
        <HashChip hash={support.ref.digest} name="reference" />
      </div>
      <p className="brief-copy" role="status">{support.text === undefined ? "Loading support…" : <FullText text={support.text} />}</p>
    </aside>,
  };

  if (page === "claims") return <BriefReview view={view} openSupport={openSupport} checked={checked} citation={citation}
    decide={input => save(() => api.review(caseId, input)).then(() => undefined, () => undefined)}
    promote={!reviewer ? undefined : () => void save(() => api.promote(caseId, {
      expected_work_revision: view.work_revision, expected_record_revision: record?.revision ?? "0",
    })).catch(() => undefined)} />;

  if (page === "reports") return <BriefReports products={view.products} schedules={view.schedules}
    openSupport={openSupport} citation={citation} />;

  if (page === "deadlines") return <NotificationDeadlines deadlines={view.deadlines} />;

  if (page === "history") return <BriefList page="history" rows={view.releases} rowKey={r => r.id}
    text={r => [words(r.view.kind), formatUtc(r.issued_at), ...r.delivery.map(d => words(d.state))].join(" ")}
    columns={[
      { key: "report", header: "Report", width: 226, min: 150, grow: true, render: r => <Safe text={words(r.view.kind)} /> },
      { key: "issued", header: "Issued", width: 208, priority: 3, sort: r => r.issued_at, render: r => <Safe text={formatUtc(r.issued_at)} /> },
      { key: "audience", header: "Audience", width: 170, priority: 1, render: r => <Id name="audience" value={r.audience.id} /> },
      { key: "delivery", header: "Delivery", width: 140, priority: 4, render: r => r.audience.recipients.length === 1
        ? <Badge code={r.delivery.find(d => d.recipient_id === r.audience.recipients[0].id)?.state ?? "unreported"} />
        : <span>{r.audience.recipients.length} recipients</span> },
    ]}>
    {r => <>
      <ReleaseDetails item={r} />
      {operatorId && r.audience.recipients.some(x => x.id === operatorId) && r.artifacts.some(a => a.format === "txt") &&
        [caseId, r.id].every(id => /^[a-zA-Z0-9_-]+$/.test(id)) &&
        <div className="brief-commands"><a className="btn" download href={api.fileUrl(caseId, r.id, "txt")}>Download TXT</a></div>}
    </>}
  </BriefList>;

  return <>
    {reviewer && record && products.length > 0 && view.audiences.length > 0 && <div className="brief-stage">
      <label>Product <select value={kind ?? ""} onChange={e => setKind(products.find(p => p.kind === e.target.value)?.kind)}>
        <option value="">Choose product</option>
        {products.map(p => <option key={p.kind} value={p.kind}>{words(p.kind)}</option>)}
      </select></label>
      <label>Audience <select value={audience} onChange={e => setAudience(e.target.value)}>
        <option value="">Choose audience</option>
        {view.audiences.map((a, i) => {
          const label = showText(a.id.length > 16 ? a.id.slice(0, 6) + "…" + a.id.slice(-6) : words(a.id));
          return <option key={a.id} value={i}>{label}</option>;
        })}
      </select></label>
      {selected && <span>Channel <Safe text={words(selected.channel)} /> · Handling <Safe text={words(selected.handling)} /></span>}
      <button type="button" className="btn" disabled={!ready || !kind || !selected} onClick={() => {
        if (kind && selected) void save(() => api.preview(caseId, {
          record, kind, audience_id: selected.id, formats: ["txt"],
        })).catch(() => undefined);
      }}>Stage TXT preview</button>
    </div>}
    <BriefList page="previews" rows={view.previews} rowKey={p => p.id}
      text={p => [words(p.view.kind), words(p.audience.channel), formatUtc(p.expires_at)].join(" ")}
      columns={[
        { key: "report", header: "Report", width: 226, min: 150, grow: true, render: p => <Safe text={words(p.view.kind)} /> },
        { key: "expires", header: "Expires", width: 208, priority: 3, sort: p => p.expires_at, render: p => <Safe text={formatUtc(p.expires_at)} /> },
        { key: "audience", header: "Audience", width: 170, priority: 2, render: p => <Id name="audience" value={p.audience.id} /> },
        { key: "channel", header: "Channel", width: 96, priority: 1, render: p => <Safe text={words(p.audience.channel)} /> },
      ]}>
      {p => <BriefRelease preview={p} accessEpoch={accessEpoch}
        current={p.view.record.case_id === caseId && (!record || (record.revision === p.view.record.revision && record.digest === p.view.record.digest))}
        workRevision={view.work_revision} approve={input => save(() => api.approve(caseId, input))} />}
    </BriefList>
  </>;
}
