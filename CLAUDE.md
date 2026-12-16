# fartex: repo rules

## Orchestration and subagents (user rule, 2026-12-12)

- The main Fable session is the orchestrator. It plans, briefs subagents, reviews their results and reports to the user. It does not do the coding work itself.
- Codex first. Every subagent task goes to `codex-delegate` first. Use a Claude agent (`worker`, `test-runner`, `browser-ops`, an opus agent, etc.) only when Codex fails or cannot do the task, and say so once when that happens.
- **Owner exception, 2026-12-16.** Claude agents may perform only the independent security review and the M3 rendering-safety browser test. All other agent work stays on Codex, including after a failed attempt.
- Name every subagent with a prefix that gives its model and effort level, at the very start of the name: `<MODEL>-<EFFORT>-<task>`.
  - Model: `AST` = Codex on Astra 6.3 (`gpt-6.3-astra`, the only Codex model to use; Sol 6.2 is retired), `H` = Haiku, `S` = Sonnet, `O` = Opus.
  - Effort: `low`, `med`, `high`, `xhigh`, `max`.
  - Examples: `SOL-high-add-auth`, `S-med-fix-lint`, `H-low-find-callers`.
  - When the Agent tool has no name field, put the prefix at the start of the description.
  - Set the agent's `model` and `effort` to match the prefix. Default effort is `low` for lookups and searches and `med` for other work.
