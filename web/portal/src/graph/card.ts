/** What a card says, in words, for a screen reader, and the icon and word of each kind. */
import type { IconName } from "../Icons";
import { TONE_GLYPH } from "../tone";
import { partsToText, showParts, type TextPart } from "../text";
import { middleEllipsis, nameCut } from "./ellipsis";
import { baseName, type GNode, type NodeKind } from "./model";

export { middleEllipsis };

/** The longest label of a full card, in characters of the raw text. A finding title has two lines, so it may be longer. */
export const LABEL_MAX = 40;
export const TITLE_MAX = 60;
/** How long the name on a full card may be, by kind. */
export const labelMax = (kind: NodeKind): number => (kind === "finding" ? TITLE_MAX : LABEL_MAX);

export const KIND_WORD: Record<NodeKind, string> = {
  case: "Case",
  endpoint: "Endpoint",
  collection: "Collection",
  evidence: "Evidence",
  finding: "Finding",
  group: "Group",
  host: "Host",
  account: "Account",
  process: "Process",
  file: "File",
  address: "Address",
};

export const KIND_ICON: Record<NodeKind, IconName> = {
  case: "case",
  endpoint: "endpoint",
  collection: "collection",
  evidence: "evidence",
  finding: "finding",
  group: "group",
  host: "host",
  account: "account",
  process: "process",
  file: "file",
  address: "address",
};

/**
 * "Finding: Word macro launched ..., Critical, Observed". Colour is never the only cue.
 * The name is the raw text: the caller passes the sentence through showText, once.
 */
export function cardName(n: GNode): string {
  const parts = [`${KIND_WORD[n.kind]}: ${n.raw}`];
  if (n.card.pill) parts.push(n.card.pill.label);
  if (n.card.fact) parts.push(n.card.fact);
  return parts.join(", ");
}

/**
 * The glyph that a compact card shows at its right end, so that a state which needs a look is not told by colour alone.
 * A quiet state (done, connected, neutral) has none, and the name gets the room.
 */
export function compactGlyph(n: GNode): string | null {
  const t = n.card.tone;
  // A collection that did not run to the end, and an endpoint of this case that is out of reach, look different from a quiet one.
  if (n.kind === "collection" && t === "neutral" && n.card.pill && n.card.pill.label !== "Done") return TONE_GLYPH.neutral;
  if (n.kind === "endpoint" && n.inCase && n.card.pill && n.card.pill.tone === "neutral") return TONE_GLYPH.neutral;
  return t === "active" || t === "wait" || t === "bad" || t === "critical" ? TONE_GLYPH[t] : null;
}

/** How many characters of a name a compact card has room for, by width level (see `compactLevel`): 12 px text, about 6.2 px a letter. */
export const nameBudget = (level: number): number => Math.floor((132 + 12 * Math.max(0, Math.min(3, level)) - 50) / 6.2);

/** The text that a card names the thing by: the file name for a process or a file (the whole path is in the title and the inspector). */
export const baseOf = (n: GNode): string => (n.kind === "process" || n.kind === "file" ? baseName(n.raw) : n.raw);

/** The name on a full card, as parts: cut first on the raw text, then made safe, so an escape is never cut in two. */
export function labelParts(n: GNode): TextPart[] {
  return n.parts ?? showParts(nameCut(n.kind, baseOf(n), labelMax(n.kind)));
}

/** The name on a compact card, as parts: cut to what the width level has room for. */
export function compactParts(n: GNode, level: number): TextPart[] {
  return n.parts ? cutParts(n.parts, nameBudget(level)) : showParts(nameCut(n.kind, baseOf(n), nameBudget(level)));
}

/** Parts cut to `max` characters at the end (an escape counts as one). Used for a group, whose words are made of parts already. */
function cutParts(parts: readonly TextPart[], max: number): TextPart[] {
  const out: TextPart[] = [];
  let used = 0;
  for (const p of parts) {
    if ("esc" in p) {
      if (used + 1 > max) return [...out, { text: "…" }];
      out.push(p);
      used += 1;
      continue;
    }
    const chars = Array.from(p.text);
    if (used + chars.length <= max) {
      out.push(p);
      used += chars.length;
      continue;
    }
    const room = Math.max(0, max - used - 1);
    return [...out, { text: chars.slice(0, room).join("") + "…" }];
  }
  return out;
}

/** The plain form of the compact name, for a test and a measure. */
export const compactName = (n: GNode, level: number): string => partsToText(compactParts(n, level));
