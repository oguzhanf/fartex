import type { ProductKind, ReleaseView } from "../../../web/portal/src/workspace/briefApi.js";
export type { ReleaseView };

export interface FileReceipt {
  format: "txt";
  digest: string;
  bytes: Uint8Array;
  release_id: string;
  version: string;
  recipient_id: string;
  status: number;
}

type CheckName = "record" | "cutoff" | "version" | "baseline" | "schedule" |
  "binding" | "authority" | "approval" | "accepted" | "support" | "claims" |
  "restricted" | "audience" | "availability" | "receipt" | "formats" |
  "manifest" | "digest" | "content";

export interface ExitChecks {
  checks: Record<CheckName, boolean>;
  mismatches: CheckName[];
  versions: Partial<Record<ProductKind, string>>;
}

export function verifyRelease(release: ReleaseView, files: readonly FileReceipt[]): Promise<ExitChecks>;
export function compareDepths(releases: readonly ReleaseView[]):
  Record<"executive-medium" | "executive-extreme" | "medium-extreme", boolean>;
export function retrieveFixture(release: ReleaseView, file: FileReceipt, actor: string):
  FileReceipt | { status: 403 };
