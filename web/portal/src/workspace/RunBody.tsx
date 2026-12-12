import { useEffect, useLayoutEffect, useRef, type ReactNode } from "react";
import type { InvestigationNote, InvestigationRun } from "../api";
import { Icon } from "../Icons";
import {
  elapsedSeconds,
  formatCount,
  formatTimer,
  formatTook,
  isActive,
  RUN_LIMITS,
  runIsStale,
  runMessage,
  runModel,
  READING_LABEL,
  stepRows,
  usageOf,
  type Meter,
} from "../investigations";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { runTone } from "../tone";
import { Safe, Time, useNow } from "../ui";
import type { LiveState } from "../events";
import { NoteCard } from "./NoteCard";
import type { RunDetailState } from "./useInvestigations";

function MeterRow({ label, m, text, limit }: { label: string; m: Meter; text: string; limit: string }) {
  return (
    <div className={m.reached ? "meter reached" : "meter"}>
      <span className="meter-label">{label}</span>
      <span className="meter-bar" role="meter" aria-label={showText(label)} aria-valuemin={0} aria-valuemax={m.max} aria-valuenow={Math.min(m.used, m.max)} aria-valuetext={showText(`${text} of ${limit}`)}>
        <span style={{ width: `${Math.round(m.frac * 100)}%` }} />
      </span>
      <span className="meter-text mono">
        {text} <span className="muted">of {limit}</span>
      </span>
    </div>
  );
}

/** Turns, tokens and time against the limits of a run. Tokens as the provider reported them, never a price. */
export function Meters({ run }: { run: InvestigationRun }) {
  const now = useNow();
  const u = usageOf(run);
  const secs = elapsedSeconds(run, now);
  const time: Meter = (() => {
    const used = secs ?? 0;
    return { used, max: RUN_LIMITS.seconds, frac: Math.min(1, used / RUN_LIMITS.seconds), reached: used >= RUN_LIMITS.seconds };
  })();
  return (
    <div className="meters">
      <MeterRow label="Turns" m={u.turns} text={String(u.turns.used)} limit={String(RUN_LIMITS.turns)} />
      <MeterRow label="Input tokens" m={u.tokensIn} text={formatCount(u.tokensIn.used)} limit={formatCount(RUN_LIMITS.inputTokens)} />
      <MeterRow label="Output tokens" m={u.tokensOut} text={formatCount(u.tokensOut.used)} limit={formatCount(RUN_LIMITS.outputTokens)} />
      <MeterRow label="Elapsed" m={time} text={secs === null ? "not started" : formatTimer(secs)} limit={formatTimer(RUN_LIMITS.seconds)} />
    </div>
  );
}

interface HeaderProps {
  run: InvestigationRun;
  live: LiveState;
  fetchedAt: Date | null;
  /** The cancel action: its confirm is held by the workspace, so that Esc and the keys x and y reach it. */
  confirming: boolean;
  stopping: boolean;
  onAskStop: () => void;
  onConfirmStop: () => void;
  onKeep: () => void;
}

/** The state of a run in one look: its pill, its words, whether the view is current, and Cancel with its confirm. */
export function RunHeader({ run, live, fetchedAt, confirming, stopping, onAskStop, onConfirmStop, onKeep }: HeaderProps) {
  const now = useNow();
  const stale = runIsStale(run, { liveKind: live.kind, fetchedAt, now });
  const active = isActive(run);
  const stopAsked = active && run.stop_requested_at !== null;
  // In a short panel the confirm can open below the fold of the card: bring it into view, so that "Yes, cancel" is seen.
  const confirmBox = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (confirming) confirmBox.current?.scrollIntoView?.({ block: "nearest" });
  }, [confirming]);
  return (
    <div className="run-head">
      <div className="run-state">
        <StatusPill info={runTone(run)} />
        {stale && (
          <span className="stale-mark" role="status">
            <StatusPill compact info={{ tone: "wait", label: live.kind === "live" ? "Not refreshed" : "Reconnecting" }} />
            <span className="muted small">{fetchedAt ? `State as of ${fetchedAt.toISOString().slice(11, 19)} UTC` : "State not read yet"}</span>
          </span>
        )}
        {active && !confirming && !stopAsked && (
          <button type="button" className="btn small danger" onClick={onAskStop} disabled={stopping}>
            <Icon name="stop" size={12} /> Cancel (x)
          </button>
        )}
      </div>
      <p className="run-message">
        <Safe text={runMessage(run)} max={500} />
      </p>
      <p className="run-model muted small">
        Model: <Safe text={runModel(run)} max={160} />
      </p>
      {confirming && (
        <div className="confirm" role="alert" ref={confirmBox}>
          <p>Cancel this investigation? The notes written so far stay in the case.</p>
          <div className="row">
            <button type="button" className="btn danger" onClick={onConfirmStop} disabled={stopping}>
              Yes, cancel (y)
            </button>
            <button type="button" className="btn" onClick={onKeep}>
              No, keep it (Esc)
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

/** The trace of a run, step by step: the tool, what it was asked, and how long it took. It follows the end while the run is live. */
export function StepList({ run, detail }: { run: InvestigationRun; detail: RunDetailState }) {
  const rows = stepRows(run, detail.steps);
  const box = useRef<HTMLOListElement>(null);
  const stick = useRef(true);
  useLayoutEffect(() => {
    const el = box.current;
    if (el && stick.current && isActive(run)) el.scrollTop = el.scrollHeight;
  }, [rows.length, run]);
  useEffect(() => {
    stick.current = true;
  }, [run.id]);
  if (rows.length === 0) {
    return <p className="muted small">{isActive(run) ? "No step yet. The investigator has not started to read." : "This run recorded no step."}</p>;
  }
  return (
    <>
      <ol
        ref={box}
        className="steps"
        aria-label="Steps of the investigation"
        onScroll={(e) => {
          const el = e.currentTarget;
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
        }}
      >
        {rows.map((s) => (
          <li key={s.seq} className="step" data-kind={s.kind} data-tone={s.tone}>
            <span className="step-seq mono muted">{s.seq}</span>
            <span className="step-word">{s.word}</span>
            <span className="step-what">
              {s.tool ? (
                <>
                  <span className="step-tool mono">
                    <Safe text={s.tool} max={40} />
                  </span>
                  {s.on && (
                    <span className="step-on muted mono">
                      {" "}
                      <Safe text={s.on} max={120} />
                    </span>
                  )}
                </>
              ) : (
                <span className="step-summary">
                  <Safe text={s.summary} max={200} />
                </span>
              )}
            </span>
            <span className="step-meta mono muted">
              {s.tokens && <span>{s.tokens}</span>}
              <span title="Time since the step before">{formatTook(s.tookMs)}</span>
            </span>
          </li>
        ))}
      </ol>
      {detail.stepsMore && <p className="muted small">Showing the first {detail.steps.length} steps.</p>}
    </>
  );
}

/** What the run is doing now: its last step. Shown while it is active. */
export function NowLine({ run, detail }: { run: InvestigationRun; detail: RunDetailState | null }) {
  if (!isActive(run) || !detail || detail.steps.length === 0) return null;
  const last = stepRows(run, detail.steps).at(-1);
  if (!last) return null;
  return (
    <p className="now-line small">
      <span className="muted">Latest step:</span> {last.word}
      {last.tool && (
        <>
          {" "}
          <span className="mono">
            <Safe text={last.tool} max={40} />
          </span>
        </>
      )}
      {last.on && (
        <span className="muted mono">
          {" "}
          <Safe text={last.on} max={80} />
        </span>
      )}
    </p>
  );
}

export function NoteList({ notes, empty }: { notes: readonly InvestigationNote[]; empty: ReactNode }) {
  if (notes.length === 0) return <div className="note-empty">{empty}</div>;
  return (
    <div className="notes">
      {notes.map((n) => (
        <NoteCard key={n.id} note={n} />
      ))}
    </div>
  );
}

/** The caption that goes over every list of notes. A note is a reading, never a verdict. */
export function ReadingCaption() {
  return (
    <p className="reading-caption muted small">
      <strong>{READING_LABEL}.</strong> Written by an AI model from the data of this case. It can be wrong. A note is not a verdict, and a finding still says only that a rule matched.
    </p>
  );
}

export function RunWhen({ run }: { run: InvestigationRun }) {
  return (
    <>
      Started {run.started_at ? <Time iso={run.started_at} relative={false} /> : <span className="muted">not yet</span>}
      {run.finished_at && (
        <>
          , ended <Time iso={run.finished_at} relative={false} />
        </>
      )}{" "}
      UTC by <Safe text={run.requested_by} max={40} />
    </>
  );
}

export const runLabel = (run: Pick<InvestigationRun, "id">) => showText(`Run ${run.id.slice(0, 8)}`);
