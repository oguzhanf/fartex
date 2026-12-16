import { useLayoutEffect, useRef, useState, type RefObject } from "react";
import { UNKNOWN_RELATION } from "../detect";
import { showText } from "../text";
import type { HostLink } from "./hosts";
import type { LabelBox } from "./labels";
import { hostDetail, type RelationshipControls } from "./RelationshipTools";
import { RelationshipTip } from "./RelationshipFeedback";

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

export function hostPairFits(view: LabelBox, a: Point, b: Point, caption?: Caption) {
  const inside = (p: Point, rx = 0, ry = rx) => p.x - rx >= view.x0 && p.x + rx <= view.x1 && p.y - ry >= view.y0 && p.y + ry <= view.y1;
  return inside(a) && inside(b) && (!caption || inside(caption, hostLabelWidth(caption.label) / 2 + 3, HEIGHT / 2));
}

type HostPath = Caption & { id: string; a: Point; b: Point; apex?: number };
type Placement = Point & { leaderX?: number; marker?: number };
const markerWidth = (number: number) => Math.max(18, String(number).length * 7 + 4);

// Sample symmetrically from the midpoint. The row cubic uses equal horizontal
// controls. For the ring, recover the quadratic from its known midpoint.
function pathPoints({ a, b, apex, x, y }: HostPath) {
  const points: Point[] = [];
  for (let i = 0; i < 63; i++) {
    const t = 0.5 + (i % 2 ? -1 : 1) * Math.ceil(i / 2) / 64;
    const bend = 4 * t * (1 - t);
    if (apex !== undefined) {
      points.push({ x: apex * bend, y: a.y + (b.y - a.y) * t * t * (3 - 2 * t) });
    } else {
      points.push({
        x: a.x + t * (b.x - a.x) + bend * (x - (a.x + b.x) / 2),
        y: a.y + t * (b.y - a.y) + bend * (y - (a.y + b.y) / 2),
      });
    }
  }
  return points;
}

/** Endpoint visibility alone determines membership, independent of the label toggle. */
export function placeHostRelationships(paths: readonly HostPath[], view: LabelBox, occupied: readonly LabelBox[] = [], markerOffset = 0) {
  const placed = new Map<string, Placement>();
  const taken = [...occupied];
  const fits = (b: LabelBox) => b.x0 >= view.x0 && b.y0 >= view.y0 && b.x1 <= view.x1 && b.y1 <= view.y1;
  const box = (p: Point, w: number, h: number) => ({ x0: p.x - w / 2, x1: p.x + w / 2, y0: p.y - h / 2, y1: p.y + h / 2 });
  const free = (b: LabelBox) => fits(b) && !taken.some(o =>
    b.x0 < o.x1 + 2 && o.x0 < b.x1 + 2 && b.y0 < o.y1 + 2 && o.y0 < b.y1 + 2);
  let marker = markerOffset;
  for (const path of paths) {
    if (!hostPairFits(view, path.a, path.b)) continue;
    const points = pathPoints(path);
    for (const point of points) {
      const label = path.apex === undefined ? point : { x: path.x, y: point.y, leaderX: point.x };
      const bounds = box(label, hostLabelWidth(path.label) + 6, HEIGHT);
      if (!free(bounds)) continue;
      placed.set(path.id, label);
      taken.push(bounds);
      break;
    }
    if (placed.has(path.id)) continue;
    const width = markerWidth(++marker);
    const bounds = (p: Point) => box(p, width, 18);
    // Even a completely packed chord must retain its stroke and a keyboard target.
    const at = points.find(p => free(bounds(p))) ?? points.find(p => fits(bounds(p))) ?? points[0];
    placed.set(path.id, { ...at, marker });
    taken.push(bounds(at));
  }
  return placed;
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

export function HostRelationship({ link, source, target, d, svg, placement, left, className, controls }: {
  link: HostLink;
  source: string;
  target: string;
  d: string;
  svg: RefObject<SVGSVGElement>;
  placement: Placement;
  left?: number;
  className: string;
  controls: RelationshipControls;
}) {
  const [hover, setHover] = useState(false);
  const [focus, setFocus] = useState(false);
  const { x, y, leaderX } = placement;
  const marker = controls.labelsOn ? placement.marker : undefined;
  const caption = controls.labelsOn && !marker;
  const detail = hostDetail(link, source, target);
  const { id, label } = detail;
  const pattern = detail.presentation?.style;
  const selected = controls.selectedRelationshipId === id;
  const activate = () => controls.onInspectRelationship(detail);
  return (
    <g className="host-relationship" data-a={link.a} data-b={link.b} tabIndex={0} role="button" aria-label={showText(`${showText(source, 120)} and ${showText(target, 120)}, ${label}. Inspect relationship.`, 4096)}
      data-marker={marker} data-label-shown={caption} data-selected={selected} data-unknown={label === UNKNOWN_RELATION}
      aria-description={showText(marker ? `Marker ${marker}` : "") || undefined}
      onMouseEnter={() => setHover(true)} onMouseLeave={() => setHover(false)}
      onFocus={() => setFocus(true)} onBlur={() => setFocus(false)}
      onClick={activate} onKeyDown={(e) => {
        if (e.key !== "Enter" && e.key !== " ") return;
        e.preventDefault();
        activate();
      }}>
      <path className={pattern === "dashed" ? className + " inferred" : className}
        strokeDasharray={pattern === "dotted" ? "1 4" : undefined} d={d} />
      <path className="relationship-hit" d={d} />
      {caption && left !== undefined && <line className={className} x1={leaderX} x2={left - 8} y1={y} y2={y} />}
      {caption && <text className="host-relationship-label" x={left ?? x} y={y} dominantBaseline="central" textAnchor={left ? "start" : "middle"} aria-hidden="true">{label}</text>}
      {marker && <>
        <rect className="host-marker-box" x={x - markerWidth(marker) / 2} y={y - 9} width={markerWidth(marker)} height={18} rx={9} />
        <text className="host-relationship-marker" x={x} y={y} dominantBaseline="central" textAnchor="middle" aria-hidden="true">{marker}</text>
      </>}
      {(hover || focus) && <RelationshipTip anchor={svg} point={{ x: leaderX ?? x, y }} text={label} />}
    </g>
  );
}
