import type { DisplayText, EventClock, EventRecord } from "../analysisApi";
import { useEffect, useRef, type ReactNode } from "react";
import { Parts, Shown } from "../Shown";
import { StatusPill } from "../StatusPill";
import { formatBytes, partsToText, showParts, showText, type TextPart } from "../text";
import { ErrorLine, IconButton, Safe, Skeleton, useNow } from "../ui";
import { Section } from "../uiWork";
import { analysisErrorText } from "./AnalysisProgress";
import { clockFacts, utcText } from "./eventChronology";
import { Prop, Props } from "./inspectorParts";
import { waitingToRetry, type EventSearchState } from "./useEventSearch";

export function projectedParts(value: DisplayText | undefined, max: number) {
  const parts: TextPart[] = [];
  let remaining = max;
  let truncated = value?.truncated ?? false;
  for (const part of value?.parts ?? []) {
    if (remaining === 0) {
      truncated = true;
      break;
    }
    if ("esc" in part && /^U\+[0-9A-F]{4,6}$/.test(part.esc)) {
      parts.push(part);
      remaining -= 1;
      continue;
    }
    let plain = "";
    const raw = "esc" in part ? part.esc : part.text;
    for (const ch of raw) {
      if (remaining === 0) {
        truncated = true;
        break;
      }
      plain += ch;
      remaining -= 1;
    }
    parts.push(...showParts(plain));
  }
  return { parts, truncated };
}

export function EventText({ value, max = 4096 }: { value?: DisplayText; max?: number }) {
  const { parts, truncated } = projectedParts(value, max);
  return (
    <bdi title={showText(partsToText(parts), 512) || undefined}>
      {parts.length > 0 ? <Parts parts={parts} /> : <span className="muted">—</span>}
      {truncated && <span className="muted" aria-label="Text truncated">{max < 512 ? "…" : " (Text truncated)"}</span>}
    </bdi>
  );
}

export function ClockDetails({ time }: { time: EventClock }) {
  const facts = clockFacts(time);
  return (
    <Section title="Clock">
      <Props>
        <Prop name="Clock state">
          <StatusPill info={facts.kind === "exact" ? { tone: "ok", label: "Bounded time" } : {
            tone: "wait", label: facts.kind === "unknown" ? "Unknown time" : "Clock uncertain",
          }} />
        </Prop>
        <Prop name="Estimate"><span className="mono">{facts.estimate ?? "Estimate unavailable"}</span></Prop>
        <Prop name="Earliest bound"><span className="mono">{facts.earliest ?? "Earliest bound unavailable"}</span></Prop>
        <Prop name="Latest bound"><span className="mono">{facts.latest ?? "Latest bound unavailable"}</span></Prop>
        <Prop name="Claimed time"><EventText value={time.claimed} /></Prop>
        <Prop name="Claimed zone or offset"><EventText value={time.zone} /></Prop>
        <Prop name="Clock basis"><EventText value={time.basis} /></Prop>
        <Prop name="Precision"><span className="mono">{Number.isSafeInteger(time.precision_ns) && time.precision_ns > 0 ? `${time.precision_ns} ns` : "Unavailable"}</span></Prop>
        <Prop name="Observed"><span className="mono">{utcText(time.observed_at) ?? "Unavailable"}</span></Prop>
        <Prop name="Ingested"><span className="mono">{utcText(time.ingested_at) ?? "Unavailable"}</span></Prop>
      </Props>
    </Section>
  );
}

const UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

export function canPivotEvidence(event: EventRecord, caseId: string): boolean {
  return event.ref.case_id === caseId && UUID.test(event.ref.evidence_id);
}

export function EventDetails({ event, caseId, onEvidence }: { event: EventRecord; caseId: string; onEvidence: (id: string) => void }) {
  return (
    <>
      <Section title="Properties">
        <Props>
          <Prop name="Event ID"><Safe className="mono" text={event.id} /></Prop>
          <Prop name="Source"><EventText value={event.source_id} /></Prop>
          <Prop name="OCSF class"><span className="mono">{Number.isSafeInteger(event.class_uid) ? event.class_uid : "Unavailable"}</span></Prop>
          <Prop name="Parser version"><Safe text={event.parser_version} /></Prop>
          <Prop name="Schema version"><Safe text={event.schema_version} /></Prop>
          <Prop name="Mapping version"><Safe text={event.mapping_version} /></Prop>
        </Props>
      </Section>
      <ClockDetails time={event.time} />
      <Section title="Evidence" actions={canPivotEvidence(event, caseId) && (
        <button type="button" className="btn small" onClick={() => onEvidence(event.ref.evidence_id)}>Open evidence</button>
      )}>
        <Props>
          <Prop name="Evidence ID"><Safe className="mono" text={event.ref.evidence_id} /></Prop>
          <Prop name="Original format"><Safe text={event.ref.format} /></Prop>
          <Prop name="Original size"><span className="mono">{Number.isSafeInteger(event.ref.size) ? formatBytes(event.ref.size) : "Unavailable"}</span></Prop>
          <Prop name="SHA-256"><Safe className="mono" text={event.ref.sha256} /></Prop>
          <Prop name="Record locator"><Safe className="mono" text={event.ref.locator} /></Prop>
        </Props>
      </Section>
      <Section title="Event fields">
        {event.fields_truncated && <p className="muted small" role="status">Fields truncated · More fields in the original evidence.</p>}
        <Props>
          {Object.entries(event.fields).map(([name, value], i) => (
            <Field key={i} name={<Shown text={name} max={256} />} value={value} />
          ))}
          {event.other_fields?.map(({ name, value }, i) => <Field key={i} name={<EventText value={name} max={256} />} value={value} />)}
        </Props>
      </Section>
      {event.ocsf && <details className="insp-section raw">
        <summary>Normalized OCSF</summary>
        <pre className="raw-block mono"><EventText value={event.ocsf} /></pre>
      </details>}
    </>
  );
}

function Field({ name, value }: { name: ReactNode; value: DisplayText }) {
  return <><dt><bdi>{name}</bdi></dt><dd><EventText value={value} /></dd></>;
}

export default function EventInspector({ detail, caseId, onClose, onEvidence, onRetry }: {
  detail: NonNullable<EventSearchState["detail"]>; caseId: string;
  onClose: () => void; onEvidence: (id: string) => void; onRetry: (id: string) => Promise<void>;
}) {
  const now = useNow();
  const inspector = useRef<HTMLElement>(null);
  useEffect(() => {
    inspector.current?.querySelector("button")?.focus();
  }, [detail.id]);
  return (
    <aside ref={inspector} className="analysis-inspector" aria-label="Event inspector" onKeyDown={(e) => {
      if (e.key === "Escape") { e.stopPropagation(); onClose(); }
    }}>
      <div className="insp-head">
        <div className="insp-kind"><h2>Event record</h2><span className="grow" />
          <IconButton icon="close" label="Close event inspector" onClick={onClose} />
        </div>
      </div>
      <div className="insp-body">
        {detail.event ? <EventDetails event={detail.event} caseId={caseId} onEvidence={onEvidence} />
          : detail.error ? <ErrorLine message={analysisErrorText(detail.error, now)} onRetry={
            waitingToRetry(detail.error, now.getTime()) ? undefined : () => { void onRetry(detail.id); }
          } /> : <div role="status"><span className="muted">Loading event record…</span><Skeleton rows={3} /></div>}
      </div>
    </aside>
  );
}
