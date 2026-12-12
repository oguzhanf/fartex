import { useCallback, useEffect, useRef, useState } from "react";
import { api, type CaseItem, type EvidenceItem, type Finding } from "./api";
import { EvidenceInspector } from "./EvidenceInspector";
import { describeLive, openEventStream, type LiveState } from "./events";
import { moveIndex } from "./keys";
import { formatBytes, showText } from "./text";
import { tooLarge, uploadEvidence, type UploadHandle } from "./upload";
import { ErrorLine, Safe, STATUS_LABEL, Time, forPage, onControl, useKeydown } from "./ui";

type UploadStatus = "queued" | "uploading" | "finishing" | "done" | "duplicate" | "failed";
interface Upload {
  key: number;
  name: string;
  size: number;
  sent: number;
  status: UploadStatus;
  message?: string;
}

const MAX_PARALLEL = 2;
const LIVE_GLYPH: Record<LiveState["kind"], string> = {
  live: "●",
  connecting: "◐",
  reconnecting: "◐",
  offline: "▲",
};
const SEVERITIES = new Set(["info", "low", "medium", "high", "critical"]);
const CERTAINTY_WORD = { observed: "Observed", inferred: "Inferred", possible: "Possible" };

function uploadText(u: Upload): string {
  switch (u.status) {
    case "queued":
      return "Waiting";
    case "uploading":
      return `Uploading ${Math.floor((u.sent / Math.max(1, u.size)) * 100)}% (${formatBytes(u.sent)} of ${formatBytes(u.size)})`;
    case "finishing":
      return "Sent. The server is storing and checking the file.";
    case "done":
      return "Added to the case.";
    case "duplicate":
      return "Already in this case. No copy was made. The repeat is recorded in custody.";
    case "failed":
      return u.message ? showText(u.message) : "Failed.";
  }
}

export function CaseScreen({ caseId }: { caseId: string }) {
  const [kase, setKase] = useState<CaseItem | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [evidence, setEvidence] = useState<EvidenceItem[] | null>(null);
  const [findings, setFindings] = useState<Finding[] | null>(null);
  const [listError, setListError] = useState<string | null>(null);
  const [live, setLive] = useState<LiveState>({ kind: "connecting" });
  const [sel, setSel] = useState(0);
  const [inspect, setInspect] = useState(false);
  const [uploads, setUploads] = useState<Upload[]>([]);
  const [dragging, setDragging] = useState(false);

  const rows = useRef<(HTMLTableRowElement | null)[]>([]);
  const picker = useRef<HTMLInputElement>(null);
  const refreshTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  // --- data -------------------------------------------------------------
  const refresh = useCallback(() => {
    Promise.all([api.listEvidence(caseId), api.listFindings(caseId)])
      .then(([e, f]) => {
        setEvidence(e);
        setFindings(f);
        setListError(null);
      })
      .catch((e: unknown) =>
        setListError(e instanceof Error ? e.message : "Could not load the case."),
      );
  }, [caseId]);

  // Several events in a burst cause one reload.
  const refreshSoon = useCallback(() => {
    clearTimeout(refreshTimer.current);
    refreshTimer.current = setTimeout(refresh, 150);
  }, [refresh]);

  useEffect(() => {
    api
      .getCase(caseId)
      .then(setKase)
      .catch((e: unknown) =>
        setLoadError(
          e instanceof Error && (e as { status?: number }).status === 404
            ? "This case was not found. Press g then c to return to the case list."
            : e instanceof Error
              ? e.message
              : "Could not load the case.",
        ),
      );
    refresh();
    const stream = openEventStream({
      url: api.eventsUrl(caseId),
      onEvent: refreshSoon,
      onState: (s) => {
        setLive(s);
        // After a reconnect, reload once so nothing is missed.
        if (s.kind === "live") refreshSoon();
      },
      onUnauthorized: () => window.dispatchEvent(new Event("fartex:unauthorized")),
    });
    return () => {
      stream.close();
      clearTimeout(refreshTimer.current);
    };
  }, [caseId, refresh, refreshSoon]);

  // A file dropped outside the drop zone must not make the browser leave the page.
  useEffect(() => {
    const stop = (e: DragEvent) => e.preventDefault();
    window.addEventListener("dragover", stop);
    window.addEventListener("drop", stop);
    return () => {
      window.removeEventListener("dragover", stop);
      window.removeEventListener("drop", stop);
    };
  }, []);

  // --- uploads ----------------------------------------------------------
  const files = useRef(new Map<number, File>());
  const handles = useRef(new Map<number, UploadHandle>());
  const queue = useRef<number[]>([]);
  const running = useRef(0);
  const nextKey = useRef(1);

  const patch = (key: number, p: Partial<Upload>) =>
    setUploads((u) => u.map((x) => (x.key === key ? { ...x, ...p } : x)));

  const pump = () => {
    while (running.current < MAX_PARALLEL && queue.current.length > 0) {
      const key = queue.current.shift()!;
      const file = files.current.get(key);
      if (!file) continue;
      running.current += 1;
      patch(key, { status: "uploading", sent: 0, message: undefined });
      const h = uploadEvidence(caseId, file, (sent, total) =>
        patch(key, { sent, status: sent >= total ? "finishing" : "uploading" }),
      );
      handles.current.set(key, h);
      void h.done.then((r) => {
        running.current -= 1;
        handles.current.delete(key);
        if (r.ok) {
          files.current.delete(key);
          patch(key, { status: r.duplicate ? "duplicate" : "done" });
          refreshSoon();
        } else {
          patch(key, { status: "failed", message: r.message });
        }
        pump();
      });
    }
  };

  const addFiles = (list: FileList | File[]) => {
    const added: Upload[] = [];
    for (const f of Array.from(list)) {
      const key = nextKey.current++;
      if (tooLarge(f.size)) {
        added.push({
          key,
          name: f.name,
          size: f.size,
          sent: 0,
          status: "failed",
          message: "The file is larger than the 4 GiB limit. Nothing was sent. Split the file or choose a smaller one.",
        });
        continue;
      }
      files.current.set(key, f);
      queue.current.push(key);
      added.push({ key, name: f.name, size: f.size, sent: 0, status: "queued" });
    }
    setUploads((u) => [...u, ...added]);
    pump();
  };

  const retry = (key: number) => {
    patch(key, { status: "queued", message: undefined });
    queue.current.push(key);
    pump();
  };
  const cancel = (key: number) => {
    const h = handles.current.get(key);
    if (h) h.cancel();
    else {
      queue.current = queue.current.filter((k) => k !== key);
      patch(key, { status: "failed", message: "Upload cancelled. Nothing was stored." });
    }
  };
  const dismiss = (key: number) => {
    files.current.delete(key);
    setUploads((u) => u.filter((x) => x.key !== key));
  };

  // --- keyboard ---------------------------------------------------------
  const list = evidence ?? [];
  const cur = moveIndex(sel, 0, list.length);
  const focusRow = (i: number) => rows.current[i]?.focus();

  useKeydown((e) => {
    if (!forPage(e)) return;
    if (e.key === "Escape" && inspect) {
      e.preventDefault();
      setInspect(false);
      focusRow(cur);
    } else if (e.key === "u") {
      e.preventDefault();
      picker.current?.click();
    } else if ((e.key === "ArrowDown" || e.key === "ArrowUp") && list.length > 0) {
      e.preventDefault();
      const i = moveIndex(cur, e.key === "ArrowDown" ? 1 : -1, list.length);
      setSel(i);
      focusRow(i);
    } else if (e.key === "Enter" && !onControl(e) && list.length > 0) {
      e.preventDefault();
      setInspect(true);
    }
  });

  const selected = cur >= 0 ? list[cur] : undefined;

  if (loadError) {
    return (
      <main>
        <ErrorLine message={loadError} />
      </main>
    );
  }

  return (
    <main className={inspect && selected ? "split" : undefined}>
      <div className="primary">
        <div className="head">
          <h1>
            {kase ? (
              <>
                <Safe text={kase.ref} /> <Safe text={kase.title} />
              </>
            ) : (
              "Loading case..."
            )}
          </h1>
          <span className="meta">
            {kase ? `Status: ${STATUS_LABEL[kase.status] ?? showText(String(kase.status))}` : ""}
          </span>
          <span className={`live ${live.kind}`} role="status" aria-live="polite">
            <span aria-hidden="true">{LIVE_GLYPH[live.kind]}</span> {describeLive(live)}
          </span>
        </div>

        {listError && <ErrorLine message={listError} onRetry={refresh} />}

        <section aria-labelledby="ev-h">
          <div className="head">
            <h2 id="ev-h">Evidence</h2>
            <button type="button" onClick={() => picker.current?.click()}>
              Add evidence (u)
            </button>
            <input
              ref={picker}
              type="file"
              multiple
              hidden
              onChange={(e) => {
                if (e.target.files) addFiles(e.target.files);
                e.target.value = "";
              }}
            />
          </div>
          <div
            className={dragging ? "drop over" : "drop"}
            onDragOver={(e) => {
              e.preventDefault();
              setDragging(true);
            }}
            onDragLeave={() => setDragging(false)}
            onDrop={(e) => {
              e.preventDefault();
              setDragging(false);
              addFiles(e.dataTransfer.files);
            }}
          >
            Drop files here to add them to this case.
          </div>

          {uploads.length > 0 && (
            <ul className="uploads" aria-label="Uploads">
              {uploads.map((u) => (
                <li key={u.key} className={u.status === "failed" ? "bad" : undefined}>
                  <Safe text={u.name} max={80} />{" "}
                  <span className="muted">{formatBytes(u.size)}</span>
                  {(u.status === "uploading" || u.status === "finishing") && (
                    <progress
                      max={u.size || 1}
                      value={u.sent}
                      aria-label={`Upload progress for ${showText(u.name, 80)}`}
                    />
                  )}
                  <div>{uploadText(u)}</div>
                  <span className="actions">
                    {u.status === "failed" && files.current.has(u.key) && (
                      <button type="button" onClick={() => retry(u.key)}>
                        Add again
                      </button>
                    )}
                    {(u.status === "queued" || u.status === "uploading") && (
                      <button type="button" onClick={() => cancel(u.key)}>
                        Cancel
                      </button>
                    )}
                    {(u.status === "done" || u.status === "duplicate" || u.status === "failed") && (
                      <button type="button" onClick={() => dismiss(u.key)}>
                        Dismiss
                      </button>
                    )}
                  </span>
                </li>
              ))}
            </ul>
          )}

          {evidence === null && !listError && <p role="status">Loading evidence...</p>}
          {evidence && evidence.length === 0 && (
            <p>No evidence yet. Drop a file here or press u.</p>
          )}
          {evidence && evidence.length > 0 && (
            <table className="grid">
              <caption className="sr">Evidence. Arrow keys move, Enter opens the inspector.</caption>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col">Kind</th>
                  <th scope="col">Size</th>
                  <th scope="col">SHA-256</th>
                  <th scope="col">Added (UTC)</th>
                </tr>
              </thead>
              <tbody>
                {evidence.map((ev, i) => (
                  <tr
                    key={ev.id}
                    ref={(el) => {
                      rows.current[i] = el;
                    }}
                    tabIndex={i === cur ? 0 : -1}
                    aria-selected={i === cur}
                    className={i === cur ? "sel" : undefined}
                    onFocus={() => setSel(i)}
                    onClick={() => {
                      setSel(i);
                      setInspect(true);
                    }}
                  >
                    <td className="wide">
                      <Safe text={ev.original_name} max={120} />
                    </td>
                    <td>
                      <Safe text={ev.kind} max={30} />
                    </td>
                    <td className="num">{formatBytes(ev.size_bytes)}</td>
                    <td>
                      <code title={showText(ev.sha256)}>
                        <Safe text={ev.sha256.slice(0, 12)} />
                      </code>
                    </td>
                    <td>
                      <Time iso={ev.added_at} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>

        <section aria-labelledby="fi-h">
          <h2 id="fi-h">Findings</h2>
          {findings === null && !listError && <p role="status">Loading findings...</p>}
          {findings && findings.length === 0 && (
            <p>No findings yet. Findings appear here when analysis records them.</p>
          )}
          {findings && findings.length > 0 && (
            <table className="grid">
              <thead>
                <tr>
                  <th scope="col">Finding</th>
                  <th scope="col">Severity</th>
                  <th scope="col">Certainty</th>
                  <th scope="col">Happened (UTC)</th>
                  <th scope="col">Summary</th>
                </tr>
              </thead>
              <tbody>
                {findings.map((f) => (
                  <tr key={f.id}>
                    <td className="wide">
                      <Safe text={f.title} max={120} />
                    </td>
                    <td>
                      <span className={`sev ${SEVERITIES.has(f.severity) ? f.severity : "unknown"}`}>
                        {showText(String(f.severity))}
                      </span>
                    </td>
                    <td>
                      <span className={`cert ${f.certainty in CERTAINTY_WORD ? f.certainty : "unknown"}`}>
                        {CERTAINTY_WORD[f.certainty] ?? showText(String(f.certainty))}
                      </span>
                    </td>
                    <td>
                      <Time iso={f.occurred_at} />
                      {f.uncertainty_s ? ` (+/- ${f.uncertainty_s} s)` : ""}
                    </td>
                    <td className="wide">
                      <Safe text={f.summary} max={300} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>

        <p className="hints">
          Keys: <kbd>Up</kbd> <kbd>Down</kbd> move, <kbd>Enter</kbd> inspect evidence,{" "}
          <kbd>Esc</kbd> close, <kbd>u</kbd> add evidence, <kbd>g</kbd> then <kbd>c</kbd> case list.
        </p>
      </div>

      {inspect && selected && (
        <EvidenceInspector
          item={selected}
          onClose={() => {
            setInspect(false);
            focusRow(cur);
          }}
        />
      )}
    </main>
  );
}
