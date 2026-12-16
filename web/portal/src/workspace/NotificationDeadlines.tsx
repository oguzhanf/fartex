import { Safe } from "../ui";
import { Section } from "../uiWork";
import { formatUtc } from "../text";
import type { DeadlineView } from "./briefApi";
import { Badge, BriefHead, BriefList, Id, words } from "./BriefParts";
import { Prop, Props, Raw } from "./inspectorParts";

// Urgency comes from the snapshot. Never promote estimates to overdue using the browser clock.
function rank(state: string) {
  switch (state) {
    case "overdue": return 0;
    case "due": return 1;
    case "date_only": case "estimate": return 2;
    case "fulfilled": case "does_not_apply": case "exception": return 4;
    default: return 3;
  }
}

function firstDue(d: DeadlineView) {
  const value = Date.parse(d.due_date || d.due.earliest || d.latest_due_date || d.due.latest || "");
  return Number.isFinite(value) ? value : Infinity;
}

export function byUrgency(a: DeadlineView, b: DeadlineView) {
  return rank(a.state) - rank(b.state) || firstDue(a) - firstDue(b) || 0;
}

function dueText(d: DeadlineView, compact = false) {
  const { earliest, latest, zone } = d.due;
  const bounds = (a: string, b: string) => {
    const shorten = (value: string) => compact ? value.replace(/( \d\d:\d\d):00(?= UTC|$)/, "$1") : value;
    if (a === b) return compact ? shorten(a) : "Due " + a;
    const end = a.slice(0, 11) === b.slice(0, 11) && b.length > 11 ? b.slice(11) : b;
    return compact ? shorten(a) + "–" + shorten(" " + end).trim() : "Due between " + a + " and " + end;
  };
  if (d.due_date || d.latest_due_date) return bounds(d.due_date || d.latest_due_date!, d.latest_due_date || d.due_date!);
  if (!earliest && !latest) return compact ? "Undetermined" : "Due time not yet determined";
  // Preserve the supplied instants across daylight saving changes. An invalid zone
  // must never silently switch to the workstation's local time.
  let format = formatUtc;
  if (zone) {
    try {
      const local = new Intl.DateTimeFormat("sv-SE", { timeZone: zone, dateStyle: "short", timeStyle: "medium", hourCycle: "h23" });
      format = value => Number.isFinite(Date.parse(value)) ? local.format(new Date(value)) : "Unknown";
    } catch { /* Keep the explicit UTC suffix. */ }
  }
  if (!earliest) return "Latest possible time " + format(latest!);
  if (!latest) return "Earliest possible time " + format(earliest);
  return bounds(format(earliest), format(latest));
}

export function NotificationDeadlines({ deadlines }: { deadlines: readonly DeadlineView[] }) {
  return <>
    <p className="brief-notice">This tracking aid provides no legal advice and does not submit notices.</p>
    <BriefList page="deadlines" rows={[...deadlines].sort(byUrgency)} rowKey={d => d.id}
      text={d => [words(d.rule.id), words(d.state), words(d.reason_code), dueText(d), d.due.zone].join(" ")}
      columns={[
        { key: "state", header: "Status", width: 142, render: d => <Badge code={d.state} /> },
        { key: "rule", header: "Notice", width: 192, min: 110, grow: true, render: d => <Safe text={words(d.rule.id)} /> },
        { key: "due", header: "Due", width: 236, min: 196, priority: 4, render: d => <strong><Safe text={dueText(d, true)} /></strong> },
        { key: "zone", header: "Zone", width: 152, priority: 3, render: d => <Safe text={d.due.zone || "Unknown"} /> },
      ]}>
      {d => <>
        <BriefHead kind="Notification deadline" name={words(d.rule.id)}>
          <Badge code={d.state} />
          {d.state === "overdue" && <strong className="bad-text">The deadline has passed.</strong>}
        </BriefHead>
        <div className="brief-body">
          <Section title="Due">
            <p className="brief-due"><Safe text={dueText(d)} /></p>
            <p><Safe text={d.due.zone || "Time zone unknown"} /> · <Safe text={d.due.original_offset || "Offset unknown"} /></p>
            <p className="muted">{d.due_date || d.latest_due_date ? "Date only. The cutoff time is unknown." :
              <Safe text={words(d.due.precision || "unknown")} />}</p>
          </Section>
          <Section title="Assessment">
            {d.reason_code && !(d.state === "overdue" && d.reason_code === "deadline_elapsed") &&
              <p><Safe text={words(d.reason_code)} /></p>}
            {d.supersedes_id && <p>Changed due assessment</p>}
            <Props>
              <Prop name="Decision"><Id name="decision" value={d.decision_id} /></Prop>
              {d.trigger_id && <Prop name="Trigger"><Id name="trigger" value={d.trigger_id} /></Prop>}
              {d.supersedes_id && <Prop name="Supersedes"><Id name="prior deadline" value={d.supersedes_id} /></Prop>}
            </Props>
          </Section>
          <Raw full value={d} />
        </div>
      </>}
    </BriefList>
  </>;
}
