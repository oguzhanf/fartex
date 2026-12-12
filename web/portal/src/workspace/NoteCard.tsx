import type { Citation, InvestigationNote } from "../api";
import type { IconName } from "../Icons";
import { Icon } from "../Icons";
import { citationTarget, noteAuthor, noteWarning, NOTE_LABEL } from "../investigations";
import { StatusPill } from "../StatusPill";
import { showText } from "../text";
import { certaintyTone } from "../tone";
import { Safe, Time } from "../ui";
import { useInvestigator } from "./investigatorContext";

const CITE_ICON: Record<string, IconName> = { finding: "finding", occurrence: "activity", evidence: "evidence" };
const ENTITY_ICON: Record<string, IconName> = { host: "host", account: "account", process: "process", file: "file", address: "address" };
const KIND_WORD: Record<string, string> = { finding: "Finding", occurrence: "Event of", evidence: "Evidence", entity: "Entity" };

const iconOf = (c: Citation): IconName => (c.kind === "entity" ? (ENTITY_ICON[c.entity_kind ?? ""] ?? "group") : (CITE_ICON[c.kind] ?? "group"));

/** One citation: a link that opens the cited item, or plain text when the item is not available. The `href` is never followed. */
function Cite({ c }: { c: Citation }) {
  const { openItem } = useInvestigator();
  const target = citationTarget(c);
  const word = KIND_WORD[c.kind] ?? "Item";
  if ("open" in target) {
    const open = target.open;
    return (
      <li>
        <button
          type="button"
          className="cite"
          title={showText(`${word}: ${c.label}. Open it.`)}
          aria-label={showText(`${word}: ${c.label}. Open it.`)}
          onClick={() => openItem(open)}
        >
          <Icon name={iconOf(c)} size={12} />
          <span className="cite-text">
            <Safe text={c.label} max={60} />
          </span>
        </button>
      </li>
    );
  }
  return (
    <li>
      <span className="cite off" title={showText(`${word}: ${c.label}. ${target.unavailable}`)}>
        <Icon name={iconOf(c)} size={12} />
        <span className="cite-text">
          <Safe text={c.label} max={60} />
        </span>
      </span>
    </li>
  );
}

/**
 * A note of the investigator. The text is model output and is shown as plain text only: a React text node, with every control and
 * direction character made visible. No HTML, no markdown, no link and no image is made from it. A note is the model's reading
 * of the case, never a verdict: it carries its label, its author (the AI model and the run), and its certainty.
 */
export function NoteCard({ note, compact = false }: { note: InvestigationNote; compact?: boolean }) {
  const { model } = useInvestigator();
  const warn = noteWarning(model, note);
  return (
    <article className={compact ? "note compact" : "note"} data-certainty={note.certainty} aria-label={showText(`${NOTE_LABEL}, note ${note.seq}`)}>
      <header className="note-head">
        <Icon name="spark" size={14} />
        <span className="note-label">{NOTE_LABEL}</span>
        <StatusPill compact info={certaintyTone(note.certainty)} />
        <span className="muted small note-by">
          <Safe text={noteAuthor(note)} max={200} />
        </span>
      </header>
      {warn && (
        <p className="note-warn" role="note">
          <span aria-hidden="true">▲ </span>
          {warn}
        </p>
      )}
      <p className="note-text">
        <Safe text={note.text} max={4000} />
      </p>
      {note.citations.length > 0 ? (
        <ul className="cites" aria-label="Cited items">
          {note.citations.map((c, i) => (
            <Cite key={`${c.kind}:${c.id}:${i}`} c={c} />
          ))}
        </ul>
      ) : (
        <p className="muted small">This note cites nothing.</p>
      )}
      <footer className="note-foot muted small">
        Note {note.seq} · <Time iso={note.created_at} relative={false} /> UTC
      </footer>
    </article>
  );
}
