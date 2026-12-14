import { createContext, useContext, useEffect, useState } from "react";
import { Icon, type IconName } from "./Icons";
import { formatClock, formatRelative } from "./time";
import { Shown } from "./Shown";
import { showText } from "./text";

/** The clock that relative times follow. The app ticks it now and then. */
export const NowContext = createContext<Date>(new Date());
export const useNow = (): Date => useContext(NowContext);

/** Re-render every `ms` milliseconds. Returns the current time. */
export function useTick(ms: number): Date {
  const [now, setNow] = useState(() => new Date());
  useEffect(() => {
    const t = setInterval(() => setNow(new Date()), ms);
    return () => clearInterval(t);
  }, [ms]);
  return now;
}

/** A UTC time of day, with the date when it is not today, and "3 min ago" beside it. The title holds the exact value. */
export function Time({ iso, relative = true }: { iso: string | null | undefined; relative?: boolean }) {
  const now = useNow();
  if (!iso) return <span className="muted">not recorded</span>;
  const rel = relative ? formatRelative(iso, now) : "";
  return (
    <time className="time" dateTime={showText(iso)} title={showText(iso)}>
      <span className="mono">{formatClock(iso, now)}</span>
      {rel && <span className="rel"> {rel}</span>}
    </time>
  );
}

/** Bounded evidence text with an isolated direction and a separately bounded tooltip. */
export function Safe({ text, max, className }: { text: string; max?: number; className?: string }) {
  return (
    <bdi className={className} title={showText(text)}>
      <Shown text={text} max={max} />
    </bdi>
  );
}

/** A reference such as C-0001: a mono chip. */
export function RefChip({ text }: { text: string }) {
  return (
    <span className="chip mono">
      <Safe text={text} max={40} />
    </span>
  );
}

export function IconButton({
  icon,
  label,
  onClick,
  disabled,
  pressed,
  className,
}: {
  icon: IconName;
  /** The accessible name, also shown as the tooltip. */
  label: string;
  onClick: () => void;
  disabled?: boolean;
  pressed?: boolean;
  className?: string;
}) {
  return (
    <button
      type="button"
      className={`icon-btn${className ? ` ${className}` : ""}`}
      aria-label={showText(label)}
      title={showText(label)}
      aria-pressed={pressed}
      disabled={disabled}
      onClick={onClick}
    >
      <Icon name={icon} />
    </button>
  );
}



export function ErrorLine({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <p className="error-line" role="alert">
      <span className="error-glyph" aria-hidden="true">
        ▲
      </span>
      <bdi><Shown text={message} max={512} /></bdi>
      {onRetry && (
        <button type="button" onClick={onRetry}>
          Try again
        </button>
      )}
    </p>
  );
}

/** A small stack of skeleton rows while a list loads. */
export function Skeleton({ rows = 5 }: { rows?: number }) {
  return (
    <div className="skeleton" aria-hidden="true">
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="skeleton-row" />
      ))}
    </div>
  );
}

