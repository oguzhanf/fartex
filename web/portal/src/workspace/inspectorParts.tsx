import { useMemo, useState, type ReactNode } from "react";
import { Icon, type IconName } from "../Icons";
import { Parts } from "../Shown";
import { showText } from "../text";
import { IconButton, Safe } from "../ui";
import { kindWord, rowName, rowsToShow, type RowIn } from "./entityRows";
import { rawHint } from "./rawHint";

/** Lines of a raw record. Each line passes through showText, so nothing in it can hide. */
function rawLines(value: unknown, full: boolean): string[] {
  return (JSON.stringify(value, null, 2) ?? "").split("\n").map(line => {
    if (!full) return showText(line);
    // Keep the entire reviewed projection while respecting the text helper's per-call limit.
    return (line.match(/.{1,4096}/gsu) ?? []).map(chunk => showText(chunk, 4096)).join("");
  });
}

export function Raw({ value, full = false }: { value: unknown; full?: boolean }) {
  const lines = useMemo(() => rawLines(value, full), [value, full]);
  return (
    <details className="insp-section raw">
      <summary>
        <Icon name="chevronRight" size={12} />
        <h3>Raw record</h3>
        <span className="muted small">{rawHint(value)}</span>
      </summary>
      <pre className="raw-block mono">{lines.join("\n")}</pre>
    </details>
  );
}

export function Props({ children }: { children: ReactNode }) {
  return <dl className="props">{children}</dl>;
}
export function Prop({ name, children }: { name: string; children: ReactNode }) {
  return (
    <>
      <dt>{name}</dt>
      <dd>{children}</dd>
    </>
  );
}

export function Related({ children }: { children: ReactNode }) {
  return <ul className="related">{children}</ul>;
}
export function Link({ icon, text, hint, onClick }: { icon: IconName; text: string; hint?: ReactNode; onClick: () => void }) {
  return (
    <li>
      <button type="button" className="related-link" onClick={onClick}>
        <Icon name={icon} size={14} />
        <span className="related-text">
          <Safe text={text} max={80} />
        </span>
        {hint}
      </button>
    </li>
  );
}

export function Head({
  icon,
  kind,
  name,
  meta,
  actions,
  onClose,
}: {
  icon: IconName;
  kind: string;
  name: string;
  meta: ReactNode;
  actions?: ReactNode;
  onClose: () => void;
}) {
  return (
    <div className="insp-head">
      <div className="insp-kind">
        <Icon name={icon} />
        <span>{kind}</span>
        <span className="grow" />
        <IconButton icon="close" label="Close the inspector (Esc)" onClick={onClose} />
      </div>
      <h2 className="insp-name">
        <Safe text={name} max={120} />
      </h2>
      <div className="insp-meta">{meta}</div>
      {actions && <div className="insp-actions">{actions}</div>}
    </div>
  );
}

/**
 * A list of entities, one to a row, left-aligned: [kind icon] [name] [kind word]. A path loses its middle (the full name is in the
 * tooltip); a long list shows eight rows and "Show all N". Every name goes through the text module.
 */
export function EntityRows({ items, isLink, onPick }: { items: readonly RowIn[]; isLink: (r: RowIn) => boolean; onPick: (r: RowIn) => void }) {
  const [all, setAll] = useState(false);
  const { rows, button } = rowsToShow(items, all);
  return (
    <div className="entity-rows">
      <ul className="entity-list">
        {rows.map((r) => {
          const icon = (ENTITY_ICON as Record<string, IconName | undefined>)[r.kind] ?? "evidence";
          const body = (
            <>
              <Icon name={icon} size={14} />
              <span className="entity-name" title={showText(r.display)}>
                <Parts parts={rowName(r.kind, r.display)} />
              </span>
              <span className="entity-kind">
                <Safe text={kindWord(r.kind, r.role)} max={20} />
              </span>
            </>
          );
          return (
            <li key={`${r.kind}:${r.id}`}>
              {isLink(r) ? (
                <button type="button" className="entity-row" onClick={() => onPick(r)}>
                  {body}
                </button>
              ) : (
                <span className="entity-row plain">{body}</span>
              )}
            </li>
          );
        })}
      </ul>
      {button && (
        <button type="button" className="linkish entity-more" aria-expanded={all} onClick={() => setAll((v) => !v)}>
          {button}
        </button>
      )}
    </div>
  );
}
const ENTITY_ICON = { host: "host", account: "account", process: "process", file: "file", address: "address" } as const;
