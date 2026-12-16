/**
 * The parts of the shared UI that only the case workspace uses. They are apart from `ui.tsx` so that the first screens
 * (sign-in, the case list) do not carry them: `ui.tsx` is in the first chunk, this file goes with the workspace chunk.
 */
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Icon } from "./Icons";
import { copyText } from "./clipboard";
import { ignoreKey } from "./keys";
import { notify } from "./shellStore";
import { showText } from "./text";
import { Safe, Time } from "./ui";
import { eventTime } from "./workspace/format";

/** The time of an event that a rule matched: a UTC time, or, when the log's own time was out of range, what the log claimed. */
export function EventTimeCell({ o }: { o: { happened_at: string | null; time_as_claimed?: string | null } }) {
  const t = eventTime(o);
  if (t.kind === "time") return <Time iso={t.iso} relative={false} />;
  if (t.kind === "claimed")
    return (
      <span className="claimed" title="The log gives a time that is before 1990 or more than two days ahead. It is not placed in the timeline.">
        The log says: <span className="mono"><Safe text={t.text} max={64} /></span>
      </span>
    );
  return <span className="muted">not recorded</span>;
}

export const HOST_MISMATCH_WORDS =
  "The computer name in the event is another host than the endpoint this log was collected from. A forwarded log or a renamed computer gives this too. It is a flag to check, not a finding of its own.";

/** A small flag beside a host name: the host in the event is not the host the log came from. */
export function HostMismatchMark() {
  return (
    <span className="flag" title={showText(HOST_MISMATCH_WORDS)}>
      host differs
    </span>
  );
}

/** Copy the exact SHA-256 or an explicitly requested opaque ID and confirm it in the status strip. */
export function CopyHashButton({ hash, what, identifier }: { hash: string; what: string; identifier?: boolean }) {
  const [done, setDone] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  if (identifier ? !/^[a-zA-Z0-9_-]{1,128}$/.test(hash) : !/^[0-9a-f]{64}$/i.test(hash)) return null;
  return (
    <button
      type="button"
      className="icon-btn small"
      aria-label={showText(`Copy ${what}`)}
      title={showText(`Copy ${what}`)}
      onClick={(e) => {
        e.stopPropagation();
        void copyText(hash).then((ok) => {
          notify(ok ? `Copied ${showText(what, 60)}` : "The browser did not allow copying. Select the text and copy it by hand.");
          setDone(ok);
          clearTimeout(timer.current);
          timer.current = setTimeout(() => setDone(false), 1500);
        });
      }}
    >
      <Icon name={done ? "check" : "copy"} size={14} />
    </button>
  );
}

/** Show 16 digest characters, or both ends of a long ID. Hover and copy always use the whole value. */
export function HashChip({ hash, name, identifier }: { hash: string; name?: string; identifier?: boolean }) {
  const short = identifier && hash.length > 13 ? hash.slice(0, 6) + "…" + hash.slice(-6) : hash.slice(0, 16);
  return (
    <span className="chip mono hash" title={showText(hash)}>
      <span>{showText(short)}</span>
      <CopyHashButton hash={hash} identifier={identifier} what={identifier ? name ?? "ID" : name ? `SHA-256 of ${name}` : "SHA-256"} />
    </span>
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
export function onControl(e: KeyboardEvent | { target: EventTarget | null }): boolean {
  const t = e.target as HTMLElement | null;
  return !!t?.closest?.("button, a, input, select, textarea, summary");
}

export function Section({ title, children, actions }: { title: string; children: ReactNode; actions?: ReactNode }) {
  return (
    <section className="insp-section">
      <header>
        <h3>{title}</h3>
        {actions}
      </header>
      {children}
    </section>
  );
}
