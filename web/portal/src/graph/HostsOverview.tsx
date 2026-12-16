import { useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { useCommand } from "../commands";
import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { severityTone, type ToneInfo } from "../tone";
import { Safe } from "../ui";
import { formatSpan, hostLinkLabel, MAX_PAIR_HOSTS, SEV_ORDER, SEV_TONE, type HostLink, type HostOverview, type HostRow, type NoHostRow, type SevKey } from "./hosts";
import type { WorkView } from "./model";
import { HostsMap } from "./HostsMap";
import { hostDetail, hostRelationshipId, RelationshipToggle, type RelationshipControls } from "./RelationshipTools";
import { hostArc, HostRelationship, placeHostRelationships, useHostViewport } from "./HostRelationship";
import { lineStatus, RelationshipTip } from "./RelationshipFeedback";
import { ViewSwitch } from "./ViewSwitch";

/** The height of a row, in pixels. The arcs are placed by it, so a row never grows: a long title is cut at two lines (the full text is in its title). */
export const ROW_H = 68;
const SEV_WORD: Record<SevKey, string> = { critical: "Critical", high: "High", medium: "Medium", low: "Low", info: "Info", unrated: "Not rated" };

const countPill = (k: SevKey, n: number): ToneInfo => ({ ...severityTone(k === "unrated" ? null : k), label: `${n} ${SEV_WORD[k]}` });

interface Props extends RelationshipControls {
  turns?: ReadonlyMap<string, number>;
  overview: HostOverview;
  loading: boolean;
  /** The plain id of the host that is selected, when one is. */
  selectedHostId: string | null;
  onOpenHost: (entityId: string) => void;
  onOpenFinding: (entityId: string) => void;
  /** The findings that name no host: shown in the Activity view. */
  onOpenNoHost: () => void;
  /** How many notes of the AI model reach each host, by the plain id of the host. */
  notesByHost?: ReadonlyMap<string, number>;
  view: WorkView;
  onView: (v: WorkView) => void;
  /** "Showing the N most connected items of M" when the server cut the document. */
  notice: string | null;
}

function Counts({ counts }: { counts: Record<SevKey, number> }) {
  const shown = SEV_ORDER.filter((k) => counts[k] > 0);
  if (shown.length === 0) return <span className="muted small">No findings</span>;
  return (
    <span className="host-counts">
      {shown.map((k) => (
        <StatusPill key={k} compact info={countPill(k, counts[k])} />
      ))}
    </span>
  );
}

function Worst({ w }: { w: HostRow["worst"] }) {
  if (!w) return <span className="muted small">No finding names this host</span>;
  return (
    <span className="host-worst">
      <StatusPill compact info={severityTone(w.severity === "unrated" ? null : w.severity)} />
      <span className="host-worst-title" title={showText(`${w.ref ?? ""} ${w.title}`.trim())}>
        <Safe text={w.title} />
      </span>
    </span>
  );
}

/**
 * The Hosts overview: one row for each host, the worst finding first, and the links between hosts drawn in the gutter on the
 * right. A click opens the host in the Activity view. The links are derived (an account or address seen on two hosts) and say so.
 */
export function HostsOverviewView(p: Props) {
  const { overview: o } = p;
  const [hover, setHover] = useState<string | null>(null);
  const [allLinks, setAllLinks] = useState(false);
  const list = useRef<HTMLUListElement>(null);
  useCommand("viewTrail", () => p.onView("trail"));
  useCommand("viewActivity", () => p.onView("activity"));

  const index = useMemo(() => new Map(o.rows.map((r, i) => [r.id, i])), [o.rows]);
  const active = hover ?? (p.selectedHostId ? `entity:${p.selectedHostId}` : null);
  const arcs = useMemo(
    () =>
      o.links
        .map((l) => ({ l, i: index.get(l.a) ?? -1, j: index.get(l.b) ?? -1 }))
        .filter((x) => x.i >= 0 && x.j >= 0 && x.i !== x.j),
    [o.links, index],
  );
  const { ref, view } = useHostViewport(arcs);
  const drawnArcs = useMemo(() => arcs.map(({ l, i, j }) => {
    const y1 = i * ROW_H + ROW_H / 2;
    const y2 = j * ROW_H + ROW_H / 2;
    return { l, id: hostRelationshipId(l), ...hostArc(y1, y2, hostLinkLabel(l)) };
  }), [arcs]);
  const gutter = Math.max(0, ...drawnArcs.map(c => c.width));
  const shown = useMemo(() => placeHostRelationships(drawnArcs, view), [drawnArcs, view]);
  const markers = [...shown.values()].filter(p => p.marker).length;
  const [ring, setRing] = useState({ lines: 0, markers: 0 });
  const [listFocus, setListFocus] = useState<HostLink | null>(null);
  const focusedButton = useRef<HTMLButtonElement>(null);
  // The hosts that the hovered or selected host is linked to: their rows are marked, so a link can be followed with the eye.
  const partners = useMemo(() => {
    const s = new Set<string>();
    if (active === null) return s;
    for (const { l } of arcs) {
      if (l.a === active) s.add(l.b);
      else if (l.b === active) s.add(l.a);
    }
    return s;
  }, [arcs, active]);
  const hostLabel = (id: string) => o.rows[index.get(id) ?? 0]?.label ?? "";
  const viaWords = (l: HostLink) => l.via.map((v) => `${v.kind} ${v.label}${v.certainty === "observed" ? "" : ` (${v.certainty})`}`).join(", ");

  const onKey = (e: ReactKeyboardEvent) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const btns = Array.from(list.current?.querySelectorAll<HTMLButtonElement>("button.host-row") ?? []);
    const at = btns.indexOf(document.activeElement as HTMLButtonElement);
    if (at < 0) return;
    e.preventDefault();
    btns[Math.max(0, Math.min(btns.length - 1, at + (e.key === "ArrowDown" ? 1 : -1)))]?.focus();
  };

  const shownLinks = allLinks ? o.links : o.links.slice(0, 8);
  const withFindings = o.totals.hostsWithFindings;

  return (
    <div className="graph hosts" data-mode="hosts" onKeyDown={e => {
      if (e.key !== "[" && e.key !== "]") return;
      if (!o.links.length) return;
      e.preventDefault();
      const root = e.currentTarget;
      const step = e.key === "]" ? 1 : -1;
      const inspect = () => {
        const items = Array.from(root.querySelectorAll<HTMLButtonElement>(".inspect-link"));
        const at = items.indexOf(document.activeElement as HTMLButtonElement);
        items[((at < 0 && step < 0 ? 0 : at) + step + items.length) % items.length]?.focus();
      };
      if (shownLinks.length === o.links.length) inspect();
      else {
        setAllLinks(true);
        requestAnimationFrame(inspect);
      }
    }}>
      <div className="graph-tools" role="toolbar" aria-label="Hosts overview tools">
        <ViewSwitch view={p.view} onView={p.onView} />
        <RelationshipToggle labelsOn={p.labelsOn} toggleLabels={p.toggleLabels} />
        <p className="hosts-summary" role="status">
          {o.links.length > 0 && <span className="relationship-hint" data-labels-on={p.labelsOn}>
            {lineStatus(shown.size + ring.lines, p.labelsOn ? markers + ring.markers : 0)} · </span>}
          <span className="mono">{o.totals.hosts}</span> {o.totals.hosts === 1 ? "host" : "hosts"}
          {o.totals.hosts > 0 && (
            <>
              , <span className="mono">{withFindings}</span> with findings
            </>
          )}
          , <span className="mono">{o.totals.findings}</span> {o.totals.findings === 1 ? "finding" : "findings"}
          {o.linkTotal > 0 && (
            <>
              , <span className="mono">{o.linkTotal}</span> {o.linkTotal === 1 ? "link" : "links"} between hosts
            </>
          )}
          . Times are UTC.
        </p>
      </div>
      <div className="hosts-body">
        {p.notice && <p className="graph-notice-inline muted small">{p.notice}</p>}
        {p.loading && o.rows.length === 0 && <p className="muted hosts-empty">Loading the hosts...</p>}
        {!p.loading && o.rows.length === 0 && !o.noHost && (
          <p className="muted hosts-empty">No host is named in this case yet. Hosts appear when a rule matches events in an analysed log.</p>
        )}
        {(o.rows.length > 0 || o.noHost) && (
          <div className="hosts-head" aria-hidden="true" style={{ marginRight: gutter }}>
            <span>Host</span>
            <span>Worst finding</span>
            <span>Findings by severity</span>
            <span className="hosts-head-links">Links</span>
          </div>
        )}
        <div className="hosts-rows">
          <ul ref={list} className="hosts-list" aria-label="Hosts" onKeyDown={onKey} onMouseLeave={() => setHover(null)}>
            {o.rows.map((r) => (
              <li key={r.id} style={{ height: ROW_H }}>
                <button
                  type="button"
                  className={`host-row${p.selectedHostId === r.entityId ? " selected" : ""}${r.worst ? "" : " quiet"}${partners.has(r.id) ? " partner" : ""}`}
                  data-tone={SEV_TONE[r.worst?.severity ?? "unrated"]}
                  data-host-id={r.id}
                  style={{ height: ROW_H - 8 }}
                  onClick={() => p.onOpenHost(r.entityId)}
                  onMouseEnter={() => setHover(r.id)}
                  onFocus={() => setHover(r.id)}
                  onBlur={() => setHover(null)}
                  aria-label={showText(`Host ${r.label}: ${r.findings === 0 ? "no findings" : `${r.findings} findings`}${r.links ? `, linked to ${r.links} other hosts` : ""}${p.notesByHost?.get(r.entityId) ? `, ${p.notesByHost.get(r.entityId)} notes of the AI model` : ""}. Open its activity.`, 240)}
                >
                  <span className="host-name">
                    <Icon name="host" size={14} />
                    <span className="host-name-text" title={showText(r.label)}>
                      <Safe text={r.label} />
                    </span>
                    {r.mismatch > 0 && (
                      <span className="flag" title="At least one finding on this host has the host-differs flag: the computer name in the event is another host than the endpoint the log came from.">
                        host differs
                      </span>
                    )}
                    <span className="host-when muted small mono" title={showText(`${r.firstSeen ?? ""} to ${r.lastSeen ?? ""}`)}>
                      {formatSpan(r.firstSeen, r.lastSeen) || "no time recorded"}
                    </span>
                  </span>
                  <Worst w={r.worst} />
                  <span className="host-counts-cell">
                    <Counts counts={r.counts} />
                    {r.findings > 0 && (
                      <span className="muted small mono host-events">
                        {r.findings} {r.findings === 1 ? "finding" : "findings"}, {r.events} {r.events === 1 ? "event" : "events"}
                      </span>
                    )}
                    <NotesMark n={p.notesByHost?.get(r.entityId) ?? 0} />
                  </span>
                  <span className="host-links muted small mono">{r.links > 0 ? `${r.links} ${r.links === 1 ? "link" : "links"}` : ""}</span>
                </button>
              </li>
            ))}
          </ul>
          {arcs.length > 0 && (
            <svg ref={ref} className="host-arcs" width={gutter} height={o.rows.length * ROW_H} role="group" aria-label="Links between hosts">
              {drawnArcs.map(arc => {
                const { l, id, d } = arc;
                const placement = shown.get(id);
                if (!placement) return null;
                const on = active !== null && (l.a === active || l.b === active);
                const cls = `host-arc${on ? " on" : active !== null ? " off" : ""}`;
                return (
                  <HostRelationship key={id} link={l} source={hostLabel(l.a)} target={hostLabel(l.b)}
                    d={d} svg={ref} placement={placement} left={arc.left} className={cls} controls={p} />
                );
              })}
              {o.rows.map((r, i) => (r.links > 0 ? <circle key={r.id} className={`host-dot${active === r.id ? " on" : ""}`} cx={0} cy={i * ROW_H + ROW_H / 2} r={3} /> : null))}
            </svg>
          )}
        </div>
        {o.noHost && <NoHost row={o.noHost} onOpen={p.onOpenNoHost} />}

        {o.rows.length > 0 && <HostsMap turns={p.turns} rows={o.rows} links={o.links} selectedHostId={p.selectedHostId} onOpenHost={p.onOpenHost}
          markerOffset={markers} onCounts={setRing}
          labelsOn={p.labelsOn} toggleLabels={p.toggleLabels} onInspectRelationship={p.onInspectRelationship} selectedRelationshipId={p.selectedRelationshipId} />}

        <section className="hosts-links" aria-label="Links between hosts">
          <h3>Links between hosts{o.linkTotal > 0 ? ` (${o.linkTotal})` : ""}</h3>
          <p className="muted small">
            A link is drawn when one account or one address is seen on two hosts. It shows that a link exists in the evidence, not which way anything moved or why. A line of dashes is inferred: a path in the evidence says it, but the evidence does not prove it.
          </p>
          {o.links.length === 0 && <p className="muted small">No account or address is seen on two hosts in this case.</p>}
          <ul className="hosts-link-list">
            {shownLinks.map((l) => (
              <li key={hostRelationshipId(l)}>
                <button type="button" className="linkish" onClick={() => p.onOpenHost(l.a.slice(l.a.indexOf(":") + 1))}>
                  <Safe text={hostLabel(l.a)} />
                </button>
                <span className="muted"> and </span>
                <button type="button" className="linkish" onClick={() => p.onOpenHost(l.b.slice(l.b.indexOf(":") + 1))}>
                  <Safe text={hostLabel(l.b)} />
                </button>
                <span className="muted small">
                  {" "}
                  <button type="button" className="linkish inspect-link"
                    ref={listFocus === l ? focusedButton : undefined} onFocus={() => setListFocus(l)} onBlur={() => setListFocus(null)}
                    aria-label={showText(`${showText(hostLabel(l.a), 120)} and ${showText(hostLabel(l.b), 120)}, ${hostLinkLabel(l)}. Inspect relationship.`, 4096)}
                    onClick={() => p.onInspectRelationship(hostDetail(l, hostLabel(l.a), hostLabel(l.b)))}>
                    {hostLinkLabel(l)}
                  </button> · <Safe text={viaWords(l)} max={200} />
                </span>
              </li>
            ))}
          </ul>
          {listFocus && shownLinks.includes(listFocus) && <RelationshipTip anchor={focusedButton} text={hostLinkLabel(listFocus)} />}
          {o.links.length > 8 && (
            <button type="button" className="btn small" onClick={() => setAllLinks((v) => !v)}>
              {allLinks ? "Show fewer links" : `Show all ${o.links.length} links`}
            </button>
          )}
          {o.linkTotal > o.links.length && <p className="muted small">Showing the {o.links.length} strongest of {o.linkTotal} links.</p>}
          {o.wide.length > 0 && (
            <p className="muted small">
              {o.wide.slice(0, 5).map((w, i) => (
                <span key={w.id}>
                  {i > 0 && "; "}
                  <Safe text={w.label} max={60} /> ({w.kind}) is on {w.hosts} hosts
                </span>
              ))}
              {o.wide.length > 5 ? `; and ${o.wide.length - 5} more` : ""}. No link is drawn for something on more than {MAX_PAIR_HOSTS} hosts.
            </p>
          )}
        </section>
      </div>
    </div>
  );
}

/** "2 AI notes" on a host row: notes of the AI model that cite a finding on the host, or the host. A count only: the notes are in the Investigator tab. */
function NotesMark({ n }: { n: number }) {
  if (n <= 0) return null;
  return (
    <span className="host-notes small" title="Notes of the AI model that cite a finding on this host, or the host itself. They are the model's reading, not a verdict.">
      <Icon name="spark" size={12} /> {n} AI {n === 1 ? "note" : "notes"}
    </span>
  );
}

function NoHost({ row, onOpen }: { row: NoHostRow; onOpen: () => void }) {
  return (
    <button type="button" className="host-row nohost" style={{ height: ROW_H - 8 }} onClick={onOpen} aria-label={showText(`${row.findings} findings that name no host. Open the findings.`)}>
      <span className="host-name">
        <Icon name="finding" size={14} />
        <span className="host-name-text">No host named</span>
        <span className="host-when muted small">Findings whose event names no computer</span>
      </span>
      <Worst w={row.worst} />
      <span className="host-counts-cell">
        <Counts counts={row.counts} />
        <span className="muted small mono host-events">
          {row.findings} {row.findings === 1 ? "finding" : "findings"}, {row.events} {row.events === 1 ? "event" : "events"}
        </span>
      </span>
      <span className="host-links" />
    </button>
  );
}
