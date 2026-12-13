/**
 * Global keys, as a pure function so they can be tested. Keys never fire while
 * a person types in a field. `g` starts a two-key command: the second key is
 * consumed by the command, so `g` then `f` does not also fit the graph.
 */
import { ignoreKey } from "./keys";

export type GotoTarget = "cases" | "workspace" | "evidence" | "findings" | "collections";

export type KeyCommand =
  | { type: "palette" }
  | { type: "rail" }
  | { type: "panel" }
  | { type: "goto"; target: GotoTarget }
  | { type: "collect" }
  | { type: "upload" }
  | { type: "investigate" }
  | { type: "guidedCollection" }
  | { type: "help" }
  | { type: "newCase" }
  | { type: "focusSearch" }
  | { type: "fit" }
  | { type: "maximise" }
  | { type: "zoomIn" }
  | { type: "zoomOut" }
  | { type: "viewTrail" }
  | { type: "viewActivity" }
  | { type: "viewHosts" }
  | { type: "toggleMinimap" }
  | { type: "toggleRelationshipLabels" }
  | { type: "escape" };

export interface KeyInput {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  /** Needed for Shift+F: a capital F from Caps Lock is not that key. */
  shiftKey: boolean;
  target: { tag: string; editable: boolean };
  /** Time of the key press in milliseconds. */
  now: number;
}

const GOTO: Record<string, GotoTarget> = {
  c: "cases",
  w: "workspace",
  e: "evidence",
  f: "findings",
  o: "collections",
};

const SINGLE: Record<string, KeyCommand> = {
  c: { type: "collect" },
  u: { type: "upload" },
  i: { type: "investigate" },
  r: { type: "guidedCollection" },
  "?": { type: "help" },
  n: { type: "newCase" },
  "/": { type: "focusSearch" },
  f: { type: "fit" },
  "+": { type: "zoomIn" },
  "=": { type: "zoomIn" },
  "-": { type: "zoomOut" },
  "1": { type: "viewTrail" },
  "2": { type: "viewActivity" },
  "3": { type: "viewHosts" },
  m: { type: "toggleMinimap" },
  l: { type: "toggleRelationshipLabels" },
  Escape: { type: "escape" },
};

export interface Keymap {
  handle(e: KeyInput): KeyCommand | null;
}

export function createKeymap(chordMs = 1000): Keymap {
  let armedAt: number | null = null;
  return {
    handle(e) {
      // Ctrl or Meta with K, B or J work everywhere, also in a field.
      if ((e.ctrlKey || e.metaKey) && !e.altKey) {
        armedAt = null;
        const k = e.key.toLowerCase();
        if (k === "k") return { type: "palette" };
        if (k === "b") return { type: "rail" };
        if (k === "j") return { type: "panel" };
        return null;
      }
      if (ignoreKey(e, e.target)) {
        armedAt = null;
        return null;
      }
      const armed = armedAt !== null && e.now - armedAt <= chordMs;
      armedAt = null;
      if (armed && Object.prototype.hasOwnProperty.call(GOTO, e.key)) {
        return { type: "goto", target: GOTO[e.key] };
      }
      if (e.key === "g") {
        armedAt = e.now;
        return null;
      }
      if (e.key === "F") return e.shiftKey ? { type: "maximise" } : null;
      return Object.prototype.hasOwnProperty.call(SINGLE, e.key) ? SINGLE[e.key] : null;
    },
  };
}
