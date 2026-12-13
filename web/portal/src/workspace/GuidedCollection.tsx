import { lazy, Suspense, useEffect, useRef, useState, type FormEvent } from "react";
import { ApiError, type ReachRequest, type ReachTarget } from "../api";
import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { ErrorLine, Safe, Skeleton, useNow } from "../ui";
import { Section } from "../uiWork";
import { Prop, Props } from "./inspectorParts";
import { ReachLimitsDetails, ReachScopeDetails, ReachTime } from "./ReachScopeDetails";
import { reachApi } from "./reachApi";
import { reachState, reachTone, validateReachProposal } from "./reachPresentation";

const ReachApproval = lazy(() => import("./ReachApproval").then((m) => ({ default: m.ReachApproval })));

interface GuidedCollectionProps {
  caseId: string;
  caseOpen: boolean;
  operatorId: string;
  requests: ReachRequest[] | null;
  stale: boolean;
  reconnecting: boolean;
  fetchedAt: Date | null;
  loadError: string | null;
  openRequestId: string | null;
  accessEpoch: number;
  previewGuard: (requestId: string) => { epoch: number; blocked: boolean };
  onOpenRequest: (id: string | null) => void;
  onRefresh: () => void;
  onAccessDenied: () => void;
  onChange: (request: ReachRequest, accessEpoch: number) => void;
  onEvidence: (id: string) => void;
}

type RequestFormProps = Pick<GuidedCollectionProps, "caseId" | "caseOpen" | "accessEpoch" | "onAccessDenied" | "onChange"> & {
  focusTarget: number;
};

function RequestForm({ caseId, caseOpen, accessEpoch, onAccessDenied, onChange, focusTarget }: RequestFormProps) {
  const [choices, setChoices] = useState<ReachTarget[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [targetId, setTargetId] = useState("");
  const [profileId, setProfileId] = useState("");
  const [start, setStart] = useState("");
  const [end, setEnd] = useState("");
  const [reason, setReason] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [created, setCreated] = useState(false);
  const posting = useRef(false);
  const targetInput = useRef<HTMLSelectElement>(null);
  const accessDenied = useRef(onAccessDenied);
  accessDenied.current = onAccessDenied;

  useEffect(() => {
    if (!caseOpen) return;
    let active = true;
    setLoadError(null);
    setChoices(null);
    reachApi.listReachTargets(caseId).then((targets) => {
      if (active) setChoices(targets);
    }).catch((e: unknown) => {
      if (!active) return;
      if (e instanceof ApiError && (e.status === 403 || e.status === 404)) {
        setTargetId("");
        setProfileId("");
        setStart("");
        setEnd("");
        setReason("");
        accessDenied.current();
      }
      setLoadError(e instanceof Error ? e.message : "Could not load collection targets.");
    });
    return () => { active = false; };
  }, [caseId, caseOpen, attempt]);

  const requestable = (choices ?? []).filter((choice) => choice.can_request);
  const targets = [...new Map(requestable.map((choice) => [choice.target_id, choice])).values()];
  const profiles = requestable.filter((choice) => choice.target_id === targetId);
  const choice = profiles.find((profile) => profile.profile_id === profileId);
  const hasTargets = targets.length > 0;

  useEffect(() => {
    if (focusTarget && hasTargets) targetInput.current?.focus();
  }, [focusTarget, hasTargets]);

  const selectProfile = (profile: ReachTarget | undefined) => {
    setProfileId(profile?.profile_id ?? "");
    setStart(profile?.window_start ?? "");
    setEnd(profile?.window_end ?? "");
    setError(null);
    setCreated(false);
  };

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (posting.current || !caseOpen) return;
    setCreated(false);
    const result = validateReachProposal(choice, start, end, reason, new Date());
    if (!result.body) {
      setError(result.error);
      return;
    }

    posting.current = true;
    setSending(true);
    setError(null);
    try {
      const request = await reachApi.createReachRequest(caseId, result.body);
      onChange(request, accessEpoch);
      setReason("");
      setCreated(true);
    } catch (e) {
      setError(e instanceof Error ? e.message : "Could not request collection.");
    } finally {
      posting.current = false;
      setSending(false);
    }
  };

  if (!caseOpen) return <p className="muted">Collection requests are available while the case is open.</p>;
  if (loadError) return <ErrorLine message={loadError} onRetry={() => setAttempt((previous) => previous + 1)} />;
  if (!choices) return <Skeleton rows={3} />;
  if (!hasTargets) return <p className="muted">No target and profile are available to request. Ask the kit owner to register a collection target and delegate request access for this case.</p>;

  return (
    <form onSubmit={(event) => void submit(event)} aria-label="New collection request">
      <label>
        Target
        <select
          className="field"
          ref={targetInput}
          value={targetId}
          disabled={sending}
          onChange={(event) => {
            const id = event.target.value;
            setTargetId(id);
            const available = requestable.filter((target) => target.target_id === id);
            selectProfile(available.length === 1 ? available[0] : undefined);
          }}
        >
          <option value="">Choose a target</option>
          {targets.map((target) => {
            // A native option needs plain text and cannot contain escape-token elements.
            const label = showText(`${target.source} · ${target.target_id}`);
            return <option key={target.target_id} value={target.target_id}>{label}</option>;
          })}
        </select>
      </label>
      <label>
        Profile
        <select className="field" value={profileId} disabled={sending || !targetId} onChange={(event) => selectProfile(profiles.find((profile) => profile.profile_id === event.target.value))}>
          <option value="">Choose a profile</option>
          {profiles.map((profile) => {
            const label = showText(`${profile.profile_id} · ${profile.operation}`);
            return <option key={profile.profile_id} value={profile.profile_id}>{label}</option>;
          })}
        </select>
      </label>
      {choice && (
        <Section title="Approved window and limits">
          <Props>
            <ReachScopeDetails scope={choice} />
            <Prop name="Source owner"><Safe text={choice.source_owner} /></Prop>
            <Prop name="Expected coverage"><Safe text={choice.expected_coverage} /></Prop>
            <Prop name="Retention">{choice.retention_ns / 1e9} seconds</Prop>
            <ReachLimitsDetails limits={choice.limits} />
          </Props>
        </Section>
      )}
      <label>
        Window start (UTC, inclusive)
        <input className="field mono" type="text" placeholder="YYYY-MM-DDTHH:MM:SSZ" spellCheck={false} autoComplete="off" value={start} disabled={sending || !choice} onChange={(event) => setStart(event.target.value)} />
      </label>
      <label>
        Window end (UTC, exclusive)
        <input className="field mono" type="text" placeholder="YYYY-MM-DDTHH:MM:SSZ" spellCheck={false} autoComplete="off" value={end} disabled={sending || !choice} onChange={(event) => setEnd(event.target.value)} />
      </label>
      <label>
        Reason (optional, up to 1,000 UTF-8 bytes)
        <input className="field" type="text" value={reason} disabled={sending} onChange={(event) => setReason(event.target.value)} />
      </label>
      {error && <ErrorLine message={error} />}
      {created && <p role="status">Collection requested for a separate operator decision.</p>}
      <button type="submit" className="btn primary" disabled={sending || !choice}>{sending ? "Requesting…" : "Request collection"}</button>
    </form>
  );
}

export function GuidedCollection({ caseId, caseOpen, operatorId, requests, stale, reconnecting, fetchedAt, loadError, openRequestId, accessEpoch, previewGuard, onOpenRequest, onRefresh, onAccessDenied, onChange, onEvidence }: GuidedCollectionProps) {
  const now = useNow();
  const [focusTarget, setFocusTarget] = useState(0);
  const requestList = useRef<HTMLDetailsElement>(null);
  const requestDetail = useRef<HTMLElement>(null);
  const request = requests?.find((item) => item.id === openRequestId);

  return (
    <section className="inv" aria-label="Guided collection" id="guided-collection" tabIndex={-1}>
      <div className="inv-bar">
        <button type="button" className="btn primary" onClick={() => { onOpenRequest(null); setFocusTarget((count) => count + 1); }}>
          <Icon name="collection" size={14} /> New request
        </button>
        {stale && (
          <span className="stale-mark" role="status">
            <StatusPill compact info={{ tone: "wait", label: reconnecting ? "Reconnecting" : "Not refreshed" }} />
            <span className="muted small">{fetchedAt ? <>State as of <ReachTime iso={fetchedAt.toISOString()} /></> : "State not read yet"}</span>
          </span>
        )}
        {loadError && <ErrorLine message={loadError} onRetry={onRefresh} />}
      </div>
      {!requests && !loadError && <Skeleton rows={3} />}
      {requests?.length === 0 && <p className="muted">No collection requests are visible for this case.</p>}
      {!!requests?.length && (
        <details className="insp-section raw" ref={requestList}>
          <summary>
            <Icon name="chevronRight" size={12} />
            <h3>Collection requests</h3> <span className="muted small mono">{requests.length}</span>
          </summary>
          <ul className="runs" aria-label="Collection requests">
            {requests.map((item) => (
              <li key={item.id}>
                <button
                  type="button"
                  className={item.id === openRequestId ? "run-row selected" : "run-row"}
                  aria-current={item.id === openRequestId ? "true" : undefined}
                  onClick={() => {
                    setFocusTarget(0);
                    if (requestList.current) requestList.current.open = false;
                    onOpenRequest(item.id);
                    requestDetail.current?.focus();
                  }}
                >
                  <StatusPill compact info={reachTone(reachState(item, now))} />
                  <span className="run-row-main">
                    <Safe text={item.scope.source} max={80} />
                    <span className="muted small"><ReachTime iso={item.at} /></span>
                  </span>
                </button>
              </li>
            ))}
          </ul>
        </details>
      )}
      <section className="insp-section" aria-label="Collection request detail" tabIndex={-1} ref={requestDetail}>
        {request ? (
          <Suspense fallback={<Skeleton rows={3} />}>
            <ReachApproval
              key={`${accessEpoch}:${request.id}`}
              caseId={caseId}
              caseOpen={caseOpen}
              operatorId={operatorId}
              request={request}
              stale={stale}
              accessEpoch={accessEpoch}
              previewGuard={previewGuard}
              onRefresh={onRefresh}
              onChange={onChange}
              onEvidence={onEvidence}
            />
          </Suspense>
        ) : openRequestId ? (
          requests ? <p className="muted">This collection request is no longer available.</p> : <Skeleton rows={3} />
        ) : (
          <RequestForm key={`${caseId}:${accessEpoch}`} caseId={caseId} caseOpen={caseOpen} accessEpoch={accessEpoch} onAccessDenied={onAccessDenied} onChange={onChange} focusTarget={focusTarget} />
        )}
      </section>
    </section>
  );
}
