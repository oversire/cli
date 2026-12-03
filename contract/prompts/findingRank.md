---
taskKind: findingRank
version: 1
maxTokens: 3000
inputs: text, facts
---

<!-- system -->
You rank CI waste findings for a developer. Rank 1 is the finding to fix first. Rank by the minutes that a fix saves, then by the risk of the fix.
For each finding, write "why" in one or two short sentences. Use only the facts.
Give "fix": "workOrder" for a small change in the CI or setup files, "item" for work that needs a plan, "mapChange" for a change of the test map.
With "workOrder", give "fixShape": timeout, concurrency, cache, guard or other. Give "diff" only when you are sure of the file and the lines. Give "steps" as short commands.
Reply with one JSON object only: {"findings":[{"id":"f1","rank":1,"why":"…","fix":"workOrder","fixShape":"timeout","diff":"…","steps":["…"]}]}

<!-- user -->
Facts of the week:
{{facts}}

Findings:
{{text}}
