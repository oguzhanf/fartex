import { describe, expect, it } from "vitest";
import { formatBytes } from "../text";
import { fitColumns } from "../table";
import { evidenceColumns } from "./tables";

const cols = evidenceColumns({ fresh: new Set(), collections: [], onSelect: () => undefined } as never);
const fit = (w: number) =>
  fitColumns(
    cols.map((c) => ({ key: c.key, width: c.width as number, min: c.min ?? (c.width as number), priority: c.priority ?? 100, grow: c.grow })),
    w,
  );
const keys = (r: { key: string }[]) => r.map((c) => c.key);

describe("the evidence table", () => {
  it("gives Size a width that holds the largest size text", () => {
    expect(formatBytes(1023.9 * 1024 * 1024)).toBe("1023.9 MiB");
    // 10 characters of 8 px, and 12 px of padding on each side.
    const size = cols.find((c) => c.key === "size")!;
    expect((size.width as number) >= 10 * 8 + 24).toBe(true);
    expect(size.min).toBe(size.width);
  });
  it("gives Added a width that holds the date, the time and the age: '2026-12-11 22:00:00 17 h ago'", () => {
    const added = cols.find((c) => c.key === "added")!;
    // 28 characters of 7 px at the least, and 12 px of padding on each side.
    expect((added.width as number) >= 28 * 7 + 24).toBe(true);
    expect(added.min).toBe(added.width);
  });
  it("fits the six columns that matter, with the name at its least, in the width of a workspace with the inspector shut", () => {
    const sum = cols.filter((c) => c.key !== "kind").reduce((n, c) => n + ((c.key === "name" ? c.min : c.width) as number), 0);
    expect(sum).toBeLessThanOrEqual(1160);
  });
  it("lets only Name flex, and keeps every other column at its width", () => {
    for (const w of [1500, 1100, 900, 700]) {
      const r = fit(w);
      for (const c of r) {
        const def = cols.find((x) => x.key === c.key)!;
        if (def.key !== "name") expect(c.width).toBe(def.width);
      }
    }
    expect(cols.filter((c) => c.grow).map((c) => c.key)).toEqual(["name"]);
  });
  it("drops the lowest priority column before it cuts a higher one", () => {
    expect(keys(fit(1500))).toContain("kind");
    const mid = keys(fit(1100));
    expect(mid).not.toContain("kind");
    expect(mid).toContain("size");
    expect(mid).toContain("source");
    const narrow = keys(fit(760));
    expect(narrow).toContain("name");
    expect(narrow).toContain("size");
    expect(narrow).not.toContain("source");
    expect(narrow).not.toContain("added");
  });
});
