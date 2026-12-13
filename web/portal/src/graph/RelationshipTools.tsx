import { useState } from "react";
import { useCommand } from "../commands";
import { IconButton } from "../ui";
import { showText } from "../text";
import { UNKNOWN_RELATION } from "../detect";
import { hostLinkLabel, type HostLink } from "./hosts";
import { placeLabelsAt } from "./labels";

const STORAGE_KEY = "fartex.graph.relationshipLabels";

export interface RelationshipDetail {
  id: string;
  source: string;
  target: string;
  label: string;
  undirected?: boolean;
  via?: string;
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

export function RelationshipInspector({ detail, onClose }: { detail: RelationshipDetail; onClose: () => void }) {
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
      </dl>
    </aside>
  );
}

export const hostRelationshipId = ({ a, b }: Pick<HostLink, "a" | "b">) => `${a}|${b}`;
export const hostLabelWidth = (label: string) => label.length * 7;

export function placeHostLabels(points: readonly { id: string; x: number; y: number; label: string }[], view: { w: number; h: number }) {
  return new Set(placeLabelsAt(points.map(({ id, x, y, label }) => ({
    id, x, y, w: hostLabelWidth(label), r: 0, centred: true, priority: 0,
  })), view, { max: 30 }).map(({ id }) => id));
}

export function HostRelationship({ link, source, target, d, x, y, className, show, controls }: {
  link: HostLink;
  source: string;
  target: string;
  d: string;
  x: number;
  y: number;
  className: string;
  show: boolean;
  controls: RelationshipControls;
}) {
  const id = hostRelationshipId(link);
  const label = hostLinkLabel(link);
  const detail: RelationshipDetail = {
    id, label, source: showText(source), target: showText(target), undirected: true,
    via: link.via.map((v) => `${v.kind} ${showText(v.label)}${v.certainty === "inferred" ? " (inferred)" : ""}`).join(", "),
  };
  const selected = controls.selectedRelationshipId === id;
  const activate = () => controls.onInspectRelationship(detail);
  return (
    <g className="host-relationship" tabIndex={0} role="button" aria-label={showText(`${source} and ${target}, ${label}. Inspect relationship.`)}
      data-label-shown={show || (controls.labelsOn && selected)} data-selected={selected} data-unknown={label === UNKNOWN_RELATION}
      onClick={activate} onKeyDown={(e) => {
        if (e.key !== "Enter" && e.key !== " ") return;
        e.preventDefault();
        activate();
      }}>
      <title>{`${detail.source} and ${detail.target}, ${label}`}</title>
      <path className={className} d={d} />
      <path className="relationship-hit" d={d} />
      <text className="host-relationship-label" x={x} y={y} dominantBaseline="central" textAnchor="middle" aria-hidden="true">{label}</text>
    </g>
  );
}
