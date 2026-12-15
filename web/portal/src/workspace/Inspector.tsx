import { lazy, Suspense, useCallback, useEffect, useState, type ReactNode } from "react";
import type { Selection } from "../activity";
import {
  api,
  type CaseItem,
  type Collection,
  type CustodyChain,
  type CustodyEntry,
  type Endpoint,
  type EvidenceItem,
} from "../api";
import { canCancel, collectionForEvidence, formatProgress, statusWords } from "../collections";
import { describeCustody } from "../custody";
import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { formatBytes, showText } from "../text";
import { formatDuration } from "../time";
import {
  caseTone,
  collectionTone,
  custodyFileTone,
  custodyRecordTone,
  endpointTone,
  severityTone,
} from "../tone";
import { ErrorLine, RefChip, Safe, Skeleton, Time, useNow } from "../ui";
import { CopyHashButton, Section } from "../uiWork";
import { analysisInfo, canAnalyseAgain } from "../detect";
import { isEntityKind } from "../graph/model";
import { notify } from "../shellStore";
import { analyseErrorNotice, analyseNotice } from "./analyse";
import { EntityInspector } from "./EntityInspector";
import { FindingInspector } from "./FindingInspector";
import { Head, Link, Prop, Props, Raw, Related } from "./inspectorParts";
import type { CaseData } from "./useCaseData";
import type { InvestigationsData } from "./useInvestigations";
import type { guidedRows } from "./reachAccess";
import { reachState, reachTone } from "./reachPresentation";

const ReachRequestDetails = lazy(() => import("./ReachApproval").then((m) => ({ default: m.ReachRequestDetails })));

// A run opens in the inspector only from the Investigator tab or a note: its code loads then, apart from the case chunk.
const RunInspector = lazy(() => import("./RunInspector").then((m) => ({ default: m.RunInspector })));

const ACTION: Record<CustodyEntry["action"], string> = {
  received: "Received",
  verified: "Checked: stored copy matches its hash",
  verify_failed: "Check failed: stored copy does NOT match its hash",
  read: "Content read",
  exported: "Exported",
  duplicate_add: "Added again (already in this case, no copy made)",
};

export interface InspectorProps {
  selection: Selection;
  data: CaseData;
  guided: ReturnType<typeof guidedRows>;
  onSelect: (s: Selection) => void;
  onClose: () => void;
  onCollect: (endpointId?: string) => void;
  confirmId: string | null;
  onAskCancel: (id: string) => void;
  onConfirmCancel: (id: string) => void;
  onKeep: () => void;
  onGoto: (section: "evidence" | "findings" | "collections") => void;
  /** Select the node in the graph, in the view that has it. */
  onShowInGraph: (s: Selection) => void;
  /** The investigations: an investigation is shown here when one is selected. */
  inv: InvestigationsData;
  confirmStop: boolean;
  onAskStop: () => void;
  onConfirmStop: () => void;
  onKeepRun: () => void;
}

const SIZE_LIMIT = 8;

// --- evidence -------------------------------------------------------------

function EvidenceView({ item, data, onSelect, onClose }: { item: EvidenceItem; data: CaseData; onSelect: (s: Selection) => void; onClose: () => void }) {
  const [chain, setChain] = useState<CustodyChain | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(() => {
    api
      .getCustody(item.id)
      .then((c) => {
        setChain(c);
        setError(null);
      })
      .catch((e: unknown) => setError(e instanceof Error ? e.message : "Could not load the custody record."));
  }, [item.id]);
  useEffect(() => {
    setChain(null);
    load();
  }, [load]);

  const [analysing, setAnalysing] = useState(false);
  const analysis = analysisInfo(item.analysis);
  const analyseAgain = () => {
    setAnalysing(true);
    api
      .analyse(item.id)
      .then((r) => notify(analyseNotice(r)))
      .catch((e: unknown) => notify(analyseErrorNotice(e)))
      .finally(() => {
        setAnalysing(false);
        data.refreshSoon();
      });
  };

  const view = chain ? describeCustody(chain) : null;
  const from = collectionForEvidence(item.source, data.collections ?? []);
  const supports = (data.findings ?? []).filter((f) => f.evidence?.some((l) => l.evidence_id === item.id));

  return (
    <>
      <Head
        icon="evidence"
        kind="Evidence"
        name={item.original_name}
        onClose={onClose}
        meta={
          <>
            <RefChip text={item.sha256.slice(0, 8)} />
            {view && <StatusPill info={custodyRecordTone(view.record.ok)} />}
            {view && view.file.state === "failed" && <StatusPill info={custodyFileTone("failed")} />}
            {analysis && <StatusPill info={analysis} />}
          </>
        }
        actions={
          <>
            <a className="btn primary" href={api.contentUrl(item.id)} download onClick={() => setTimeout(load, 1500)}>
              <Icon name="download" size={14} /> Download original
            </a>
            {canAnalyseAgain(item) && (
              <button type="button" className="btn" disabled={analysing} onClick={analyseAgain}>
                <Icon name="activity" size={14} /> {analysing ? "Asking..." : "Analyse again"}
              </button>
            )}
          </>
        }
      />
      <div className="insp-body">
        <Section title="Properties">
          <Props>
            <Prop name="Name">
              <Safe text={item.original_name} />
            </Prop>
            <Prop name="SHA-256">
              <span className="mono wrap"><Safe text={item.sha256} /></span> <CopyHashButton hash={item.sha256} what={`SHA-256 of ${item.original_name}`} />
            </Prop>
            <Prop name="Size">
              {formatBytes(item.size_bytes)} <span className="muted mono">({item.size_bytes} bytes)</span>
            </Prop>
            <Prop name="Kind">
              <Safe text={item.display_kind ?? item.kind} />
              {item.display_kind && item.display_kind !== item.kind ? (
                <span className="muted small">
                  {" "}
                  (sent as <Safe text={item.kind} max={40} />)
                </span>
              ) : null}
            </Prop>
            {analysis && (
              <Prop name="Analysis">
                <StatusPill info={analysis} />
                {item.analysis?.message ? (
                  <p className="muted small">
                    <Safe text={item.analysis.message} max={400} />
                  </p>
                ) : null}
              </Prop>
            )}
            <Prop name="Source">
              {from ? (
                <>
                  Collection on <Safe text={from.endpoint_hostname || from.endpoint_id} max={60} />
                </>
              ) : (
                "Added by hand"
              )}
            </Prop>
            <Prop name="Collected">
              <Time iso={item.collected_at} />
            </Prop>
            <Prop name="Added">
              <Time iso={item.added_at} /> by <Safe text={item.added_by} />
            </Prop>
          </Props>
        </Section>

        <Section title="Custody">
          {error && <ErrorLine message={error} onRetry={load} />}
          {!error && !chain && <Skeleton rows={3} />}
          {chain && view && (
            <>
              <div className="status-lines">
                <div>
                  <StatusPill info={custodyRecordTone(view.record.ok)} /> <span>{view.record.text}</span>
                </div>
                <div role={view.file.state === "failed" ? "alert" : undefined}>
                  <StatusPill info={custodyFileTone(view.file.state)} /> <span>{view.file.text}</span>
                  {view.file.note ? <span className="muted"> {view.file.note}</span> : null}
                </div>
              </div>
              <p className="muted small">{view.caveat}</p>
              {view.legacyNote && <p className="muted small">{view.legacyNote}</p>}
              <table className="mini">
                <thead>
                  <tr>
                    <th scope="col">Time</th>
                    <th scope="col">Who</th>
                    <th scope="col">What happened</th>
                  </tr>
                </thead>
                <tbody>
                  {chain.items.map((c) => (
                    <tr key={c.id}>
                      <td>
                        <Time iso={c.at} relative={false} />
                      </td>
                      <td>
                        <Safe text={c.actor} max={30} />
                      </td>
                      <td className={c.action === "verify_failed" ? "bad-text" : undefined}>{ACTION[c.action] ?? showText(String(c.action))}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}
        </Section>

        <Section title="Related">
          {supports.length > 0 && analysis && (
            <p className="muted small">Recorded observations linked to this evidence can come from outside the latest analysis run.</p>
          )}
          <Related>
            {from && (
              <Link
                icon="collection"
                text={`${from.profile} on ${from.endpoint_hostname || from.endpoint_id}`}
                hint={<StatusPill compact info={collectionTone(from.status)} />}
                onClick={() => onSelect({ kind: "collection", id: from.id })}
              />
            )}
            {supports.map((f) => (
              <Link key={f.id} icon="finding" text={f.title} hint={<StatusPill compact info={severityTone(f.severity)} />} onClick={() => onSelect({ kind: "finding", id: f.id })} />
            ))}
            {!from && data.kase && <Link icon="case" text={`${data.kase.ref} ${data.kase.title}`} onClick={() => onSelect({ kind: "case", id: data.kase!.id })} />}
          </Related>
          {supports.length === 0 && <p className="muted small">No finding uses this evidence yet.</p>}
        </Section>
        <Raw value={item} />
      </div>
    </>
  );
}


// --- collection -----------------------------------------------------------

function CollectionView({
  c,
  data,
  p,
}: {
  c: Collection;
  data: CaseData;
  p: InspectorProps;
}) {
  const host = c.endpoint_hostname || c.endpoint_id;
  const made = (data.evidence ?? []).filter((e) => collectionForEvidence(e.source, [c]) !== undefined);
  const stats = c.stats;
  const total = stats?.files_total ?? 0;
  const asking = p.confirmId === c.id;
  return (
    <>
      <Head
        icon="collection"
        kind="Collection"
        name={`${c.profile} on ${host}`}
        onClose={p.onClose}
        meta={
          <>
            <RefChip text={c.id.slice(0, 8)} />
            <StatusPill info={collectionTone(c.status)} />
          </>
        }
        actions={
          canCancel(c.status) && !asking ? (
            <button type="button" className="btn danger" onClick={() => p.onAskCancel(c.id)}>
              <Icon name="stop" size={14} /> Cancel collection (x)
            </button>
          ) : undefined
        }
      />
      <div className="insp-body">
        {asking && (
          <div className="confirm" role="alert">
            <p>Cancel this collection? Files already verified stay in the case.</p>
            <div className="row">
              <button type="button" className="btn danger" onClick={() => p.onConfirmCancel(c.id)}>
                Yes, cancel (y)
              </button>
              <button type="button" className="btn" onClick={p.onKeep}>
                No, keep it (Esc)
              </button>
            </div>
          </div>
        )}
        <Section title="Progress">
          <p>{statusWords(c.status)}</p>
          {total > 0 && <progress className="bar" max={total} value={stats?.files_done ?? 0} aria-label="Files collected" />}
          <p className="mono">{formatProgress(c.stats, c.status) || "No progress reported yet"}</p>
          {c.message ? (
            <p className="muted">
              <Safe text={c.message} max={400} />
            </p>
          ) : null}
        </Section>
        <Section title="Properties">
          <Props>
            <Prop name="Endpoint">
              <Safe text={host} max={80} />
            </Prop>
            <Prop name="Profile">
              <Safe text={c.profile} max={60} />
            </Prop>
            <Prop name="Requested">
              <Time iso={c.requested_at} />
            </Prop>
            <Prop name="Started">{c.started_at ? <Time iso={c.started_at} /> : <span className="muted">not started</span>}</Prop>
            <Prop name="Finished">{c.finished_at ? <Time iso={c.finished_at} /> : <span className="muted">not finished</span>}</Prop>
          </Props>
        </Section>
        <Section title="Related">
          <Related>
            <Link icon="endpoint" text={host} onClick={() => p.onSelect({ kind: "endpoint", id: c.endpoint_id })} />
            {made.slice(0, SIZE_LIMIT).map((e) => (
              <Link key={e.id} icon="evidence" text={e.original_name} onClick={() => p.onSelect({ kind: "evidence", id: e.id })} />
            ))}
          </Related>
          {made.length > SIZE_LIMIT && (
            <p className="muted small">
              and {made.length - SIZE_LIMIT} more.{" "}
              <button type="button" className="linkish" onClick={() => p.onGoto("evidence")}>
                Show them in the evidence table
              </button>
            </p>
          )}
          {made.length === 0 && <p className="muted small">No file from this collection yet.</p>}
        </Section>
        <Raw value={c} />
      </div>
    </>
  );
}

// --- endpoint -------------------------------------------------------------

function EndpointView({ id, data, p }: { id: string; data: CaseData; p: InspectorProps }) {
  const known: Endpoint | undefined = data.endpoints?.items.find((e) => e.id === id);
  const cols = (data.collections ?? []).filter((c) => c.endpoint_id === id);
  const host = known?.hostname ?? cols[0]?.endpoint_hostname ?? id;
  return (
    <>
      <Head
        icon="endpoint"
        kind="Endpoint"
        name={host}
        onClose={p.onClose}
        meta={
          <>
            {known && <RefChip text={known.os} />}
            {known ? <StatusPill info={endpointTone(known.connected)} /> : <span className="muted">Not in the endpoint list</span>}
          </>
        }
        actions={
          <button type="button" className="btn primary" onClick={() => p.onCollect(id)}>
            <Icon name="collection" size={14} /> Collect from this endpoint (c)
          </button>
        }
      />
      <div className="insp-body">
        <Section title="Properties">
          <Props>
            <Prop name="Host name">
              <Safe text={host} max={80} />
            </Prop>
            <Prop name="System">{known ? <Safe text={known.os} max={30} /> : <span className="muted">unknown</span>}</Prop>
            <Prop name="Last seen">
              <Time iso={known?.last_seen_at} />
            </Prop>
          </Props>
        </Section>
        <Section title="Related">
          <Related>
            {cols.map((c) => (
              <Link key={c.id} icon="collection" text={c.profile} hint={<StatusPill compact info={collectionTone(c.status)} />} onClick={() => p.onSelect({ kind: "collection", id: c.id })} />
            ))}
          </Related>
          {cols.length === 0 && <p className="muted small">This case has no collection on this endpoint.</p>}
        </Section>
        <Raw value={known ?? { id, hostname: host }} />
      </div>
    </>
  );
}

// --- case -----------------------------------------------------------------

function CaseView({ k, data, p }: { k: CaseItem; data: CaseData; p: InspectorProps }) {
  const now = useNow();
  const open = Math.max(0, (now.getTime() - Date.parse(k.created_at)) / 1000);
  return (
    <>
      <Head icon="case" kind="Case" name={k.title} onClose={p.onClose} meta={<><RefChip text={k.ref} /><StatusPill info={caseTone(k.status)} /></>} />
      <div className="insp-body">
        <Section title="Properties">
          <Props>
            <Prop name="Ref">
              <span className="mono"><Safe text={k.ref} /></span>
            </Prop>
            <Prop name="Opened">
              <Time iso={k.created_at} /> {Number.isFinite(open) && <span className="muted">(open for {formatDuration(open)})</span>}
            </Prop>
            {k.created_by_name || k.created_by ? (
              <Prop name="Opened by">
                <Safe text={k.created_by_name ?? k.created_by ?? ""} max={40} />
              </Prop>
            ) : null}
          </Props>
        </Section>
        <Section title="Related">
          <Related>
            <li>
              <button type="button" className="related-link" onClick={() => p.onGoto("evidence")}>
                <Icon name="evidence" size={14} />
                <span className="related-text">Evidence</span>
                <span className="mono muted">{data.evidence ? data.evidence.length + p.guided.evidence.length : "…"}</span>
              </button>
            </li>
            <li>
              <button type="button" className="related-link" onClick={() => p.onGoto("findings")}>
                <Icon name="finding" size={14} />
                <span className="related-text">Findings</span>
                <span className="mono muted">{data.findings?.length ?? "…"}</span>
              </button>
            </li>
            <li>
              <button type="button" className="related-link" onClick={() => p.onGoto("collections")}>
                <Icon name="collection" size={14} />
                <span className="related-text">Collections</span>
                <span className="mono muted">{data.collections ? data.collections.length + p.guided.collections.length : "…"}</span>
              </button>
            </li>
          </Related>
        </Section>
        <Raw value={k} />
      </div>
    </>
  );
}

export function Inspector(p: InspectorProps) {
  const { selection: s, data } = p;
  const receipt = s.kind === "evidence" ? p.guided.evidence.find((r) => r.id === s.id) : null;
  let body: ReactNode = null;
  if (s.kind === "evidence") {
    const item = data.evidence?.find((e) => e.id === s.id);
    if (item) body = <EvidenceView key={item.id} item={item} data={data} onSelect={p.onSelect} onClose={p.onClose} />;
    else if (receipt) body = (
      <>
        <Head icon="evidence" kind="Evidence" name="Verified collection item" meta={null} onClose={p.onClose} />
        <div className="insp-body">
          <Section title="Receipt">
            <Props>
              <Prop name="Evidence ID"><Safe text={receipt.id} className="mono wrap" /></Prop>
              <Prop name="Size">{formatBytes(receipt.size_bytes)} <span className="muted mono">({receipt.size_bytes} bytes)</span></Prop>
            </Props>
            <p className="muted small">This view shows the verified receipt. The original remains in custody.</p>
            {receipt.request.collection_id && (
              <button type="button" className="linkish" onClick={() => p.onSelect({ kind: "collection", id: receipt.request.collection_id! })}>
                View collection and coverage
              </button>
            )}
          </Section>
        </div>
      </>
    );
  } else if (s.kind === "collection") {
    const c = data.collections?.find((x) => x.id === s.id);
    const request = p.guided.collections.find((x) => x.id === s.id)?.request;
    if (c) body = <CollectionView c={c} data={data} p={p} />;
    else if (request) body = (
      <>
        <Head icon="collection" kind="Guided collection" name={request.scope.source || request.scope.target_id}
          meta={<StatusPill info={reachTone(reachState(request, new Date()))} />} onClose={p.onClose} />
        <div className="insp-body">
          <Suspense fallback={<Skeleton rows={4} />}>
            <ReachRequestDetails request={request} onEvidence={(id) => p.onSelect({ kind: "evidence", id })} />
          </Suspense>
        </div>
      </>
    );
  } else if (s.kind === "endpoint") {
    body = <EndpointView id={s.id} data={data} p={p} />;
  } else if (s.kind === "finding") {
    body = <FindingInspector key={s.id} id={s.id} data={data} onSelect={p.onSelect} onClose={p.onClose} onShowInGraph={p.onShowInGraph} />;
  } else if (isEntityKind(s.kind)) {
    body = <EntityInspector selection={{ kind: s.kind, id: s.id }} data={data} onSelect={p.onSelect} onClose={p.onClose} onShowInGraph={p.onShowInGraph} />;
  } else if (s.kind === "run") {
    body = (
      <Suspense fallback={<div className="insp-body"><Skeleton rows={4} /></div>}>
        <RunInspector runId={s.id} inv={p.inv} live={data.live} confirming={p.confirmStop} onClose={p.onClose} onAskStop={p.onAskStop} onConfirmStop={p.onConfirmStop} onKeep={p.onKeepRun} />
      </Suspense>
    );
  } else if (s.kind === "case" && data.kase) {
    body = <CaseView k={data.kase} data={data} p={p} />;
  }
  return (
    <aside className="inspector" aria-label="Inspector" id={receipt ? "guided-evidence-receipt" : undefined} tabIndex={receipt ? -1 : undefined}>
      {body ?? (
        <div className="insp-body">
          <p className="muted">This item is not in the case any more.</p>
          <button type="button" className="btn" onClick={p.onClose}>
            Close
          </button>
        </div>
      )}
    </aside>
  );
}
