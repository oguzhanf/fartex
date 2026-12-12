import { describe, expect, it } from "vitest";
import type { CustodyChain } from "./api";
import { describeCustody } from "./custody";

function chain(over: Partial<CustodyChain> = {}): CustodyChain {
  return {
    items: [],
    chain_valid: true,
    legacy: false,
    file_verified_at: null,
    file_verify_failed_at: null,
    ...over,
  };
}

describe("describeCustody: the record", () => {
  it("says no inconsistency was found, never intact", () => {
    const v = describeCustody(chain());
    expect(v.record.ok).toBe(true);
    expect(v.record.text).toBe("No inconsistency found in the custody record");
    expect(JSON.stringify(v).toLowerCase()).not.toContain("intact");
  });

  it("says the record is inconsistent, never altered", () => {
    const v = describeCustody(chain({ chain_valid: false }));
    expect(v.record.ok).toBe(false);
    expect(v.record.text).toBe("The custody record is inconsistent");
    expect(JSON.stringify(v).toLowerCase()).not.toContain("altered");
  });

  it("states what the check cannot show", () => {
    const v = describeCustody(chain());
    expect(v.caveat).toMatch(/cannot show/);
    expect(v.caveat).toMatch(/control of the database/);
  });

  it("marks a legacy record instead of calling it inconsistent", () => {
    const v = describeCustody(chain({ legacy: true }));
    expect(v.record.ok).toBe(true);
    expect(v.legacyNote).toMatch(/older rules/);
    expect(describeCustody(chain()).legacyNote).toBeNull();
  });
});

describe("describeCustody: the stored file", () => {
  it("says the file was never checked", () => {
    const v = describeCustody(chain());
    expect(v.file.state).toBe("never");
    expect(v.file.text).toMatch(/has not been checked against its hash yet/);
  });

  it("gives the time of the last good check", () => {
    const v = describeCustody(chain({ file_verified_at: "2026-12-12T14:03:05Z" }));
    expect(v.file.state).toBe("verified");
    expect(v.file.text).toContain("2026-12-12 14:03:05 UTC");
    expect(v.file.note).toBeNull();
  });

  it("warns when the last check failed", () => {
    const v = describeCustody(
      chain({ file_verified_at: "2026-12-12T14:03:05Z", file_verify_failed_at: "2026-12-12T15:00:00Z" }),
    );
    expect(v.file.state).toBe("failed");
    expect(v.file.text).toContain("2026-12-12 15:00:00 UTC");
    expect(v.file.text).toMatch(/Do not rely on this file/);
  });

  it("warns when a check failed and none has passed", () => {
    const v = describeCustody(chain({ file_verify_failed_at: "2026-12-12T15:00:00Z" }));
    expect(v.file.state).toBe("failed");
  });

  it("reports a good check after an earlier failure, and mentions the failure", () => {
    const v = describeCustody(
      chain({ file_verify_failed_at: "2026-12-12T13:00:00Z", file_verified_at: "2026-12-12T14:00:00Z" }),
    );
    expect(v.file.state).toBe("verified");
    expect(v.file.note).toContain("2026-12-12 13:00:00 UTC");
  });

  it("keeps the file line apart from the record line", () => {
    const v = describeCustody(chain({ chain_valid: false, file_verified_at: "2026-12-12T14:03:05Z" }));
    expect(v.record.ok).toBe(false);
    expect(v.file.state).toBe("verified");
  });

  it("shows a time it cannot read as escaped text", () => {
    const v = describeCustody(chain({ file_verified_at: "bad\ntime" }));
    expect(v.file.text).toContain("bad[U+000A]time");
  });
});
