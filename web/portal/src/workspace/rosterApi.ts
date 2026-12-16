import { portalOptions, transport, type ApiOptions, type Citation } from "../api";
import { loadAllPages, type Page } from "../paging";

export interface AgentRow {
  id: string;
  case_id: string;
  root_id: string;
  parent_id: string;
  predecessor_id: string;
  role: string;
  objective: string;
  status: string;
  why: string;
  found: string;
  provider: string;
  model: string;
  qualification: string;
  revision: string;
  created_at: string;
  deadline: string;
  tokens_in: number;
  tokens_out: number;
  attempts: number;
  handoff: null | { reason: string; next_action: string; blocked_at: string; retry_eligible: boolean };
  citations: Citation[];
}

export type AgentAction = "stop" | "redirect";

export function createRosterApi(options: ApiOptions = portalOptions) {
  const { request } = transport(options);
  return {
    list(caseId: string, isStale?: () => boolean) {
      const path = `/cases/${encodeURIComponent(caseId)}/agent-roster`;
      return loadAllPages<AgentRow>(async cursor => {
        const page = await request<Page<AgentRow>>("GET", path + (cursor ? "?cursor=" + encodeURIComponent(cursor) : ""));
        if (page.items.some(row => row.case_id !== caseId)) throw new Error("Case changed");
        return page;
      }, { key: row => row.id, maxPages: 20, isStale });
    },
    act(row: AgentRow, action: AgentAction) {
      const body = action === "stop" ? { case_id: row.case_id } : {
        case_id: row.case_id, expected_revision: row.revision, playbook_step: row.objective,
      };
      return request<unknown>("POST", `/investigations/${encodeURIComponent(row.id)}/${action}`, body);
    },
  };
}
