import { useEffect, useId, useRef, useState, type ReactNode, type Ref } from "react";
import { ApiError, type ReachDecision, type ReachRequest } from "../api";
import { StatusPill } from "../StatusPill";
import { formatBytes, showText } from "../text";
import { ErrorLine, Safe, useNow } from "../ui";
import { Section } from "../uiWork";
import { Link, Prop, Props, Related } from "./inspectorParts";
import { ReachLimitsDetails, ReachScopeDetails, ReachTime, ReachWindow } from "./ReachScopeDetails";
import { reachApi } from "./reachApi";
import { gapWords, previewIsCurrent, reachState, reachTone, type ReachPreview } from "./reachPresentation";

const LABELS: Record<ReachDecision, string> = { approve: "Approve", deny: "Deny", revoke: "Revoke" };
const QUESTIONS: Record<ReachDecision, string> = {
  approve: "Approve this collection window with the scope and limits shown?",
  deny: "Deny this collection request?",
  revoke: "Revoke approval and stop remaining reads? Evidence already preserved stays in custody.",
};

interface ActionsProps {
  actions: ReachDecision[];
  canAct: (decision: ReachDecision) => boolean;
  confirming: ReachDecision | null;
  busy: boolean;
  confirmId: string;
  onAsk: (decision: ReachDecision) => void;
  onConfirm: () => void;
  onCancel: () => void;
  onConfirmCancelRef?: Ref<HTMLButtonElement>;
}

export function ReachDecisionActions({ actions, canAct, confirming, busy, confirmId, onAsk, onConfirm, onCancel, onConfirmCancelRef }: ActionsProps) {
  return (
    <>
      <div className="row">
        {actions.map((action) => (
          <button
            key={action}
            type="button"
            className={action === "approve" ? "btn primary" : "btn danger"}
            onClick={() => onAsk(action)}
            disabled={!canAct(action) || busy || confirming !== null}
            aria-expanded={confirming === action}
            aria-controls={confirming === action ? confirmId : undefined}
          >
            {LABELS[action]}
          </button>
        ))}
      </div>
      {confirming && (
        <div className="confirm" id={confirmId} role="group" aria-labelledby={`${confirmId}-question`}>
          <p id={`${confirmId}-question`} role="status">{QUESTIONS[confirming]}</p>
          <div className="row">
            <button
              type="button"
              className={confirming === "approve" ? "btn primary" : "btn danger"}
              onClick={onConfirm}
              disabled={!canAct(confirming) || busy}
            >
              {busy ? "Sending…" : `Yes, ${confirming}`}
            </button>
            <button type="button" className="btn" onClick={onCancel} disabled={busy} ref={onConfirmCancelRef}>
              Back (Esc)
            </button>
          </div>
        </div>
      )}
    </>
  );
}

function sourceHealth(request: ReachRequest): string {
  switch (request.outcome) {
    case "complete":
    case "empty": return "Source read finished.";
    case "partial": return "The source returned partial coverage.";
    case "denied": return "Source access was denied.";
    case "unsupported": return "The source could not perform the approved operation.";
    case "failed": return "The source read failed.";
    case "stopped": return "Remaining source reads were stopped.";
    case "unknown_coverage": return "The source coverage could not be verified.";
    default:
      if (request.state === "revoked") return "Collection permission was revoked.";
      if (request.job_status === "running") return "Collection is in progress.";
      if (request.job_status === "queued") return "Collection is waiting to start.";
      if (request.job_status === "failed") return "The collection job failed.";
      return "No source health has been reported.";
  }
}

function Gap({ kind, start, end }: { kind: string; start?: string | null; end?: string | null }) {
  const words = gapWords(kind);
  return (
    <li className="insp-section">
      <strong>{words.label}</strong>
      {start && end && <p className="muted small"><ReachWindow start={start} end={end} /></p>}
      <p>{words.next}</p>
    </li>
  );
}

function reportedGap(request: ReachRequest): string | null {
  const { coverage, outcome } = request;
  if (outcome === "empty" && coverage?.state !== "verified") return "unknown_coverage";
  if (outcome && outcome !== "complete") return outcome;
  if (request.state === "denied") return "denied";
  if (request.job_status === "failed") return "failed";
  if (coverage?.state === "partial") return "partial";
  if (coverage?.state === "unknown" || (request.job_status === "done" && !coverage)) return "unknown_coverage";
  return null;
}

export function ReachRequestDetails({ request, onEvidence, decision }: { request: ReachRequest | null; onEvidence: (id: string) => void; decision?: ReactNode }) {
  if (!request) return null;
  const coverage = request.coverage;
  const gap = reportedGap(request);
  const kept = request.state === "revoked" || request.outcome === "stopped";

  return (
    <>
      <Section title="Request scope">
        <Props>
          <ReachScopeDetails scope={request.scope} />
          <Prop name="Source owner"><Safe text={request.source_owner} /></Prop>
          <Prop name="Requested"><ReachTime iso={request.at} /></Prop>
          <Prop name="Requester">
            {request.run_id ? (
              <>Investigator (AI) proposal · Run <Safe text={request.run_id} className="mono" /></>
            ) : (
              <>Operator <Safe text={request.requester_id} className="mono" /></>
            )}
          </Prop>
          <Prop name="Reason">{request.reason ? <Safe text={request.reason} /> : "No reason given"}</Prop>
          <Prop name="Impact"><Safe text={request.impact} /></Prop>
          <Prop name="Stopping"><Safe text={request.stop_behavior} /></Prop>
        </Props>
      </Section>
      <Section title="Collection limits">
        <Props><ReachLimitsDetails limits={request.scope.limits} /></Props>
      </Section>
      {decision}
      <Section title="Progress and coverage">
        <Props>
          <Prop name="Source health">{sourceHealth(request)}</Prop>
          {coverage && (
            <Prop name="Coverage">
              {coverage.state === "verified" ? "Verified" : coverage.state === "partial" ? "Partial" : "Unknown"}
              {coverage.window_start && coverage.window_end && (
                <div><ReachWindow start={coverage.window_start} end={coverage.window_end} /></div>
              )}
            </Prop>
          )}
        </Props>
        {(gap || !!coverage?.gaps.length) && (
          <ul aria-label="Coverage gaps">
            {gap && <Gap kind={gap} start={coverage?.window_start} end={coverage?.window_end} />}
            {coverage?.gaps.map((entry, index) => (
              <Gap key={index} kind={entry.reason} start={entry.window_start} end={entry.window_end} />
            ))}
          </ul>
        )}
      </Section>
      <Section title={showText(kept ? "Evidence kept after stopping" : "Verified evidence")}>
        <p className="muted small">{request.evidence.length} verified {request.evidence.length === 1 ? "item" : "items"} shown</p>
        <Related>
          {request.evidence.map((item) => (
            <Link key={item.id} icon="evidence" text={item.id} hint={<span className="mono muted">{formatBytes(item.size_bytes)}</span>} onClick={() => onEvidence(item.id)} />
          ))}
        </Related>
      </Section>
    </>
  );
}

interface ApprovalProps {
  caseId: string;
  caseOpen: boolean;
  operatorId: string;
  request: ReachRequest;
  stale: boolean;
  accessEpoch: number;
  previewGuard: (requestId: string) => { epoch: number; blocked: boolean };
  onRefresh: () => void;
  onChange: (request: ReachRequest, accessEpoch: number) => void;
  onEvidence: (id: string) => void;
}

export function ReachApproval({ caseId, caseOpen, operatorId, request, stale, accessEpoch, previewGuard, onRefresh, onChange, onEvidence }: ApprovalProps) {
  const now = useNow();
  const guard = previewGuard(request.id);
  const [preview, setPreview] = useState<ReachPreview | null>(() => stale || guard.blocked ? null : {
    id: request.id, revision: request.revision, epoch: guard.epoch,
  });
  const [confirming, setConfirming] = useState<ReachDecision | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [rejected, setRejected] = useState(false);
  const posting = useRef(false);
  const returnFocus = useRef<HTMLElement | null>(null);
  const cancelButton = useRef<HTMLButtonElement>(null);
  const reviewButton = useRef<HTMLButtonElement>(null);
  const decisionHead = useRef<HTMLDivElement>(null);
  const confirmId = useId();
  const state = reachState(request, now);
  const pending = request.state === "pending";
  const self = request.requester_id === operatorId;
  const actions: ReachDecision[] = pending ? ["approve", "deny"] : request.state === "approved" ? ["revoke"] : [];
  const current = !!preview && !rejected && !stale && !guard.blocked && previewIsCurrent(preview, request, guard.epoch);
  const permits = (action: ReachDecision, time: Date) => {
    if (action === "approve") return caseOpen && request.can_approve && !self && reachState(request, time) === "pending";
    return action === "deny" ? request.can_deny : request.can_revoke;
  };

  useEffect(() => {
    if (confirming) {
      cancelButton.current?.focus();
      cancelButton.current?.scrollIntoView?.({ block: "nearest" });
    }
  }, [confirming]);

  const review = () => {
    const latest = previewGuard(request.id);
    if (stale || latest.blocked || posting.current) return;
    setPreview({ id: request.id, revision: request.revision, epoch: latest.epoch });
    setConfirming(null);
    setRejected(false);
    setError(null);
    decisionHead.current?.focus();
  };

  const cancel = () => {
    if (posting.current) return;
    setConfirming(null);
    // The action button is enabled again after React commits the dismissal.
    requestAnimationFrame(() => (current ? returnFocus.current : reviewButton.current)?.focus());
  };

  const decide = async () => {
    const latest = previewGuard(request.id);
    if (!confirming || !preview || rejected || stale || latest.blocked || posting.current ||
      !previewIsCurrent(preview, request, latest.epoch) || !permits(confirming, new Date())) return;

    posting.current = true;
    setBusy(true);
    setError(null);
    try {
      const updated = await reachApi.decideReachRequest(caseId, request.id, confirming, confirming === "approve" ? preview.revision : undefined);
      onChange(updated, accessEpoch);
      setPreview(null);
      decisionHead.current?.focus();
    } catch (e) {
      if (e instanceof ApiError && e.code === "stale_preview") {
        setRejected(true);
        setError("The collection preview changed. Review the current request. A change to the approved source may require a new request.");
        onRefresh();
      } else if (e instanceof ApiError && e.code === "reach_approval_unavailable") {
        setError("Collection approval is not configured. Ask the kit owner to configure the approval key for the API and grant verifier.");
      } else if (e instanceof ApiError && e.code === "reach_denied") {
        setError(self && confirming === "approve"
          ? "You cannot approve your own request. Ask the kit owner to delegate approval to a different operator."
          : "Current collection access does not allow that decision. Ask the kit owner to check the delegation.");
        onRefresh();
      } else {
        setError(e instanceof Error ? e.message : "Could not send the collection decision.");
        if (e instanceof ApiError && e.status === 404) onRefresh();
      }
      decisionHead.current?.focus();
    } finally {
      posting.current = false;
      setBusy(false);
      setConfirming(null);
    }
  };

  const decision = actions.length > 0 && (
    <Section title="Decision">
      {preview && !current && <p className="muted small" role="status">This preview is out of date. Review the current preview before deciding.</p>}
      {pending && self && <p className="muted small">You cannot approve your own request. Ask the kit owner to delegate approval to a different operator.</p>}
      {pending && !self && !request.can_approve && <p className="muted small">Approval needs a delegated operator. Ask the kit owner to check approval access for this target and profile.</p>}
      {pending && state === "expired" && <p className="muted small">This scope has expired. Request a new window for approval.</p>}
      {pending && !caseOpen && <p className="muted small">Approval is available while the case is open.</p>}
      {pending && !request.can_deny && <p className="muted small">Denying this request needs a delegated approver.</p>}
      {request.state === "approved" && !request.can_revoke && <p className="muted small">Revoking approval needs the requester or a delegated approver with current access.</p>}
      {error && <ErrorLine message={error} />}
      <ReachDecisionActions
        actions={actions}
        canAct={(action) => current && permits(action, now)}
        confirming={confirming}
        busy={busy}
        confirmId={confirmId}
        onAsk={(action) => {
          if (!current || !permits(action, now)) return;
          returnFocus.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
          setConfirming(action);
        }}
        onConfirm={() => void decide()}
        onCancel={cancel}
        onConfirmCancelRef={cancelButton}
      />
    </Section>
  );

  return (
    <div onKeyDown={(e) => {
      if (e.key === "Escape" && confirming) {
        e.preventDefault();
        e.stopPropagation();
        cancel();
      }
    }}>
      <div className="run-state" ref={decisionHead} tabIndex={-1} aria-label="Collection decision">
        <StatusPill info={reachTone(state)} />
        {actions.length > 0 && !current && (
          <button type="button" className="btn small" ref={reviewButton} disabled={stale || guard.blocked || busy} onClick={review}>
            {preview ? "Review current preview" : "Review decision"}
          </button>
        )}
      </div>
      <ReachRequestDetails request={request} onEvidence={onEvidence} decision={decision} />
    </div>
  );
}
