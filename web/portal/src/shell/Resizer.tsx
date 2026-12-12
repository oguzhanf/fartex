import { showText } from "../text";
import { useRef, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent } from "react";

interface Props {
  /** `vertical` is a divider that moves left and right. */
  orientation: "vertical" | "horizontal";
  value: number;
  min: number;
  max: number;
  /** The panel grows when the divider moves up or left, because the panel sits below or to the right. */
  onChange: (value: number) => void;
  label: string;
  step?: number;
}

/** A divider that a pointer drags and the arrow keys move. */
export function Resizer({ orientation, value, min, max, onChange, label, step = 16 }: Props) {
  const drag = useRef<{ start: number; from: number } | null>(null);
  const vertical = orientation === "vertical";
  const clamp = (v: number) => Math.min(max, Math.max(min, Math.round(v)));

  const onDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    drag.current = { start: vertical ? e.clientX : e.clientY, from: value };
    e.currentTarget.setPointerCapture(e.pointerId);
    e.preventDefault();
  };
  const onMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const d = drag.current;
    if (!d) return;
    const now = vertical ? e.clientX : e.clientY;
    onChange(clamp(d.from + (d.start - now)));
  };
  const onUp = (e: ReactPointerEvent<HTMLDivElement>) => {
    drag.current = null;
    if (e.currentTarget.hasPointerCapture(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId);
  };
  const onKey = (e: ReactKeyboardEvent) => {
    const grow = vertical ? "ArrowLeft" : "ArrowUp";
    const shrink = vertical ? "ArrowRight" : "ArrowDown";
    if (e.key === grow) onChange(clamp(value + step));
    else if (e.key === shrink) onChange(clamp(value - step));
    else if (e.key === "Home") onChange(min);
    else if (e.key === "End") onChange(max);
    else return;
    e.preventDefault();
  };

  return (
    <div
      className={`resizer ${orientation}`}
      role="separator"
      tabIndex={0}
      aria-label={showText(label)}
      aria-orientation={vertical ? "vertical" : "horizontal"}
      aria-valuemin={min}
      aria-valuemax={max}
      aria-valuenow={value}
      title={showText(`${label}. Drag, or use the arrow keys.`)}
      onPointerDown={onDown}
      onPointerMove={onMove}
      onPointerUp={onUp}
      onPointerCancel={onUp}
      onKeyDown={onKey}
    />
  );
}
