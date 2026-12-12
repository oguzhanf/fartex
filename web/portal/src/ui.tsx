import { useEffect, useRef } from "react";
import { ignoreKey } from "./keys";
import { formatUtc, showText } from "./text";

export const STATUS_LABEL: Record<string, string> = {
  open: "Open",
  contained: "Contained",
  closed: "Closed",
};

/** A UTC time. The title holds the exact stored value. */
export function Time({ iso }: { iso: string | null | undefined }) {
  if (!iso) return <span className="muted">not recorded</span>;
  return (
    <time dateTime={showText(iso)} title={showText(iso)}>
      {formatUtc(iso)}
    </time>
  );
}

/** Text that came from evidence or a user. Always passes through showText. */
export function Safe({ text, max, className }: { text: string; max?: number; className?: string }) {
  return (
    <bdi className={className} title={showText(text)}>
      {showText(text, max)}
    </bdi>
  );
}

/** Run a handler on every key press, with the latest closure. */
export function useKeydown(fn: (e: KeyboardEvent) => void) {
  const ref = useRef(fn);
  ref.current = fn;
  useEffect(() => {
    const h = (e: KeyboardEvent) => ref.current(e);
    window.addEventListener("keydown", h);
    return () => window.removeEventListener("keydown", h);
  }, []);
}

/** True when the key press is for the page, not for a field or the browser. */
export function forPage(e: KeyboardEvent): boolean {
  const t = e.target as HTMLElement | null;
  return !ignoreKey(e, { tag: t?.tagName ?? "", editable: !!t?.isContentEditable });
}

/** True when the key press landed on a button, link or field. */
export function onControl(e: KeyboardEvent): boolean {
  const t = e.target as HTMLElement | null;
  return !!t?.closest?.("button, a, input, select, textarea, summary");
}

export function ErrorLine({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <p className="notice" role="alert">
      {message}{" "}
      {onRetry && (
        <button type="button" onClick={onRetry}>
          Try again
        </button>
      )}
    </p>
  );
}
