import { useState } from "react";
import { useCommand } from "../commands";
import { IconButton, Safe } from "../ui";
import { showText } from "../text";
import { UNKNOWN_RELATION } from "../detect";
import { hostLinkLabel, type HostLink } from "./hosts";
import { presentRelationship } from "./assertionPresentation";
import { placeLabelsAt, type LabelBox } from "./labels";

const STORAGE_KEY = "fartex.graph.relationshipLabels";

export interface RelationshipDetail {
  id: string;
  source: string;
  target: string;
  label: string;
  undirected?: boolean;
  via?: string;
  presentation?: import("./assertionPresentation").RelationshipPresentation;
}

export interface RelationshipControls {
  labelsOn: boolean;
  toggleLabels: () => void;
  onInspectRelationship: (detail: RelationshipDetail) => void;
  selectedRelationshipId?: string;
}

export function useRelationshipLabels(): Pick<RelationshipControls, "labelsOn" | "toggleLabels"> {
  const [labelsOn, setLabelsOn] = useState(() => {
    try {
      return localStorage.getItem(STORAGE_KEY) !== "off";
    } catch {
      return true;
    }
  });
  return {
    labelsOn,
    toggleLabels: () => {
      const on = !labelsOn;
      setLabelsOn(on);
      try {
        localStorage.setItem(STORAGE_KEY, on ? "on" : "off");
      } catch {
        // The in-memory choice still applies throughout this workspace.
      }
    },
  };
}

export function RelationshipToggle({ labelsOn, toggleLabels }: Pick<RelationshipControls, "labelsOn" | "toggleLabels">) {
  useCommand("toggleRelationshipLabels", toggleLabels);
  return (
    <button type="button" className="btn small relationship-toggle" aria-pressed={labelsOn} aria-keyshortcuts="L"
      title="Show or hide relationship labels (l)" onClick={toggleLabels}>
      Relationship labels
    </button>
  );
}

export function RelationshipInspector({ detail, onClose, onEvidence }: { detail: RelationshipDetail; onClose: () => void; onEvidence?: (id: string) => void }) {
  const p = detail.presentation;
  return (
    <aside className="insp-body" aria-label="Relationship inspector">
      <div className="relationship-inspector-head">
        <h2>Relationship</h2>
        <IconButton icon="close" label="Close relationship inspector" onClick={onClose} />
      </div>
      <p className="relationship-inspector-label">{detail.label}</p>
      <dl className="props">
        <dt>{detail.undirected ? "Host" : "From"}</dt><dd>{detail.source}</dd>
        <dt>{detail.undirected ? "Host" : "To"}</dt><dd>{detail.target}</dd>
        {detail.via && <><dt>Shared in the logs</dt><dd>{detail.via}</dd></>}
        {p && <><dt>Certainty</dt><dd>{p.certaintyText}</dd></>}
      </dl>
      {p?.reason && <p><Safe text={[p.reason.ruleId, p.reason.version, p.reason.explanation].filter(Boolean).join(" · ")} /></p>}
      {p?.evidence.map((link, i) => link.evidenceId && onEvidence
        ? <button key={i} className="linkish" onClick={() => onEvidence(link.evidenceId!)}>Open evidence · <Safe text={link.evidenceId} /></button>
        : <p key={i}><Safe text={link.kind} /> · <Safe text={link.objectId} /></p>)}
    </aside>
  );
}

// Hosts are sorted by severity. Reversing their row order does not create a new link.
export const hostRelationshipId = ({ a, b }: Pick<HostLink, "a" | "b">) => a < b ? `${a}|${b}` : `${b}|${a}`;
export const hostLabelWidth = (label: string) => label.length * 7;
const LINE_HEIGHT = 14;

export function wrapHostLabel(label: string, width: number) {
  const lines: string[] = [];
  for (const word of label.split(" ")) {
    const last = lines.length - 1;
    if (last < 0 || hostLabelWidth(lines[last] + " " + word) > width) lines.push(word);
    else lines[last] += " " + word;
  }
  return lines;
}

export function placeHostLabels(points: readonly { id: string; x: number; y: number; label: string; lines?: string[] }[], view: { w: number; h: number }, occupied: readonly LabelBox[] = []) {
  return new Set(placeLabelsAt(points.map(({ id, x, y, label, lines = [label] }) => ({
    id, x, y, w: Math.max(...lines.map(hostLabelWidth)), height: LINE_HEIGHT * lines.length + 2, r: 0, centred: true, priority: 0,
  })), view, { max: 30, occupied }).map(({ id }) => id));
}

export function hostDetail(link: HostLink, source: string, target: string): RelationshipDetail {
  const id = hostRelationshipId(link);
  const label = hostLinkLabel(link);
  const presentation = presentRelationship({ label, certainty: link.certainty,
    evidence: link.evidence ?? [], reason: null });
  return {
    id, label, presentation, source: showText(source), target: showText(target), undirected: true,
    via: link.via.map(v => showText(`${v.kind} ${v.label} (${v.certainty})`)).join(", "),
  };
}

export function HostRelationship({ link, source, target, d, x, y, lines, className, show, controls }: {
  link: HostLink;
  source: string;
  target: string;
  d: string;
  x: number;
  y: number;
  lines?: string[];
  className: string;
  show: boolean;
  controls: RelationshipControls;
}) {
  const id = hostRelationshipId(link);
  const label = hostLinkLabel(link);
  const detail = hostDetail(link, source, target);
  const pattern = detail.presentation?.style;
  const selected = controls.selectedRelationshipId === id;
  const activate = () => controls.onInspectRelationship(detail);
  return (
    <g className="host-relationship" tabIndex={0} role="button" aria-label={showText(`${source} and ${target}, ${label}. Inspect relationship.`)}
      data-label-shown={show && controls.labelsOn} data-selected={selected} data-unknown={label === UNKNOWN_RELATION}
      onClick={activate} onKeyDown={(e) => {
        if (e.key !== "Enter" && e.key !== " ") return;
        e.preventDefault();
        activate();
      }}>
      <title>{`${detail.source} and ${detail.target}, ${label}`}</title>
      {(!controls.labelsOn || show) && <path className={pattern === "dashed" ? className + " inferred" : className}
        strokeDasharray={pattern === "dotted" ? "1 4" : undefined} d={d} />}
      {(!controls.labelsOn || show) && <path className="relationship-hit" d={d} />}
      <text className="host-relationship-label" x={x} y={y} dominantBaseline="central" textAnchor="middle" aria-hidden="true">
        {lines ? lines.map((line, i) =>
          <tspan key={i} x={x} y={y + (i - (lines.length - 1) / 2) * LINE_HEIGHT}>{i ? " " + line : line}</tspan>) : label}
      </text>
    </g>
  );
}
