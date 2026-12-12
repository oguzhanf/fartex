import { describe, expect, it } from "vitest";
import { viewForSelection } from "./viewSelection";

describe("viewForSelection", () => {
  it("keeps a finding in whatever view is open", () => {
    expect(viewForSelection("trail", "finding")).toBe("trail");
    expect(viewForSelection("activity", "finding")).toBe("activity");
  });
  it("switches to Activity for the kinds that evidence names", () => {
    for (const k of ["host", "account", "process", "file", "address"] as const) {
      expect(viewForSelection("trail", k)).toBe("activity");
      expect(viewForSelection("activity", k)).toBe("activity");
    }
  });
  it("switches to the evidence trail for the kinds of the trail", () => {
    for (const k of ["case", "endpoint", "collection", "evidence"] as const) {
      expect(viewForSelection("activity", k)).toBe("trail");
      expect(viewForSelection("trail", k)).toBe("trail");
    }
  });
});
