import {
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type FocusEvent as ReactFocusEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
} from "react";
import { Icon } from "../Icons";
import { filterRows, fitColumns, nextSort, sortRows, windowRange, type SortState, type SortValue } from "../table";
import { Skeleton } from "../ui";
import { showText } from "../text";

export interface Column<T> {
  key: string;
  header: string;
  /** Width in pixels, or any CSS width. A column with no width shares the rest. */
  width?: number | string;
  /**
   * Width in pixels below which the column does not shrink further. With a
   * pixel width, the column may shrink to this, and a table never scrolls sideways.
   */
  min?: number;
  /** Which columns go first when the table is too narrow: the lowest goes first. A column with none always stays. */
  priority?: number;
  /** Takes the room that is left, and shrinks first. Every other column keeps its width when its `min` is its `width`. */
  grow?: boolean;
  align?: "right";
  /** Makes the column sortable. */
  sort?: (r: T) => SortValue;
  render: (r: T) => ReactNode;
}

interface Props<T> {
  /** The accessible name of the table. */
  label: string;
  /** null while the first load runs. */
  rows: T[] | null;
  columns: Column<T>[];
  rowKey: (r: T) => string;
  /** The text that the filter field searches. */
  text: (r: T) => string;
  selectedKey: string | null;
  /** `open` is true for a click or Enter, false for an arrow key or focus. */
  onSelect: (r: T, o: { open: boolean }) => void;
  /** Shown when there are no rows. */
  empty: ReactNode;
  /** Shown above the rows when a list could not load. */
  error?: ReactNode;
  /** Extra controls on the right of the filter field. */
  tools?: ReactNode;
  rowClass?: (r: T) => string | undefined;
}

const ROW_H = 30;
const WINDOW_AT = 120;
const OVERSCAN = 8;
const HEAD_H = 28;

function allFit<T>(cols: Column<T>[]): boolean {
  return cols.length > 0 && cols.every((c) => typeof c.width === "number");
}

function DataTableInner<T>({ label, rows, columns: allColumns, rowKey, text, selectedKey, onSelect, empty, error, tools, rowClass }: Props<T>) {
  const [sort, setSort] = useState<SortState | null>(null);
  const [query, setQuery] = useState("");
  const [scrollTop, setScrollTop] = useState(0);
  const [viewH, setViewH] = useState(0);
  const [viewW, setViewW] = useState(0);
  const scroller = useRef<HTMLDivElement>(null);
  const filterInput = useRef<HTMLInputElement>(null);
  const focusKey = useRef<string | null>(null);

  const shown = useMemo(() => {
    if (!rows) return [];
    const filtered = filterRows(rows, query, text);
    const col = sort ? allColumns.find((c) => c.key === sort.key) : undefined;
    return col?.sort && sort ? sortRows(filtered, col.sort, sort.dir) : filtered;
  }, [rows, query, sort, allColumns, text]);

  // The columns that fit. A table never scrolls sideways: a narrow one drops its least important columns.
  const cols = useMemo(() => {
    if (viewW === 0 || !allFit(allColumns)) return allColumns;
    const fit = fitColumns(
      allColumns.map((c) => ({ key: c.key, width: c.width as number, min: Math.min(c.min ?? (c.width as number), c.width as number), priority: c.priority ?? 100, grow: c.grow })),
      viewW,
    );
    const w = new Map(fit.map((f) => [f.key, f.width]));
    return allColumns.filter((c) => w.has(c.key)).map((c) => ({ ...c, width: Math.floor(w.get(c.key)!) }));
  }, [allColumns, viewW]);

  const active = selectedKey === null ? -1 : shown.findIndex((r) => rowKey(r) === selectedKey);
  const windowed = shown.length > WINDOW_AT;
  const range = windowed
    ? windowRange({ scrollTop, viewHeight: viewH, rowHeight: ROW_H, total: shown.length, overscan: OVERSCAN })
    : { start: 0, end: shown.length };

  useEffect(() => {
    const el = scroller.current;
    if (!el) return;
    setViewH(el.clientHeight);
    setViewW(el.clientWidth);
    const ro =
      typeof ResizeObserver !== "undefined"
        ? new ResizeObserver(() => {
            setViewH(el.clientHeight);
            setViewW(el.clientWidth);
          })
        : null;
    ro?.observe(el);
    return () => ro?.disconnect();
  }, []);

  // Keep the selected row in view, whoever selected it, and move focus when a key did.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el || active < 0) return;
    const top = active * ROW_H;
    const view = el.clientHeight - HEAD_H;
    if (top < el.scrollTop) el.scrollTop = top;
    else if (top + ROW_H > el.scrollTop + view) el.scrollTop = top + ROW_H - view;
    if (focusKey.current !== null && focusKey.current === selectedKey) {
      const row = el.querySelector<HTMLElement>(`tr[data-i="${active}"]`);
      if (row) {
        focusKey.current = null;
        row.focus({ preventScroll: true });
      }
    }
  }, [active, selectedKey, range.start, range.end]);

  const select = useCallback(
    (i: number, open: boolean) => {
      const r = shown[i];
      if (r) onSelect(r, { open });
    },
    [shown, onSelect],
  );

  const rowFrom = (target: EventTarget | null): number => {
    const tr = (target as HTMLElement | null)?.closest?.("tr[data-i]");
    return tr ? Number(tr.getAttribute("data-i")) : -1;
  };

  const onClick = (e: ReactMouseEvent) => {
    if ((e.target as HTMLElement).closest("button, a, input")) return;
    const i = rowFrom(e.target);
    if (i >= 0) select(i, true);
  };

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const onField = (e.target as HTMLElement).closest("input");
    if (e.key === "/" && !onField) {
      e.preventDefault();
      filterInput.current?.focus();
      return;
    }
    if (onField) {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        setQuery("");
        (e.target as HTMLElement).blur();
      } else if (e.key === "ArrowDown" && shown.length > 0) {
        e.preventDefault();
        focusKey.current = rowKey(shown[0]);
        select(0, false);
      }
      return;
    }
    if (!(e.target as HTMLElement).closest(".table-scroll")) return;
    const move = (to: number) => {
      e.preventDefault();
      const i = Math.min(shown.length - 1, Math.max(0, to));
      if (shown.length === 0) return;
      focusKey.current = rowKey(shown[i]);
      select(i, false);
    };
    if (e.key === "ArrowDown") move(active < 0 ? 0 : active + 1);
    else if (e.key === "ArrowUp") move(active < 0 ? 0 : active - 1);
    else if (e.key === "Home") move(0);
    else if (e.key === "End") move(shown.length - 1);
    else if (e.key === "PageDown") move(active + Math.max(1, Math.floor(viewH / ROW_H) - 1));
    else if (e.key === "PageUp") move(active - Math.max(1, Math.floor(viewH / ROW_H) - 1));
    else if (e.key === "Enter" && !(e.target as HTMLElement).closest("button, a")) {
      const i = rowFrom(e.target);
      if (i >= 0) {
        e.preventDefault();
        select(i, true);
      }
    }
  };

  const onFocus = (e: ReactFocusEvent) => {
    const i = rowFrom(e.target);
    if (i >= 0 && i !== active && (e.target as HTMLElement).matches("tr")) select(i, false);
  };

  const body = [];
  for (let i = range.start; i < range.end; i++) {
    const r = shown[i];
    const key = rowKey(r);
    const selected = key === selectedKey;
    const cls = [selected ? "sel" : "", rowClass?.(r) ?? ""].filter(Boolean).join(" ");
    body.push(
      <tr
        key={key}
        data-i={i}
        role="row"
        aria-selected={selected}
        aria-rowindex={i + 2}
        tabIndex={selected || (active < 0 && i === 0) ? 0 : -1}
        className={cls || undefined}
      >
        {cols.map((c) => (
          <td key={c.key} role="gridcell" className={c.align === "right" ? "num" : undefined}>
            {c.render(r)}
          </td>
        ))}
      </tr>,
    );
  }

  const loading = rows === null && !error;
  const count = rows ? (shown.length === rows.length ? `${rows.length}` : `${shown.length} of ${rows.length}`) : "";

  return (
    <div className="table-wrap" onKeyDown={onKeyDown}>
      <div className="table-tools">
        <label className="filter">
          <Icon name="filter" size={14} />
          <input
            ref={filterInput}
            type="text"
            value={query}
            autoComplete="off"
            spellCheck={false}
            placeholder="Filter  ( / )"
            aria-label={`Filter ${showText(label)}`}
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>
        {count && <span className="muted mono">{count}</span>}
        {tools}
      </div>
      {error}
      <div
        ref={scroller}
        className="table-scroll"
        onScroll={(e) => windowed && setScrollTop((e.target as HTMLDivElement).scrollTop)}
        onClick={onClick}
        onFocus={onFocus}
      >
        {loading && <Skeleton />}
        {rows !== null && rows.length === 0 && <div className="table-empty">{empty}</div>}
        {rows !== null && rows.length > 0 && shown.length === 0 && (
          <div className="table-empty">Nothing matches this filter. Press Esc in the filter field to clear it.</div>
        )}
        {shown.length > 0 && (
          <table role="grid" aria-label={showText(label)} aria-rowcount={shown.length + 1} className="grid">
            <colgroup>
              {cols.map((c) => (
                <col key={c.key} style={c.width === undefined ? undefined : { width: c.width }} />
              ))}
            </colgroup>
            <thead>
              <tr role="row" aria-rowindex={1}>
                {cols.map((c) => {
                  const dir = sort && sort.key === c.key ? sort.dir : null;
                  return (
                    <th
                      key={c.key}
                      scope="col"
                      role="columnheader"
                      className={c.align === "right" ? "num" : undefined}
                      aria-sort={dir === "asc" ? "ascending" : dir === "desc" ? "descending" : c.sort ? "none" : undefined}
                    >
                      {c.sort ? (
                        <button type="button" className="th-btn" onClick={() => setSort(nextSort(sort, c.key))}>
                          {c.header}
                          <span className="sort-mark" aria-hidden="true">
                            {dir === "asc" ? "▲" : dir === "desc" ? "▼" : ""}
                          </span>
                        </button>
                      ) : (
                        c.header
                      )}
                    </th>
                  );
                })}
              </tr>
            </thead>
            <tbody>
              {range.start > 0 && (
                <tr aria-hidden="true" className="spacer" style={{ height: range.start * ROW_H }}>
                  <td colSpan={cols.length} />
                </tr>
              )}
              {body}
              {range.end < shown.length && (
                <tr aria-hidden="true" className="spacer" style={{ height: (shown.length - range.end) * ROW_H }}>
                  <td colSpan={cols.length} />
                </tr>
              )}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

export const DataTable = memo(DataTableInner) as typeof DataTableInner;
