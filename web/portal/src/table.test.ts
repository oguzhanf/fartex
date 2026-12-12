import { describe, expect, it } from "vitest";
import { filterRows, fitColumns, nextSort, sortRows, windowRange } from "./table";

interface Row {
  name: string;
  size: number;
}
const rows: Row[] = [
  { name: "b.log", size: 20 },
  { name: "a.log", size: 5 },
  { name: "C.log", size: 20 },
  { name: "d.log", size: 1 },
];

describe("sortRows", () => {
  it("keeps the order when there is no sort", () => {
    expect(sortRows(rows, (r) => r.name, null).map((r) => r.name)).toEqual(["b.log", "a.log", "C.log", "d.log"]);
  });
  it("sorts text without regard to case, and numbers by value", () => {
    expect(sortRows(rows, (r) => r.name, "asc").map((r) => r.name)).toEqual(["a.log", "b.log", "C.log", "d.log"]);
    expect(sortRows(rows, (r) => r.size, "desc").map((r) => r.size)).toEqual([20, 20, 5, 1]);
  });
  it("is stable for equal values", () => {
    expect(sortRows(rows, (r) => r.size, "desc").map((r) => r.name)).toEqual(["b.log", "C.log", "a.log", "d.log"]);
  });
  it("puts missing values last in both directions", () => {
    const withGap = [{ name: "x", size: 1 }, { name: "y", size: NaN }, { name: "z", size: 3 }];
    expect(sortRows(withGap, (r) => (Number.isNaN(r.size) ? null : r.size), "asc").map((r) => r.name)).toEqual(["x", "z", "y"]);
    expect(sortRows(withGap, (r) => (Number.isNaN(r.size) ? null : r.size), "desc").map((r) => r.name)).toEqual(["z", "x", "y"]);
  });
  it("does not change the input", () => {
    const copy = [...rows];
    sortRows(rows, (r) => r.size, "asc");
    expect(rows).toEqual(copy);
  });
});

describe("nextSort", () => {
  it("cycles ascending, descending, none, and starts again on another column", () => {
    expect(nextSort({ key: "a", dir: "asc" }, "a")).toEqual({ key: "a", dir: "desc" });
    expect(nextSort({ key: "a", dir: "desc" }, "a")).toBeNull();
    expect(nextSort(null, "a")).toEqual({ key: "a", dir: "asc" });
    expect(nextSort({ key: "a", dir: "desc" }, "b")).toEqual({ key: "b", dir: "asc" });
  });
});

describe("filterRows", () => {
  it("keeps rows whose text contains every word, ignoring case", () => {
    expect(filterRows(rows, "LOG a", (r) => r.name).map((r) => r.name)).toEqual(["a.log"]);
    expect(filterRows(rows, "", (r) => r.name)).toBe(rows);
    expect(filterRows(rows, "  ", (r) => r.name)).toBe(rows);
  });
  it("takes the text as text, not a pattern", () => {
    expect(filterRows(rows, ".*", (r) => r.name)).toEqual([]);
    expect(filterRows(rows, "[", (r) => r.name)).toEqual([]);
  });
});

describe("windowRange", () => {
  it("shows the rows in view and a few more", () => {
    expect(windowRange({ scrollTop: 0, viewHeight: 300, rowHeight: 30, total: 1000, overscan: 5 })).toEqual({ start: 0, end: 15 });
    expect(windowRange({ scrollTop: 3000, viewHeight: 300, rowHeight: 30, total: 1000, overscan: 5 })).toEqual({ start: 95, end: 115 });
  });
  it("stays inside the list", () => {
    expect(windowRange({ scrollTop: 29900, viewHeight: 300, rowHeight: 30, total: 1000, overscan: 5 }).end).toBe(1000);
    expect(windowRange({ scrollTop: 0, viewHeight: 300, rowHeight: 30, total: 3, overscan: 5 })).toEqual({ start: 0, end: 3 });
    expect(windowRange({ scrollTop: 0, viewHeight: 300, rowHeight: 30, total: 0, overscan: 5 })).toEqual({ start: 0, end: 0 });
  });
  it("copes with a view that has no height yet", () => {
    const r = windowRange({ scrollTop: 0, viewHeight: 0, rowHeight: 30, total: 100, overscan: 5 });
    expect(r.end).toBeGreaterThan(0);
  });
});

describe("fitColumns", () => {
  const cols = [
    { key: "name", width: 220, min: 140, priority: 10 },
    { key: "kind", width: 70, min: 60, priority: 2 },
    { key: "size", width: 90, min: 70, priority: 6 },
    { key: "hash", width: 210, min: 160, priority: 8 },
    { key: "source", width: 200, min: 140, priority: 4 },
    { key: "added", width: 170, min: 130, priority: 3 },
  ];
  const keys = (r: { key: string }[]) => r.map((c) => c.key);

  it("keeps every column and its width when there is room", () => {
    const r = fitColumns(cols, 2000);
    expect(keys(r)).toEqual(["name", "kind", "size", "hash", "source", "added"]);
    expect(r.map((c) => c.width)).toEqual([220, 70, 90, 210, 200, 170]);
  });
  it("shrinks widths toward their minimum before it drops a column", () => {
    const total = 220 + 70 + 90 + 210 + 200 + 170;
    const r = fitColumns(cols, total - 100);
    expect(r).toHaveLength(6);
    expect(r.reduce((a, c) => a + c.width, 0)).toBeCloseTo(total - 100);
    for (const c of r) expect(c.width).toBeGreaterThanOrEqual(cols.find((x) => x.key === c.key)!.min - 1e-9);
  });
  it("drops the lowest priority column first, then the next", () => {
    const minSum = cols.reduce((a, c) => a + c.min, 0);
    expect(keys(fitColumns(cols, minSum - 1))).toEqual(["name", "size", "hash", "source", "added"]);
    expect(keys(fitColumns(cols, minSum - 1 - 130 + 1))).toEqual(["name", "size", "hash", "source"]);
    expect(keys(fitColumns(cols, 140 + 70 + 160 + 1))).toEqual(["name", "size", "hash"]);
    expect(keys(fitColumns(cols, 140 + 160 + 1))).toEqual(["name", "hash"]);
  });
  it("never gives a table of no columns, and the last one left is the most important", () => {
    expect(keys(fitColumns(cols, 10))).toEqual(["name"]);
    expect(keys(fitColumns(cols, 0))).toEqual(["name"]);
  });
  it("keeps the order of the columns as they were given", () => {
    const r = fitColumns(cols, 500);
    const order = cols.map((c) => c.key);
    const idx = keys(r).map((k) => order.indexOf(k));
    expect([...idx].sort((a, b) => a - b)).toEqual(idx);
  });
  it("breaks a tie by dropping the column further right first", () => {
    const tie = [
      { key: "a", width: 100, min: 100, priority: 5 },
      { key: "b", width: 100, min: 100, priority: 5 },
      { key: "c", width: 100, min: 100, priority: 5 },
    ];
    expect(keys(fitColumns(tie, 250))).toEqual(["a", "b"]);
  });
  it("fits at the widths of a common lower panel: key columns stay at 585 px", () => {
    // The evidence table beside an open inspector: name, hash and size must survive.
    const r = keys(fitColumns(cols, 585));
    expect(r).toContain("name");
    expect(r).toContain("hash");
    expect(r).toContain("size");
    expect(r).not.toContain("kind");
  });
});

describe("windowRange for a long timeline", () => {
  it("draws only the rows in view, plus the overscan, in 10,000 rows", () => {
    const total = 10000;
    for (const scrollTop of [0, 1234 * 30, 5000 * 30, total * 30 - 300]) {
      const { start, end } = windowRange({ scrollTop, viewHeight: 300, rowHeight: 30, total, overscan: 8 });
      expect(end - start).toBeLessThanOrEqual(10 + 16 + 1);
      expect(start).toBeGreaterThanOrEqual(0);
      expect(end).toBeLessThanOrEqual(total);
    }
    expect(windowRange({ scrollTop: 5000 * 30, viewHeight: 300, rowHeight: 30, total, overscan: 8 })).toEqual({ start: 4992, end: 5018 });
  });
});

describe("fitColumns with a column that grows", () => {
  const cols = [
    { key: "name", width: 260, min: 200, priority: 10, grow: true },
    { key: "kind", width: 110, min: 110, priority: 2 },
    { key: "size", width: 112, min: 112, priority: 6 },
    { key: "source", width: 230, min: 230, priority: 4 },
  ];
  const keys = (r: { key: string }[]) => r.map((c) => c.key);
  const width = (r: { key: string; width: number }[], k: string) => r.find((c) => c.key === k)!.width;

  it("gives the room that is left to the column that grows, and leaves the others at their width", () => {
    const r = fitColumns(cols, 1000);
    expect(keys(r)).toEqual(["name", "kind", "size", "source"]);
    expect(width(r, "size")).toBe(112);
    expect(width(r, "source")).toBe(230);
    expect(width(r, "kind")).toBe(110);
    expect(r.reduce((a, c) => a + c.width, 0)).toBeCloseTo(1000);
  });
  it("shrinks only the column that grows, down to its minimum", () => {
    const r = fitColumns(cols, 260 + 110 + 112 + 230 - 40);
    expect(width(r, "name")).toBeCloseTo(220);
    expect(width(r, "size")).toBe(112);
    expect(width(r, "source")).toBe(230);
  });
  it("drops the lowest priority column before it cuts a column that ranks higher than it", () => {
    const r = fitColumns(cols, 200 + 112 + 230 + 109);
    expect(keys(r)).toEqual(["name", "size", "source"]);
    expect(width(r, "size")).toBe(112);
    expect(width(r, "source")).toBe(230);
    const narrower = fitColumns(cols, 200 + 112 + 229);
    expect(keys(narrower)).toEqual(["name", "size"]);
  });
  it("does not grow a column when no column asks to", () => {
    const plain = [{ key: "a", width: 100, min: 100, priority: 2 }, { key: "b", width: 100, min: 100, priority: 1 }];
    expect(fitColumns(plain, 900).map((c) => c.width)).toEqual([100, 100]);
  });
});
