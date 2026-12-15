import type { Selection, ActivityRow } from "../activity";
import type { Collection, Endpoint, EvidenceItem, Finding, TimelineItem } from "../api";
import { collectionForEvidence, formatProgress } from "../collections";
import { analysisInfo } from "../detect";
import { hostText } from "../host";
import { StatusPill } from "../StatusPill";
import type { Column } from "../tables/DataTable";
import { formatBytes, showText } from "../text";
import { collectionTone, endpointTone, severityTone } from "../tone";
import { Parts } from "../Shown";
import { Safe, Time } from "../ui";
import { EventTimeCell, HashChip, HostMismatchMark } from "../uiWork";
import { recordIdOf, techniqueText } from "./format";
import type { GuidedJob, GuidedReceipt } from "./reachAccess";
import { coverageSummary, reachState, reachTone } from "./reachPresentation";

export type EvidenceRow = EvidenceItem | GuidedReceipt;
export type CollectionRow = Collection | GuidedJob;

const time = (iso: string | null | undefined): number | null => {
  if (!iso) return null;
  const t = Date.parse(iso);
  return Number.isNaN(t) ? null : t;
};

const SEVERITY_RANK: Record<string, number> = { critical: 5, high: 4, medium: 3, low: 2, info: 1 };

function NewDot() {
  return <span className="new-dot" role="img" aria-label="New" title="New: not looked at yet" />;
}

export interface TableContext {
  collections: Collection[];
  /** Node ids that arrived after the first load and have not been looked at. */
  fresh: ReadonlySet<string>;
  onSelect: (s: Selection) => void;
}

export function evidenceColumns(ctx: TableContext): Column<EvidenceRow>[] {
  return [
    {
      key: "name",
      header: "Name",
      width: 280, min: 200, priority: 10, grow: true,
      sort: (r) => "request" in r ? r.id : r.original_name,
      render: (r) => (
        <>
          {ctx.fresh.has(`evidence:${r.id}`) && <NewDot />}
          {"request" in r ? <>Verified collection item · <Safe text={r.id} /></> : <Safe text={r.original_name} max={160} />}
        </>
      ),
    },
    { key: "kind", header: "Kind", width: 110, min: 110, priority: 2, sort: (r) => "request" in r ? "Receipt" : r.display_kind ?? r.kind, render: (r) => "request" in r ? "Receipt" : <Safe text={r.display_kind ?? r.kind} max={40} /> },
    {
      key: "analysis",
      header: "Analysis",
      width: 186, min: 186, priority: 9,
      sort: (r) => "request" in r ? null : analysisInfo(r.analysis)?.label ?? "",
      render: (r) => {
        if ("request" in r) return <span className="muted">Original in custody</span>;
        const info = analysisInfo(r.analysis);
        return info ? (
          <span className="analysis-status" title={showText(r.analysis?.message ? `${info.label} — ${r.analysis.message}` : info.label)}>
            <StatusPill info={info} />
          </span>
        ) : null;
      },
    },
    { key: "size", header: "Size", width: 104, min: 104, priority: 6, align: "right", sort: (r) => r.size_bytes, render: (r) => <span className="mono">{formatBytes(r.size_bytes)}</span> },
    { key: "hash", header: "SHA-256", width: 180, min: 180, priority: 8, sort: (r) => "request" in r ? null : r.sha256, render: (r) => "request" in r ? null : <HashChip hash={r.sha256} name={r.original_name} /> },
    {
      key: "source",
      header: "Source",
      width: 260, min: 260, priority: 4,
      sort: (r) => "request" in r ? r.request.scope.source : collectionForEvidence(r.source, ctx.collections)?.endpoint_hostname ?? "",
      render: (r) => {
        if ("request" in r) return <Safe text={r.request.scope.source || r.request.scope.target_id} />;
        const from = collectionForEvidence(r.source, ctx.collections);
        if (!from) return <span className="muted">Added by hand</span>;
        return (
          <button type="button" className="linkish" aria-label={`Show the collection on ${showText(from.endpoint_hostname || from.endpoint_id, 80)} that this file came from`} onClick={() => ctx.onSelect({ kind: "collection", id: from.id })}>
            Collection on <Safe text={from.endpoint_hostname || from.endpoint_id} max={40} />
          </button>
        );
      },
    },
    { key: "added", header: "Added (UTC)", width: 230, min: 230, priority: 3, sort: (r) => "request" in r ? null : time(r.added_at), render: (r) => "request" in r ? null : <Time iso={r.added_at} /> },
  ];
}

export function findingColumns(ctx: TableContext): Column<Finding>[] {
  return [
    { key: "severity", header: "Severity", width: 104, min: 104, priority: 9, sort: (r) => SEVERITY_RANK[r.severity ?? ""] ?? 0, render: (r) => <StatusPill info={severityTone(r.severity)} /> },
    {
      key: "title",
      header: "Finding",
      width: 330, min: 220, priority: 10, grow: true,
      sort: (r) => r.title,
      render: (r) => (
        <>
          {ctx.fresh.has(`finding:${r.id}`) && <NewDot />}
          <Safe text={r.title} max={160} />
        </>
      ),
    },
    { key: "host", header: "Host", width: 190, min: 150, priority: 6, sort: (r) => r.host?.display ?? "", render: (r) => (r.host ? <><Safe text={r.host.display} max={60} />{r.host_mismatch && <HostMismatchMark />}</> : <span className="muted">none</span>) },
    { key: "count", header: "Events", width: 70, min: 56, priority: 7, align: "right", sort: (r) => r.occurrence_count ?? 0, render: (r) => <span className="mono">{r.occurrence_count ?? 0}</span> },
    { key: "first", header: "First seen (UTC)", width: 176, min: 176, priority: 3, sort: (r) => time(r.first_seen ?? r.occurred_at), render: (r) => <Time iso={r.first_seen ?? r.occurred_at} relative={false} /> },
    { key: "last", header: "Last seen (UTC)", width: 176, min: 176, priority: 2, sort: (r) => time(r.last_seen ?? r.occurred_at), render: (r) => <Time iso={r.last_seen ?? r.occurred_at} relative={false} /> },
    {
      key: "tech",
      header: "Techniques",
      width: 170, min: 100, priority: 4,
      sort: (r) => (r.techniques ?? []).join(","),
      render: (r) => {
        const t = techniqueText(r.techniques);
        return t.short ? (
          <span className="mono" title={showText(t.full)}>
            <Safe text={t.short} />
          </span>
        ) : (
          <span className="muted">none</span>
        );
      },
    },
  ];
}

export interface TimelineContext {
  onSelectFinding: (findingId: string) => void;
}

export function timelineColumns(ctx: TimelineContext): Column<TimelineItem>[] {
  return [
    { key: "time", header: "Match time (UTC)", width: 186, min: 186, priority: 10, sort: (r) => time(r.happened_at), render: (r) => <EventTimeCell o={r} /> },
    {
      key: "finding",
      header: "Finding",
      width: 320, min: 220, priority: 9, grow: true,
      sort: (r) => r.finding_title,
      render: (r) => (
        <button type="button" className="linkish" aria-label={showText(`Show the finding: ${r.finding_title}`, 200)} onClick={() => ctx.onSelectFinding(r.finding_id)}>
          <Safe text={r.finding_title} max={120} />
        </button>
      ),
    },
    { key: "host", header: "Host", width: 170, min: 140, priority: 6, sort: (r) => hostText(r) ?? "", render: (r) => { const h = hostText(r); return h ? <Safe text={h} max={60} /> : <span className="muted">none</span>; } },
    { key: "channel", header: "Channel", width: 200, min: 100, priority: 4, sort: (r) => r.channel, render: (r) => <Safe text={r.channel} max={60} /> },
    { key: "event", header: "Event id", width: 80, min: 60, priority: 5, align: "right", sort: (r) => r.event_id, render: (r) => <span className="mono">{r.event_id ?? ""}</span> },
    { key: "record", header: "Record id", width: 130, min: 110, priority: 3, align: "right", sort: (r) => r.record_id, render: (r) => <Safe className="mono" text={recordIdOf(r)} max={40} /> },
  ];
}

export function collectionColumns(ctx: TableContext): Column<CollectionRow>[] {
  const source = (r: CollectionRow) => "request" in r ? r.request.scope.source || r.request.scope.target_id : r.endpoint_hostname || r.endpoint_id;
  const profile = (r: CollectionRow) => "request" in r ? r.request.scope.profile_id : r.profile;
  const state = (r: CollectionRow) => "request" in r ? reachTone(reachState(r.request, new Date())) : collectionTone(r.status);
  return [
    {
      key: "endpoint",
      header: "Source",
      width: 170, min: 140, priority: 10,
      sort: source,
      render: (r) => (
        <>
          {ctx.fresh.has(`collection:${r.id}`) && <NewDot />}
          <Safe text={source(r)} max={80} />
          {/* Several endpoints can have one host name: the start of the id says which one. */}
          {"request" in r ? null : <span className="muted small mono"> <Safe text={r.endpoint_id.slice(0, 8)} /></span>}
        </>
      ),
    },
    { key: "profile", header: "Profile", width: 130, min: 100, priority: 6, sort: profile, render: (r) => <Safe text={profile(r)} max={40} /> },
    {
      key: "state",
      header: "State",
      width: 300, min: 190, priority: 9, grow: true,
      sort: (r) => state(r).label,
      render: (r) => (
        <>
          <StatusPill info={state(r)} />
          {"request" in r ? <span title={showText(coverageSummary(r.request))}> {coverageSummary(r.request)}</span> : r.message ? (
            <span className="muted">
              {" "}
              <Safe text={r.message} max={160} />
            </span>
          ) : null}
        </>
      ),
    },
    { key: "progress", header: "Progress", width: 230, min: 130, priority: 7, render: (r) => <span className="mono">{"request" in r ? `${r.request.evidence.length} verified` : formatProgress(r.stats, r.status)}</span> },
    { key: "started", header: "Started (UTC)", width: 232, min: 232, priority: 3, sort: (r) => "request" in r ? null : time(r.started_at ?? r.requested_at), render: (r) => "request" in r ? null : (r.started_at ? <Time iso={r.started_at} /> : <span className="muted">not started</span>) },
  ];
}

export function endpointColumns(collections: Collection[]): Column<Endpoint>[] {
  const count = (e: Endpoint) => collections.filter((c) => c.endpoint_id === e.id).length;
  return [
    { key: "host", header: "Host", width: 260, min: 140, priority: 10, sort: (r) => r.hostname, render: (r) => <Safe text={r.hostname} max={80} /> },
    { key: "id", header: "Id", width: 110, min: 100, priority: 6, sort: (r) => r.id, render: (r) => <span className="mono"><Safe text={r.id.slice(0, 8)} /></span> },
    { key: "os", header: "System", width: 120, min: 80, priority: 5, sort: (r) => r.os, render: (r) => <Safe text={r.os} max={30} /> },
    { key: "state", header: "Connection", width: 160, min: 120, priority: 8, sort: (r) => (r.connected ? 1 : 0), render: (r) => <StatusPill info={endpointTone(r.connected)} /> },
    { key: "seen", header: "Last seen (UTC)", width: 232, min: 232, priority: 4, sort: (r) => time(r.last_seen_at), render: (r) => <Time iso={r.last_seen_at} /> },
    { key: "cols", header: "Collections in this case", width: 200, min: 100, priority: 2, align: "right", sort: count, render: (r) => <span className="mono">{count(r)}</span> },
  ];
}

export function activityColumns(): Column<ActivityRow>[] {
  return [
    { key: "at", header: "When (UTC)", width: 232, min: 232, priority: 9, sort: (r) => time(r.at), render: (r) => <Time iso={r.at} /> },
    { key: "text", header: "What happened", width: 520, min: 220, priority: 10, sort: (r) => r.text, render: (r) => <bdi><Parts parts={r.parts} /></bdi> },
    { key: "state", header: "State", width: 150, min: 140, priority: 5, render: (r) => (r.tone.label ? <StatusPill info={r.tone} /> : null) },
  ];
}
