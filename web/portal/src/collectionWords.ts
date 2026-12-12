/**
 * The words for an API collection status. Kept in its own module, apart from `collections.ts`, so that the tone map
 * (which the first screen needs) does not pull the whole collection logic into the first chunk.
 */
import type { CollectionStatus } from "./api";
import { showText } from "./text";

const WORDS: Record<CollectionStatus, string> = {
  queued: "Queued",
  waiting_endpoint: "Waiting for the endpoint",
  running: "Collecting",
  transferring: "Transferring files",
  done: "Done",
  partial: "Partly collected",
  failed: "Failed",
  cancelled: "Cancelled",
  expired: "Expired: the endpoint did not connect in time",
};

export const ALL_STATUSES = Object.keys(WORDS) as CollectionStatus[];

const has = (o: object, k: string) => Object.prototype.hasOwnProperty.call(o, k);

/** The phrase for an API status. An unknown value is shown as escaped text. */
export function statusWords(status: string): string {
  return has(WORDS, status) ? WORDS[status as CollectionStatus] : showText(String(status));
}
