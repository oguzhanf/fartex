import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { api, type CaseItem } from "./api";
import { moveIndex } from "./keys";
import { showText } from "./text";
import { caseHref } from "./route";
import { ErrorLine, Safe, STATUS_LABEL, Time, forPage, onControl, useKeydown } from "./ui";

export function Cases() {
  const [items, setItems] = useState<CaseItem[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [sel, setSel] = useState(0);
  const [adding, setAdding] = useState(false);
  const [title, setTitle] = useState("");
  const [formError, setFormError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const rows = useRef<(HTMLTableRowElement | null)[]>([]);
  const titleInput = useRef<HTMLInputElement>(null);

  const load = useCallback(() => {
    setError(null);
    api
      .listCases()
      .then(setItems)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : "Could not load cases."));
  }, []);
  useEffect(load, [load]);
  useEffect(() => {
    if (adding) titleInput.current?.focus();
  }, [adding]);

  const open = (c: CaseItem) => {
    window.location.hash = caseHref(c.id);
  };

  useKeydown((e) => {
    if (!forPage(e)) return;
    const list = items ?? [];
    if (e.key === "n") {
      e.preventDefault();
      setAdding(true);
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (list.length === 0) return;
      e.preventDefault();
      const i = moveIndex(sel, e.key === "ArrowDown" ? 1 : -1, list.length);
      setSel(i);
      rows.current[i]?.focus();
    } else if (e.key === "Enter" && !onControl(e)) {
      const c = list[moveIndex(sel, 0, list.length)];
      if (c) {
        e.preventDefault();
        open(c);
      }
    }
  });

  const create = (ev: FormEvent) => {
    ev.preventDefault();
    const t = title.trim();
    if (t.length < 1 || t.length > 200) {
      setFormError("The title must be 1 to 200 characters.");
      return;
    }
    setSaving(true);
    setFormError(null);
    api
      .createCase(t)
      .then((c) => open(c))
      .catch((e: unknown) =>
        setFormError(e instanceof Error ? e.message : "The case was not created. Try again."),
      )
      .finally(() => setSaving(false));
  };

  return (
    <main>
      <div className="head">
        <h1>Cases</h1>
        {!adding && (
          <button type="button" onClick={() => setAdding(true)}>
            New case (n)
          </button>
        )}
      </div>

      {adding && (
        <form
          className="row"
          onSubmit={create}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              setAdding(false);
              setTitle("");
              setFormError(null);
            }
          }}
        >
          <label htmlFor="case-title">Case title</label>
          <input
            id="case-title"
            ref={titleInput}
            value={title}
            maxLength={200}
            size={50}
            onChange={(e) => setTitle(e.target.value)}
          />
          <button type="submit" disabled={saving}>
            {saving ? "Creating..." : "Create case"}
          </button>
          <button type="button" onClick={() => setAdding(false)}>
            Cancel (Esc)
          </button>
          {formError && <ErrorLine message={formError} />}
        </form>
      )}

      {error && <ErrorLine message={error} onRetry={load} />}
      {!error && items === null && <p role="status">Loading cases...</p>}
      {items && items.length === 0 && (
        <p>No cases yet. Press n to create the first case.</p>
      )}
      {items && items.length > 0 && (
        <table className="grid">
          <caption className="sr">Cases. Arrow keys move, Enter opens.</caption>
          <thead>
            <tr>
              <th scope="col">Ref</th>
              <th scope="col">Title</th>
              <th scope="col">Status</th>
              <th scope="col">Created (UTC)</th>
            </tr>
          </thead>
          <tbody>
            {items.map((c, i) => (
              <tr
                key={c.id}
                ref={(el) => {
                  rows.current[i] = el;
                }}
                tabIndex={i === sel ? 0 : -1}
                aria-selected={i === sel}
                className={i === sel ? "sel" : undefined}
                onFocus={() => setSel(i)}
                onClick={(e) => {
                  setSel(i);
                  if (!(e.target as HTMLElement).closest("a")) open(c);
                }}
              >
                <td>
                  <a href={caseHref(c.id)}>
                    <Safe text={c.ref} />
                  </a>
                </td>
                <td className="wide">
                  <Safe text={c.title} />
                </td>
                <td>{STATUS_LABEL[c.status] ?? showText(String(c.status))}</td>
                <td>
                  <Time iso={c.created_at} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="hints">
        Keys: <kbd>n</kbd> new case, <kbd>Up</kbd> <kbd>Down</kbd> move,{" "}
        <kbd>Enter</kbd> open.
      </p>
    </main>
  );
}
