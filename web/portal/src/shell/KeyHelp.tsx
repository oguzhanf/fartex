import { useEffect, useRef } from "react";
import { useModal } from "../commands";
import { shell } from "../shellStore";

const KEYS: { group: string; rows: [string, string][] }[] = [
  {
    group: "Everywhere",
    rows: [
      ["Ctrl K", "Command palette"],
      ["Ctrl B", "Narrow or widen the rail"],
      ["Ctrl J", "Show or hide the lower panel"],
      ["g c", "Case list"],
      ["g w", "Workspace of the open case"],
      ["g e", "Evidence"],
      ["g f", "Findings"],
      ["g o", "Collections"],
      ["c", "Collect from an endpoint"],
      ["r", "Open guided collection and its pending decisions"],
      ["u", "Add evidence"],
      ["i", "Investigate the case with the AI model"],
      ["n", "New case (in the case list)"],
      ["Esc", "Close the dialog, the inspector or the filter. From guided collection, return to where you were."],
      ["?", "This list"],
    ],
  },
  {
    group: "Graph",
    rows: [
      ["Arrow keys", "Move along connections"],
      ["[ ]", "Focus the previous or next visible relationship"],
      ["Enter", "Inspect the focused relationship or selected node"],
      ["l", "Show or hide relationship labels"],
      ["/", "Search the graph"],
      ["f", "Fit the graph in view"],
      ["1 2 3", "Show the Evidence trail, the Activity view or the Hosts overview"],
      ["m", "Show or hide the map"],
      ["Shift F", "Give the graph the whole height, and back"],
      ["+ -", "Zoom in and out"],
    ],
  },
  {
    group: "Tables",
    rows: [
      ["Up Down", "Move between rows (the graph follows)"],
      ["Home End", "First or last row"],
      ["Enter", "Open the inspector"],
      ["/", "Filter the table"],
      ["x then y", "Cancel the selected collection, then confirm"],
      ["x then y", "Cancel the open investigation, then confirm"],
    ],
  },
];

/** The list of keys. Keys never fire while you type in a field. */
export default function KeyHelp() {
  useModal();
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => box.current?.focus(), []);
  return (
    <div className="overlay" onMouseDown={(e) => e.target === e.currentTarget && shell.closeHelp()}>
      <div
        ref={box}
        tabIndex={-1}
        className="dialog help"
        role="dialog"
        aria-modal="true"
        aria-label="Keys"
        onKeyDown={(e) => {
          if (e.key === "Escape" || e.key === "?") {
            e.preventDefault();
            e.stopPropagation();
            shell.closeHelp();
          }
        }}
      >
        <header className="dialog-head">
          <h2>Keys</h2>
          <button type="button" className="btn" onClick={shell.closeHelp}>
            Close (Esc)
          </button>
        </header>
        <div className="dialog-body help-body">
          {KEYS.map((g) => (
            <section key={g.group}>
              <h3>{g.group}</h3>
              <dl>
                {g.rows.map(([k, d]) => (
                  <div key={k + d} className="help-row">
                    <dt>
                      {k.split(" ").map((p, i) => (p === "then" ? <span key={i}> then </span> : <kbd key={i}>{p}</kbd>))}
                    </dt>
                    <dd>{d}</dd>
                  </div>
                ))}
              </dl>
            </section>
          ))}
          <p className="muted small">Keys never fire while you type in a field. All times are UTC.</p>
        </div>
      </div>
    </div>
  );
}
