import { describe, expect, it } from "vitest";
import { ApiError } from "../api";
import { analyseErrorNotice, analyseNotice } from "./analyse";

describe("analyseNotice", () => {
  it("says that a job was queued, with its own words when the server sends none", () => {
    expect(analyseNotice({ queued: true })).toBe("Analysis queued.");
  });
  it("uses the server's message when nothing was queued", () => {
    expect(analyseNotice({ queued: false, message: "This file was already analysed with the current rules. Nothing new was queued." })).toBe(
      "This file was already analysed with the current rules. Nothing new was queued.",
    );
  });
  it("has words of its own for a reply with no message", () => {
    expect(analyseNotice({ queued: false })).toBe("Nothing new was queued.");
  });
  it("makes hidden characters in a server message visible", () => {
    expect(analyseNotice({ queued: false, message: "a‮b" })).toBe("a[U+202E]b");
  });
});

describe("analyseErrorNotice", () => {
  it("uses the message of a 422 not_event_log", () => {
    const e = new ApiError(422, "not_event_log", "This file is not a Windows event log, so it was not analysed.");
    expect(analyseErrorNotice(e)).toBe("This file is not a Windows event log, so it was not analysed.");
  });
  it("falls back for a 422 with no message and for other errors", () => {
    expect(analyseErrorNotice(new ApiError(422, "not_event_log", ""))).toBe("This file is not a Windows event log, so it was not analysed.");
    expect(analyseErrorNotice(new Error("Cannot reach the server."))).toBe("Cannot reach the server.");
    expect(analyseErrorNotice("odd")).toBe("Could not start the analysis.");
  });
});
