import { useMemo } from "react";
import type { Selection } from "../activity";
import type { EntityFindingRow, EntityNeighbour as ApiNeighbour } from "../api";
import { edgeWord } from "../detect";
import { Icon } from "../Icons";
import { isEntityKind, nodeId, type EntityKind } from "../graph/model";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { certaintyTone, severityTone } from "../tone";
import { ErrorLine, Safe, Skeleton, Time } from "../ui";
import { Section } from "../uiWork";
import { shownOfTotal } from "./entityPaging";
import { entityFacts } from "./entityFacts";
import { Head, Link, Prop, Props, Related } from "./inspectorParts";
import type { CaseData } from "./useCaseData";
import { useEntityDetail } from "./useEntityDetail";

const WORD: Record<EntityKind, string> = { host: "Host", account: "Account", process: "Process", file: "File", address: "Address" };

interface Props_ {
  selection: Selection & { kind: EntityKind };
  data: CaseData;
  onSelect: (s: Selection) => void;
  onClose: () => void;
  onShowInGraph: (s: Selection) => void;
}

/** The edge word as a verb phrase for a sentence: "connection from" is a noun phrase. */
const verb = (w: string): string => (w === "connection from" ? "had a connection from" : w);

/** One neighbour as the server lists it, in a sentence. */
function neighbourSentence(n: ApiNeighbour): string {
  const w = verb(edgeWord(n.edge_kind));
  const s = n.direction === "out" ? `This one ${w} it` : `It ${w} this one`;
  return n.count > 0 ? `${s}, ${n.count} ${n.count === 1 ? "time" : "times"}` : s;
}

/**
 * A host, account, process, file or address. The graph document gives the first answer at once (and the whole answer when the
 * server cannot be asked); `GET /entities/{id}` gives the findings and the neighbours, a page at a time, with the total of each.
 */
export function EntityInspector({ selection, data, onSelect, onClose, onShowInGraph }: Props_) {
  const facts = useMemo(() => entityFacts(data.graph, nodeId(selection.kind, selection.id)), [data.graph, selection.kind, selection.id]);
  const srv = useEntityDetail(selection.id, data.graph?.version ?? null);
  const d = srv.detail;
  if (!facts && !d) {
    return (
      <div className="insp-body">
        {srv.error ? <ErrorLine message={srv.error} onRetry={srv.retry} /> : data.graph === null || srv.detail === null ? <Skeleton rows={3} /> : <p className="muted">This item is not in the graph any more.</p>}
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      </div>
    );
  }
  const kind: EntityKind = facts?.kind ?? (d && isEntityKind(d.kind) ? d.kind : selection.kind);
  const display = d?.display ?? facts?.display ?? "";
  const notes = facts?.notes ?? [];
  const sel: Selection = { kind, id: selection.id };
  const pickEntity = (k: string, id: string) => {
    if (isEntityKind(k)) onSelect({ kind: k, id });
  };
  const findingRow = (f: EntityFindingRow) => (
    <Link
      key={f.id}
      icon="finding"
      text={f.ref ? `${f.ref}  ${f.title}` : f.title}
      hint={<StatusPill compact info={severityTone(f.severity)} />}
      onClick={() => onSelect({ kind: "finding", id: f.id })}
    />
  );
  return (
    <>
      <Head
        icon={kind}
        kind={WORD[kind]}
        name={display}
        onClose={onClose}
        meta={notes.map((n) => (
          <span key={n} className="chip">
            {n}
          </span>
        ))}
        actions={
          <button type="button" className="btn primary" onClick={() => onShowInGraph(sel)}>
            <Icon name="workspace" size={14} /> Show in graph
          </button>
        }
      />
      <div className="insp-body">
        <Section title="Properties">
          <Props>
            <Prop name="Kind">{WORD[kind]}</Prop>
            <Prop name="Name">
              <Safe text={display} className="wrap" />
            </Prop>
            <Prop name="First seen">
              <Time iso={d?.first_seen ?? facts?.firstSeen ?? null} relative={false} />
            </Prop>
            <Prop name="Last seen">
              <Time iso={d?.last_seen ?? facts?.lastSeen ?? null} relative={false} />
            </Prop>
            {d && (
              <>
                <Prop name="Findings">
                  <span className="mono">{d.findings.total}</span>
                </Prop>
                <Prop name="Connected to">
                  <span className="mono">{d.neighbours.total}</span>
                </Prop>
              </>
            )}
          </Props>
        </Section>
        {srv.error && (
          <div className="insp-note">
            <ErrorLine message={srv.error} onRetry={srv.retry} />
          </div>
        )}
        <Section title={showText(d ? `Findings that involve it (${d.findings.total})` : "Findings that involve it")}>
          {d ? (
            <>
              <Related>{srv.findings.map(findingRow)}</Related>
              {srv.findings.length === 0 && <p className="muted small">No finding names this item.</p>}
              {srv.moreFindings && (
                <button type="button" className="btn small" disabled={srv.busy.findings} onClick={srv.loadMoreFindings}>
                  {srv.busy.findings ? "Loading..." : "Show more findings"}
                </button>
              )}
              <p className="muted small">{shownOfTotal(srv.findings.length, d.findings.total, "findings")}</p>
            </>
          ) : facts ? (
            <>
              <Related>
                {facts.findings.map((f) => (
                  <Link key={f.selection.id} icon="finding" text={f.title} hint={<StatusPill compact info={severityTone(f.severity)} />} onClick={() => onSelect(f.selection)} />
                ))}
              </Related>
              {facts.findings.length === 0 && <p className="muted small">No finding names this item.</p>}
            </>
          ) : null}
        </Section>
        <Section title={showText(d ? `Connected to (${d.neighbours.total})` : "Connected to")}>
          {d ? (
            <>
              <ul className="related">
                {srv.neighbours.map((n) => (
                  <li key={n.edge_id} className="neighbour">
                    <button type="button" className="related-link" onClick={() => pickEntity(n.entity.kind, n.entity.id)}>
                      <Icon name={isEntityKind(n.entity.kind) ? n.entity.kind : "workspace"} size={14} />
                      <span className="related-text">
                        <Safe text={n.entity.display} max={80} />
                      </span>
                      {n.certainty === "inferred" && <StatusPill compact info={certaintyTone("inferred")} />}
                    </button>
                    <p className="muted small neighbour-detail">
                      {neighbourSentence(n)}
                      {n.first_seen && (
                        <>
                          , first seen <Time iso={n.first_seen} relative={false} />
                        </>
                      )}
                      {n.last_seen && n.last_seen !== n.first_seen && (
                        <>
                          , last seen <Time iso={n.last_seen} relative={false} />
                        </>
                      )}
                    </p>
                  </li>
                ))}
              </ul>
              {srv.neighbours.length === 0 && <p className="muted small">The evidence names no activity of this item with another.</p>}
              {srv.moreNeighbours && (
                <button type="button" className="btn small" disabled={srv.busy.neighbours} onClick={srv.loadMoreNeighbours}>
                  {srv.busy.neighbours ? "Loading..." : "Show more connected items"}
                </button>
              )}
              <p className="muted small">{shownOfTotal(srv.neighbours.length, d.neighbours.total, "connected items")}</p>
            </>
          ) : facts ? (
            <>
              <ul className="related">
                {facts.neighbours.map((n) => (
                  <li key={n.id} className="neighbour">
                    <button type="button" className="related-link" onClick={() => onSelect(n.selection)}>
                      <Icon name={n.kind} size={14} />
                      <span className="related-text">
                        <Safe text={n.display} max={80} />
                      </span>
                      {n.certainty === "inferred" && <StatusPill compact info={certaintyTone("inferred")} />}
                    </button>
                    <p className="muted small neighbour-detail">
                      {n.dir === "out" ? `This one ${verb(n.word)} it` : `It ${verb(n.word)} this one`}
                      {n.count !== null ? `, ${n.count} ${n.count === 1 ? "time" : "times"}` : ""}
                    </p>
                  </li>
                ))}
              </ul>
              {facts.neighbours.length === 0 && <p className="muted small">The evidence names no activity of this item with another.</p>}
            </>
          ) : null}
          {srv.moreError && <ErrorLine message={srv.moreError} />}
        </Section>
      </div>
    </>
  );
}
