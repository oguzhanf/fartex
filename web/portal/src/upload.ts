import type { EvidenceItem } from "./api";

export const MAX_UPLOAD_BYTES = 4 * 1024 ** 3;

export function tooLarge(size: number): boolean {
  return size > MAX_UPLOAD_BYTES;
}

/** Say in plain words what failed and what to do. Status 0 means no answer. */
export function describeUploadFailure(
  status: number,
  serverMessage?: string,
): string {
  switch (status) {
    case 0:
      return "The connection dropped before the upload finished. Nothing was stored. Check that fartex is running. Add the file again.";
    case 400:
      return serverMessage || "The server could not read the upload. Nothing was stored. Add the file again.";
    case 401:
      return "Your sign-in has ended. Nothing was stored. Sign in again, then add the file again.";
    case 403:
      return "The server refused the upload. Nothing was stored. Reload the page, then add the file again.";
    case 404:
      return "The server does not know this case. Nothing was stored. Go back to the case list and open the case again.";
    case 413:
      return "The file is larger than the 4 GiB limit. Nothing was stored. Split the file or choose a smaller one.";
    default:
      return "The server could not store the file. Nothing was stored. Add the file again. If it fails again, check the fartex logs.";
  }
}

export type UploadResult =
  | { ok: true; duplicate: boolean; item: EvidenceItem }
  | { ok: false; status: number; message: string };

/** Read the answer to an upload: 201, or 200 with `duplicate: true`. */
export function parseUploadResponse(status: number, text: string): UploadResult {
  let body: Record<string, unknown> | null = null;
  try {
    const v: unknown = JSON.parse(text);
    if (v && typeof v === "object") body = v as Record<string, unknown>;
  } catch {
    body = null;
  }
  if ((status === 200 || status === 201) && body) {
    return {
      ok: true,
      duplicate: body.duplicate === true,
      item: body as unknown as EvidenceItem,
    };
  }
  const msg = body && typeof body.message === "string" ? body.message : undefined;
  return { ok: false, status, message: describeUploadFailure(status, msg) };
}

export interface UploadHandle {
  done: Promise<UploadResult>;
  cancel(): void;
}

/**
 * Send one file to a case. Uses XMLHttpRequest because fetch cannot report
 * upload progress. The file is streamed by the browser, never read into memory.
 */
export function uploadEvidence(
  caseId: string,
  file: File,
  onProgress: (sent: number, total: number) => void,
): UploadHandle {
  const xhr = new XMLHttpRequest();
  const done = new Promise<UploadResult>((resolve) => {
    xhr.open("POST", `/api/v1/cases/${encodeURIComponent(caseId)}/evidence`);
    xhr.setRequestHeader("X-Fartex-Request", "1");
    xhr.setRequestHeader("Accept", "application/json");
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onProgress(e.loaded, e.total);
    };
    xhr.onload = () => {
      if (xhr.status === 401) window.dispatchEvent(new Event("fartex:unauthorized"));
      resolve(parseUploadResponse(xhr.status, xhr.responseText));
    };
    xhr.onerror = () =>
      resolve({ ok: false, status: 0, message: describeUploadFailure(0) });
    xhr.onabort = () =>
      resolve({
        ok: false,
        status: 0,
        message: "Upload cancelled. Nothing was stored.",
      });
    const form = new FormData();
    form.append("file", file, file.name);
    xhr.send(form);
  });
  return { done, cancel: () => xhr.abort() };
}
