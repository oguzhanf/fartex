import { describe, expect, it } from "vitest";
import { ApiError } from "../api";
import { graphErrorMessage } from "./useCaseData";

describe("graphErrorMessage", () => {
  it("does not report a missing case when the graph returns 404", () => {
    const error = new ApiError(404, "not_found", "This case does not exist.");
    expect(graphErrorMessage(error)).toBe("The graph is unavailable for this case.");
  });

  it("preserves other error messages and the fallback", () => {
    expect(graphErrorMessage(new ApiError(503, "busy", "Try again later."))).toBe("Try again later.");
    expect(graphErrorMessage(null)).toBe("Could not load the graph.");
  });
});
