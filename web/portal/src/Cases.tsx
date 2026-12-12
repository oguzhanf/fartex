import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { api, type CaseItem } from "./api";
import { useCommand, useModal } from "./commands";
import { Icon } from "./Icons";
import { caseHref } from "./route";
import { shell } from "./shellStore";
import { StatusPill } from "./StatusPill";
import type { Column } from "./tables/DataTable";
import { DataTable } from "./tables/DataTable";
import { caseSummary } from "./caseSummary";
import { caseTone } from "./tone";
import { ErrorLine, RefChip, Safe, Time } from "./ui";

/** Up to this many cases, the table is only as tall as its rows, and a summary sits below it. */
const FEW = 12;

const rowKey = (c: CaseItem) => c.id;
const rowText = (c: CaseItem) => `${c.ref} ${c.title} ${c.status}`;
const time = (iso: string) => {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? null : t;
};

const COLUMNS: Column<CaseItem>[] = [
  { key: "ref", header: "Ref", width: 110, sort: (c) => c.ref, render: (c) => <RefChip text={c.ref} /> },
  {
    key: "title",
    header: "Title",
    width: 280,
    sort: (c) => c.title,
    render: (c) => (
      <a className="row-link" href={caseHref(c.id)}>
        <Safe text={c.title} max={160} />
      </a>
    ),
  },
  { key: "status", header: "State", width: 130, sort: (c) => caseTone(c.status).label, render: (c) => <StatusPill info={caseTone(c.status)} /> },
  { key: "by", header: "Opened by", width: 130, sort: (c) => c.created_by_name ?? c.created_by ?? "", render: (c) => (c.created_by_name || c.created_by ? <Safe text={c.created_by_name ?? c.created_by ?? ""} max={30} /> : <span className="muted">unknown</span>) },
  { key: "created", header: "Opened (UTC)", width: 260, sort: (c) => time(c.created_at), render: (c) => <Time iso={c.created_at} /> },
];

function NewCase({ onClose, onCreated }: { onClose: () => void; onCreated: (c: CaseItem) => void }) {
  useModal();
  const [title, setTitle] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);

  const create = (ev: FormEvent) => {
    ev.preventDefault();
    const t = title.trim();
    if (t.length < 1 || t.length > 200) {
      setError("The title must be 1 to 200 characters.");
      return;
    }
    setSaving(true);
    setError(null);
    api
      .createCase(t)
      .then(onCreated)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : "The case was not created. Try again."))
      .finally(() => setSaving(false));
  };

  return (
    <div className="overlay" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <form
        className="dialog small"
        role="dialog"
        aria-modal="true"
        aria-label="New case"
        onSubmit={create}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            onClose();
          }
        }}
      >
        <header className="dialog-head">
          <h2>New case</h2>
        </header>
        <div className="dialog-body">
          <label htmlFor="case-title">Case title</label>
          <input id="case-title" ref={input} className="field" value={title} maxLength={200} autoComplete="off" onChange={(e) => setTitle(e.target.value)} />
          {error && <ErrorLine message={error} />}
          <div className="row">
            <button type="button" className="btn" onClick={onClose}>
              Cancel (Esc)
            </button>
            <button type="submit" className="btn primary" disabled={saving}>
              {saving ? "Creating..." : "Create case"}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
}

export function Cases() {
  const [items, setItems] = useState<CaseItem[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [sel, setSel] = useState<string | null>(null);
  const [adding, setAdding] = useState(() => shell.takePending("newCase"));

  const load = useCallback(() => {
    setError(null);
    api
      .listCases()
      .then(setItems)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : "Could not load cases."));
  }, []);
  useEffect(load, [load]);
  useEffect(() => {
    document.title = "Cases - fartex";
  }, []);
  useCommand("newCase", () => setAdding(true));

  const open = useCallback((c: CaseItem) => {
    window.location.hash = caseHref(c.id);
  }, []);
  const onSelect = useCallback(
    (c: CaseItem, o: { open: boolean }) => {
      setSel(c.id);
      if (o.open) open(c);
    },
    [open],
  );

  const few = items !== null && items.length > 0 && items.length <= FEW;
  const summary = useMemo(() => (items && items.length > 0 ? caseSummary(items) : null), [items]);

  const tools = useMemo(
    () => (
      <button type="button" className="btn small primary" onClick={() => setAdding(true)}>
        <Icon name="plus" size={14} /> New case (n)
      </button>
    ),
    [],
  );

  return (
    <div className={few ? "page-table few" : "page-table"}>
      <DataTable
        label="Cases"
        rows={items}
        columns={COLUMNS}
        rowKey={rowKey}
        text={rowText}
        selectedKey={sel}
        onSelect={onSelect}
        error={error ? <ErrorLine message={error} onRetry={load} /> : undefined}
        tools={tools}
        empty={
          <p>
            No cases yet. Press <kbd>n</kbd> to create the first case.
          </p>
        }
      />
      {few && summary && (
        <p className="case-strip">
          <span>{summary.words}</span>
          {summary.states.map((s) => (
            <span key={s.status} className="case-strip-item">
              <StatusPill compact info={caseTone(s.status)} />
              <span className="mono">{s.count}</span>
            </span>
          ))}
        </p>
      )}
      {adding && (
        <NewCase
          onClose={() => setAdding(false)}
          onCreated={(c) => {
            setAdding(false);
            open(c);
          }}
        />
      )}
    </div>
  );
}
