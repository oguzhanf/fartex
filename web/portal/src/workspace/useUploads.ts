import { useCallback, useRef, useState } from "react";
import { tooLarge, uploadEvidence, type UploadHandle } from "../upload";
import { notify } from "../shellStore";
import { showText } from "../text";
import type { UploadState } from "../tone";

export interface Upload {
  key: number;
  name: string;
  size: number;
  sent: number;
  status: UploadState;
  message?: string;
}

const MAX_PARALLEL = 2;
const TOO_LARGE =
  "The file is larger than the 4 GiB limit. Nothing was sent. Split the file or choose a smaller one.";

/** The upload queue of one case: two at a time, with progress, retry and cancel. */
export function useUploads(caseId: string, onStored: () => void) {
  const [uploads, setUploads] = useState<Upload[]>([]);
  const files = useRef(new Map<number, File>());
  const handles = useRef(new Map<number, UploadHandle>());
  const queue = useRef<number[]>([]);
  const running = useRef(0);
  const nextKey = useRef(1);
  const stored = useRef(onStored);
  stored.current = onStored;

  const patch = useCallback((key: number, p: Partial<Upload>) => setUploads((u) => u.map((x) => (x.key === key ? { ...x, ...p } : x))), []);

  const pump = useCallback(() => {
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
          notify(r.duplicate ? `Already in the case: ${showText(file.name, 60)}` : `Added to the case: ${showText(file.name, 60)}`);
          stored.current();
        } else {
          patch(key, { status: "failed", message: r.message });
        }
        pump();
      });
    }
  }, [caseId, patch]);

  const addFiles = useCallback(
    (list: FileList | File[]) => {
      const added: Upload[] = [];
      for (const f of Array.from(list)) {
        const key = nextKey.current++;
        if (tooLarge(f.size)) {
          added.push({ key, name: f.name, size: f.size, sent: 0, status: "failed", message: TOO_LARGE });
          continue;
        }
        files.current.set(key, f);
        queue.current.push(key);
        added.push({ key, name: f.name, size: f.size, sent: 0, status: "queued" });
      }
      setUploads((u) => [...u, ...added]);
      pump();
    },
    [pump],
  );

  const retry = useCallback(
    (key: number) => {
      patch(key, { status: "queued", message: undefined });
      queue.current.push(key);
      pump();
    },
    [patch, pump],
  );

  const cancel = useCallback(
    (key: number) => {
      const h = handles.current.get(key);
      if (h) h.cancel();
      else {
        queue.current = queue.current.filter((k) => k !== key);
        patch(key, { status: "failed", message: "Upload cancelled. Nothing was stored." });
      }
    },
    [patch],
  );

  const dismiss = useCallback((key: number) => {
    files.current.delete(key);
    setUploads((u) => u.filter((x) => x.key !== key));
  }, []);

  const canRetry = useCallback((key: number) => files.current.has(key), []);

  return { uploads, addFiles, retry, cancel, dismiss, canRetry };
}
