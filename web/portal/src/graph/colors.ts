/** Small colour helpers for the graph, which draws on a canvas and cannot use CSS variables. */

export function parseHex(s: string): [number, number, number] | null {
  const t = s.trim();
  const long = /^#([0-9a-f]{6})$/i.exec(t);
  if (long) {
    const n = parseInt(long[1], 16);
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
  }
  const short = /^#([0-9a-f]{3})$/i.exec(t);
  if (short) {
    const [r, g, b] = [...short[1]].map((c) => parseInt(c + c, 16));
    return [r, g, b];
  }
  return null;
}

const hex2 = (n: number) => Math.round(Math.min(255, Math.max(0, n))).toString(16).padStart(2, "0");

/** `a` at 1 - t and `b` at t. A colour that cannot be read leaves `a` as it is. */
export function mixHex(a: string, b: string, t: number): string {
  const x = parseHex(a);
  const y = parseHex(b);
  if (!x || !y) return a;
  return `#${hex2(x[0] + (y[0] - x[0]) * t)}${hex2(x[1] + (y[1] - x[1]) * t)}${hex2(x[2] + (y[2] - x[2]) * t)}`;
}

/** Sparse dots need the full theme foreground even when other links are dimmed. */
export function relationshipStroke(pattern: "solid" | "dashed" | "dotted", style: { color: string; size: number }, foreground: string, active?: string) {
  const possible = pattern === "dotted";
  return {
    pattern,
    color: active ?? (possible ? foreground : style.color),
    width: Math.max(style.size, possible ? (active ? 3 : 2.4) : active ? 2.4 : 1.6),
  };
}
