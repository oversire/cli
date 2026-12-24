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

### Steps

Only when the change has parts that follow each other.

1. <what the step does>. Files: `<file>`, `<file>`. Tests: `<TestName>`.

### Split

Only in a parent spec with sub-items.

- <sub-item>: <the reason from "When to split", and the sub-items that run at the same time>.

### Contract and events

- New or changed schema, fixtures, event kinds. Name the files.

### Tests

- `<TestName>`: <the case and the expected result>.

### Out of scope

- <what this ticket does not do>.

### Open questions

- <question>: <options>. Recommendation: <option>.
````

When to split:

One ticket is the default. Each sub-item costs a spec, a worktree group, a worker with a fresh context, its own tests and a merge. A step costs one commit.

Split only for one of these reasons:

- Parallel work: two parts can run at the same time. No part blocks the other, they change no common file, and each part has about 1,000 changed lines or more.
- Size: the whole change has more than about 5,000 changed lines, tests included. Then make the fewest parts that stay below the limit.
- Release: a part must be released or deployed before the next part can start.

These are not reasons: a second repository, a different layer, a copy of the contract, tests, docs or a clean up.

Fold a chain: when B only waits for A, B is a step of A, up to the size limit.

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
