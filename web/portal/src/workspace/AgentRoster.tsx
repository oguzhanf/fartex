import { useEffect, useRef, useState } from "react";
import { citationTarget } from "../investigations";
import { StatusPill } from "../StatusPill";
import { formatUtc } from "../text";
import { createRefetcher, type Refetcher } from "../throttle";
import { Safe, Skeleton } from "../ui";
import { Prop, Props } from "./inspectorParts";
import { useInvestigator } from "./investigatorContext";
import { createRosterApi, type AgentAction, type AgentRow } from "./rosterApi";
import "./briefs.css";

const api = createRosterApi();
const roles = { lead: "Lead", analysis: "Analysis", bulk_extraction: "Bulk extraction" };
const providers = { openai_compatible: "OpenAI-compatible", anthropic: "Anthropic" };
const objectives = { triage: "Triage", identity: "Identity", chronology: "Chronology" };
const statuses = {
  running: "Running", queued: "Queued", done: "Complete", stopped: "Stopped", paused: "Paused",
  expired: "Expired", redirected: "Redirected", superseded: "Superseded",
};
const outcomes = {
  gaps_recorded: "Gaps recorded", visibility_gap: "Visibility gap", custody_checked: "Custody checked",
  preservation_gap: "Preservation gap", identity_reviewed: "Identity reviewed", identity_uncertain: "Identity uncertain",
  chronology_reviewed: "Chronology reviewed", clock_uncertain: "Clock uncertain", reviews_joined: "Reviews combined",
  review_blocked: "Review blocked", citations_checked: "Citations checked", evidence_gap: "Evidence gap",
  recommendation_pending: "Recommendation pending", human_decision: "Analyst decision needed",
  handoff_ready: "Handoff ready", verify_response_and_recovery: "Verify response and recovery",
};
const reasons = {
  refusal: "Request declined", unavailable: "Service unavailable", timeout: "Time limit reached",
  throttled: "Rate limit reached", authentication: "Authentication failed", malformed: "Invalid response",
  unsupported: "Unsupported request", cancelled: "Cancelled", budget: "Budget reached", policy: "Policy restriction",
  unknown: "Unknown reason", fallback_complete: "Fallback complete",
};
function label(map: Record<string, string>, code: string) {
  return Object.hasOwn(map, code) ? map[code] : "Not recorded";
}

function AgentStatus({ row }: { row: AgentRow }) {
  const tone = row.status === "done" ? "ok" : row.status === "running" ? "active" :
    row.status === "paused" || row.status === "expired" ? "wait" : "neutral";
  return <StatusPill compact info={{ tone, label: label(statuses, row.status) }} />;
}

type DetailProps = { row: AgentRow; act: (action: AgentAction) => void; busy?: boolean };

export function AgentDetails({ row, act, busy }: DetailProps) {
  const { openItem } = useInvestigator();
  const fallback = row.role === "lead" && row.predecessor_id && row.root_id !== row.id;
  const active = row.status === "running" || row.status === "queued";
  const redirect = active && !fallback && Object.hasOwn(objectives, row.objective) && row.revision;
  return <aside className="brief-inspector" aria-label="Agent details">
    <div className="roster-details">
      <div className="brief-body">
        <h3>{label(objectives, row.objective)} · {label(roles, row.role)}</h3>
        {row.handoff && <p className="brief-line">
          {row.handoff.next_action === "review" && <StatusPill compact info={{ tone: "wait", label: "Needs review" }} />}
          {label(reasons, row.handoff.reason)}
          {row.handoff.blocked_at && <> · {formatUtc(row.handoff.blocked_at)}</>}
          {row.handoff.retry_eligible && " · Eligible for retry"}
        </p>}
        <Props>
          <Prop name="Status"><AgentStatus row={row} /></Prop>
          <Prop name="Why"><Safe text={row.why || "Not recorded"} max={360} /></Prop>
          <Prop name="Work found">{label(outcomes, row.found)}</Prop>
          <Prop name="Served by">
            {row.provider && row.model ? <>{label(providers, row.provider)} · <Safe text={row.model} max={120} /></> : "Not recorded"}
          </Prop>
          <Prop name="Qualification">{row.qualification === "replay" ? "Replay only" : "Unverified"}</Prop>
          <Prop name="Usage">{row.tokens_in + row.tokens_out} tokens · {row.attempts} {row.attempts === 1 ? "attempt" : "attempts"}</Prop>
          <Prop name="Deadline">{row.deadline ? formatUtc(row.deadline) : "Not recorded"}</Prop>
        </Props>
        <div className="brief-line">
          {row.citations.map((citation, index) => {
            const target = citationTarget(citation);
            const text = <Safe text={citation.label} max={96} />;
            return "open" in target
              ? <button type="button" key={index} className="linkish" onClick={() => openItem(target.open)}>
                {citation.kind === "evidence" ? "Open evidence" : "Open citation"} · {text}
              </button>
              : <span key={index} className="muted">Unavailable · {text}</span>;
          })}
        </div>
        {redirect && <p className="muted small">Redirect starts a new branch at this step with the same scope and remaining budget.</p>}
      </div>
      {active && <div className="brief-commands">
        <button type="button" className="btn" disabled={busy} onClick={() => act("stop")}>
          {row.id === row.root_id ? "Stop tree" : "Stop agent"}
        </button>
        {redirect && <button type="button" className="btn" disabled={busy} onClick={() => act("redirect")}>Redirect</button>}
      </div>}
    </div>
  </aside>;
}

type RosterProps = { caseId: string; stamp: number; onChange: () => void };

export default function AgentRoster({ caseId, stamp, onChange }: RosterProps) {
  const [page, setPage] = useState<Awaited<ReturnType<typeof api.list>> | null>();
  const [chosen, choose] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const refresh = useRef<Refetcher | null>(null);
  const sending = useRef(false);
  const generation = useRef(0);

  useEffect(() => {
    const job = createRefetcher(async () => {
      const ticket = generation.current;
      const stale = () => generation.current !== ticket;
      const result = await api.list(caseId, stale).catch(() => null);
      if (!stale()) {
        setPage(result);
        choose(id => result?.items.some(row => row.id === id) ? id : undefined);
      }
    }, { minGapMs: 700 });
    refresh.current = job;
    return () => {
      generation.current++;
      job.cancel();
      refresh.current = null;
    };
  }, [caseId]);
  useEffect(() => refresh.current?.request(), [stamp]);

  async function submit(row: AgentRow, action: AgentAction) {
    if (sending.current) return;
    sending.current = true;
    setBusy(true);
    setFailed(false);
    generation.current++;
    setPage(undefined);
    try {
      await api.act(row, action);
      onChange();
    } catch {
      setFailed(true);
    } finally {
      generation.current++;
      sending.current = false;
      setBusy(false);
      refresh.current?.request();
    }
  }

  const rows = page?.items ?? [];
  const selected = rows.find(row => row.id === chosen);
  const numbers = new Map(rows.map((row, index) => [row.id, index + 1]));
  return <section className="briefs-panel roster" aria-label="Agent roster">
    {failed && <p className="brief-notice" role="alert">Change unconfirmed. Check the latest roster before trying again.</p>}
    {busy || page === undefined ? <Skeleton rows={3} /> :
      page === null ? <div className="brief-header"><p>Roster unavailable.</p>
        <button type="button" className="btn" onClick={() => refresh.current?.request()}>Retry</button></div> :
      !rows.length ? <p className="brief-notice">No agents in this case.</p> :
      <div className="brief-split">
        <div className="inv-scroll">
          {page.more && <p className="brief-notice">Showing the first {rows.length} agents.</p>}
          {rows.map((row, i) => <button type="button" key={row.id} aria-pressed={chosen === row.id}
            className={chosen === row.id ? "run-row selected" : "run-row"} onClick={() => choose(row.id)}>
            <span className="run-row-main">
              <strong>{i + 1} · {label(objectives, row.objective)}</strong>
              <span className="muted small">{label(roles, row.role)}
                {row.parent_id && <> · Child of {numbers.get(row.parent_id) ?? "earlier agent"}</>}
                {row.predecessor_id && <> · Follows {numbers.get(row.predecessor_id) ?? "earlier segment"}</>}
              </span>
            </span>
            <span className="grow" />
            {row.handoff?.next_action === "review" && <strong className="roster-review">Needs review</strong>}
            <AgentStatus row={row} />
          </button>)}
        </div>
        {selected ? <AgentDetails key={selected.id} row={selected} busy={busy} act={action => void submit(selected, action)} />
          : <aside className="brief-inspector"><p className="brief-notice">Select an agent to inspect its work and controls.</p></aside>}
      </div>}
  </section>;
}
