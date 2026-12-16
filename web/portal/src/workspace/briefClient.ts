import { ApiError, portalOptions, transport, type ApiOptions } from "../api";
import type { BriefApi } from "./briefApi";

function segment(value: string) {
  if (!value || value === "." || value === "..") throw new Error("Invalid brief identifier.");
  return encodeURIComponent(value);
}

const root = (caseId: string) => `/cases/${segment(caseId)}/briefs` as const;
const opaque = /^[a-zA-Z0-9_-]{1,128}$/;

export function briefFailure(error: unknown) {
  return error instanceof ApiError && [401, 403, 404].includes(error.status) ? "denied" : "error";
}

export function createBriefApi(opts: ApiOptions = portalOptions): BriefApi {
  const { request } = transport(opts);
  return {
    list: (c) => request("GET", root(c)),
    async citation(c, { kind, id, revision, digest }) {
      if (!opaque.test(kind) || !opaque.test(id) || !/^[1-9][0-9]{0,18}$/.test(revision) ||
          BigInt(revision) > 9223372036854775807n || !/^[a-f0-9]{64}$/.test(digest)) {
        throw new Error("Invalid citation identity.");
      }
      const query = new URLSearchParams({ revision, digest });
      return request("GET", `${root(c)}/citations/${kind}/${id}?${query}`);
    },
    review: (c, input) => request("POST", `${root(c)}/reviews`, input),
    judgement: (c, input) => request("POST", `${root(c)}/judgements`, input),
    promote: (c, input) => request("POST", `${root(c)}/records`, input),
    preview: (c, input) => request("POST", `${root(c)}/previews`, input),
    approve: (c, input) => request("POST", `${root(c)}/releases`, input),
    fileUrl: (c, release, format) => `/api/v1${root(c)}/releases/${segment(release)}/files/${format}`,
    schedule: (c, schedule, input) => request("PUT", `${root(c)}/schedules/${segment(schedule)}`, input),
    trigger: (c, input) => request("POST", `${root(c)}/triggers`, input),
    deadline: (c, input) => request("POST", `${root(c)}/deadlines`, input),
    receipt: (c, release, input) => request("POST", `${root(c)}/releases/${segment(release)}/receipts`, input),
  };
}
