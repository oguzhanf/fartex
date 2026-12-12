/**
 * The controls that only the Activity view has, in a bar under the graph toolbar: the Focus control, the counter
 * ("Showing N of M items") and the time brush. The brush is a histogram of what the evidence saw over the case's time,
 * with a range that can be dragged or moved with the arrow keys. What the range does not meet is dimmed in the graph.
 */
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type PointerEvent as ReactPointerEvent } from "react";
import { Icon } from "../Icons";
import { showText } from "../text";
import type { Focus } from "./activityView";
import { bucketTimes, formatSpan, moveRange, rangeOf, resizeRange, startRange, stepOf, timeAtX, xAtTime, type Span, type TimePoint } from "./timebrush";

/** Above this many items the Everything focus says that it will be dense. */
export const DENSE_ABOVE = 300;

const FOCUS_WORD = { findings: "Findings", host: "Host", everything: "Everything" } as const;

export function FocusControl(p: {
  focus: Focus;
  hosts: readonly { id: string; label: string }[];
  onFocus: (f: Focus) => void;
}) {
  const { focus } = p;
  const choose = (mode: Focus["mode"]) => {
    if (mode === focus.mode) return;
    if (mode === "host") {
      const first = p.hosts[0];
      if (first) p.onFocus({ mode: "host", hostId: first.id });
    } else p.onFocus(mode === "findings" ? { mode: "findings" } : { mode: "everything" });
  };
  return (
    <div className="focus-control" role="group" aria-label="Focus: what the graph shows">
      <span className="focus-label" aria-hidden="true">
        Focus
      </span>
      <div className="focus-modes">
        {(["findings", "host", "everything"] as const).map((m) => (
          <button
            key={m}
            type="button"
            className="chip-toggle focus-mode"
            aria-pressed={focus.mode === m}
            disabled={m === "host" && p.hosts.length === 0}
            title={showText(
              m === "findings" ? "Findings, and the hosts, accounts and items that they name" : m === "host" ? "Everything on one host" : "Every item of the case (dense)",
            )}
            onClick={() => choose(m)}
          >
            {FOCUS_WORD[m]}
          </button>
        ))}
      </div>
      {focus.mode === "host" && (
        <select
          className="focus-host"
          aria-label="Host to show"
          value={focus.hostId}
          onChange={(e) => p.onFocus({ mode: "host", hostId: e.target.value })}
        >
          {p.hosts.map((h) => (
            <option key={h.id} value={h.id}>
              {h.label}
            </option>
          ))}
        </select>
      )}
    </div>
  );
}

/** "Showing 118 of 740 items". A click says in one sentence what is folded and how to see it. */
export function Counter(p: { shown: number; total: number; focus: Focus }) {
  const [open, setOpen] = useState(false);
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const down = (e: PointerEvent) => {
      if (!el.current?.contains(e.target as Node)) setOpen(false);
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        setOpen(false);
      }
    };
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("keydown", key, true);
    return () => {
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("keydown", key, true);
    };
  }, [open]);
  const rest = p.total - p.shown;
  const why =
    rest <= 0
      ? "Every item in this focus is on the canvas."
      : p.focus.mode === "everything"
        ? `${rest} items are folded into group cards: click a group card to show 25 more.`
        : `${rest} items are folded into group cards: click a group card to show 25 more, or choose Everything in Focus to show all.`;
  return (
    <div ref={el} className="graph-count">
      <button type="button" className="btn small" aria-expanded={open} aria-haspopup="true" onClick={() => setOpen((v) => !v)}>
        Showing <span className="mono">{p.shown}</span> of <span className="mono">{p.total}</span> items
      </button>
      {open && (
        <div className="graph-count-pop" role="status">
          {why}
        </div>
      )}
    </div>
  );
}

const BUCKETS = 56;
const EDGE_PX = 7;

type Drag = { kind: "move"; from: number; sel: Span } | { kind: "start"; sel: Span } | { kind: "end"; sel: Span } | { kind: "new"; anchor: number; moved: boolean };

/** The brush. `points` are what the histogram counts; `range` is the chosen range, or null. */
export function TimeBrush(p: { points: readonly TimePoint[]; range: Span | null; onRange: (r: Span | null) => void }) {
  const bounds = useMemo(() => rangeOf(p.points), [p.points]);
  const bars = useMemo(() => (bounds ? bucketTimes(p.points, bounds, BUCKETS) : []), [p.points, bounds]);
  const top = useMemo(() => Math.max(1, ...bars), [bars]);
  const track = useRef<HTMLDivElement>(null);
  const drag = useRef<Drag | null>(null);
  const [width, setWidth] = useState(0);
  useEffect(() => {
    const el = track.current;
    if (!el) return;
    const read = () => setWidth(el.clientWidth);
    read();
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(read) : null;
    ro?.observe(el);
    return () => ro?.disconnect();
  }, [bounds]);
  const { range, onRange } = p;
  const xOf = useCallback((e: { clientX: number }) => e.clientX - (track.current?.getBoundingClientRect().left ?? 0), []);
  const setRange = useCallback(
    (r: Span | null) => {
      onRange(r);
    },
    [onRange],
  );
  if (!bounds) return null;
  const step = stepOf(bounds);
  const minWidth = Math.max(1000, (bounds.to - bounds.from) / BUCKETS);

  const onDown = (e: ReactPointerEvent) => {
    if (e.button !== 0 || width === 0) return;
    const x = xOf(e);
    const t = timeAtX(x, width, bounds);
    try {
      e.currentTarget.setPointerCapture(e.pointerId);
    } catch {
      // A pointer that is gone: the drag goes on, but it ends when the pointer leaves the track.
    }
    if (range) {
      const a = xAtTime(range.from, width, bounds);
      const b = xAtTime(range.to, width, bounds);
      if (Math.abs(x - a) <= EDGE_PX) drag.current = { kind: "start", sel: range };
      else if (Math.abs(x - b) <= EDGE_PX) drag.current = { kind: "end", sel: range };
      else if (x > a && x < b) drag.current = { kind: "move", from: t, sel: range };
      else drag.current = { kind: "new", anchor: t, moved: false };
    } else drag.current = { kind: "new", anchor: t, moved: false };
  };
  const onMove = (e: ReactPointerEvent) => {
    const d = drag.current;
    if (!d || width === 0) return;
    const t = timeAtX(xOf(e), width, bounds);
    if (d.kind === "move") setRange(moveRange(d.sel, bounds, t - d.from));
    else if (d.kind === "start") setRange({ from: Math.min(t, d.sel.to - minWidth), to: d.sel.to });
    else if (d.kind === "end") setRange({ from: d.sel.from, to: Math.max(t, d.sel.from + minWidth) });
    else {
      if (Math.abs(t - d.anchor) < minWidth / 2 && !d.moved) return;
      d.moved = true;
      setRange({ from: Math.min(t, d.anchor), to: Math.max(t, d.anchor) });
    }
  };
  const onUp = () => {
    const d = drag.current;
    drag.current = null;
    // A click on the bare track, with no drag, clears the range.
    if (d && d.kind === "new" && !d.moved) setRange(null);
  };
  const onKey = (e: ReactKeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const dir = e.key === "ArrowLeft" || e.key === "ArrowDown" ? -1 : e.key === "ArrowRight" || e.key === "ArrowUp" ? 1 : 0;
    if (dir !== 0) {
      e.preventDefault();
      e.stopPropagation();
      if (!range) setRange(startRange(bounds, dir));
      else if (e.shiftKey) setRange(resizeRange(range, bounds, dir * step, minWidth));
      else setRange(moveRange(range, bounds, dir * step));
    } else if (e.key === "Home" && range) {
      e.preventDefault();
      setRange(moveRange(range, bounds, bounds.from - range.from));
    } else if (e.key === "End" && range) {
      e.preventDefault();
      setRange(moveRange(range, bounds, bounds.to - range.to));
    } else if (e.key === "Escape" && range) {
      e.preventDefault();
      e.stopPropagation();
      setRange(null);
    }
  };
  const left = range ? xAtTime(range.from, width, bounds) : 0;
  const right = range ? xAtTime(range.to, width, bounds) : 0;
  const text = range ? formatSpan(range) : "No range chosen";
  const whole = formatSpan(bounds);
  return (
    <div className="tbrush" role="group" aria-label="Time brush">
      <div
        ref={track}
        className="tbrush-track"
        role="slider"
        tabIndex={0}
        aria-label={showText(`Time range of the case, ${whole}. Arrow keys move the range, Shift and arrows change its end, Escape clears it.`)}
        aria-valuemin={bounds.from}
        aria-valuemax={bounds.to}
        aria-valuenow={range ? range.from : bounds.from}
        aria-valuetext={showText(range ? text : "No range chosen. Press an arrow key to choose one.")}
        onPointerDown={onDown}
        onPointerMove={onMove}
        onPointerUp={onUp}
        onPointerCancel={onUp}
        onKeyDown={onKey}
      >
        <div className="tbrush-bars" aria-hidden="true">
          {bars.map((v, i) => (
            <span key={i} className={v > 0 ? "tbrush-bar" : "tbrush-bar empty"} style={{ height: `${v > 0 ? Math.max(12, Math.round((Math.sqrt(v) / Math.sqrt(top)) * 100)) : 4}%` }} />
          ))}
        </div>
        {range && (
          <div className="tbrush-sel" aria-hidden="true" style={{ left: `${left}px`, width: `${Math.max(2, right - left)}px` }}>
            <span className="tbrush-handle start" />
            <span className="tbrush-handle end" />
          </div>
        )}
      </div>
      <span className="tbrush-text mono" aria-live="polite">
        {range ? text : "All time"}
      </span>
      {range && (
        <button type="button" className="icon-btn small" aria-label="Clear the time range" title="Clear the time range (Esc)" onClick={() => setRange(null)}>
          <Icon name="close" size={12} />
        </button>
      )}
    </div>
  );
}

/** The bar under the toolbar: the focus, what is shown of how much, and the time brush. */
export function ActivityBar(p: {
  focus: Focus;
  hosts: readonly { id: string; label: string }[];
  onFocus: (f: Focus) => void;
  shown: number;
  total: number;
  points: readonly TimePoint[];
  range: Span | null;
  onRange: (r: Span | null) => void;
}) {
  return (
    <div className="graph-tools activity-bar" role="toolbar" aria-label="Activity focus and time">
      <FocusControl focus={p.focus} hosts={p.hosts} onFocus={p.onFocus} />
      <Counter shown={p.shown} total={p.total} focus={p.focus} />
      <TimeBrush points={p.points} range={p.range} onRange={p.onRange} />
    </div>
  );
}
