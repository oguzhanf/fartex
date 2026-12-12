/** Command palette items and their filter. Pure, so it can be tested. */

export const GROUP_ORDER = ["Go to", "Actions", "Cases", "Evidence", "Endpoints"] as const;
export type PaletteGroup = (typeof GROUP_ORDER)[number];

export interface PaletteItem {
  id: string;
  group: PaletteGroup;
  /** Text already passed through `showText`. */
  title: string;
  /** A short hint on the right: a key, a ref or a hash start. */
  hint?: string;
  /** Extra text to match from the start: hashes, refs, host names. Lower case. */
  keywords?: string[];
  run: () => void;
}

const MAX = 50;

function words(s: string): string[] {
  return s.toLowerCase().split(/[^\p{L}\p{N}]+/u).filter(Boolean);
}

/** Lower is better. -1 means no match. */
function scoreWord(item: PaletteItem, w: string): number {
  const title = item.title.toLowerCase();
  if (title.startsWith(w)) return 0;
  if (words(item.title).some((x) => x.startsWith(w))) return 1;
  if ((item.keywords ?? []).some((k) => k.toLowerCase().startsWith(w))) return 2;
  if (w.length >= 3 && title.includes(w)) return 3;
  return -1;
}

export function filterItems(items: readonly PaletteItem[], query: string, limit = MAX): PaletteItem[] {
  const q = query.trim().toLowerCase();
  const groupRank = (g: PaletteGroup) => GROUP_ORDER.indexOf(g);
  const indexed = items.map((item, i) => ({ item, i }));
  if (q === "") {
    return indexed
      .sort((a, b) => groupRank(a.item.group) - groupRank(b.item.group) || a.i - b.i)
      .slice(0, limit)
      .map((x) => x.item);
  }
  const ws = q.split(/\s+/);
  const scored: { item: PaletteItem; i: number; score: number }[] = [];
  for (const { item, i } of indexed) {
    let total = 0;
    let ok = true;
    for (const w of ws) {
      const s = scoreWord(item, w);
      if (s < 0) {
        ok = false;
        break;
      }
      total += s;
    }
    if (ok) scored.push({ item, i, score: total });
  }
  return scored
    .sort((a, b) => a.score - b.score || groupRank(a.item.group) - groupRank(b.item.group) || a.i - b.i)
    .slice(0, limit)
    .map((x) => x.item);
}
