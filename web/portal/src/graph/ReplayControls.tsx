import { useEffect, useMemo, useRef, useState } from "react";
import type { GraphAssertion, ReplayPage, ReplayQuery, Revision } from "../graphApi";
import type { GraphDocNode } from "../api";
import { Safe } from "../ui";
import { showText } from "../text";
import { presentAssertion } from "./assertionPresentation";
import { clockGroups, formatPrecision, formatWindow, inWindow, newRevisions, stepReplay, type WindowUTC } from "./replay";

interface Props {
  query: ReplayQuery | null;
  liveRevision: Revision;
  onChange: (query: ReplayQuery | null) => void;
  page?: ReplayPage;
  bounds?: WindowUTC;
  error?: boolean;
  restoreFocus?: boolean;
}

export function ReplayControls({ query, liveRevision, onChange, page, bounds, error, restoreFocus }: Props) {
  const [playing, setPlaying] = useState(false);
  const [draft, setDraft] = useState<WindowUTC>();
  const next = useMemo(() => query && stepReplay(query, 1, liveRevision, bounds), [query, liveRevision, bounds]);
  const previous = query && stepReplay(query, -1, liveRevision, bounds);
  // Live updates can change the ceiling several times per second. Keep the
  // latest step without restarting the timer for the displayed replay page.
  const advance = useRef(() => onChange(next));
  useEffect(() => { advance.current = () => onChange(next); }, [next, onChange]);
  const atEnd = next === query;
  useEffect(() => {
    if (!playing) return;
    if (error || (page && atEnd)) { setPlaying(false); return; }
    if (!page) return;
    const timer = setTimeout(() => advance.current(), 1000);
    return () => clearTimeout(timer);
  }, [playing, page, error, atEnd, query]);

  function change(value: ReplayQuery | null) {
    setPlaying(false);
    setDraft(undefined);
    onChange(value);
  }
  const count = query && newRevisions(query, liveRevision);
  const window = query?.mode === "incident" ? draft ?? query : null;
  return <section className="replay" aria-label="Graph replay">
    <div className="replay-row">
      <strong>Replay</strong>
      <button className="btn small" autoFocus={restoreFocus}
        aria-disabled={!!query && !playing && next === query}
        onClick={() => {
          if (!query) change({ mode: "revision", knownAt: liveRevision });
          else if (playing || next !== query) setPlaying(!playing);
        }}>{!query || playing ? "Pause" : "Play"}</button>
      {query ? <>
        <button className="btn small" aria-disabled={previous === query} onClick={() => change(previous)}>Step back</button>
        <button className="btn small" aria-disabled={next === query} onClick={() => change(next)}>Step forward</button>
        <select aria-label="Replay mode" value={query.mode} onChange={e => {
          if (e.target.value === "revision") change({ mode: "revision", knownAt: query.knownAt });
          else if (bounds) change({ mode: "incident", knownAt: query.knownAt, ...bounds });
        }}>
          <option value="revision">Case revisions</option>
          <option value="incident" disabled={!bounds}>Incident time</option>
        </select>
        <button className="btn small primary" onClick={() => change(null)}>Return to live</button>
      </> : <span>Live graph · Revision {liveRevision}</span>}
    </div>
    {window && bounds && <form className="replay-row" onSubmit={event => {
      event.preventDefault();
      if (draft && query && inWindow(draft, bounds)) change({ ...query, ...draft });
    }}>
      <label>From UTC <input value={window.from} onChange={e => setDraft({ from: e.target.value, through: window.through })} /></label>
      <label>Through UTC <input value={window.through} onChange={e => setDraft({ from: window.from, through: e.target.value })} /></label>
      <button className="btn small" disabled={!draft || !inWindow(draft, bounds)}>Apply window</button>
      {draft && !inWindow(draft, bounds) ? <span role="alert">Use UTC within {bounds.from} – {bounds.through}.</span> : <span>Step ±1 min</span>}
    </form>}
    {query && <div className="replay-row replay-status">
      <div role="status">
        {page ? <>
          <strong>Showing what was known at revision {query.knownAt}
            {query.mode === "incident" && <> · incident window <Safe text={formatWindow(query)} /></>}</strong>
          {" · Case "}<Safe text={page.projection.caseStatus || "unknown"} />
        </> : !error && "Loading replay…"}
        {count !== "0" && <b> · {count} new revision{count === "1" ? "" : "s"}</b>}
      </div>
      {page && <details>
        <summary>History details</summary>
        <div>Recorded <code><Safe text={page.projection.recordedAt} /></code></div>
        <div>History from <code><Safe text={page.projection.knownFrom} /></code> · Earlier history unavailable</div>
      </details>}
    </div>}
    {error && <div role="alert">History unavailable or access changed. Return to live to refresh.</div>}
  </section>;
}

export function ReplayEvents({ page, onEvidence }: { page: ReplayPage; onEvidence: (id: string) => void }) {
  const { ranges, unknown } = useMemo(() => clockGroups([...page.projection.edges, ...page.unknownTime]), [page]);
  const names = useMemo(() => new Map(page.projection.nodes.map(node => [node.id, node.label])), [page]);
  function event(row: GraphAssertion) {
    const t = row.time, presentation = presentAssertion(row);
    return <article key={row.id}>
      <div><strong><Safe text={names.get(row.sourceId) ?? ""} /> <Safe text={presentation.label} /> <Safe text={names.get(row.targetId) ?? ""} /></strong>
        <span>{presentation.certaintyText} · <Safe text={row.review} /></span>
        {presentation.evidence.map((link, i) => link.evidenceId && <button key={i} className="linkish"
          onClick={() => onEvidence(link.evidenceId!)}>Open evidence · <Safe text={link.evidenceId} /></button>)}</div>
      <div>
        <code><Safe text={t.bestUtc ?? "No estimate"} /></code>
        {t.earliestUtc && t.latestUtc ? <code><Safe text={t.earliestUtc} /> – <Safe text={t.latestUtc} /></code> : <span>Bounds unknown</span>}
        <span title={showText(t.precisionNs + " ns")}>Precision {formatPrecision(t.precisionNs)}</span>
      </div>
      <details><summary>Clock details</summary>
        <div>Claimed <Safe text={t.claimed || "unknown"} /> · <Safe text={t.zone || "zone unknown"} /> · <Safe text={t.basis || "basis unknown"} /></div>
        <div>Observed <Safe text={t.observedAt} /> · Ingested <Safe text={t.ingestedAt} /> · Recorded <Safe text={row.recordedAt} /></div>
      </details>
    </article>;
  }
  return <section className="replay-events" aria-label="Replay relationships" tabIndex={0}>
    <header><strong>Relationship times · UTC</strong> Display order does not establish sequence or cause.</header>
    {page.projection.coverage.map((c, i) => <p key={i}><Safe text={c.sourceId} /> · <Safe text={c.state} /> · <Safe text={c.reasonCode} /></p>)}
    {ranges.map(group => <section key={group[0].id}>
      {group.length > 1 && <h3>Overlapping ranges · {group.length}</h3>}
      {group.map(event)}
    </section>)}
    {unknown.length > 0 && <section><h3>Unknown time · {unknown.length}</h3>{unknown.map(event)}</section>}
    {!ranges.length && !unknown.length && <p>No relationships in this window.</p>}
  </section>;
}

export function ReplayInspector({ node, page, evidenceId, onClose }: {
  node?: GraphDocNode; page?: ReplayPage; evidenceId?: string; onClose: () => void;
}) {
  const citations = page && evidenceId ? [...page.projection.edges, ...page.unknownTime]
    .flatMap(row => presentAssertion(row).evidence.filter(link => link.evidenceId === evidenceId)) : [];
  return <aside className="insp-body" aria-label="Replay inspector">
    <div className="relationship-inspector-head">
      <h2>Replay · {node?.kind ?? "Selection"}</h2>
      <button className="btn small" onClick={onClose}>Close</button>
    </div>
    {node ? <>
      <h3><Safe text={node.label} /></h3>
      <dl className="props">
        <dt>ID</dt><dd><Safe text={node.id} /></dd>
        {node.at && <><dt>UTC</dt><dd><Safe text={node.at} /></dd></>}
        {node.status && <><dt>Status</dt><dd><Safe text={node.status} /></dd></>}
        {node.sha256 && <><dt>SHA-256</dt><dd><Safe text={node.sha256} /></dd></>}
      </dl>
    </> : !citations.length && <p>Details unavailable in this replay.</p>}
    {citations.length > 0 && <>
      <h3>Evidence references</h3>
      <p><Safe text={evidenceId!} /></p>
      {citations.map((link, i) => <p key={i}><Safe text={link.kind} /> · <Safe text={link.objectId} />
        {link.locator && <> · <Safe text={link.locator} /></>}</p>)}
    </>}
  </aside>;
}
