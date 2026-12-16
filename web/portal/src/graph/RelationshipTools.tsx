import { useState } from "react";
import { useCommand } from "../commands";
import { IconButton, Safe } from "../ui";
import { showText } from "../text";
import { hostLinkLabel, type HostLink } from "./hosts";
import { presentRelationship } from "./assertionPresentation";

const STORAGE_KEY = "fartex.graph.relationshipLabels";

export interface RelationshipDetail {
  id: string;
  source: string;
  target: string;
  label: string;
  undirected?: boolean;
  via?: string;
  presentation?: import("./assertionPresentation").RelationshipPresentation;
  members?: readonly Pick<import("./model").GEdge, "id" | "label" | "presentation">[];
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
  const [memberId, setMemberId] = useState<string>();
  const selected = detail.members?.find(m => m.id === memberId);
  const p = selected?.presentation ?? detail.presentation;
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
        {detail.presentation && <><dt>Certainty</dt><dd>{detail.presentation.certaintyText}</dd></>}
      </dl>
      {detail.members && <div className="relationship-members" role="group" aria-label="Individual assertions">
        {detail.members.map((member, i) => (
          <button type="button" key={member.id} className="btn small relationship-member"
            data-relationship-id={member.id} aria-pressed={selected === member}
            onClick={() => setMemberId(member.id)}>
            {i + 1}. {member.label} · {member.presentation?.certaintyText}
          </button>
        ))}
      </div>}
      {selected && <p><Safe text={selected.id} /> · {p?.certaintyText}</p>}
      {p?.reason && <p><Safe text={[p.reason.ruleId, p.reason.version, p.reason.explanation].filter(Boolean).join(" · ")} /></p>}
      {p?.evidence.map((link, i) => link.evidenceId && onEvidence
        ? <button key={i} className="linkish" onClick={() => onEvidence(link.evidenceId!)}>Open evidence · <Safe text={link.evidenceId} /></button>
        : <p key={i}><Safe text={link.kind} /> · <Safe text={link.objectId} /></p>)}
    </aside>
  );
}

// Hosts are sorted by severity. Reversing their row order does not create a new link.
export const hostRelationshipId = ({ a, b }: Pick<HostLink, "a" | "b">) => a < b ? `${a}|${b}` : `${b}|${a}`;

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
