import { StatusPill } from "../StatusPill";
import { formatBytes, showText } from "../text";
import { uploadTone } from "../tone";
import { IconButton, Safe } from "../ui";
import type { Upload } from "./useUploads";

function uploadText(u: Upload): string {
  switch (u.status) {
    case "queued":
      return "Waiting";
    case "uploading":
      return `${Math.floor((u.sent / Math.max(1, u.size)) * 100)}% (${formatBytes(u.sent)} of ${formatBytes(u.size)})`;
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

interface Props {
  uploads: Upload[];
  canRetry: (key: number) => boolean;
  onRetry: (key: number) => void;
  onCancel: (key: number) => void;
  onDismiss: (key: number) => void;
}

/** Uploads float over the canvas, so adding a file never moves a table. */
export function UploadTray({ uploads, canRetry, onRetry, onCancel, onDismiss }: Props) {
  if (uploads.length === 0) return null;
  return (
    <section className="upload-tray" aria-label="Uploads">
      <ul>
        {uploads.map((u) => (
          <li key={u.key} className={u.status === "failed" ? "bad" : undefined}>
            <div className="upload-head">
              <Safe text={u.name} max={50} className="upload-name" />
              <span className="muted mono small">{formatBytes(u.size)}</span>
              <StatusPill compact info={uploadTone(u.status)} />
            </div>
            {(u.status === "uploading" || u.status === "finishing") && (
              <progress className="bar" max={u.size || 1} value={u.sent} aria-label={`Upload progress for ${showText(u.name, 80)}`} />
            )}
            <div className="small muted" role={u.status === "failed" ? "alert" : undefined}>
              {uploadText(u)}
            </div>
            <div className="row tight">
              {u.status === "failed" && canRetry(u.key) && (
                <button type="button" className="btn small" onClick={() => onRetry(u.key)}>
                  Add again
                </button>
              )}
              {(u.status === "queued" || u.status === "uploading") && (
                <button type="button" className="btn small" onClick={() => onCancel(u.key)}>
                  Cancel
                </button>
              )}
              {(u.status === "done" || u.status === "duplicate" || u.status === "failed") && <IconButton icon="close" label={`Dismiss ${showText(u.name, 60)}`} onClick={() => onDismiss(u.key)} />}
            </div>
          </li>
        ))}
      </ul>
    </section>
  );
}
