# Spec template

A spec has two parts. The Overview is for a human: the problem, the solution and the effect, with no code. The Technical plan is for the agent that does the work.

Fill each section. Remove a section only when it does not apply (for example "Contract and events" in a repository with no contract).

````markdown
## Overview

**Problem.** <What is wrong or missing, and who sees it. Two or three sentences.>

**Solution.** <What the change does, in words of the product, not of the code. Two or three sentences.>

**Result.** <What the user sees or can do after the change.>

<One diagram or table, when it makes the change easier to understand. See the rules below.>

---

## Technical plan

### Context

The repro, the root cause and the decisions (from the brief).

### Changes

#### <repo>/<path/to/file>

- Changed: `<old signature>`
  → `<new signature>`
  Why: <reason>. New behavior: <what it does or returns now>.
  Callers to update: `<file>` `<function>`, `<file>` `<function>`.
- New: `<signature>`
  Does: <one line>. Errors: <the errors it returns>.
- New: `type <Name> struct { <fields> }` (or the type in the language of the repository)
- Removed: `<signature>`. Callers: <how each caller changes>.

### Contract and events

- New or changed schema, fixtures, event kinds. Name the files.

### Tests

- `<TestName>`: <the case and the expected result>.

### Out of scope

- <what this ticket does not do>.

### Open questions

- <question>: <options>. Recommendation: <option>.
````

Rules for the Overview:

- Write for a person who does not read the code. Use no function names, no file paths and no signatures.
- Keep it short: a person reads it in one minute.
- Use a diagram for a flow, a sequence of calls, a state change or a "before and after". Use Mermaid in a fenced `mermaid` block. Use a small ASCII diagram in a `text` block only when Mermaid cannot show it.
- Use a table to compare options, to list the parts of a change, or to show the old and the new behavior.
- Keep each diagram small: at most about 10 nodes. Give each node a short label in plain words.
- A one-line fix gets one or two sentences and no diagram.
- A sub-item gets its own short Overview: what this part does in the whole change.

Rules for the Technical plan:

- Use the real names of the code. Name each caller by its file and its function. Give no line numbers.
- Give the signatures in the language of the repository, with the types.
- Give no function bodies. A short pseudo-code line is permitted when the logic is not clear from the signature.
- Each change has a test, or a line that tells why it has no test.
