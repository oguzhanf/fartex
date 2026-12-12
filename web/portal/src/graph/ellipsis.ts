/**
 * Shortening a name to a number of characters. A file name loses its middle, so that its extension stays;
 * a title or a host name loses its end. Counted in whole characters, so that a pair of code units is never split.
 * The functions take the raw text: the caller makes the result safe (`showParts`) after the cut, so an escape is never cut in two.
 */

/**
 * A name cut to `max` characters in the middle, so that the end stays: the extension of a file, and a little before it.
 * A name with no extension keeps both ends.
 */
export function middleEllipsis(text: string, max: number): string {
  const chars = Array.from(text);
  if (chars.length <= max) return text;
  if (max <= 3) return chars.slice(0, Math.max(1, max - 1)).join("") + "…";
  const dot = text.lastIndexOf(".");
  const ext = dot > 0 ? Array.from(text.slice(dot)).length : 0;
  const keepEnd = ext > 0 && ext <= 7 ? ext + 2 : Math.floor((max - 1) / 2);
  const end = Math.min(keepEnd, max - 3);
  const head = max - 1 - end;
  return chars.slice(0, head).join("") + "…" + chars.slice(chars.length - end).join("");
}

/** A name cut to `max` characters at the end. */
export function endEllipsis(text: string, max: number): string {
  const chars = Array.from(text);
  if (chars.length <= max) return text;
  return chars.slice(0, Math.max(1, max - 1)).join("") + "…";
}

/** Whether a text looks like a file name or a path: it has a path separator, or an extension of up to eight letters or digits at its end. */
export function isFileLike(text: string): boolean {
  return /[\\/]/.test(text) || /[^.\s]\.[A-Za-z0-9]{1,8}$/.test(text);
}

/** Cut `text` to `max` characters: in the middle for a file name, at the end for a title. */
export function ellipsize(text: string, max: number, fileLike: boolean): string {
  return fileLike ? middleEllipsis(text, max) : endEllipsis(text, max);
}

/** The kinds of thing whose name is a file name or a path. A host, an account, an address and a finding title are not. */
const FILE_KINDS = new Set(["process", "file", "evidence"]);

/** Cut the name of a thing of this kind: the middle only when its kind holds file names and the text looks like one. */
export function nameCut(kind: string, text: string, max: number): string {
  return ellipsize(text, max, FILE_KINDS.has(kind) && isFileLike(text));
}
