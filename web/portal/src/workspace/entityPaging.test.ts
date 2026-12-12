import { describe, expect, it } from "vitest";
import { mergeById, shownOfTotal } from "./entityPaging";

describe("mergeById", () => {
  const key = (r: { id: string }) => r.id;
  it("appends new rows and keeps the first copy of a repeated one", () => {
    const a = [{ id: "1", v: "old" }, { id: "2", v: "old" }];
    const out = mergeById(a, [{ id: "2", v: "new" }, { id: "3", v: "new" }], key);
    expect(out.map((r) => r.id)).toEqual(["1", "2", "3"]);
    expect(out[1]).toEqual({ id: "2", v: "old" });
  });
  it("does not change its input", () => {
    const a = [{ id: "1" }];
    mergeById(a, [{ id: "2" }], key);
    expect(a).toHaveLength(1);
  });
});

describe("shownOfTotal", () => {
  it("says nothing when everything is shown", () => {
    expect(shownOfTotal(5, 5, "findings")).toBe("");
  });
  it("says how many of how many", () => {
    expect(shownOfTotal(50, 130, "findings")).toBe("Showing 50 of 130 findings.");
  });
});
