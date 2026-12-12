/** Keyboard helpers, kept apart from React so they can be tested. */

/** Move a selection by `delta` inside a list of `len` rows. -1 when empty. */
export function moveIndex(cur: number, delta: number, len: number): number {
  if (len <= 0) return -1;
  return Math.min(len - 1, Math.max(0, cur + delta));
}

/** Recognise the two-key command `g` then `c` (go to the case list). */
export function createChord(timeoutMs = 1000) {
  let armedAt: number | null = null;
  return {
    press(key: string, now: number): "cases" | null {
      const armed = armedAt !== null && now - armedAt <= timeoutMs;
      armedAt = null;
      if (key === "g") {
        armedAt = now;
        return null;
      }
      return armed && key === "c" ? "cases" : null;
    },
  };
}

/** True when a key press belongs to the browser or to a text field. */
export function ignoreKey(
  e: { ctrlKey: boolean; metaKey: boolean; altKey: boolean },
  target: { tag: string; editable: boolean },
): boolean {
  if (e.ctrlKey || e.metaKey || e.altKey) return true;
  if (target.editable) return true;
  return target.tag === "INPUT" || target.tag === "TEXTAREA" || target.tag === "SELECT";
}
