import { useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { EQUALITY_FIELDS, type EventClock, type EventQuery, type EventRecord } from "../analysisApi";
import { StatusPill } from "../StatusPill";
import { DataTable, type Column } from "../tables/DataTable";
import { partsToText, showText } from "../text";
import { useNow } from "../ui";
import { AnalysisProgress, analysisErrorText, CoverageStatus, coverageTone } from "./AnalysisProgress";
import { chronology, clockFacts, type ChronologyRow } from "./eventChronology";
import EventInspector, { EventText, projectedParts } from "./EventInspector";
import { useEventSearch, waitingToRetry, type EventSearchState } from "./useEventSearch";

const FILTER_NAMES = {
  source_id: "Source ID", event_id: "Event ID", evidence_id: "Evidence ID", source_format: "Source format",
  mapping_version: "Mapping version", parser_version: "Parser version", schema_version: "Schema version",
} satisfies Record<typeof EQUALITY_FIELDS[number], string>;

export function EventFilters({ onSubmit }: { onSubmit: (query: EventQuery) => void }) {
  return (
    <form className="analysis-filters" aria-label="Event search filters" onSubmit={(e) => {
      e.preventDefault();
      const form = new FormData(e.currentTarget);
      const field = form.get("equal_field") as EventQuery["equal_field"] | "";
      onSubmit({
        contains: String(form.get("contains") || "") || undefined,
        from: String(form.get("from") || "").trim() || undefined,
        to: String(form.get("to") || "").trim() || undefined,
        equal_field: field || undefined,
        equal_value: field ? String(form.get("equal_value") ?? "") : undefined,
        include_unknown: form.has("include_unknown"),
      });
    }}>
      <div className="analysis-filter-line">
        <label>Message contains <input name="contains" maxLength={4096} autoComplete="off" /></label>
        <label><input name="include_unknown" type="checkbox" defaultChecked /> Include unknown time</label>
        <button type="submit" className="btn small primary">Search events</button>
      </div>
      <details className="analysis-filter-details">
        <summary>Time and exact match filters</summary>
        <div className="analysis-filter-line">
          <label>From (UTC or offset) <input name="from" placeholder="YYYY-MM-DDTHH:MM:SSZ" maxLength={40} /></label>
          <label>To (UTC or offset) <input name="to" placeholder="YYYY-MM-DDTHH:MM:SSZ" maxLength={40} /></label>
          <label>Match field <select name="equal_field">
            <option value="">Any field</option>
            {EQUALITY_FIELDS.map((field) => <option key={field} value={field}>{FILTER_NAMES[field]}</option>)}
          </select></label>
          <label>Exact value <input name="equal_value" maxLength={4096} autoComplete="off" /></label>
        </div>
      </details>
    </form>
  );
}

export function EventActions(props: {
  more: boolean; paging: boolean; exporting: boolean; retry: boolean; retryBlocked?: boolean; exportBlocked?: boolean;
  onMore: () => void; onCancel: () => void; onExport: () => void; onRetry: () => void;
  moreRef?: RefObject<HTMLButtonElement>;
}) {
  return (
    <div className="analysis-actions">
      {props.more && <button type="button" className="btn small" ref={props.moreRef} aria-disabled={props.paging}
        onClick={() => { if (!props.paging) props.onMore(); }}>Load more events</button>}
      {props.paging && <button type="button" className="btn small" onClick={props.onCancel}>Cancel loading more events</button>}
      {props.retry && <button type="button" className="btn small" onClick={props.onRetry} disabled={props.retryBlocked}>Restart event search</button>}
      <button type="button" className="btn small" disabled={props.exporting || props.exportBlocked} onClick={props.onExport}>
        {props.exporting ? "Checking CSV…" : "Export events CSV"}
      </button>
    </div>
  );
}

export function SearchStatus({ state }: { state: EventSearchState }) {
  const now = useNow();
  return (
    <>
      {state.page && <CoverageStatus coverage={state.page.coverage} count={state.page.items.length}
        total={state.page.total_matches} more={state.page.truncated}
        capped={state.capped} empty={state.page.items.length === 0 && !state.stale} />}
      {(state.pending || state.error || state.stale || state.exportError || state.exportCoverage) && (
        <div className="analysis-strip" role="status" aria-label="Event search status">
          {state.stale && <StatusPill info={{ tone: "wait", label: "Showing stale results" }} compact />}
          {state.pending && <span>{state.pending === "more" ? "Loading more events…" : "Searching event records…"}</span>}
          {state.error && <span>{analysisErrorText(state.error, now)}</span>}
          {state.exportError && <span>CSV export · {analysisErrorText(state.exportError, now)}</span>}
          {state.exportCoverage && <>
            <span>CSV coverage at export check</span>
            <StatusPill info={coverageTone(state.exportCoverage.coverage, state.exportCoverage.unknown)} compact />
            {state.exportCoverage.unknown && <span>Export coverage is incomplete or unknown</span>}
            <ExportDownload url={state.exportCoverage.url} />
          </>}
        </div>
      )}
    </>
  );
}

function ExportDownload({ url }: { url: string }) {
  const [action, query] = url.split("?", 2);
  return (
    <form method="get" action={action}>
      {[...new URLSearchParams(query)].map(([name, value]) => <input key={name} type="hidden" name={name} value={value} />)}
      <button type="submit" className="btn small">Download events CSV</button>
    </form>
  );
}

export function EventClockCell({ time, group }: { time: EventClock; group: number | null }) {
  const { kind, estimate, earliest, latest } = clockFacts(time);
  const label = kind === "unknown" ? "Unknown time" : kind === "uncertain" ? "Clock uncertain" : "Bounded time";
  const summary = estimate ? `${kind === "exact" ? "" : "Estimate "}${estimate}` : "Estimate unavailable";
  const range = `${earliest ?? "Earliest bound unavailable"} – ${latest ?? "Latest bound unavailable"}`;
  return (
    <span className="analysis-clock" title={showText(`${label} · ${summary} · ${range}${group ? ` · Order uncertain, group ${group}` : ""}`)}>
      <span className="mono">{kind !== "exact" && <span data-tone="wait">{label} · </span>}{summary}</span>
      {kind !== "exact" && <span className="mono muted">{range}</span>}
    </span>
  );
}

export function EventResultText({ event }: { event: EventRecord }) {
  return <>
    <EventText value={event.fields.message ?? event.fields.event} max={120} />
    {event.fields_truncated && <span className="muted small"> · Fields truncated</span>}
  </>;
}

const SEARCH_COLUMNS: Column<ChronologyRow>[] = [
  { key: "when", header: "Clock (UTC)", width: 390, min: 265, render: (r) => <EventClockCell time={r.event.time} group={r.group} /> },
  { key: "message", header: "Event", width: 320, min: 160, grow: true, render: (r) => <EventResultText event={r.event} /> },
  { key: "source", header: "Source", width: 150, min: 100, priority: 4, render: ({ event }) => <EventText value={event.source_id} max={60} /> },
  { key: "host", header: "Host", width: 140, min: 100, priority: 3, render: ({ event }) => <EventText value={event.fields.host ?? event.fields.hostname ?? event.fields.host_name} max={60} /> },
  { key: "class", header: "OCSF class", width: 96, min: 80, priority: 2, align: "right",
    render: ({ event }) => <span className="mono">{Number.isSafeInteger(event.class_uid) ? event.class_uid : "—"}</span> },
];
const CHRONOLOGY_COLUMNS: Column<ChronologyRow>[] = [...SEARCH_COLUMNS.slice(0, 1), {
  key: "order", header: "Order", width: 145, min: 125,
  render: ({ group }) => group === null ? null : <span className="analysis-order" data-tone="wait">Order uncertain · {group}</span>,
}, ...SEARCH_COLUMNS.slice(1)];

const rowKey = ({ event }: ChronologyRow) => event.id;
const rowText = ({ event }: ChronologyRow) => [
  event.source_id, event.fields.message, event.fields.event, event.fields.host, event.fields.hostname, event.fields.host_name,
].map((value) => partsToText(projectedParts(value, 120).parts)).join(" ");

type View = "search" | "chronology" | "findings";
const VIEWS: readonly [View, string][] = [["search", "Event search"], ["chronology", "Event chronology"], ["findings", "Finding timeline"]];

export default function EventSearch({ caseId, findings, onEvidence }: {
  caseId: string; findings: ReactNode; onEvidence: (id: string) => void;
}) {
  const [view, setView] = useState<View>("search");
  const [selected, setSelected] = useState<string | null>(null);
  const { reader, state } = useEventSearch(caseId);
  const now = useNow();
  const more = useRef<HTMLButtonElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const rows = useMemo(() => {
    if (!state.page) return null;
    return view === "chronology" ? chronology(state.page.items) : state.page.items.map((event) => ({ event, group: null }));
  }, [state.page, view]);
  const closeInspector = () => {
    reader.closeDetail();
    body.current?.querySelector<HTMLElement>('tr[aria-selected="true"]')?.focus();
  };

  return (
    <div className="analysis-workspace">
      <nav className="tabs analysis-views" aria-label="Case timeline views">
        {VIEWS.map(([key, label]) => <button type="button" key={key} aria-pressed={view === key}
          className={view === key ? "tab active" : "tab"} onClick={() => setView(key)}>{label}</button>)}
      </nav>
      <AnalysisProgress progress={state.progress} error={state.progressError} onRetry={reader.retryProgress} now={now} />
      {view === "findings" && <div className="analysis-findings">{findings}</div>}
      <div className="analysis-events" ref={body} hidden={view === "findings"}>
        <EventFilters onSubmit={reader.submit} />
        {view === "chronology" && <p className="analysis-strip muted">
          UTC estimates and bounds · Overlapping ranges have uncertain order · Unknown times appear last
        </p>}
        <SearchStatus state={state} />
        <div className="analysis-result-body">
          <div className="analysis-results">
            <DataTable label={view === "chronology" ? "Loaded events in chronology" : "Loaded event records"}
              rows={rows ?? (state.pending ? null : [])} columns={view === "chronology" ? CHRONOLOGY_COLUMNS : SEARCH_COLUMNS} rowKey={rowKey}
              text={rowText} selectedKey={selected}
              rowClass={view === "chronology" ? ({ event }) => clockFacts(event.time).kind === "unknown" ? "analysis-unknown-time" : undefined : undefined}
              onSelect={({ event }, { open }) => { setSelected(event.id); if (open) void reader.openDetail(event.id); }}
              empty={null}
              tools={<EventActions
                more={!!state.page?.next_cursor && !state.capped && !state.stale}
                paging={state.pending === "more"} exporting={state.exporting} retry={!!state.error}
                retryBlocked={waitingToRetry(state.error, now.getTime())}
                exportBlocked={!state.page?.snapshot_token || state.stale || waitingToRetry(state.exportError, now.getTime())}
                onMore={() => reader.more(() => more.current?.focus())} onCancel={reader.cancelPage}
                onExport={() => { void reader.exportCSV(); }} onRetry={() => reader.submit(state.query)} moreRef={more}
              />} />
          </div>
          {state.detail && <EventInspector caseId={caseId} detail={state.detail} onClose={closeInspector}
            onEvidence={(id) => { reader.closeDetail(); onEvidence(id); }} onRetry={reader.openDetail} />}
        </div>
      </div>
    </div>
  );
}
