import { Icon } from "../Icons";
import { StatusPill } from "../StatusPill";
import { certaintyTone, collectionTone, severityTone } from "../tone";
import { IconButton } from "../ui";

/** What the shapes, rings and tones on the graph mean. It lists the same pills as the tables. */
export function Legend({ onClose }: { onClose: () => void }) {
  return (
    <aside className="legend" aria-label="Legend">
      <header>
        <h3>Legend</h3>
        <IconButton icon="close" label="Close the legend" onClick={onClose} />
      </header>
      <h4>Cards and shapes</h4>
      <p className="muted small">Zoomed in, each item is a card. Zoom out, or open a very large case, and the cards become these shapes.</p>
      <h4>Shapes</h4>
      <ul>
        <li>
          <Icon name="case" /> Case
        </li>
        <li>
          <Icon name="endpoint" /> Endpoint
        </li>
        <li>
          <Icon name="collection" /> Collection
        </li>
        <li>
          <Icon name="evidence" /> Evidence. A ring shows an analysis that runs, or that failed.
        </li>
        <li>
          <Icon name="finding" /> Finding, coloured by severity
        </li>
        <li>
          <Icon name="group" /> Group of evidence. Click to open it.
        </li>
      </ul>
      <h4>Activity view</h4>
      <p className="muted small">Each kind has a shape of its own. Press 1 for the Evidence trail and 2 for Activity.</p>
      <ul>
        <li>
          <Icon name="host" /> Host (a wide box)
        </li>
        <li>
          <Icon name="account" /> Account (a pentagon)
        </li>
        <li>
          <Icon name="process" /> Process (a cross)
        </li>
        <li>
          <Icon name="file" /> File (a tall box)
        </li>
        <li>
          <Icon name="address" /> Address (a slanted box)
        </li>
      </ul>
      <h4>Lines in the Activity view</h4>
      <p className="muted small">The path of the selected item says what happened on each line.</p>
      <ul>
        {["logged on to", "started", "ran as", "wrote", "connected to"].map((w) => (
          <li key={w}>{w}</li>
        ))}
      </ul>
      <h4>Collection rings</h4>
      <ul>
        <li>
          <StatusPill info={collectionTone("running")} /> A ring that pulses
        </li>
        <li>
          <StatusPill info={collectionTone("waiting_endpoint")} /> A solid ring
        </li>
        <li>
          <StatusPill info={collectionTone("failed")} /> A solid ring
        </li>
      </ul>
      <h4>Severity</h4>
      <ul className="inline">
        {["critical", "high", "medium", "low", "info"].map((s) => (
          <li key={s}>
            <StatusPill info={severityTone(s)} />
          </li>
        ))}
      </ul>
      <h4>Certainty of a finding</h4>
      <ul>
        <li>
          <StatusPill info={certaintyTone("observed")} /> A solid ring
        </li>
        <li>
          <StatusPill info={certaintyTone("inferred")} /> A dashed ring
        </li>
        <li>
          <StatusPill info={certaintyTone("possible")} /> A dotted ring
        </li>
      </ul>
      <h4>Other</h4>
      <ul>
        <li>A small accent dot on a card, or a dotted ring: new since you opened the case</li>
        <li>An accent border or ring: the selected item</li>
        <li>A moving dashed line, a pulsing ring: a collection that is running</li>
        <li>A short-dashed line, labelled "inferred": a path in the evidence says it, but the evidence does not prove it</li>
        <li>Dimmed: not on the path of the selected item</li>
      </ul>
    </aside>
  );
}
