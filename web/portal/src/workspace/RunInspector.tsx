import type { InvestigationRun } from "../api";
import type { LiveState } from "../events";
import { formatCount, isActive } from "../investigations";
import { showText } from "../text";
import { RefChip, Safe, Skeleton, ErrorLine, Time } from "../ui";
import { Section } from "../uiWork";
import { Head, Prop, Props, Raw } from "./inspectorParts";
import { StatusPill } from "../StatusPill";
import { runTone } from "../tone";
import { Meters, NoteList, NowLine, ReadingCaption, RunHeader, StepList } from "./RunBody";
import type { InvestigationsData } from "./useInvestigations";

interface Props_ {
  runId: string;
  inv: InvestigationsData;
  live: LiveState;
  confirming: boolean;
  onClose: () => void;
  onAskStop: () => void;
  onConfirmStop: () => void;
  onKeep: () => void;
}

/** One investigation in the inspector: its state and limits, the notes it wrote, every step, and its record. */
export function RunInspector({ runId, inv, live, confirming, onClose, onAskStop, onConfirmStop, onKeep }: Props_) {
  const listed: InvestigationRun | undefined = inv.runs?.find((r) => r.id === runId);
  // The open run has its steps. Another run in the list shows its numbers until it is opened.
  const detail = inv.detail && inv.detail.run.id === runId ? inv.detail : null;
  const run = detail?.run ?? listed;
  if (!run) {
    return (
      <div className="insp-body">
        {inv.runs === null ? <Skeleton rows={4} /> : <p className="muted">This investigation is not in the case any more.</p>}
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      </div>
    );
  }
  const active = isActive(run);
  const stepsTitle = `Steps${detail ? ` (${detail.steps.length})` : ""}`;
  return (
    <>
      <Head icon="spark" kind="Investigation" name={`Run ${run.id.slice(0, 8)}`} onClose={onClose} meta={<><RefChip text={run.id.slice(0, 8)} /><StatusPill info={runTone(run)} /></>} />
      <div className="insp-body">
        <RunHeader run={run} live={live} fetchedAt={detail?.fetchedAt ?? inv.runsFetchedAt} confirming={confirming} stopping={inv.stopping} onAskStop={onAskStop} onConfirmStop={onConfirmStop} onKeep={onKeep} />
        <NowLine run={run} detail={detail} />
        <Section title="Use of the limits">
          <Meters run={run} />
        </Section>
        <Section title="The model's reading">
          <ReadingCaption />
          {!detail && !inv.detailError && <Skeleton rows={2} />}
          {inv.detailError && <ErrorLine message={inv.detailError} onRetry={inv.refresh} />}
          {detail && <NoteList notes={detail.notes} empty={<p className="muted small">{active ? "No note yet. Notes appear here as the investigator writes them." : "This run wrote no note."}</p>} />}
        </Section>
        <Section title={showText(stepsTitle)}>
          {detail ? <StepList run={run} detail={detail} /> : <Skeleton rows={3} />}
        </Section>
        <Section title="Properties">
          <Props>
            <Prop name="Requested by">
              <Safe text={run.requested_by} max={40} />
            </Prop>
            <Prop name="Queued">
              <Time iso={run.created_at} />
            </Prop>
            <Prop name="Started">{run.started_at ? <Time iso={run.started_at} /> : <span className="muted">not started</span>}</Prop>
            <Prop name="Ended">{run.finished_at ? <Time iso={run.finished_at} /> : <span className="muted">not ended</span>}</Prop>
            <Prop name="Turns">
              <span className="mono">{run.turns}</span>
            </Prop>
            <Prop name="Tokens">
              <span className="mono">
                {formatCount(run.tokens_in)} in, {formatCount(run.tokens_out)} out
              </span>
            </Prop>
            <Prop name="Case version read">
              {run.graph_version_read === null ? <span className="muted">not recorded</span> : <span className="mono">{run.graph_version_read}</span>}
            </Prop>
            {run.stop_reason && (
              <Prop name="Stop reason">
                <span className="mono">
                  <Safe text={run.stop_reason} max={40} />
                </span>
              </Prop>
            )}
          </Props>
        </Section>
        <Raw value={run} />
      </div>
    </>
  );
}
