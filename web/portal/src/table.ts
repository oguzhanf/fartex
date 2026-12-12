/** Table helpers: sort, filter and the visible window of a long list. */

export type SortDir = "asc" | "desc";
export interface SortState {
  key: string;
  dir: SortDir;
}
export type SortValue = string | number | null | undefined;

/** Ascending, then descending, then no sort. Another column starts ascending. */
export function nextSort(cur: SortState | null, key: string): SortState | null {
  if (!cur || cur.key !== key) return { key, dir: "asc" };
  return cur.dir === "asc" ? { key, dir: "desc" } : null;
}

function compare(a: SortValue, b: SortValue): number {
  if (typeof a === "number" && typeof b === "number") return a - b;
  return String(a).localeCompare(String(b), "en", { sensitivity: "base", numeric: true });
}

const missing = (v: SortValue) => v === null || v === undefined || (typeof v === "number" && Number.isNaN(v));

/** A stable sort. Rows with no value go last in both directions. */
export function sortRows<T>(rows: readonly T[], value: (r: T) => SortValue, dir: SortDir | null): T[] {
  if (dir === null) return [...rows];
  const sign = dir === "asc" ? 1 : -1;
  return rows
    .map((r, i) => ({ r, i, v: value(r) }))
    .sort((a, b) => {
      const ma = missing(a.v);
      const mb = missing(b.v);
      if (ma || mb) return ma === mb ? a.i - b.i : ma ? 1 : -1;
      return sign * compare(a.v, b.v) || a.i - b.i;
    })
    .map((x) => x.r);
}

/** Keep rows whose text holds every typed word. The text is not a pattern. */
export function filterRows<T>(rows: T[], query: string, text: (r: T) => string): T[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (words.length === 0) return rows;
  return rows.filter((r) => {
    const s = text(r).toLowerCase();
    return words.every((w) => s.includes(w));
  });
}

export interface WindowArgs {
  scrollTop: number;
  viewHeight: number;
  rowHeight: number;
  total: number;
  overscan: number;
}

/** The rows to draw: those in view plus a few more on each side. */
export function windowRange({ scrollTop, viewHeight, rowHeight, total, overscan }: WindowArgs): { start: number; end: number } {
  const view = viewHeight > 0 ? viewHeight : 600;
  const first = Math.floor(Math.max(0, scrollTop) / rowHeight);
  const last = Math.ceil((Math.max(0, scrollTop) + view) / rowHeight);
  return {
    start: Math.max(0, Math.min(total, first - overscan)),
    end: Math.max(0, Math.min(total, last + overscan)),
  };
}

/** A column that can be dropped on a narrow table. */
export interface FitInput {
  key: string;
  /** The width that the column likes. */
  width: number;
  /** The least width that it can still be read at. */
  min: number;
  /** Higher stays longer. The column with the lowest priority goes first. */
  priority: number;
  /** The column takes the room that is left over, and is the one that shrinks first. The others keep their width when `min` is `width`. */
  grow?: boolean;
}

/**
 * Choose the columns that fit in `available` pixels, and their widths, so that a
 * table never needs a sideways scroll. A column first shrinks toward its minimum.
 * When even that is not enough the column with the lowest priority is dropped,
 * and a tie drops the one further right. The most important column always stays.
 */
export function fitColumns<T extends FitInput>(cols: readonly T[], available: number): (T & { width: number })[] {
  let kept = cols.map((c, i) => ({ c, i }));
  const minSum = () => kept.reduce((a, x) => a + x.c.min, 0);
  while (kept.length > 1 && minSum() > available) {
    let drop = 0;
    for (let k = 1; k < kept.length; k++) {
      const a = kept[k];
      const b = kept[drop];
      if (a.c.priority < b.c.priority || (a.c.priority === b.c.priority && a.i > b.i)) drop = k;
    }
    kept = kept.filter((_, k) => k !== drop);
  }
  const want = kept.reduce((a, x) => a + x.c.width, 0);
  const least = minSum();
  const shrink = want > available && want > least ? Math.min(1, (want - available) / (want - least)) : 0;
  const out = kept.map(({ c }) => ({ ...c, width: c.width - (c.width - c.min) * shrink }));
  // Room that is left over goes to the columns that grow, in equal parts.
  const spare = available - out.reduce((a, c) => a + c.width, 0);
  const growers = out.filter((c) => c.grow);
  if (spare > 0 && growers.length > 0) for (const c of growers) c.width += spare / growers.length;
  return out;
}
