import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vitest";
import { AgentDetails } from "./workspace/AgentRoster";
import { createRosterApi, type AgentRow } from "./workspace/rosterApi";

const lead = "00000000-0000-4000-8000-000000000001";
const child: AgentRow = {
  case_id: "synthetic", id: "00000000-0000-4000-8000-000000000002", root_id: lead, parent_id: lead, predecessor_id: "",
  role: "analysis", objective: "identity", status: "running", why: "Compare observations", found: "identity_reviewed",
  provider: "anthropic", model: "Reader 7", qualification: "replay", revision: "b".repeat(32),
  created_at: "2026-01-01T00:00:00Z", deadline: "2026-01-01T01:00:00Z", tokens_in: 65, tokens_out: 18, attempts: 2,
  handoff: null, citations: [
    { kind: "evidence", id: "sample", label: "<img src=x>\u202e", href: "/never-follow" },
    { kind: "evidence", id: "hidden", label: "Unavailable file", href: null },
  ],
};
const render = (row: AgentRow) => renderToStaticMarkup(createElement(AgentDetails, { row, act: vi.fn() }));

it("shows actual qualified route and evidence", () => {
  const html = render(child);
  for (const value of ["Anthropic", "Reader 7", "Replay", "Identity", "Compare observations", "Identity reviewed",
    "83 tokens", "2 attempts", "01:00:00 UTC", "&lt;img", "U+202E", "Unavailable file"]) expect(html).toContain(value);
  expect(html.match(/Open evidence/g)).toHaveLength(1);
  for (const value of [lead, child.id, child.revision, "/never-follow", "<img", "\u202e"]) expect(html).not.toContain(value);
  const unknown = render({ ...child, qualification: "future_code", status: "future_state", role: "__proto__" });
  expect(unknown).not.toMatch(/future_code|future_state|__proto__|Qualified|Stop agent|Redirect/);
  const fallback = render({ ...child, predecessor_id: lead, role: "lead", objective: "triage", provider: "openai_compatible" });
  expect(fallback).toContain("OpenAI-compatible");
  expect(fallback).toContain("Stop agent");
  expect(fallback).not.toMatch(/openai_compatible|Redirect/);
});

it("keeps routine updates quiet", () => {
  expect(render(child)).not.toMatch(/role="(?:alert|status)"|aria-live|Needs review/);
  const review = render({ ...child, status: "done", handoff: {
    reason: "fallback_complete", next_action: "review", blocked_at: "", retry_eligible: false,
  } });
  expect(review).toContain("Needs review");
  expect(review).toContain("Fallback complete");
  expect(review).not.toMatch(/fallback_complete|Stop agent|Redirect/);
});

it("stops or redirects the selected agent", async () => {
  const requests: unknown[] = [];
  const api = createRosterApi({ fetchFn: async (url, init) => {
    requests.push([url, init?.method, JSON.parse(String(init?.body))]);
    return Response.json({});
  } });
  await api.act(child, "stop");
  await api.act(child, "redirect");
  expect(requests).toEqual([
    [`/api/v1/investigations/${child.id}/stop`, "POST", { case_id: child.case_id }],
    [`/api/v1/investigations/${child.id}/redirect`, "POST", {
      case_id: child.case_id, expected_revision: child.revision, playbook_step: "identity",
    }],
  ]);
});

it("discards a partial roster if another page loses access", async () => {
  const paths: string[] = [];
  const api = createRosterApi({ fetchFn: async url => {
    paths.push(String(url));
    return paths.length === 1 ? Response.json({ items: [child], next_cursor: "page+" }) : Response.json({}, { status: 403 });
  } });
  await expect(api.list(child.case_id)).rejects.toMatchObject({ status: 403 });
  expect(paths).toEqual(["/api/v1/cases/synthetic/agent-roster", "/api/v1/cases/synthetic/agent-roster?cursor=page%2B"]);
});
