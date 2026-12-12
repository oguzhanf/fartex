/**
 * The form of a column header for the width that its column has. The text of a header is 11 px, in capitals, with some
 * spacing: an estimate of its width is enough, and it errs on the wide side so that a word is never cut.
 */
const CHAR_PX = 7.2;
const DIGIT_PX = 6.2;
const GAP_PX = 8;
const ICON_PX = 14;

export type HeaderForm = "full" | "short" | "none";

export function headerForm(title: string, count: number, width: number, total?: number): HeaderForm {
  const digits = String(Math.max(0, Math.trunc(count))).length * DIGIT_PX;
  // "18 of 250": the count, the word, the total.
  const more = total === undefined ? 0 : (String(Math.max(0, Math.trunc(total))).length + 4) * DIGIT_PX;
  if (title.length * CHAR_PX + GAP_PX + digits + more <= width) return "full";
  if (ICON_PX + 4 + digits <= width) return "short";
  return "none";
}
