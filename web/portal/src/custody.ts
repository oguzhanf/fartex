import type { CustodyChain } from "./api";
import { formatUtc } from "./text";

/**
 * What the inspector says about the custody record and the stored file. The two
 * are separate questions. The record check looks for inconsistency in the
 * chain of entries. The file check says whether the stored bytes last matched
 * their hash. Neither is "intact": the record check cannot show that someone
 * who controls the database did not rewrite the whole record.
 */
export interface CustodyView {
  record: { ok: boolean; text: string };
  /** What the record check cannot show. */
  caveat: string;
  /** Set for a record written before the case id joined the hashed payload. */
  legacyNote: string | null;
  file: {
    state: "verified" | "failed" | "never";
    text: string;
    /** A failed check that came before the last good one, or null. */
    note: string | null;
  };
}

const CAVEAT =
  "This check finds accidental damage and casual edits. It cannot show that someone with control of the database did not rewrite the whole record.";

const LEGACY_NOTE =
  "This evidence was recorded before custody entries carried the case and the file facts. Its record is checked by the older rules.";

function at(iso: string): number {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? Number.NaN : t;
}

export function describeCustody(chain: CustodyChain): CustodyView {
  const record = chain.chain_valid
    ? { ok: true, text: "No inconsistency found in the custody record" }
    : { ok: false, text: "The custody record is inconsistent" };

  const good = chain.file_verified_at;
  const bad = chain.file_verify_failed_at;
  let file: CustodyView["file"];
  if (bad && (!good || !(at(good) > at(bad)))) {
    file = {
      state: "failed",
      text: `The last check of the stored file failed at ${formatUtc(bad)}. Its bytes did not match the recorded hash. Do not rely on this file.`,
      note: null,
    };
  } else if (good) {
    file = {
      state: "verified",
      text: `The stored file matched its hash when it was last checked, at ${formatUtc(good)}.`,
      note: bad ? `An earlier check failed at ${formatUtc(bad)}.` : null,
    };
  } else {
    file = {
      state: "never",
      text: "The stored file has not been checked against its hash yet. It is checked each time it is downloaded.",
      note: null,
    };
  }
  return { record, caveat: CAVEAT, legacyNote: chain.legacy ? LEGACY_NOTE : null, file };
}
