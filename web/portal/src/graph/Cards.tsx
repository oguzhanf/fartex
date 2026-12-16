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
import { severityTone, TONE_GLYPH } from "../tone";
import type { Bundle } from "./bundles";
import { cardName, compactGlyph, compactParts, KIND_ICON, labelParts } from "./card";
import type { GraphGeometry } from "./geometry";
import { inRange } from "./lod";
import { CARD_H, CARD_W } from "./layout";
import type { GNode } from "./model";

export type CardMode = "cards" | "compact";

export interface CardProps {
  n: GNode;
  bundle?: Bundle;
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

const Card = memo(function Card({ n, bundle, x, y, mode, selected, dim, fresh, level, tabbable, focusReq, onPick, onCollapse }: CardProps) {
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
  if (bundle) {
    const ratings = bundle.severities.map(([severity, count]) => {
      const info = severityTone(severity === "none" ? null : severity);
      const short = bundle.members.length > 999 ? info.label[0] : info.label.length > 4 ? info.label.slice(0, 3) : info.label;
      return { ...info, label: info.label + " " + count, short, count };
    });
    const title = [bundle.name, ...ratings.map(r => r.label), fresh && "Changed", "Inspect members"].filter(Boolean).join(", ");
    return (
      <div className={cls + " bundle"} data-id={n.id} data-kind="group" data-tone={c.tone} style={style}>
        <button type="button" className="gcard-main" ref={ref} title={showText(title)} aria-label={showText(title)}
          onClick={() => onPick(n.id)} tabIndex={0}>
          {(compact || ratings.length < 2 || (ratings.length === 2 && bundle.members.length <= 999)) && <span className="gcard-tile" aria-hidden="true"><Icon name="group" size={compact ? 12 : 16} /></span>}
          <span className="gcard-body">
            <span className="gcard-name">{bundle.name}</span>
            {!compact && (
              <span className="gcard-sub">
                {ratings.length === 0 ? <span className="gcard-fact">Inspect members</span> :
                  ratings.map((r, i) => ratings.length <= 2 ? <StatusPill key={i} info={r} compact /> :
                    <span key={i} className="bundle-rating" data-tone={r.tone} title={showText(r.label)}>
                      {ratings.length === 3 ? `${TONE_GLYPH[r.tone]} ${r.short} ${r.count}` : r.label[0] + r.count}
                    </span>)}
              </span>
            )}
          </span>
        </button>
        {fresh && <span className="gcard-new" role="img" aria-label="Changed" title="New members" />}
      </div>
    );
  }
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
            <bdi className="gcard-name">
              <Parts parts={compactParts(n, level)} />
            </bdi>
          ) : (
            <span className="gcard-body">
              <bdi className="gcard-name">
                <Parts parts={labelParts(n)} />
              </bdi>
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
          <bdi className="gcard-name">
            <Parts parts={compactParts(n, level)} />
          </bdi>
          {glyph && (
            <span className="gcard-glyph" aria-hidden="true">
              {glyph}
            </span>
          )}
        </>
      ) : (
        <span className="gcard-body">
          <bdi className="gcard-name">
            <Parts parts={labelParts(n)} />
          </bdi>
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
  bundles?: ReadonlyMap<string, Bundle>;
  geo: GraphGeometry;
  mode: CardMode;
  /** The width level of the compact cards: 0 to 3. */
  level?: number;
  /** Node indexes to draw as cards. */
  nodes: readonly number[];
  selectedId: string | null;
  related: ReadonlySet<string> | null;
  matches: ReadonlySet<string> | null;
  fresh: ReadonlySet<string>;
  focusReq: MutableRefObject<string | null>;
  onPick: (id: string) => void;
  onCollapse?: (id: string) => void;
  /** The Activity view: what the time range does not meet. Dimmed, not removed. */
  dimNodes?: ReadonlySet<string> | null;
  view?: "trail" | "activity";
}

/** The layer that holds the routes, their labels and the cards. The caller moves it with the camera. */
export const CardLayer = forwardRef<HTMLDivElement, LayerProps>(function CardLayer(p, ref) {
  const { geo, model, selectedId, related, matches, fresh, mode } = p;
  const nodeList = inRange(p.nodes, geo.ids.length);
  const first = nodeList.length > 0 ? nodeList[0] : -1;
  // One card is a tab stop: the selected one, or else the first. Arrow keys move along the graph.
  const selectedShown = selectedId !== null && nodeList.some((i) => geo.ids[i] === selectedId);
  return (
    <div ref={ref} className="glayer" data-card-mode={mode} data-view={p.view ?? "trail"}>
      {nodeList.map((i) => {
        const id = geo.ids[i];
        const n = model.byId.get(id);
        if (!n) return null;
        const dim = (related !== null && !related.has(id)) || (matches !== null && !matches.has(id)) || p.dimNodes?.has(id) === true;
        return (
          <Card
            key={id}
            n={n}
            bundle={p.bundles?.get(id)}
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
    </div>
  );
});
