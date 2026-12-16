import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { showText } from "../text";
import { SEV_TONE, type HostLink, type HostRow, type SevKey } from "./hosts";
import { linkMap, miniTimelines } from "./hostsMapLayout";
import { hostRelationshipId, type RelationshipControls } from "./RelationshipTools";
import { HostRelationship, placeHostRelationships, useHostViewport } from "./HostRelationship";

const SEV_WORD: Record<SevKey, string> = { critical: "Critical", high: "High", medium: "Medium", low: "Low", info: "Info", unrated: "Not rated" };
const TONE_VAR: Record<string, string> = { critical: "var(--tone-critical)", bad: "var(--tone-bad)", wait: "var(--tone-wait)", neutral: "var(--text-2)" };
const fill = (s: SevKey) => TONE_VAR[SEV_TONE[s]];

/** The width of an element, followed. The drawing is made for pixels, so that its text is 12 px at any width. */
function useWidth(): [React.RefObject<HTMLDivElement>, number] {
  const ref = useRef<HTMLDivElement>(null);
  const [w, setW] = useState(900);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const read = () => setW(Math.max(320, Math.floor(el.clientWidth)));
    read();
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(read) : null;
    ro?.observe(el);
    return () => ro?.disconnect();
  }, []);
  return [ref, w];
}

const dayMs = 24 * 3600_000;
const pad = (n: number) => String(n).padStart(2, "0");
const utc = (t: number) => {
  const d = new Date(t);
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())} ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;
};

interface Props extends RelationshipControls {
  markerOffset: number;
  onCounts: (counts: { lines: number; markers: number }) => void;
  turns?: ReadonlyMap<string, number>;
  rows: readonly HostRow[];
  links: readonly HostLink[];
  selectedHostId: string | null;
  onOpenHost: (entityId: string) => void;
}

/**
 * Under the rows: the link map when hosts are linked, else one small timeline for each host. It adds no fact of its own: it draws
 * what the rows and the links above already say, where a small case would leave the page empty.
 */
export function HostsMap(p: Props) {
  const { rows, links, onOpenHost } = p;
  const [ref, w] = useWidth();
  const hasLinks = links.length > 0 && rows.some((r) => r.links > 0);
  return (
    <section className="hosts-map" aria-label={showText(hasLinks ? "Map of the links between hosts" : "Findings of each host over time")}>
      <h3>{hasLinks ? "How the hosts are linked" : "When each host's findings were first seen"}</h3>
      <div ref={ref} className="hosts-map-canvas">
        {hasLinks ? <LinkMap {...p} w={w} /> : <Mini rows={rows} w={w} onOpenHost={onOpenHost} />}
      </div>
    </section>
  );
}

function LinkMap(p: Props & { w: number }) {
  const { rows, links, w, selectedHostId, onOpenHost } = p;
  const h = Math.max(300, Math.min(440, Math.round(w * 0.28)));
  const m = useMemo(() => linkMap(rows, links, { w, h }, p.turns), [rows, links, w, h, p.turns]);
  const linkById = useMemo(() => new Map(links.map((l) => [hostRelationshipId(l), l])), [links]);
  const nameById = useMemo(() => new Map(rows.map((r) => [r.id, r.label])), [rows]);
  // Reserve the larger hover/focus radius even at rest so no gesture covers a caption.
  const { ref, view } = useHostViewport(m);
  const shown = useMemo(() => {
    const at = new Map(m.nodes.map(n => [n.id, n]));
    return placeHostRelationships(
      m.chords.map(c => ({ ...c, id: hostRelationshipId(c), a: at.get(c.a)!, b: at.get(c.b)! })),
      { x0: Math.max(0, view.x0), x1: Math.min(w, view.x1), y0: Math.max(0, view.y0), y1: Math.min(h, view.y1) },
      m.nodes.map(({ x, y }) => ({ x0: x - 8, y0: y - 8, x1: x + 8, y1: y + 8 })),
      p.markerOffset,
    );
  }, [p.markerOffset, m, w, h, view]);
  const { onCounts } = p;
  const markers = [...shown.values()].filter(placement => placement.marker).length;
  useLayoutEffect(() => {
    onCounts({ lines: shown.size, markers });
  }, [onCounts, shown.size, markers]);
  const [hover, setHover] = useState<string | null>(null);
  const active = hover ?? (selectedHostId ? `entity:${selectedHostId}` : null);
  return (
    <>
      <svg ref={ref} className="hosts-linkmap" width={w} height={h} role="group" aria-label="The hosts on a circle, a line between two linked hosts">
        {m.chords.map((c) => {
          const on = active !== null && (c.a === active || c.b === active);
          const id = hostRelationshipId(c);
          const placement = shown.get(id);
          if (!placement) return null;
          return <HostRelationship key={id} link={linkById.get(id)!} source={nameById.get(c.a) ?? ""} target={nameById.get(c.b) ?? ""}
            svg={ref} placement={placement} controls={p}
            className={`hm-chord${on ? " on" : active !== null ? " off" : ""}`} d={c.d} />;
        })}
        {m.nodes.map((n) => {
          const on = n.id === active;
          const dx = n.side === "right" ? 12 : n.side === "left" ? -12 : 0;
          const dy = n.side === "top" ? -14 : n.side === "bottom" ? 20 : 4;
          const anchor = n.side === "right" ? "start" : n.side === "left" ? "end" : "middle";
          return (
            <g
              key={n.id}
              data-host-id={n.id}
              className={`hm-node${on ? " on" : ""}`}
              tabIndex={0}
              role="button"
              aria-label={showText(`Host ${n.label}, ${n.findings} findings, worst ${SEV_WORD[n.worst]}. Open its activity.`)}
              onClick={() => onOpenHost(n.entityId)}
              onKeyDown={(e) => {
                if (e.key === "Enter" || e.key === " ") {
                  e.preventDefault();
                  onOpenHost(n.entityId);
                }
              }}
              onMouseEnter={() => setHover(n.id)}
              onMouseLeave={() => setHover(null)}
              onFocus={() => setHover(n.id)}
              onBlur={() => setHover(null)}
            >
              <title>{showText(`${n.label}: ${n.findings} findings, worst ${SEV_WORD[n.worst]}`)}</title>
              <circle cx={n.x} cy={n.y} r={on ? 8 : 6} fill={fill(n.worst)} />
              <text x={n.x + dx} y={n.y + dy} textAnchor={anchor} unicodeBidi="isolate">
                {showText(n.label, 28)}
              </text>
            </g>
          );
        })}
      </svg>
      <p className="muted small">
        A line joins two hosts that share an account or an address, as in the list above; dashes mean inferred and dots mean possible. A dot has the colour of the worst finding on the host.
        {m.hidden > 0 ? ` The ${m.nodes.length} most linked hosts are drawn; ${m.hidden} more are in the rows.` : ""}
      </p>
    </>
  );
}

function Mini({ rows, w, onOpenHost }: { rows: readonly HostRow[]; w: number; onOpenHost: (id: string) => void }) {
  const left = Math.min(220, Math.round(w * 0.28));
  const track = Math.max(120, w - left - 16);
  const m = useMemo(() => miniTimelines(rows, track), [rows, track]);
  if (m.rows.length === 0) return <p className="muted small">No finding has a time yet, so there is nothing to draw.</p>;
  const ROW = 30;
  const h = m.rows.length * ROW + 26;
  const spanDays = (m.to - m.from) / dayMs;
  return (
    <>
      <svg className="hosts-mini" width={w} height={h} role="group" aria-label="One line for each host, one dot for each finding">
        {m.rows.map((r, i) => {
          const y = i * ROW + ROW / 2;
          return (
            <g key={r.id} className="hm-mini-row">
              <text className="hm-label" x={left - 10} y={y + 4} textAnchor="end" unicodeBidi="isolate" onClick={() => onOpenHost(r.entityId)}>
                {showText(r.label, 26)}
              </text>
              <line x1={left} x2={left + track} y1={y} y2={y} className="hm-axis" />
              {r.dots.map((d, k) => (
                <g key={k} onClick={() => onOpenHost(r.entityId)} className="hm-dot-g">
                  <title>{showText(`${d.n} ${d.n === 1 ? "finding" : "findings"}, worst ${SEV_WORD[d.sev]}`)}</title>
                  <circle cx={left + d.x} cy={y} r={d.n > 1 ? 7 : 5} fill={fill(d.sev)} />
                  {d.n > 1 && (
                    <text x={left + d.x} y={y + 4} textAnchor="middle" className="hm-n">
                      {d.n}
                    </text>
                  )}
                </g>
              ))}
            </g>
          );
        })}
        <text className="hm-tick" x={left} y={h - 6} textAnchor="start">
          {utc(m.from)}
        </text>
        <text className="hm-tick" x={left + track} y={h - 6} textAnchor="end">
          {utc(m.to)} UTC{spanDays >= 1 ? "" : ""}
        </text>
      </svg>
      <p className="muted small">
        One line for each host, one dot for each finding at the time it was first seen; a number is how many fall on one spot. All the lines share one time scale (UTC).
        {m.hidden > 0 ? ` The ${m.rows.length} hosts with the worst findings are drawn; ${m.hidden} more are in the rows.` : ""}
      </p>
    </>
  );
}
