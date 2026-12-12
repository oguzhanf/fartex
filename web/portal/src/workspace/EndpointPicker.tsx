import { useEffect, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import { api, type CollectionProfile, type Endpoint, type EndpointList } from "../api";
import { filterEndpoints, formatLimits } from "../collections";
import { useModal } from "../commands";
import { StatusPill } from "../StatusPill";
import { moveIndex } from "../keys";
import { showText } from "../text";
import { endpointTone } from "../tone";
import { ErrorLine, Safe, Skeleton, Time } from "../ui";

interface Props {
  endpoints: EndpointList | null;
  endpointsError: string | null;
  /** Start with this endpoint chosen, for example from the inspector. */
  initialEndpointId?: string;
  /** Starts the collection. Returns an error message, or null when it started. */
  onStart: (endpointId: string, profileId: string) => Promise<string | null>;
  onClose: () => void;
}

/**
 * Two steps: choose an endpoint (type to filter, arrows, Enter), then choose a
 * profile (the first one is chosen already, Enter confirms). Esc closes.
 */
export function EndpointPicker({ endpoints, endpointsError, initialEndpointId, onStart, onClose }: Props) {
  useModal();
  const [step, setStep] = useState<"endpoint" | "profile">("endpoint");
  const [query, setQuery] = useState("");
  const [idx, setIdx] = useState(0);
  const [chosen, setChosen] = useState<Endpoint | null>(null);
  const [profiles, setProfiles] = useState<CollectionProfile[] | null>(null);
  const [profileError, setProfileError] = useState<string | null>(null);
  const [pidx, setPidx] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const profileBox = useRef<HTMLDivElement>(null);
  const preset = useRef(initialEndpointId);

  const all = endpoints?.items ?? [];
  const shown = filterEndpoints(all, query);
  const cur = moveIndex(idx, 0, shown.length);
  const pcur = moveIndex(pidx, 0, profiles?.length ?? 0);

  useEffect(() => {
    let live = true;
    api
      .listProfiles()
      .then((p) => live && setProfiles(p))
      .catch((e: unknown) => live && setProfileError(e instanceof Error ? e.message : "Could not load the collection profiles."));
    return () => {
      live = false;
    };
  }, []);

  useEffect(() => {
    if (step === "endpoint") input.current?.focus();
    else profileBox.current?.focus();
  }, [step]);

  const choose = (e: Endpoint | undefined) => {
    if (!e) return;
    setChosen(e);
    setPidx(0);
    setError(null);
    setStep("profile");
  };

  // An endpoint chosen elsewhere skips the first step.
  useEffect(() => {
    const id = preset.current;
    if (!id || !endpoints) return;
    preset.current = undefined;
    choose(endpoints.items.find((e) => e.id === id));
  }, [endpoints]);

  const confirm = async () => {
    const p = profiles?.[pcur];
    if (!chosen || !p || busy) return;
    setBusy(true);
    setError(null);
    const msg = await onStart(chosen.id, p.id);
    setBusy(false);
    if (msg) setError(msg);
  };

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
      return;
    }
    if (e.key === "Enter" && (e.target as HTMLElement).closest("button, a")) return;
    const len = step === "endpoint" ? shown.length : (profiles?.length ?? 0);
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const next = moveIndex(step === "endpoint" ? cur : pcur, e.key === "ArrowDown" ? 1 : -1, len);
      if (step === "endpoint") setIdx(next);
      else setPidx(next);
    } else if (e.key === "Enter") {
      e.preventDefault();
      if (step === "endpoint") choose(shown[cur]);
      else void confirm();
    }
  };

  return (
    <div className="overlay" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="dialog" role="dialog" aria-modal="true" aria-label="Collect from an endpoint" onKeyDown={onKeyDown}>
        <header className="dialog-head">
          <h2>{step === "endpoint" ? "Choose an endpoint" : "Choose what to collect"}</h2>
          <button type="button" className="btn" onClick={onClose}>
            Close (Esc)
          </button>
        </header>

        {step === "endpoint" && (
          <div className="dialog-body">
            {endpointsError && <ErrorLine message={endpointsError} />}
            {!endpoints && !endpointsError && <Skeleton rows={4} />}
            {endpoints && all.length === 0 && <p>No endpoints are enrolled yet.</p>}
            {endpoints && all.length > 0 && (
              <>
                <label className="sr" htmlFor="ep-filter">
                  Filter by host name
                </label>
                <input
                  id="ep-filter"
                  ref={input}
                  className="field"
                  type="text"
                  value={query}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="Type a host name"
                  role="combobox"
                  aria-expanded="true"
                  aria-controls="ep-list"
                  aria-activedescendant={cur >= 0 ? `ep-opt-${cur}` : undefined}
                  onChange={(e) => {
                    setQuery(e.target.value);
                    setIdx(0);
                  }}
                />
                {shown.length === 0 ? (
                  <p>No endpoint matches this filter.</p>
                ) : (
                  <ul id="ep-list" className="options" role="listbox" aria-label="Endpoints">
                    {shown.map((e, i) => (
                      <li key={e.id} id={`ep-opt-${i}`} role="option" aria-selected={i === cur} className={i === cur ? "sel" : undefined} onClick={() => choose(e)}>
                        <strong>
                          <Safe text={e.hostname} max={80} />
                        </strong>
                        <span className="muted">
                          <Safe text={e.os} max={20} />
                        </span>
                        <StatusPill info={endpointTone(e.connected)} />
                        <span className="muted small">
                          Last seen <Time iso={e.last_seen_at} />
                        </span>
                      </li>
                    ))}
                  </ul>
                )}
              </>
            )}
            <p className="muted small">
              Type to filter. <kbd>Up</kbd> <kbd>Down</kbd> choose, <kbd>Enter</kbd> selects, <kbd>Esc</kbd> closes.
            </p>
          </div>
        )}

        {step === "profile" && chosen && (
          <div className="dialog-body" ref={profileBox} tabIndex={-1}>
            <p>
              Endpoint <Safe text={chosen.hostname} max={80} /> <StatusPill info={endpointTone(chosen.connected)} />
              {!chosen.connected && " The collection waits until the endpoint connects."}
            </p>
            {profileError && <ErrorLine message={profileError} />}
            {!profiles && !profileError && <Skeleton rows={3} />}
            {profiles && profiles.length === 0 && <p>No collection profiles are available.</p>}
            {profiles && profiles.length > 0 && (
              <ul className="options" role="listbox" aria-label="Collection profiles">
                {profiles.map((p, i) => (
                  <li key={p.id} role="option" aria-selected={i === pcur} className={i === pcur ? "sel" : undefined} onClick={() => setPidx(i)}>
                    <div className="grow">
                      <strong>
                        <Safe text={p.title} max={80} />
                      </strong>
                      <div>
                        <Safe text={p.description} max={300} />
                      </div>
                      {formatLimits(p.limits) && <div className="muted small">{showText(formatLimits(p.limits))}</div>}
                    </div>
                  </li>
                ))}
              </ul>
            )}
            {error && <ErrorLine message={error} />}
            <div className="row">
              <button type="button" className="btn" onClick={() => setStep("endpoint")} disabled={busy}>
                Back
              </button>
              <button type="button" className="btn primary" onClick={() => void confirm()} disabled={busy || !profiles?.length}>
                {busy ? "Starting..." : "Start collection (Enter)"}
              </button>
            </div>
            <p className="muted small">
              <kbd>Up</kbd> <kbd>Down</kbd> choose, <kbd>Enter</kbd> starts, <kbd>Esc</kbd> closes.
            </p>
          </div>
        )}
      </div>
    </div>
  );
}
