/**
 * Display helpers. Text that comes from evidence (file names, sources, finding
 * text) is data from an untrusted place. Every such string passes through
 * `showText` (a plain string) or `showParts` (parts for React) before it is shown. React escapes
 * HTML; these make invisible and reordering characters visible.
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

/** A piece of shown text: ordinary text, or an escape token such as `U+202E` for a character that is made visible. */
export type TextPart = { text: string } | { esc: string };

const tokenOf = (cp: number): string => `U+${cp.toString(16).toUpperCase().padStart(4, "0")}`;

/**
 * Split a string into the parts that React renders: ordinary text, and one escape token for each control,
 * bidirectional, zero-width or lone-surrogate character. A backslash is an ordinary character. Because an
 * escape is a part of its own (a `<span class="esc">`), text that only looks like one, such as `\u202E` or `[U+202E]`,
 * stays plain text. With `max`, the text is cut at that many characters and the cut is stated, as plain text.
 */
export function showParts(s: string, max?: number): TextPart[] {
  const chars = Array.from(s);
  let cut = 0;
  let list = chars;
  if (max !== undefined && chars.length > max) {
    cut = chars.length - max;
    list = chars.slice(0, max);
  }
  const out: TextPart[] = [];
  let run = "";
  for (const ch of list) {
    const cp = ch.codePointAt(0)!;
    if (isInvisible(cp)) {
      if (run !== "") out.push({ text: run });
      run = "";
      out.push({ esc: tokenOf(cp) });
    } else run += ch;
  }
  if (cut > 0) run += `… (${cut} more)`;
  if (run !== "") out.push({ text: run });
  return out;
}

/** The plain string of parts, for a title, an accessible name or a filter: an escape is written in brackets, `[U+202E]`. */
export function partsToText(parts: readonly TextPart[]): string {
  let out = "";
  for (const p of parts) out += "esc" in p ? `[${p.esc}]` : p.text;
  return out;
}

/** Join strings and parts into parts; neighbouring plain text merges. */
export function concatParts(...pieces: readonly (string | readonly TextPart[])[]): TextPart[] {
  const out: TextPart[] = [];
  const push = (p: TextPart) => {
    const last = out[out.length - 1];
    if (!("esc" in p) && last && !("esc" in last)) last.text += p.text;
    else out.push({ ...p });
  };
  for (const piece of pieces) {
    if (typeof piece === "string") {
      if (piece !== "") push({ text: piece });
    } else for (const p of piece) push(p);
  }
  return out;
}

/**
 * The plain string that is safe to show as text, to put in a title or an accessible name, or to measure:
 * the escapes are written in brackets, `evil[U+202E]txt`. Never put this in a card or a list as the text of a
 * name: there the parts (`showParts`, or the `Safe` component) show each escape as a token that typed text cannot imitate.
 */
export function showText(s: string, max?: number): string {
  return partsToText(showParts(s, max));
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
