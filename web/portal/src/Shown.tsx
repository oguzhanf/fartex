/**
 * Evidence text for React. Each escape (a control, bidirectional or zero-width character) is a
 * `<span class="esc">` token such as `U+202E`; everything else is a React text node. Nothing here sets
 * inner HTML, so a name from evidence reaches the page only as text.
 */
import { Fragment } from "react";
import { showParts, type TextPart } from "./text";

/** Parts as React nodes. */
export function Parts({ parts }: { parts: readonly TextPart[] }) {
  return (
    <>
      {parts.map((p, i) =>
        "esc" in p ? (
          <span key={i} className="esc">
            {p.esc}
          </span>
        ) : (
          <Fragment key={i}>{p.text}</Fragment>
        ),
      )}
    </>
  );
}

/** A string from evidence, cut to `max` characters when given, with each escape as a token. */
export function Shown({ text, max }: { text: string; max?: number }) {
  return <Parts parts={showParts(text, max)} />;
}
