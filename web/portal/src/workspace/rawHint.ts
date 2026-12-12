/** What the collapsed "Raw record" heading says, so that it is never an empty heading. */
export function rawHint(value: unknown): string {
  if (value === null || value === undefined) return "empty";
  if (Array.isArray(value)) return value.length === 0 ? "empty" : `${value.length} ${value.length === 1 ? "item" : "items"}`;
  if (typeof value === "object") {
    const n = Object.keys(value).length;
    return n === 0 ? "empty" : `${n} ${n === 1 ? "field" : "fields"}`;
  }
  return "1 value";
}
