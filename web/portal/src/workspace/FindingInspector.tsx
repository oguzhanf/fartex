import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { Selection } from "../activity";
import { api, type Finding, type FindingDetail, type Occurrence } from "../api";
import { findingLead, plural, ruleCredit } from "../detect";
import { isEntityKind, nodeId } from "../graph/model";
import { Icon } from "../Icons";
import { Parts } from "../Shown";
import { StatusPill } from "../StatusPill";
import { cutParts, partsToText, showText, type ProjectedText } from "../text";
import { certaintyTone, severityTone } from "../tone";
import { ErrorLine, RefChip, Safe, Skeleton, Time } from "../ui";
import { EventTimeCell, HOST_MISMATCH_WORDS, HostMismatchMark, Section } from "../uiWork";
import { mergeOccurrences, recordIdOf } from "./format";
import { notesCiting, READING_LABEL } from "../investigations";
import { NoteCard } from "./NoteCard";
import { useInvestigator } from "./investigatorContext";
import { EntityRows, Head, Link, Prop, Props, Raw, Related } from "./inspectorParts";
import type { CaseData } from "./useCaseData";

interface FindingInspectorProps {
  id: string;
  data: CaseData;
  onSelect: (s: Selection) => void;
  onClose: () => void;
  onShowInGraph: (s: Selection) => void;
}

const message = (e: unknown, fallback: string) => (e instanceof Error && e.message ? e.message : fallback);

function Chips({ items }: { items: readonly string[] }) {
  return (
    <span className="chips-row">
      {items.map((t) => (
        <span key={t} className="chip mono">
          <Safe text={t} max={40} />
        </span>
      ))}
    </span>
  );
}

function ProjectedField({ text }: { text: ProjectedText }) {
  return (
    <bdi title={showText(partsToText(cutParts(text.parts, 512)))}>
      <Parts parts={cutParts(text.parts, 300)} />
    </bdi>
  );
}

export function OccurrenceRows({ rows }: { rows: readonly Occurrence[] }) {
  return (
    <table className="mini occurrences">
      <thead>
        <tr>
          <th scope="col">Time</th>
          <th scope="col">Channel</th>
          <th scope="col" className="num">
            Event id
          </th>
          <th scope="col" className="num">
            Record id
          </th>
        </tr>
      </thead>
      {rows.map((o) => {
        const fields = Object.entries(o.fields ?? {});
        return (
          <tbody key={o.id}>
            <tr>
              <td>
                <EventTimeCell o={o} />
              </td>
              <td>
                <Safe text={o.channel} max={60} />
              </td>
              <td className="num mono">{o.event_id ?? ""}</td>
              <td className="num mono"><Safe text={recordIdOf(o)} max={40} /></td>
            </tr>
            {fields.length > 0 && (
              <tr className="fields-row">
                <td colSpan={4}>
                  <dl className="kv">
                    {fields.map(([k, v]) => {
                      const projected = o.display_fields?.[k];
                      return (
                        <div key={k}>
                          <dt><Safe text={k} max={40} /></dt>
                          <dd className="mono">
                            {projected ? <ProjectedField text={projected} /> : <Safe text={String(v)} max={300} />}
                          </dd>
                        </div>
                      );
                    })}
                  </dl>
                </td>
              </tr>
            )}
          </tbody>
        );
      })}
    </table>
  );
}

/**
 * A finding: what rule matched, who wrote the rule, where, and the events that matched. The finding comes from
 * `GET /findings/{id}`; the row of the list is shown until it arrives.
 */
/** The caller gives it `key={id}`, so a new finding starts with clean state. */
export function FindingInspector({ id, data, onSelect, onClose, onShowInGraph }: FindingInspectorProps) {
  const listed: Finding | undefined = data.findings?.find((f) => f.id === id);
  // A change of the event count makes the finding load again, so the inspector follows a run that is still going.
  const listedCount = listed?.occurrence_count;
  const [detail, setDetail] = useState<FindingDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [events, setEvents] = useState<Occurrence[]>([]);
  const [next, setNext] = useState<string | null>(null);
  const [more, setMore] = useState<{ busy: boolean; error: string | null }>({ busy: false, error: null });
  const paged = useRef(false);
  const current = useRef(id);
  current.current = id;
  const { notes: caseNotes } = useInvestigator();
  const citing = useMemo(() => notesCiting(caseNotes, id), [caseNotes, id]);

  const load = useCallback(
    (isStale: () => boolean) => {
      api
        .getFinding(id)
        .then((d) => {
          if (isStale()) return;
          setDetail(d);
          setError(null);
          const first = d.occurrences?.items ?? [];
          if (paged.current) setEvents((prev) => mergeOccurrences(prev, first));
          else {
            setEvents(first);
            setNext(d.occurrences?.next_cursor ?? null);
          }
        })
        .catch((e: unknown) => {
          if (!isStale()) setError(message(e, "Could not load the finding."));
        });
    },
    [id],
  );
  useEffect(() => {
    let dead = false;
    load(() => dead);
    return () => {
      dead = true;
    };
  }, [load, listedCount]);

  const loadMore = () => {
    if (!next || more.busy) return;
    const at = id;
    setMore({ busy: true, error: null });
    api
      .listOccurrences(id, next)
      .then((page) => {
        if (current.current !== at) return;
        paged.current = true;
        setEvents((prev) => mergeOccurrences(prev, page.items));
        setNext(page.next_cursor);
        setMore({ busy: false, error: null });
      })
      .catch((e: unknown) => {
        if (current.current === at) setMore({ busy: false, error: message(e, "Could not load more events.") });
      });
  };

  const inGraph = useMemo(() => new Set((data.graph?.nodes ?? []).filter((n) => n.kind === "entity").map((n) => n.id)), [data.graph]);

  const base: Finding | null = detail ?? listed ?? null;
  if (!base) {
    return (
      <div className="insp-body">
        {error ? <ErrorLine message={error} onRetry={() => load(() => false)} /> : <Skeleton rows={4} />}
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      </div>
    );
  }

  const evidenceId = detail?.evidence_item?.id ?? base.evidence_id ?? base.evidence?.[0]?.evidence_id ?? null;
  const evidenceName = detail?.evidence_item?.original_name ?? (evidenceId ? data.evidence?.find((e) => e.id === evidenceId)?.original_name : undefined) ?? null;
  const isRule = base.kind === "rule_match" || !!base.rule_id;
  const count = base.occurrence_count ?? 0;
  const hostName = base.host?.display ?? null;
  const techniques = base.techniques ?? [];
  const tactics = base.tactics ?? [];
  const refs = detail?.rule_references ?? [];
  const sel: Selection = { kind: "finding", id };
  const hosts = (detail?.hosts ?? []).filter((h, i, all) => all.findIndex((x) => x.id === h.id) === i);
  const entities = detail?.entities ?? [];
  const canLink = (kindText: string, entId: string) => isEntityKind(kindText) && inGraph.has(nodeId(kindText, entId));
  const pick = (kindText: string, entId: string) => {
    if (isEntityKind(kindText)) onSelect({ kind: kindText, id: entId });
  };

  return (
    <>
      <Head
        icon="finding"
        kind="Finding"
        name={base.title}
        onClose={onClose}
        meta={
          <>
            <RefChip text={base.ref ?? id.slice(0, 8)} />
            <StatusPill info={severityTone(base.severity)} />
            <StatusPill info={certaintyTone(base.certainty)} />
          </>
        }
        actions={
          <>
            <button type="button" className="btn primary" onClick={() => onShowInGraph(sel)}>
              <Icon name="workspace" size={14} /> Show in graph
            </button>
            {evidenceId && (
              <button type="button" className="btn" onClick={() => onSelect({ kind: "evidence", id: evidenceId })}>
                <Icon name="evidence" size={14} /> Show evidence
              </button>
            )}
          </>
        }
      />
      <div className="insp-body">
        <Section title="What matched">
          <p>
            <Safe text={isRule ? findingLead({ title: base.title, host: hostName, evidenceName, count }) : base.summary} max={2000} className="block" />
          </p>
          {isRule && detail && (
            <p className="muted small">
              <Safe text={ruleCredit(detail.rule_authors)} max={400} />
            </p>
          )}
          {isRule && !detail && !error && <Skeleton rows={1} />}
          {error && <ErrorLine message={error} onRetry={() => load(() => false)} />}
        </Section>

        {citing.length > 0 && (
          <Section title="Notes that cite this finding">
            <p className="reading-caption muted small">
              <strong>{READING_LABEL}.</strong> An AI model wrote these. They do not change what the rule matched.
            </p>
            <div className="notes">
              {citing.map((n) => (
                <NoteCard key={n.id} note={n} compact />
              ))}
            </div>
          </Section>
        )}

        {refs.length > 0 && (
          <Section title="References">
            <ul className="refs">
              {refs.map((u) => (
                <li key={u}>
                  <Safe text={u} max={120} />
                </li>
              ))}
            </ul>
          </Section>
        )}

        <Section title="Properties">
          <Props>
            {techniques.length > 0 && (
              <Prop name="Techniques">
                <Chips items={techniques} />
              </Prop>
            )}
            {tactics.length > 0 && (
              <Prop name="Tactics">
                <Chips items={tactics} />
              </Prop>
            )}
            {base.host_mismatch && (
              <Prop name="Host check">
                <span className="small">
                  <HostMismatchMark /> <Safe text={HOST_MISMATCH_WORDS} max={400} />
                </span>
              </Prop>
            )}
            {hosts.length > 0 ? (
              <Prop name="Hosts">
                <EntityRows items={hosts.map((h) => ({ kind: "host", id: h.id, display: h.display, role: "host" }))} isLink={(r) => canLink(r.kind, r.id)} onPick={(r) => pick(r.kind, r.id)} />
              </Prop>
            ) : (
              hostName && (
                <Prop name="Host">
                  <Safe text={hostName} max={80} />
                </Prop>
              )
            )}
            {entities.length > 0 && (
              <Prop name="Involves">
                <EntityRows items={entities} isLink={(r) => canLink(r.kind, r.id)} onPick={(r) => pick(r.kind, r.id)} />
              </Prop>
            )}
            <Prop name="Evidence">
              {evidenceId ? (
                <button type="button" className="linkish" onClick={() => onSelect({ kind: "evidence", id: evidenceId })}>
                  <Safe text={evidenceName ?? evidenceId.slice(0, 8)} max={80} />
                </button>
              ) : (
                <span className="muted">none listed</span>
              )}
            </Prop>
            <Prop name="First seen">
              <Time iso={base.first_seen ?? base.occurred_at} relative={false} />
            </Prop>
            <Prop name="Last seen">
              <Time iso={base.last_seen ?? base.occurred_at} relative={false} />
            </Prop>
            <Prop name="Events">
              <span className="mono">{count}</span>
            </Prop>
            {base.rule_id && (
              <Prop name="Rule">
                <span className="mono wrap">
                  <Safe text={base.rule_id} max={80} />
                </span>
              </Prop>
            )}
            {(base.engine_version || base.ruleset_version) && (
              <Prop name="Engine">
                <span className="mono">
                  <Safe text={[base.engine_version, base.ruleset_version].filter(Boolean).join(", ")} max={80} />
                </span>
              </Prop>
            )}
            {detail?.run_status && (
              <Prop name="Analysis">
                <Safe text={detail.run_status} max={30} />
              </Prop>
            )}
          </Props>
        </Section>

        {isRule && (
          <Section title="Events that matched">
            {detail && events.length === 0 && <p className="muted small">No event is stored for this finding.</p>}
            {events.length > 0 && <OccurrenceRows rows={events} />}
            {more.error && <ErrorLine message={more.error} onRetry={loadMore} />}
            {next && (
              <button type="button" className="btn small" disabled={more.busy} onClick={loadMore}>
                {more.busy ? "Loading..." : "Load more events"}
              </button>
            )}
            {!next && detail && events.length > 0 && count > events.length && (
              <p className="muted small">
                Showing {plural(events.length, "event")} of {count}. At most 200 events are kept for each finding.
              </p>
            )}
          </Section>
        )}

        {!isRule && (
          <Section title="Evidence">
            <Related>
              {(base.evidence ?? []).map((l) => {
                const ev = data.evidence?.find((e) => e.id === l.evidence_id);
                return ev ? (
                  <Link key={l.evidence_id} icon="evidence" text={ev.original_name} onClick={() => onSelect({ kind: "evidence", id: ev.id })} />
                ) : (
                  <li key={l.evidence_id} className="muted small">
                    Evidence <span className="mono"><Safe text={l.evidence_id.slice(0, 8)} /></span> has not loaded yet.
                  </li>
                );
              })}
            </Related>
            {(base.evidence ?? []).length === 0 && <p className="muted small">This finding lists no evidence. A claim needs its evidence: open the finding record before relying on it.</p>}
          </Section>
        )}
        <Raw value={detail ? { ...detail, occurrences: undefined } : base} />
      </div>
    </>
  );
}
