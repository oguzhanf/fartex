/** A count of the cases by state, from the list that is already loaded. */
import type { CaseItem } from "./api";
import { caseTone, type Tone } from "./tone";

export interface CaseStateCount {
  status: string;
  label: string;
  tone: Tone;
  count: number;
}

export interface CaseSummary {
  total: number;
  states: CaseStateCount[];
  words: string;
}

const KNOWN = ["open", "contained", "closed"];

export function caseSummary(items: readonly CaseItem[]): CaseSummary {
  const counts = new Map<string, number>();
  for (const c of items) counts.set(c.status, (counts.get(c.status) ?? 0) + 1);
  const order = [...KNOWN.filter((s) => counts.has(s)), ...[...counts.keys()].filter((s) => !KNOWN.includes(s)).sort()];
  const states = order.map((status) => {
    const t = caseTone(status);
    return { status, label: t.label, tone: t.tone, count: counts.get(status) ?? 0 };
  });
  return { total: items.length, states, words: `${items.length} ${items.length === 1 ? "case" : "cases"}` };
}
