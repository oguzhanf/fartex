import { useLayoutEffect, useRef, useState } from "react";
import { StatusPill } from "../StatusPill";
import { Safe } from "../ui";
import { severityTone } from "../tone";
import type { GEdge, GraphModel } from "./model";
import type { Bundle } from "./bundles";

const PAGE = 20;

export function BundleDrawer({ bundle, model, onClose, onExpand, onInspect }: {
  bundle: Bundle;
  model: GraphModel;
  onClose: () => void;
  onExpand: (member?: string) => void;
  onInspect: (edge: GEdge) => void;
}) {
  const [page, setPage] = useState(0);
  const panel = useRef<HTMLElement>(null);
  const rows = useRef<HTMLOListElement>(null);
  const total = bundle.members.length;
  const start = Math.min(page, Math.ceil(total / PAGE) - 1) * PAGE;
  const end = Math.min(start + PAGE, total);
  useLayoutEffect(() => panel.current?.focus({ preventScroll: true }), []);
  useLayoutEffect(() => { if (rows.current) rows.current.scrollTop = 0; }, [start]);
  return (
    <section className="bundle-drawer graph-ui" aria-label="Bundle members" ref={panel} tabIndex={-1}
      onKeyDown={e => {
        if (e.key === "Escape") {
          e.stopPropagation();
          onClose();
        }
      }}>
      <div className="row">
        <strong className="grow">{bundle.name}</strong>
        <button type="button" className="btn small" onClick={() => onExpand()}>Expand group</button>
        <button type="button" className="btn small" aria-label="Close members" onClick={onClose}>Close</button>
      </div>
      {bundle.edges.map(edge => (
        <div className="small" key={edge.id}>
          <Safe text={model.byId.get(edge.source)?.raw ?? ""} max={48} /> {edge.label} · {edge.presentation?.certaintyText}
        </div>
      ))}
      {bundle.severities.length > 0 && <div className="bundle-ratings">
        {bundle.severities.map(([key, count]) => {
          const info = severityTone(key === "none" ? null : key);
          return <StatusPill key={key} info={{ ...info, label: info.label + " " + count }} compact />;
        })}
      </div>}
      <ol ref={rows} start={start + 1}>
        {bundle.members.slice(start, end).map(({ node, edges }) => (
          <li key={node.id}>
            <button type="button" className="bundle-member" onClick={() => onExpand(node.id)}>
              {node.ref && <Safe className="mono" text={/^f-\d+$/.test(node.ref) ? node.ref.toUpperCase() : node.ref} max={40} />}
              <Safe className="grow" text={node.raw} max={512} />
              {node.card.pill && <StatusPill compact info={node.card.pill} />}
            </button>
            {edges.map(edge => (
              <button key={edge.id} type="button" className="bundle-relationship" onClick={() => onInspect(edge)}>
                <Safe text={model.byId.get(edge.source)?.raw ?? ""} max={36} /> {edge.label} · {edge.presentation?.certaintyText}
              </button>
            ))}
          </li>
        ))}
      </ol>
      <div className="row">
        <button type="button" className="btn small" disabled={!start} onClick={() => setPage(start / PAGE - 1)}>Previous page</button>
        <span className="grow mono" role="status">{start + 1}–{end} of {total}</span>
        <button type="button" className="btn small" disabled={end === total} onClick={() => setPage(start / PAGE + 1)}>Next page</button>
      </div>
    </section>
  );
}
