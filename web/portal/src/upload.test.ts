import { describe, expect, it } from "vitest";
import {
  describeUploadFailure,
  MAX_UPLOAD_BYTES,
  parseUploadResponse,
  tooLarge,
} from "./upload";

describe("describeUploadFailure", () => {
  it("says a dropped connection stored nothing and what to do", () => {
    const m = describeUploadFailure(0);
    expect(m).toMatch(/Nothing was stored/);
    expect(m).toMatch(/Add the file again/);
  });
  it("covers the status codes the API uses", () => {
    expect(describeUploadFailure(401)).toMatch(/Sign in again/);
    expect(describeUploadFailure(403)).toMatch(/Reload the page/);
    expect(describeUploadFailure(404)).toMatch(/case/);
    expect(describeUploadFailure(413)).toMatch(/4 GiB/);
    expect(describeUploadFailure(500)).toMatch(/Nothing was stored/);
  });
  it("prefers the server's own message for a 400", () => {
    expect(describeUploadFailure(400, "The title is empty.")).toBe(
      "The title is empty.",
    );
  });
});

describe("tooLarge", () => {
  it("refuses a file over 4 GiB before sending it", () => {
    expect(tooLarge(MAX_UPLOAD_BYTES)).toBe(false);
    expect(tooLarge(MAX_UPLOAD_BYTES + 1)).toBe(true);
  });
});

describe("parseUploadResponse", () => {
  it("reads a created item", () => {
    expect(
      parseUploadResponse(201, '{"id":"e1","original_name":"a"}'),
    ).toEqual({ ok: true, duplicate: false, item: { id: "e1", original_name: "a" } });
  });
  it("reads a duplicate", () => {
    const r = parseUploadResponse(200, '{"id":"e1","duplicate":true}');
    expect(r).toMatchObject({ ok: true, duplicate: true });
  });
  it("turns an error body into a failure with words", () => {
    const r = parseUploadResponse(413, '{"error":"too_large"}');
    expect(r.ok).toBe(false);
    expect(!r.ok && r.message).toMatch(/4 GiB/);
  });
  it("survives a body that is not JSON", () => {
    const r = parseUploadResponse(502, "<html>bad gateway</html>");
    expect(r.ok).toBe(false);
  });
});
