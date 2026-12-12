/** Paging of the two lists of `GET /entities/{id}`. The pure part. */

/** Add a page to the rows, keeping the first copy of a row that is there already (a new row can shift the pages). */
export function mergeById<T>(rows: readonly T[], page: readonly T[], key: (r: T) => string): T[] {
  const seen = new Set(rows.map(key));
  const out = rows.slice();
  for (const r of page) {
    const k = key(r);
    if (seen.has(k)) continue;
    seen.add(k);
    out.push(r);
  }
  return out;
}

/**
 * The line under a list: how many are shown of how many there are. The server counts the whole list (`total`);
 * what is loaded can be less. An empty string when all of it is shown.
 */
export function shownOfTotal(shown: number, total: number, noun: string): string {
  if (total <= shown) return "";
  return `Showing ${shown} of ${total} ${noun}.`;
}
