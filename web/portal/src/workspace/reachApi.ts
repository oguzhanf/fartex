import { portalOptions, transport, type ApiOptions, type ReachDecision, type ReachProposal, type ReachRequest, type ReachTarget } from "../api";

export function createReachApi(opts: ApiOptions = {}) {
  const { request, items } = transport(opts);
  const path = (caseId: string) => `/cases/${encodeURIComponent(caseId)}/reach-requests`;
  return {
    listReachTargets: (caseId: string) => items<ReachTarget>(`/cases/${encodeURIComponent(caseId)}/collection-targets`),
    listReachRequests: (caseId: string) => items<ReachRequest>(path(caseId)),
    createReachRequest: (caseId: string, proposal: ReachProposal) => request<ReachRequest>("POST", path(caseId), proposal),
    decideReachRequest: (caseId: string, requestId: string, decision: ReachDecision, revision?: number) =>
      request<ReachRequest>("POST", `${path(caseId)}/${encodeURIComponent(requestId)}/${decision}`, decision === "approve" ? { revision } : {}),
  };
}

export const reachApi = createReachApi(portalOptions);
