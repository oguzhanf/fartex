import type { EventClock, EventRecord } from "../analysisApi";

const RFC3339 = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/;

/** Preserve the wire precision when normalizing an explicit offset to UTC. */
function instant(value: string | null): string | null {
  const match = value?.match(RFC3339);
  if (!match) return null;
  const ms = Date.parse(match[1] + match[3]);
  if (!Number.isFinite(ms)) return null;
  return new Date(ms).toISOString().slice(0, -5) + "." + (match[2] ?? "").padEnd(9, "0");
}

function display(value: string | null): string | null {
  return value === null ? null : value.replace("T", " ").replace(/\.?0+$/, "") + " UTC";
}

export function utcText(value: string | null): string | null {
  return display(instant(value));
}

function bounds(clock: EventClock) {
  const earliest = instant(clock.earliest_utc);
  const latest = instant(clock.latest_utc);
  const estimate = instant(clock.best_utc);
  const known = !clock.unknown && earliest !== null && latest !== null && earliest <= latest &&
    (estimate === null || (earliest <= estimate && estimate <= latest));
  return { earliest, latest, estimate, known };
}

export function clockFacts(clock: EventClock) {
  const { earliest, latest, estimate, known } = bounds(clock);
  const kind = !known ? "unknown" : earliest === latest && estimate === earliest ? "exact" : "uncertain";
  return { kind, earliest: display(earliest), latest: display(latest), estimate: display(estimate) };
}

export interface ChronologyRow {
  event: EventRecord;
  group: number | null;
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

/** Build connected groups of inclusive ranges over all loaded pages. */
export function chronology(events: EventRecord[]): ChronologyRow[] {
  const unknown: EventRecord[] = [];
  const known = events.flatMap((event) => {
    const { earliest, latest, estimate, known } = bounds(event.time);
    if (!known || earliest === null || latest === null) {
      unknown.push(event);
      return [];
    }
    return [{ event, earliest, latest, order: estimate ?? earliest }];
  });
  known.sort((a, b) => compare(a.earliest, b.earliest) || compare(a.event.id, b.event.id));
  const rows: ChronologyRow[] = [];
  let group = 0;
  for (let start = 0; start < known.length;) {
    let end = start + 1;
    let latest = known[start].latest;
    while (end < known.length && known[end].earliest <= latest) {
      if (known[end].latest > latest) latest = known[end].latest;
      end += 1;
    }
    const members = known.slice(start, end).sort((a, b) => compare(a.order, b.order) || compare(a.event.id, b.event.id));
    const label = members.length > 1 ? ++group : null;
    for (const { event } of members) rows.push({ event, group: label });
    start = end;
  }
  unknown.sort((a, b) => compare(a.id, b.id));
  for (const event of unknown) rows.push({ event, group: null });
  return rows;
}
