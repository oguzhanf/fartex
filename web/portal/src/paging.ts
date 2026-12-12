/**
 * Read a list that the server gives in pages. Each page names the next one with an opaque cursor.
 * The walk publishes the rows after every page, so a table can fill in step by step, and it
 * never runs for ever: it stops at a repeated cursor and at a limit.
 */
export interface Page<T> {
  items: T[];
  next_cursor: string | null;
}

export interface PageOptions<T> {
  /** A stable id of a row. A row that comes twice is kept once: a new row can shift the pages while the walk runs. */
  key: (row: T) => string;
  /** Called with all rows so far after each page. */
  onPage?: (all: T[]) => void;
  maxPages?: number;
  maxItems?: number;
  /** Return true when nobody wants the result any more: the walk ends at once. */
  isStale?: () => boolean;
}

export interface PageResult<T> {
  items: T[];
  /** True when the walk stopped at a limit and the server has more. */
  more: boolean;
  stale: boolean;
}

export async function loadAllPages<T>(fetchPage: (cursor: string | null) => Promise<Page<T>>, o: PageOptions<T>): Promise<PageResult<T>> {
  const maxPages = o.maxPages ?? 500;
  const maxItems = o.maxItems ?? Number.POSITIVE_INFINITY;
  const seen = new Set<string>();
  const cursors = new Set<string>();
  const all: T[] = [];
  let cursor: string | null = null;
  for (let page = 0; ; page++) {
    const r: Page<T> = await fetchPage(cursor);
    if (o.isStale?.()) return { items: all, more: false, stale: true };
    for (const row of r.items) {
      const k = o.key(row);
      if (seen.has(k)) continue;
      seen.add(k);
      all.push(row);
    }
    const capped = all.length > maxItems;
    if (capped) all.length = maxItems;
    o.onPage?.(all.slice());
    if (o.isStale?.()) return { items: all, more: false, stale: true };
    const next = r.next_cursor;
    if (next === null || next === undefined) return { items: all, more: false, stale: false };
    if (cursors.has(next)) return { items: all, more: false, stale: false };
    if (capped || all.length >= maxItems || page + 1 >= maxPages) return { items: all, more: true, stale: false };
    cursors.add(next);
    cursor = next;
  }
}
