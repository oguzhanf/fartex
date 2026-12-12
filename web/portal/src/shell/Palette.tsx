import { useEffect, useMemo, useRef, useState } from "react";
import { api, type CaseItem } from "../api";
import { useModal } from "../commands";
import { moveIndex } from "../keys";
import { caseHref } from "../route";
import { filterItems, type PaletteItem } from "../palette";
import { shell, useShell } from "../shellStore";
import { showText } from "../text";

/** Ctrl+K: jump to a case, a section, an evidence item or an endpoint, or run an action. */
export default function Palette() {
  useModal();
  const s = useShell();
  const [query, setQuery] = useState("");
  const [idx, setIdx] = useState(0);
  const [cases, setCases] = useState<CaseItem[]>([]);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLUListElement>(null);

  useEffect(() => {
    input.current?.focus();
    let live = true;
    api
      .listCases()
      .then((c) => live && setCases(c))
      .catch(() => undefined);
    return () => {
      live = false;
    };
  }, []);

  const items = useMemo<PaletteItem[]>(() => {
    // The open case comes first, so its actions lead the Actions group.
    const own = Object.entries(s.paletteItems)
      .sort(([a], [b]) => (a === "workspace" ? -1 : b === "workspace" ? 1 : 0))
      .flatMap(([, v]) => v);
    const caseItems: PaletteItem[] = cases.slice(0, 200).map((c) => ({
      id: `case:${c.id}`,
      group: "Cases",
      title: `${showText(c.ref, 40)} ${showText(c.title, 80)}`,
      hint: "Open case",
      keywords: [c.ref.toLowerCase()],
      run: () => {
        window.location.hash = caseHref(c.id);
      },
    }));
    return [...own, ...caseItems];
  }, [s.paletteItems, cases]);

  const shown = useMemo(() => filterItems(items, query), [items, query]);
  const cur = moveIndex(idx, 0, shown.length);

  useEffect(() => {
    list.current?.querySelector<HTMLElement>(`[data-i="${cur}"]`)?.scrollIntoView({ block: "nearest" });
  }, [cur]);

  const run = (item: PaletteItem | undefined) => {
    if (!item) return;
    shell.closePalette();
    item.run();
  };

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      shell.closePalette();
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setIdx(moveIndex(cur, e.key === "ArrowDown" ? 1 : -1, shown.length));
    } else if (e.key === "Enter") {
      e.preventDefault();
      run(shown[cur]);
    } else if (e.key === "Tab") {
      e.preventDefault();
    }
  };

  let lastGroup = "";
  return (
    <div className="overlay top" onMouseDown={(e) => e.target === e.currentTarget && shell.closePalette()}>
      <div className="dialog palette" role="dialog" aria-modal="true" aria-label="Command palette" onKeyDown={onKeyDown}>
        <input
          ref={input}
          className="palette-input"
          type="text"
          value={query}
          autoComplete="off"
          spellCheck={false}
          placeholder="Go to, search, or run an action"
          role="combobox"
          aria-expanded="true"
          aria-controls="palette-list"
          aria-activedescendant={shown.length > 0 ? `pal-${cur}` : undefined}
          aria-label="Search or run a command"
          onChange={(e) => {
            setQuery(e.target.value);
            setIdx(0);
          }}
        />
        <ul id="palette-list" ref={list} className="palette-list" role="listbox" aria-label="Results">
          {shown.length === 0 && <li className="palette-empty">Nothing matches. Try a name, a hash start or a case ref.</li>}
          {shown.map((it, i) => {
            const head = it.group !== lastGroup ? it.group : "";
            lastGroup = it.group;
            return (
              <li key={it.id} role="presentation">
                {head && (
                  <div className="palette-group" aria-hidden="true">
                    {head}
                  </div>
                )}
                <div id={`pal-${i}`} data-i={i} role="option" aria-selected={i === cur} className={i === cur ? "palette-item sel" : "palette-item"} onClick={() => run(it)} onMouseMove={() => i !== cur && setIdx(i)}>
                  <span className="palette-title">{it.title}</span>
                  {it.hint && <span className="palette-hint mono">{it.hint}</span>}
                </div>
              </li>
            );
          })}
        </ul>
        <footer className="palette-foot muted small">
          <kbd>Up</kbd> <kbd>Down</kbd> choose <kbd>Enter</kbd> run <kbd>Esc</kbd> close
        </footer>
      </div>
    </div>
  );
}
