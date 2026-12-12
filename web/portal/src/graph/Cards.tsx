/**
 * The cards: one HTML element for each node in view, drawn over the renderer
 * and moved with its camera as one layer. Only the nodes in view are here.
 * A card is a real button, so a keyboard and a screen reader reach it.
 *
 * There are two kinds of card. A full card is 190 x 52 world units and scales with the view.
 * A compact card is 132 x 26 pixels at every scale: the layer has the scale in a custom property
 * (`--s`), and the card divides by it, so a move of the camera is one write to the layer and no
 * write to any card. A card is drawn again only when what it shows changes.
 */
import { forwardRef, memo, useLayoutEffect, useRef, type CSSProperties, type MutableRefObject } from "react";
import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { Parts } from "../Shown";
import { showText } from "../text";
import { cardName, compactGlyph, compactParts, KIND_ICON, labelParts } from "./card";
import type { GraphGeometry } from "./geometry";
import { inRange } from "./lod";
import { CARD_H, CARD_W } from "./layout";
import type { GNode } from "./model";
import { placeLabels, type Attach } from "./route";

export type CardMode = "cards" | "compact";

export interface CardProps {
  n: GNode;
  /** The left edge and the middle of the card, in world units. */
  x: number;
  y: number;
  mode: CardMode;
  selected: boolean;
  dim: boolean;
  fresh: boolean;
  /** The width level of a compact card (see `compactLevel`): the name is cut to what fits. */
  level: number;
  tabbable: boolean;
  /** An id whose card should take the focus when it is drawn. */
  focusReq: MutableRefObject<string | null>;
  onPick: (id: string) => void;
  /** A group card that has been opened closes with this. */
  onCollapse?: (id: string) => void;
}

const Card = memo(function Card({ n, x, y, mode, selected, dim, fresh, level, tabbable, focusReq, onPick, onCollapse }: CardProps) {
  const ref = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (focusReq.current === n.id) {
      focusReq.current = null;
      ref.current?.focus({ preventScroll: true });
    }
  });
  const c = n.card;
  const compact = mode === "compact";
  const cls = ["gcard", compact ? "compact" : "", selected ? "selected" : "", dim ? "dim" : "", n.pulse ? "pulse" : "", n.kind === "group" ? "group" : ""].filter(Boolean).join(" ");
  const style = compact
    ? ({ "--x": `${x + CARD_W / 2}px`, "--y": `${y}px` } as CSSProperties)
    : { transform: `translate(${x}px, ${y - CARD_H / 2}px)` };
  const glyph = compact ? compactGlyph(n) : null;
  if (n.kind === "group" && n.groupKind) {
    // A group card of the Activity view holds two buttons: the card itself shows the next page of what is folded, and the small one closes what was opened.
    const open = (n.revealed ?? 0) > 0;
    const left = n.members?.length ?? 0;
    // The name already ends with what a click does: "Show 25 more", or "Collapse" when all of it is shown.
    const label = cardName(n);
    return (
      <div className={cls} data-id={n.id} data-kind="group" data-tone={c.tone} style={style} role="group" aria-label={showText(`Group: ${n.raw}`)} title={showText(n.raw)}>
        <button
          ref={ref}
          type="button"
          className="gcard-main"
          tabIndex={tabbable ? 0 : -1}
          aria-label={showText(label)}
          onClick={() => (left === 0 ? onCollapse?.(n.id) : onPick(n.id))}
        >
          <span className="gcard-tile" aria-hidden="true">
            <Icon name={KIND_ICON[n.kind]} size={compact ? 12 : 16} />
          </span>
          {compact ? (
            <span className="gcard-name">
              <Parts parts={compactParts(n, level)} />
            </span>
          ) : (
            <span className="gcard-body">
              <span className="gcard-name">
                <Parts parts={labelParts(n)} />
              </span>
              <span className="gcard-sub">
                {c.pill && <StatusPill compact info={c.pill} />}
                {c.fact && <span className="gcard-fact">{c.fact}</span>}
              </span>
            </span>
          )}
        </button>
        {open && left > 0 && (
          <button type="button" className="gcard-collapse" tabIndex={tabbable ? 0 : -1} aria-label="Collapse what was opened" title="Collapse what was opened" onClick={() => onCollapse?.(n.id)}>
            <Icon name="close" size={12} />
          </button>
        )}
      </div>
    );
  }
  return (
    <button
      ref={ref}
      type="button"
      className={cls}
      data-id={n.id}
      data-kind={n.kind}
      data-tone={c.tone}
      style={style}
      tabIndex={tabbable ? 0 : -1}
      aria-label={showText(cardName(n))}
      title={showText(n.raw)}
      aria-current={selected ? "true" : undefined}
      onClick={() => onPick(n.id)}
    >
      <span className="gcard-tile" aria-hidden="true">
        <Icon name={KIND_ICON[n.kind]} size={compact ? 12 : 16} />
      </span>
      {compact ? (
        <>
          <span className="gcard-name">
            <Parts parts={compactParts(n, level)} />
          </span>
          {glyph && (
            <span className="gcard-glyph" aria-hidden="true">
              {glyph}
            </span>
          )}
        </>
      ) : (
        <span className="gcard-body">
          <span className="gcard-name">
            <Parts parts={labelParts(n)} />
          </span>
          <span className="gcard-sub">
            {c.pill && <StatusPill compact info={c.pill} />}
            {c.fact && <span className={c.mono ? "gcard-fact mono" : "gcard-fact"}>{c.fact}</span>}
          </span>
        </span>
      )}
      {fresh && <span className="gcard-new" role="img" aria-label="New" title="New: not looked at yet" />}
    </button>
  );
});

export interface LayerProps {
  model: { byId: Map<string, GNode> };
  geo: GraphGeometry;
  mode: CardMode;
  /** Compact cards only: how far from the middle of a gutter an edge may bend, in world units (`compactLevel(scale).bend`). */
  bend?: number;
  /** The width level of the compact cards: 0 to 3. */
  level?: number;
  /** Node indexes to draw as cards. */
  nodes: readonly number[];
  /** Edge indexes to draw. */
  edges: readonly number[];
  selectedId: string | null;
  related: ReadonlySet<string> | null;
  matches: ReadonlySet<string> | null;
  fresh: ReadonlySet<string>;
  focusReq: MutableRefObject<string | null>;
  onPick: (id: string) => void;
  onCollapse?: (id: string) => void;
  /** The Activity view: the lines on the path of the selection. When given, a line is on the path only if it is in this set. */
  relatedEdges?: ReadonlySet<string> | null;
  /** The Activity view: what the time range does not meet. Dimmed, not removed. */
  dimNodes?: ReadonlySet<string> | null;
  dimEdges?: ReadonlySet<string> | null;
  view?: "trail" | "activity";
}

const ARROWS = (
  <defs>
    {/* auto-start-reverse: at the start of a path the same arrow points backwards, along the edge that was drawn from its target. */}
    <marker id="garrow" className="garrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" markerUnits="userSpaceOnUse" orient="auto-start-reverse">
      <path d="M1 1 7 4 1 7" />
    </marker>
    <marker id="garrow-hi" className="garrow hi" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" markerUnits="userSpaceOnUse" orient="auto-start-reverse">
      <path d="M1 1 7 4 1 7" />
    </marker>
  </defs>
);

/** The layer that holds the routes, their labels and the cards. The caller moves it with the camera. */
export const CardLayer = forwardRef<HTMLDivElement, LayerProps>(function CardLayer(p, ref) {
  const { geo, model, selectedId, related, matches, fresh, mode } = p;
  const attach: Attach = mode === "compact" ? "centre" : "edge";
  // The lists of cards and edges in view come from the layout of the moment before: drop what the new layout does not have.
  const nodeList = inRange(p.nodes, geo.ids.length);
  const edgeList = inRange(p.edges, geo.edges.length);
  const first = nodeList.length > 0 ? nodeList[0] : -1;
  // One card is a tab stop: the selected one, or else the first. Arrow keys move along the graph.
  const selectedShown = selectedId !== null && nodeList.some((i) => geo.ids[i] === selectedId);
  const onPath = (i: number) =>
    related !== null && (p.relatedEdges ? p.relatedEdges.has(geo.edges[i].id) : related.has(geo.ids[geo.edges[i].src]) && related.has(geo.ids[geo.edges[i].dst]));
  const base: number[] = [];
  const hi: number[] = [];
  for (const i of edgeList) (onPath(i) ? hi : base).push(i);
  const arrows = mode === "cards";
  const bend = p.bend ?? 3;
  const edgePath = (i: number, hot: boolean) => {
    const e = geo.edges[i];
    // The collection that is running is the one that the edge leads to, whichever end the route starts at.
    const running = model.byId.get(geo.ids[e.reversed ? e.src : e.dst])?.pulse === true;
    const timed = p.dimEdges?.has(e.id) === true;
    const cls = ["gedge", e.inferred ? "inferred" : "", hot ? "hi" : "", (related !== null && !hot) || timed ? "dim" : "", running ? "run" : ""].filter(Boolean).join(" ");
    const mark = arrows ? (hot ? "url(#garrow-hi)" : "url(#garrow)") : undefined;
    return <path key={e.id} className={cls} d={geo.pathD(i, attach, bend)} markerEnd={e.reversed ? undefined : mark} markerStart={e.reversed ? mark : undefined} />;
  };
  return (
    <div ref={ref} className="glayer" data-card-mode={mode} data-view={p.view ?? "trail"}>
      <svg className="gedges" width="1" height="1" aria-hidden="true" focusable="false">
        {ARROWS}
        {base.map((i) => edgePath(i, false))}
      </svg>
      {nodeList.map((i) => {
        const id = geo.ids[i];
        const n = model.byId.get(id);
        if (!n) return null;
        const dim = (related !== null && !related.has(id)) || (matches !== null && !matches.has(id)) || p.dimNodes?.has(id) === true;
        return (
          <Card
            key={id}
            n={n}
            x={geo.pts[i].x}
            y={geo.pts[i].y}
            mode={mode}
            selected={id === selectedId}
            dim={dim}
            fresh={fresh.has(id)}
            level={p.level ?? 0}
            tabbable={selectedShown ? id === selectedId : i === first}
            focusReq={p.focusReq}
            onPick={p.onPick}
            onCollapse={p.onCollapse}
          />
        );
      })}
      {/* The path of the selected node: above the dimmed cards, below the cards that it joins. */}
      <svg className="gedges hot" width="1" height="1" aria-hidden="true" focusable="false">
        {hi.map((i) => edgePath(i, true))}
      </svg>
      {/* The word of each line on the path, in both card modes. A compact layer is scaled: the word divides by the scale to stay 12 px. */}
      {(() => {
        const rs = geo.routes(attach, bend);
        const spots = placeLabels(hi.map((i) => rs[i]));
        return hi.map((i, k) => {
        const e = geo.edges[i];
        const at = spots[k];
        return (
          <span key={e.id} className={mode === "compact" ? "gedge-label compact" : "gedge-label"} style={{ transform: `translate(${at.x}px, ${at.y}px)${mode === "compact" ? " scale(calc(1 / var(--s, 1)))" : ""}` }}>
            {e.label}
          </span>
        );
        });
      })()}
    </div>
  );
});
