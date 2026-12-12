/** The rows of a list of entities in the inspector: the pure part. A row is [kind icon] [name] [kind word], one entity to a row. */
import { nameCut } from "../graph/ellipsis";
import { showParts, type TextPart } from "../text";

/** A long list shows this many rows, and "Show all N" for the rest. */
export const ROWS_SHOWN = 8;

export interface RowIn {
  kind: string;
  id: string;
  display: string;
  role?: string;
}

export function rowsToShow<T>(items: readonly T[], all: boolean): { rows: readonly T[]; hidden: number; button: string | null } {
  if (items.length <= ROWS_SHOWN) return { rows: items, hidden: 0, button: null };
  if (all) return { rows: items, hidden: 0, button: "Show fewer" };
  return { rows: items.slice(0, ROWS_SHOWN), hidden: items.length - ROWS_SHOWN, button: `Show all ${items.length}` };
}

/** The name of a row: a path or a file name loses the middle (its end says what it is), anything else loses the end. */
export function rowName(kind: string, display: string, max = 34): TextPart[] {
  return showParts(nameCut(kind, display, max));
}

/** The word at the right of a row. */
export const kindWord = (kind: string, role: string | undefined): string => (role && role.trim() !== "" ? role : kind);
