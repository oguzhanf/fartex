import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "../api";
import { doc } from "../fixtures";
import { advanceGraph, loadCaseGraph } from "./useCaseData";

describe("case graph access", () => {
  afterEach(() => { vi.restoreAllMocks(); });

  it("invalidates reservations even when a clear and a new page commit together", () => {
    const graph = doc([], []);
    const before = { graph, epoch: 3 };
    const append = advanceGraph(before, { ...graph, version: 2 });
    expect(append.epoch).toBe(before.epoch);
    const cleared = advanceGraph(append, null);
    expect(cleared.graph).toBeNull();
    const reread = advanceGraph(cleared, graph);
    expect(reread.epoch).toBeGreaterThan(before.epoch);
    expect(reread.graph).toBe(graph);
  });

  it("skips graph requests for an approver without the investigator role", async () => {
    const get = vi.spyOn(api, "getGraph").mockResolvedValue({ notModified: true });
    await expect(loadCaseGraph("case", null, false)).resolves.toEqual({
      notice: "Viewing the graph requires the investigator role and access to this case.",
    });
    expect(get).not.toHaveBeenCalled();
  });

  it.each([true, undefined])("keeps the server's access check and conditional reads for investigator=%s", async (role) => {
    const get = vi.spyOn(api, "getGraph").mockResolvedValue({ notModified: true });
    await expect(loadCaseGraph("case", "tag", role)).resolves.toEqual({ notModified: true });
    expect(get).toHaveBeenCalledWith("case", "tag");
  });

  it("treats a 404 as a neutral notice without inferring a missing case, role or policy", async () => {
    vi.spyOn(api, "getGraph").mockRejectedValue(new ApiError(404, "not_found", "This case does not exist."));
    await expect(loadCaseGraph("case", "tag", true)).resolves.toEqual({ notice: "The graph is unavailable for this case." });
  });

  it("preserves service failures as errors", async () => {
    const error = new ApiError(503, "busy", "Try again later.");
    vi.spyOn(api, "getGraph").mockRejectedValue(error);
    await expect(loadCaseGraph("case", null, true)).rejects.toBe(error);
  });
});
