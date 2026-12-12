import { describe, expect, it } from "vitest";
import { loadAllPages, type Page } from "./paging";

interface Row {
  id: string;
}
const rows = (...ids: string[]): Row[] => ids.map((id) => ({ id }));
const key = (r: Row) => r.id;

/** A server with pages of the given rows; `next` is the cursor of the following page. */
function server(pages: Row[][]) {
  const calls: (string | null)[] = [];
  const fetchPage = async (cursor: string | null): Promise<Page<Row>> => {
    calls.push(cursor);
    const i = cursor === null ? 0 : Number(cursor);
    return { items: pages[i], next_cursor: i + 1 < pages.length ? String(i + 1) : null };
  };
  return { fetchPage, calls };
}

describe("loadAllPages", () => {
  it("follows next_cursor until it is null and returns every row in order", async () => {
    const s = server([rows("a", "b"), rows("c"), rows("d", "e")]);
    const out = await loadAllPages(s.fetchPage, { key });
    expect(out.items.map(key)).toEqual(["a", "b", "c", "d", "e"]);
    expect(out.more).toBe(false);
    expect(s.calls).toEqual([null, "1", "2"]);
  });

  it("publishes the rows so far after each page, so a table can fill in step by step", async () => {
    const s = server([rows("a"), rows("b"), rows("c")]);
    const seen: string[][] = [];
    await loadAllPages(s.fetchPage, { key, onPage: (all) => seen.push(all.map(key)) });
    expect(seen).toEqual([["a"], ["a", "b"], ["a", "b", "c"]]);
  });

  it("drops a row that comes twice, because a new row can shift the pages while the walk runs", async () => {
    const s = server([rows("a", "b"), rows("b", "c")]);
    const out = await loadAllPages(s.fetchPage, { key });
    expect(out.items.map(key)).toEqual(["a", "b", "c"]);
  });

  it("stops when a cursor repeats, so a faulty server cannot make an endless loop", async () => {
    const calls: (string | null)[] = [];
    const fetchPage = async (cursor: string | null): Promise<Page<Row>> => {
      calls.push(cursor);
      return { items: rows(`r${calls.length}`), next_cursor: "same" };
    };
    const out = await loadAllPages(fetchPage, { key });
    expect(calls).toEqual([null, "same"]);
    expect(out.items).toHaveLength(2);
    expect(out.more).toBe(false);
  });

  it("stops at maxPages and says there is more", async () => {
    const s = server([rows("a"), rows("b"), rows("c"), rows("d")]);
    const out = await loadAllPages(s.fetchPage, { key, maxPages: 2 });
    expect(out.items.map(key)).toEqual(["a", "b"]);
    expect(out.more).toBe(true);
  });

  it("stops at maxItems and says there is more", async () => {
    const s = server([rows("a", "b"), rows("c", "d"), rows("e")]);
    const out = await loadAllPages(s.fetchPage, { key, maxItems: 3 });
    expect(out.items.map(key)).toEqual(["a", "b", "c"]);
    expect(out.more).toBe(true);
  });

  it("stops quietly when the caller no longer wants the result", async () => {
    const s = server([rows("a"), rows("b"), rows("c")]);
    let stale = false;
    const out = await loadAllPages(s.fetchPage, {
      key,
      isStale: () => stale,
      onPage: (all) => {
        if (all.length === 1) stale = true;
      },
    });
    expect(s.calls).toEqual([null]);
    expect(out.stale).toBe(true);
  });

  it("passes an error to the caller, with the rows that arrived before it", async () => {
    let n = 0;
    const fetchPage = async (): Promise<Page<Row>> => {
      n += 1;
      if (n === 2) throw new Error("boom");
      return { items: rows(`r${n}`), next_cursor: "x" + n };
    };
    const seen: string[][] = [];
    await expect(loadAllPages(fetchPage, { key, onPage: (a) => seen.push(a.map(key)) })).rejects.toThrow("boom");
    expect(seen).toEqual([["r1"]]);
  });
});
