import { useLayoutEffect, useRef, useState } from "react";
import { UNKNOWN_RELATION } from "../detect";
import { showText } from "../text";
import type { HostLink } from "./hosts";
import { placeLabelsAt, type LabelBox } from "./labels";
import { hostDetail, type RelationshipControls } from "./RelationshipTools";

// Closed vocabulary from hostLinkLabel, at 12px. Reserve space for the text halo too.
export const HOST_GUTTER = 296;
export const hostLabelWidth = (label: string) => label.length * 7.5;
const HEIGHT = 22;
type Point = { x: number; y: number };
type Caption = Point & { label: string };

/** Only leaders enter the space between the widest arc and the caption column. */
export function hostArc(y1: number, y2: number, label: string) {
  const left = 94;
  const apex = Math.min(78, 28 + Math.abs(y2 - y1) / 8);
  // At t=.5 the cubic reaches .75 of its control points' horizontal offset.
  const dx = apex / 0.75;
  const w = hostLabelWidth(label);
  return {
    a: { x: 0, y: y1 }, b: { x: 0, y: y2 }, apex, left, label,
    x: left + w / 2, y: (y1 + y2) / 2, width: Math.max(HOST_GUTTER, Math.ceil(left + w + 6)),
    d: `M0 ${y1} C${dx} ${y1}, ${dx} ${y2}, 0 ${y2}`,
  };
}

export function placeHostLabels(points: readonly (Caption & { id: string })[], view: { w: number; h: number }, occupied: readonly LabelBox[] = []) {
  return new Set(placeLabelsAt(points.map(({ id, x, y, label }) => ({
    id, x, y, w: hostLabelWidth(label), height: HEIGHT, r: 0, centred: true, priority: 0,
  })), view, { max: 30, occupied }).map(({ id }) => id));
}

export function hostPairFits(view: LabelBox, a: Point, b: Point, caption?: Caption) {
  const inside = (p: Point, rx = 0, ry = rx) => p.x - rx >= view.x0 && p.x + rx <= view.x1 && p.y - ry >= view.y0 && p.y + ry <= view.y1;
  return inside(a) && inside(b) && (!caption || inside(caption, hostLabelWidth(caption.label) / 2 + 3, HEIGHT / 2));
}

// Coordinates in the SVG's own space. Both the gutter and ring scroll with the list.
export function useHostViewport(layout: unknown) {
  const ref = useRef<SVGSVGElement>(null);
  const [view, setView] = useState<LabelBox>({ x0: 0, y0: 0, x1: 0, y1: 0 });
  useLayoutEffect(() => {
    const svg = ref.current;
    const body = svg?.closest(".hosts-body");
    if (!svg || !body) return;
    const read = () => {
      const rect = svg.getBoundingClientRect();
      const clip = body.getBoundingClientRect();
      const x0 = clip.left - rect.left, y0 = clip.top - rect.top;
      setView({ x0, y0, x1: x0 + body.clientWidth, y1: y0 + body.clientHeight });
    };
    read();
    body.addEventListener("scroll", read);
    const observer = typeof ResizeObserver !== "undefined" ? new ResizeObserver(read) : null;
    observer?.observe(body);
    observer?.observe(svg);
    return () => {
      body.removeEventListener("scroll", read);
      observer?.disconnect();
    };
  }, [layout]);
  return { ref, view };
}

export function HostRelationship({ link, source, target, d, x, y, arc, className, show, controls }: {
  link: HostLink;
  source: string;
  target: string;
  d: string;
  x: number;
  y: number;
  arc?: { apex: number; left: number };
  className: string;
  show: boolean;
  controls: RelationshipControls;
}) {
  const detail = hostDetail(link, source, target);
  const { id, label } = detail;
  const pattern = detail.presentation?.style;
  const selected = controls.selectedRelationshipId === id;
  const activate = () => controls.onInspectRelationship(detail);
  return (
    <g className="host-relationship" data-a={link.a} data-b={link.b} tabIndex={show ? 0 : -1} role="button" aria-label={showText(`${showText(source, 120)} and ${showText(target, 120)}, ${label}. Inspect relationship.`)}
      data-label-shown={show && controls.labelsOn} data-selected={selected} data-unknown={label === UNKNOWN_RELATION}
      onClick={activate} onKeyDown={(e) => {
        if (e.key !== "Enter" && e.key !== " ") return;
        e.preventDefault();
        activate();
      }}>
      <title>{`${detail.source} and ${detail.target}, ${label}`}</title>
      {show && <path className={pattern === "dashed" ? className + " inferred" : className}
        strokeDasharray={pattern === "dotted" ? "1 4" : undefined} d={d} />}
      {show && <path className="relationship-hit" d={d} />}
      {arc && show && controls.labelsOn && <line className={className} x1={arc.apex} x2={arc.left - 8} y1={y} y2={y} />}
      <text className="host-relationship-label" x={arc?.left ?? x} y={y} dominantBaseline="central" textAnchor={arc ? "start" : "middle"} aria-hidden="true">{label}</text>
    </g>
  );
}
