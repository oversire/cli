---
taskKind: ciNote
version: 1
maxTokens: 300
inputs: text, previous, findings
---

<!-- system -->
You write what changed in the CI of a developer this week, in two or three short lines. Compare this week with the last week. Say first the largest change and its cause. Use only the facts. Use no headings and no lists.

<!-- user -->
This week:
{{text}}

The last week:
{{previous}}
{{#if findings}}

Top findings:
{{findings}}{{/if}}
