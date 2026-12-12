# Owner requirements

These are the project owner's stated requirements, recorded on 2026-12-12. They take precedence over any recommendation in the research reports. Where a report disagrees, the requirement stands and the report is noted under "Corrections".

## Purpose

1. A defensive (blue-team) solution that an organization and its defender can deploy to protect against ARTEX and similar AI-based attacks, using AI itself. The aim is to slow these attacks down and contain them.
2. It is mostly an agent. It must understand the whole DFIR process needed to contain an unfolding cybersecurity incident, and bring in incident response principles.

## Agents and model access

3. The main orchestrator agent always runs as a defender. It can spawn an army of defender sub-agents.
4. AI model access must be used in a secure and isolated way.
5. The owner's own deployment uses Anthropic Claude models, through the owner's own Claude access. The system itself is not tied to Claude; see requirement 26.

## Capabilities

6. DFIR collectors, analyzers and action mechanisms that analyze and contain an attack.
7. It deploys a temporary environment that it uses for correlation, attack investigation and attack containment.
8. Many kinds of secure credential and connection management, for responding to an incident that is unfolding.
9. It can use the credentials it is given to extend its reach to the data it needs.

## Deployment

10. Deployable on Linux, Windows, macOS and Kubernetes, on-prem or in the cloud.

## Analyst experience

11. One unified portal. All the tools are merged into a single UI. The analyst must not be made to jump between the portals of separate tools.
12. A live visual graph. As the lead investigator agent works, a graph unfolds and correlates the findings into one large graph, like the one ARTEX shows.

## Communication

13. An executive briefing.
14. Regular update briefs while the response is under way, which can be shared with the relevant people.
15. A post-incident outbrief at three levels of detail: executive, medium and extreme.

## Building it

16. Reuse existing open-source software where it speeds development; write the code that stitches it together.
17. No commercial-only software. Software that is provided to the community free of charge for defense may be used.
18. Research and documentation come first. No coding starts until the owner has seen the research.

## Testing

19. Test against the local ARTEX deployment in the owner's isolated Windows domain test lab. ARTEX simulates an incident, and this software must catch it.

## Deployability, design and delivery (added 2026-12-12)

20. Easy deployment is the top priority. During an incident nobody wants to spend time deploying a tool; everyone wants to work on the incident.
21. Design goals guide the build: make the defense analyst's job easier and let them focus on the right thing at the right time. Function over beauty, brutal efficiency, but not ugly. User experience directly affects how soon the analyst gets to the bottom of something. The implementation plan must refer to the design goals (`docs/design-goals.md`).
22. A GitHub Pages site explains the processes and the easiest way to use the solution.
23. Docker Desktop on the owner's machine may be used for building and testing.
24. The implementation plan includes further research wherever it is needed.
25. Fable, the orchestrator session, is never used for coding. Coding work goes to Codex first and to Claude agents second.

## Model providers (added 2026-12-12)

26. The system is open to any AI model provider. It is not Claude-only: an organization can bring whichever provider or AI subscription it has.

## Installation and deployment (added 2026-12-13)

27. Deployment is done by a proper installer, not by a list of commands that can each fail. One step installs fartex. The installer checks the machine first, handles failures (it says what went wrong, fixes what it can, and undoes a failed install), and offers alternatives when the preferred way of deploying is not possible on that machine.

## Corrections to the first research report

- The report recommends testing only with replayed telemetry, "without live offensive orchestration". Requirement 19 stands: live ARTEX in the lab is the test. Replay is an addition.
- The report treats Claude as optional, pending a "no-charge grant". Requirement 5 stands: Claude is the owner's model, and requirement 26 keeps the system open to other providers. Requirement 17 is about software components, not the model.
- The report does not cover requirements 11 to 15. A follow-up research round covers them.
