import { useLayoutEffect, useRef, type RefObject } from "react";
import { createPortal } from "react-dom";
import { Safe } from "../ui";
import type { P } from "./camera";

export function lineStatus(lines: number, markers: number, folded = 0) {
  const count = lines + (lines === 1 ? " line visible" : " lines visible") + (folded ? " · " + folded + " folded" : "");
  return markers ? count + " · " + markers + (markers === 1 ? " caption on hover" : " captions on hover") : count;
}

// A portal keeps the complete caption readable at the edge of either scrolling
// SVG and the clipped canvas. All anchors are in the owning element's CSS pixels.
export function RelationshipTip({ anchor, point, text }: { anchor: RefObject<Element>; point?: P; text: string }) {
  const tip = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = tip.current;
    const rect = anchor.current?.getBoundingClientRect();
    if (!el || !rect) return;
    const x = rect.left + (point?.x ?? rect.width / 2);
    const y = rect.top + (point?.y ?? rect.height / 2);
    const left = Math.max(6, Math.min(x - el.offsetWidth / 2, window.innerWidth - el.offsetWidth - 6));
    const top = y >= el.offsetHeight + 22 ? y - el.offsetHeight - 16 : y + 16;
    el.style.left = left + "px";
    el.style.top = top + "px";
  });
  return createPortal(
    <div ref={tip} className="relationship-tooltip" role="tooltip"><Safe text={text} /></div>,
    document.body,
  );
}
