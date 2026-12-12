import { Fragment } from "react";

/** A plain sentence in which `code` between backticks is shown as a command. The words are the portal's own. */
export function ReasonText({ text }: { text: string }) {
  const parts = text.split("`");
  return (
    <>
      {parts.map((p, i) => (i % 2 === 1 ? <code key={i}>{p}</code> : <Fragment key={i}>{p}</Fragment>))}
    </>
  );
}
