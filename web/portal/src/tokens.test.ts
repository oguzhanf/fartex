import { describe, expect, it } from "vitest";
// The tokens file is read as text, so this test checks the real values.
import tokensCss from "./styles/tokens.css?raw";

type Theme = Record<string, string>;

function declarations(block: string): Theme {
  const out: Theme = {};
  for (const m of block.matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/gi)) out[m[1]] = m[2].trim();
  return out;
}

/** The first `{ ... }` after `start`, with nested braces balanced. */
function blockAfter(css: string, start: number): string {
  const open = css.indexOf("{", start);
  let depth = 0;
  for (let i = open; i < css.length; i++) {
    if (css[i] === "{") depth += 1;
    else if (css[i] === "}" && --depth === 0) return css.slice(open + 1, i);
  }
  throw new Error("unbalanced braces in tokens.css");
}

const css = tokensCss.replace(/\/\*[\s\S]*?\*\//g, "");
const dark = declarations(blockAfter(css, css.indexOf(":root")));
const lightStart = css.indexOf("@media (prefers-color-scheme: light)");
const light = { ...dark, ...declarations(blockAfter(css, css.indexOf(":root", lightStart))) };

function rgb(hex: string): [number, number, number] {
  const m = /^#([0-9a-f]{6})$/i.exec(hex);
  if (!m) throw new Error(`not a #rrggbb colour: ${hex}`);
  const n = parseInt(m[1], 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}
function luminance([r, g, b]: [number, number, number]): number {
  const f = (v: number) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}
function ratio(a: [number, number, number], b: [number, number, number]): number {
  const la = luminance(a);
  const lb = luminance(b);
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
}
function blend(over: [number, number, number], under: [number, number, number], alpha: number): [number, number, number] {
  return [0, 1, 2].map((i) => Math.round(over[i] * alpha + under[i] * (1 - alpha))) as [number, number, number];
}

const themes: [string, Theme][] = [
  ["dark", dark],
  ["light", light],
];
const SURFACES = ["--bg", "--surface", "--surface-2", "--canvas"];
const TONES = ["neutral", "active", "ok", "wait", "bad"];

describe("tokens.css", () => {
  it("holds the spec's dark values", () => {
    expect(dark["--bg"]).toBe("#0b0e14");
    expect(dark["--surface"]).toBe("#11151d");
    expect(dark["--surface-2"]).toBe("#171c26");
    expect(dark["--canvas"]).toBe("#0d1118");
    expect(dark["--border"]).toBe("#232a37");
    expect(dark["--text"]).toBe("#e6e9ef");
    expect(dark["--text-2"]).toBe("#9aa4b5");
    expect(dark["--accent"]).toBe("#5b9dff");
    expect(dark["--tone-neutral"]).toBe("#8a94a6");
    expect(dark["--tone-active"]).toBe("#5b9dff");
    expect(dark["--tone-ok"]).toBe("#3ecf8e");
    expect(dark["--tone-wait"]).toBe("#e5a93d");
    expect(dark["--tone-bad"]).toBe("#f0616d");
  });
  it("holds the spec's light values", () => {
    expect(light["--bg"]).toBe("#f4f5f7");
    expect(light["--surface"]).toBe("#ffffff");
    expect(light["--surface-2"]).toBe("#f0f1f4");
    expect(light["--canvas"]).toBe("#eceef2");
    expect(light["--border"]).toBe("#d9dce3");
    expect(light["--text"]).toBe("#14171c");
    expect(light["--text-2"]).toBe("#4d5666");
    expect(light["--accent"]).toBe("#1f5fd1");
  });
  it("uses a light theme only for prefers-color-scheme: light", () => {
    expect(lightStart).toBeGreaterThan(0);
  });
});

describe.each(themes)("WCAG 2.2 AA contrast, %s theme", (_name, theme) => {
  it("gives text at least 4.5:1 on every surface", () => {
    for (const s of SURFACES) {
      for (const t of ["--text", "--text-2", "--accent"]) {
        expect(ratio(rgb(theme[t]), rgb(theme[s])), `${t} on ${s}`).toBeGreaterThanOrEqual(4.5);
      }
    }
  });
  it("gives every tone's text at least 4.5:1 on its own tinted pill, on every surface", () => {
    for (const s of SURFACES) {
      for (const tone of TONES) {
        const fg = rgb(theme[`--tone-${tone}`]);
        const bg = blend(fg, rgb(theme[s]), 0.14);
        expect(ratio(fg, bg), `${tone} on ${s}`).toBeGreaterThanOrEqual(4.5);
      }
    }
  });
  it("gives white text on the solid critical fill at least 4.5:1", () => {
    expect(ratio(rgb(theme["--on-critical"]), rgb(theme["--tone-critical"]))).toBeGreaterThanOrEqual(4.5);
  });
  it("gives the focus ring, the nodes and the tone colours at least 3:1 against the graph canvas", () => {
    for (const t of [
      "--accent",
      "--node",
      "--edge",
      "--kind-case",
      "--kind-endpoint",
      "--kind-collection",
      "--kind-host",
      "--kind-account",
      "--kind-process",
      "--kind-file",
      "--kind-address",
      "--tone-active",
      "--tone-ok",
      "--tone-wait",
      "--tone-bad",
      "--tone-critical",
      "--tone-neutral",
    ]) {
      expect(ratio(rgb(theme[t]), rgb(theme["--canvas"])), t).toBeGreaterThanOrEqual(3);
    }
  });
  it("gives the focus ring at least 3:1 on every surface", () => {
    for (const s of SURFACES) expect(ratio(rgb(theme["--accent"]), rgb(theme[s])), s).toBeGreaterThanOrEqual(3);
  });
});
