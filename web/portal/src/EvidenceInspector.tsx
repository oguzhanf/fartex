import { useCallback, useEffect, useState } from "react";
import { api, type CustodyChain, type CustodyEntry, type EvidenceItem } from "./api";
import { describeCustody } from "./custody";
import { formatBytes, showText } from "./text";
import { ErrorLine, Safe, Time } from "./ui";

const ACTION: Record<CustodyEntry["action"], string> = {
  received: "Received",
  verified: "Checked: stored copy matches its hash",
  verify_failed: "Check failed: stored copy does NOT match its hash",
  read: "Content read",
  exported: "Exported",
  duplicate_add: "Added again (already in this case, no copy made)",
};

function describeSource(source: unknown): string {
  const s = JSON.stringify(source);
  return s === undefined ? "none recorded" : showText(s);
}

export function EvidenceInspector({
  item,
  onClose,
}: {
  item: EvidenceItem;
  onClose: () => void;
}) {
  const [chain, setChain] = useState<CustodyChain | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(() => {
    api
      .getCustody(item.id)
      .then((c) => {
        setChain(c);
        setError(null);
      })
      .catch((e: unknown) =>
        setError(e instanceof Error ? e.message : "Could not load the custody record."),
      );
  }, [item.id]);

  useEffect(() => {
    setChain(null);
    load();
  }, [load]);

  const view = chain ? describeCustody(chain) : null;

  return (
    <aside className="inspector" aria-label="Evidence inspector">
      <div className="head">
        <h2>Evidence</h2>
        <button type="button" onClick={onClose}>
          Close (Esc)
        </button>
      </div>
      <dl>
        <dt>Original name</dt>
        <dd>
          <Safe text={item.original_name} />
        </dd>
        <dt>SHA-256</dt>
        <dd>
          <code className="hash">{showText(item.sha256)}</code>
        </dd>
        <dt>Size</dt>
        <dd>
          {formatBytes(item.size_bytes)} ({item.size_bytes} bytes)
        </dd>
        <dt>Kind</dt>
        <dd>
          <Safe text={item.kind} />
        </dd>
        <dt>Source</dt>
        <dd>
          <code className="hash">{describeSource(item.source)}</code>
        </dd>
        <dt>Collected</dt>
        <dd>
          <Time iso={item.collected_at} />
        </dd>
        <dt>Added</dt>
        <dd>
          <Time iso={item.added_at} /> by <Safe text={item.added_by} />
        </dd>
      </dl>
      <p>
        <a
          href={api.contentUrl(item.id)}
          target="_blank"
          rel="noopener"
          onClick={() => setTimeout(load, 1500)}
        >
          Download original bytes
        </a>{" "}
        <span className="muted">(adds a custody entry)</span>
      </p>

      <h3>Custody</h3>
      {error && <ErrorLine message={error} onRetry={load} />}
      {!error && !chain && <p role="status">Loading the custody record...</p>}
      {chain && view && (
        <>
          <p className={view.record.ok ? "ok" : "bad"} role="status">
            <span aria-hidden="true">{view.record.ok ? "✓ " : "▲ "}</span>
            {view.record.text}
          </p>
          <p className="muted">{view.caveat}</p>
          {view.legacyNote && <p className="muted">{view.legacyNote}</p>}
          <p className={view.file.state === "failed" ? "bad" : view.file.state === "verified" ? "ok" : "muted"} role={view.file.state === "failed" ? "alert" : "status"}>
            <span aria-hidden="true">
              {view.file.state === "failed" ? "▲ " : view.file.state === "verified" ? "✓ " : "– "}
            </span>
            {view.file.text}
            {view.file.note ? ` ${view.file.note}` : ""}
          </p>
          <table className="grid">
            <thead>
              <tr>
                <th scope="col">Time (UTC)</th>
                <th scope="col">Who</th>
                <th scope="col">What happened</th>
              </tr>
            </thead>
            <tbody>
              {chain.items.map((c) => (
                <tr key={c.id}>
                  <td>
                    <Time iso={c.at} />
                  </td>
                  <td>
                    <Safe text={c.actor} />
                  </td>
                  <td className={c.action === "verify_failed" ? "bad" : undefined}>
                    {ACTION[c.action] ?? showText(String(c.action))}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </aside>
  );
}
