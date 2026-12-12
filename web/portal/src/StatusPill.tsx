import { TONE_GLYPH, type ToneInfo } from "./tone";

/**
 * The one pill for every state and severity. Tinted background, tinted border,
 * saturated text and a leading glyph, so colour is never the only cue. The
 * glyph pulses only when the tone map says that the thing is really running.
 * Critical is the only solid fill.
 */
export function StatusPill({ info, compact = false }: { info: ToneInfo; compact?: boolean }) {
  const cls = ["pill", info.pulse ? "pulse" : "", compact ? "compact" : ""].filter(Boolean).join(" ");
  return (
    <span className={cls} data-tone={info.tone} data-border={info.border}>
      <span className="pill-glyph" aria-hidden="true">
        {TONE_GLYPH[info.tone]}
      </span>
      <span className="pill-label">{info.label}</span>
    </span>
  );
}
