/**
 * Display helpers. Text that comes from evidence (file names, sources, finding
 * text) is data from an untrusted place. Every such string passes through
 * `showText` before it is shown. React escapes HTML; `showText` makes
 * invisible and reordering characters visible.
 */

function isInvisible(cp: number): boolean {
  return (
    cp < 0x20 ||
    (cp >= 0x7f && cp <= 0x9f) ||
    cp === 0xad ||
    cp === 0x61c ||
    cp === 0x180e ||
    (cp >= 0x200b && cp <= 0x200f) ||
    (cp >= 0x2028 && cp <= 0x202e) ||
    (cp >= 0x2060 && cp <= 0x206f) ||
    (cp >= 0xd800 && cp <= 0xdfff) ||
    cp === 0xfeff ||
    (cp >= 0xfff9 && cp <= 0xfffb) ||
    (cp >= 0xe0000 && cp <= 0xe007f)
  );
}

function escapeCodePoint(ch: string): string {
  const cp = ch.codePointAt(0)!;
  if (ch === "\\") return "\\\\";
  if (ch === "\n") return "\\n";
  if (ch === "\r") return "\\r";
  if (ch === "\t") return "\\t";
  if (!isInvisible(cp)) return ch;
  const hex = cp.toString(16).toUpperCase();
  return cp > 0xffff ? `\\u{${hex}}` : `\\u${hex.padStart(4, "0")}`;
}

/**
 * Return a string that is safe to show: control characters, bidirectional
 * overrides, zero-width characters and lone surrogates become visible escapes
 * such as `‮`. A backslash is doubled, so typed text cannot look like an
 * escape. With `max`, the text is cut at that many characters and the cut is
 * stated.
 */
export function showText(s: string, max?: number): string {
  const chars = Array.from(s);
  let cut = 0;
  let list = chars;
  if (max !== undefined && chars.length > max) {
    cut = chars.length - max;
    list = chars.slice(0, max);
  }
  let out = "";
  for (const ch of list) out += escapeCodePoint(ch);
  return cut > 0 ? `${out}… (${cut} more)` : out;
}

/** UTC time with its zone name, for example `2026-12-12 14:03:05 UTC`. */
export function formatUtc(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return showText(iso);
  return d.toISOString().slice(0, 19).replace("T", " ") + " UTC";
}

/** Time of day in UTC without seconds, for example `14:03 UTC`. */
export function formatClockUtc(d: Date): string {
  return d.toISOString().slice(11, 16) + " UTC";
}

const UNITS = ["KiB", "MiB", "GiB", "TiB"];

/** Size in binary units. */
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 1024) return `${Math.max(0, Math.trunc(n || 0))} B`;
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < UNITS.length - 1) {
    v /= 1024;
    i += 1;
  }
  return `${v.toFixed(1)} ${UNITS[i]}`;
}
