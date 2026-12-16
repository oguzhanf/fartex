import { lazy, Suspense, useState } from "react";
import type { InvestigationRun } from "../api";
import type { LiveState } from "../events";
import { Icon } from "../Icons";
import { canInvestigate, isActive, formatCount, type ModelState } from "../investigations";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { runTone } from "../tone";
import { ErrorLine, Safe, Skeleton, Time } from "../ui";
import { NowLine, Meters, NoteList, ReadingCaption, RunHeader, StepList, runLabel } from "./RunBody";
import { ReasonText } from "./ReasonText";
import type { InvestigationsData } from "./useInvestigations";

const AgentRoster = lazy(() => import("./AgentRoster"));

interface Props {
  roster: boolean;
  toggleRoster: () => void;
  accessEpoch: number;
  inv: InvestigationsData;
  model: ModelState;
  live: LiveState;
  confirming: boolean;
  onAskStop: () => void;
  onConfirmStop: () => void;
  onKeep: () => void;
  onStart: () => void;
  /** Open the run in the inspector, for the whole trace and its properties. */
  onOpenInspector: (runId: string) => void;
}

function RunsList({ runs, openId, onOpen, notesOf }: { runs: InvestigationRun[]; openId: string | null; onOpen: (id: string) => void; notesOf: (id: string) => number }) {
  return (
    <ul className="runs" aria-label="Past investigations">
      {runs.map((r) => (
        <li key={r.id}>
          <button type="button" className={r.id === openId ? "run-row selected" : "run-row"} aria-current={r.id === openId ? "true" : undefined} onClick={() => onOpen(r.id)}>
            <StatusPill compact info={runTone(r)} />
            <span className="run-row-main">
              <span className="mono">{runLabel(r)}</span>
              <span className="muted small">
                {r.started_at ? <Time iso={r.started_at} relative={false} /> : "queued"} · {r.turns} {r.turns === 1 ? "turn" : "turns"} · {formatCount(r.tokens_in + r.tokens_out)} tokens · {notesOf(r.id)} {notesOf(r.id) === 1 ? "note" : "notes"}
              </span>
            </span>
          </button>
        </li>
      ))}
    </ul>
  );
}

/** The Investigator tab of the lower panel: the run, its live steps, and the notes that the model wrote. */
export function InvestigatorPanel({ inv, model, live, confirming, onAskStop, onConfirmStop, onKeep, onStart, onOpenInspector, roster, toggleRoster, accessEpoch }: Props) {
  const [view, setView] = useState<"notes" | "steps" | null>(null);
  const runs = inv.runs;
  const gate = canInvestigate(model, runs ?? [], inv.starting);
  const open = runs?.find((r) => r.id === inv.openRunId) ?? null;
  const run = inv.detail?.run ?? open;
  const detail = inv.detail;
  const notes = detail ? detail.notes : [];
  const notesOf = (id: string) => inv.notes.filter((n) => n.run_id === id).length;
  const active = run ? isActive(run) : false;
  // While a run is going, the steps are what is new; once it ends, the notes are what matters.
  // While the run works, the steps are what moves: they show first. A finished run opens on its notes.
  const shown = view ?? (active ? "steps" : "notes");

  const notConfigured = model.kind === "ok" && !model.status.configured;
  const data = model.kind === "ok" && model.status.configured ? model.status.data_notice : null;

  const switchView = <button type="button" className="btn" aria-pressed={roster} onClick={toggleRoster}>
    {roster ? "Back to investigations" : "Agent roster"}
  </button>;
  if (roster) return <div className="inv">
    <div className="inv-bar">{switchView}<strong>Agent roster</strong><span className="muted small">Fixture controls · provisional, awaiting owner</span></div>
    {live.kind === "live" ? <Suspense fallback={<Skeleton rows={3} />}>
      <AgentRoster key={JSON.stringify([inv.caseId, accessEpoch])} caseId={inv.caseId} stamp={inv.stamp} onChange={inv.refresh} />
    </Suspense> : <p className="inv-empty">Roster paused until the case reconnects.</p>}
  </div>;

  const bar = (
    <div className="inv-bar">
      {switchView}
      <button type="button" className={gate.ok ? "btn primary" : "btn off"} aria-disabled={!gate.ok} onClick={onStart} title={showText(gate.ok ? "Ask the AI model to read this case and write notes (i)" : (gate.reason ?? ""))}>
        <Icon name="spark" size={14} /> {inv.starting ? "Starting..." : "Investigate"} <kbd>i</kbd>
      </button>
      {!gate.ok && gate.reason && (
        <p className="inv-reason" role="status">
          <ReasonText text={gate.reason} />
        </p>
      )}
      {gate.ok && data && <p className="inv-reason muted small">
          <Safe text={data} max={300} /> Starting a run sends case data there.
        </p>}
      {inv.startError && <ErrorLine message={inv.startError} />}
    </div>
  );

  if (runs === null) {
    return (
      <div className="inv">
        {bar}
        {inv.runsError ? <ErrorLine message={inv.runsError} onRetry={inv.refresh} /> : <Skeleton rows={3} />}
      </div>
    );
  }

  if (runs.length === 0) {
    return (
      <div className="inv">
        {bar}
        <div className="inv-empty">
          {notConfigured ? (
            <>
              <p>
                <strong>The AI model reads the case and writes short notes, each one citing the findings and evidence it rests on.</strong>
              </p>
              <p className="muted">
                No model is connected, so no case data leaves this deployment, and every other view works as before. Connect a model with the command above.
              </p>
            </>
          ) : (
            <>
              <p>
                <strong>No investigation has run on this case yet.</strong> Press Investigate (<kbd>i</kbd>) to ask the AI model to read the case.
              </p>
              <p className="muted">It reads only. It can change nothing. Its notes appear here as they are written, each citing the items they rest on.</p>
            </>
          )}
        </div>
      </div>
    );
  }

  return (
    <div className="inv">
      {bar}
      <div className="inv-grid">
        <section className="inv-runs" aria-label="Investigations">
          {run && (
            <div className="inv-current">
              <RunHeader
                run={run}
                live={live}
                fetchedAt={detail?.fetchedAt ?? inv.runsFetchedAt}
                confirming={confirming}
                stopping={inv.stopping}
                onAskStop={onAskStop}
                onConfirmStop={onConfirmStop}
                onKeep={onKeep}
              />
              <NowLine run={run} detail={detail} />
              <Meters run={run} />
              <p className="muted small">
                <button type="button" className="linkish" onClick={() => onOpenInspector(run.id)}>
                  Open the full record in the inspector
                </button>
              </p>
            </div>
          )}
          {runs.length > 1 && <RunsList runs={runs} openId={inv.openRunId} onOpen={inv.openRun} notesOf={notesOf} />}
        </section>
        <section className="inv-main" aria-label="Run detail">
          <div className="seg" role="tablist" aria-label="What to show of the run">
            <button type="button" role="tab" aria-selected={shown === "notes"} className={shown === "notes" ? "seg-btn on" : "seg-btn"} onClick={() => setView("notes")}>
              Notes <span className="mono muted">{notes.length}</span>
            </button>
            <button type="button" role="tab" aria-selected={shown === "steps"} className={shown === "steps" ? "seg-btn on" : "seg-btn"} onClick={() => setView("steps")}>
              Steps <span className="mono muted">{detail ? detail.steps.length : "…"}</span>
            </button>
            {run && (
              <span className="muted small seg-note">
                <Safe text={runLabel(run)} />
              </span>
            )}
          </div>
          {inv.detailError && <ErrorLine message={inv.detailError} onRetry={inv.refresh} />}
          {!detail && !inv.detailError && <Skeleton rows={3} />}
          {detail && shown === "notes" && (
            <div className="inv-scroll">
              <ReadingCaption />
              <NoteList
                notes={notes}
                empty={<p className="muted">{active ? "No note yet. Notes appear here as the investigator writes them." : "This run wrote no note."}</p>}
              />
            </div>
          )}
          {detail && shown === "steps" && (
            <div className="inv-scroll steps-wrap">
              <StepList run={detail.run} detail={detail} />
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
