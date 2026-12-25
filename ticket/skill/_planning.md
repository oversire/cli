{{define "planning"}}### Plan with a subagent

A fresh subagent writes the spec, so that its context is clean. Run `oversire ticket skill spec` to get the spec template.

Make an output folder for the planner next to the brief. Start one planner subagent (type `Plan` if it exists, else `general-purpose`). Give it the brief, the spec template, the code folder and the output folder. Tell it to:

- Read the rules files first: `CLAUDE.md`, `AGENTS.md` or `CONTRIBUTING.md` of the root and of each repository that the change touches.
- Read the code. Use `grep -n` and line ranges (`sed -n 'a,bp'`). Read a full file only when it is short or the change touches most of it.
- Change no file outside the output folder.
- Write the spec to `spec.md` in the output folder, and each sub-item to `sub-<n>.md`. If it has no Write tool, it writes with a shell heredoc.
- Return only the file paths, two or three lines about the plan, and the open questions. Do not return the spec text.
- Write the Overview for a human who does not read the code: the problem, the solution and the result. Add a Mermaid diagram or a table when it makes the change easier to understand.
- Fill the Technical plan at the interface level. Each changed function gets its old and new signature, its new behavior and its callers. Each new function or type gets its name, parameters, return types and errors. Give no function bodies.
- Name each caller by its file and its function. Give no line numbers: they change before the work starts.
- Give a test for each change, with the test name and the case.
- Mark each fact that it could not check with "(not checked)".
- Return each open design question with its options and a recommendation.
- Plan one ticket. Write parts that follow each other as the Steps of its spec. Propose sub-items only for a reason of "When to split" in the spec template, and write that reason in the Split section of the parent spec. Each sub-item gets its own Changes and Tests. Its Changes section names each file that it changes. Propose blocked-by relations among the sub-items: a sub-item that needs the code of another sub-item is blocked by it. Name the shared generated files (for example `PromptFiles.swift`) in the parent spec. Main makes them one time at the end.
- Keep the detail in proportion. A one-line fix gets a short spec, but it still names the function and the test.

Do not type the spec again in this session. Use the files of the planner from here to the ticket update.

### Check with a second subagent

When the spec changes more than one file, start a checker subagent in the background when the planner ends. Use type `Explore` if it exists, else `general-purpose`, with `model: sonnet` when the Agent tool takes a model. Give it only the spec file paths and the code folder, not the brief. Tell it to compare the spec with the code, to change no file, and to return a list of corrections. Each correction names the spec file, the wrong text and the correct text. It checks that:

- The Overview agrees with the Technical plan, and it has no code names.
- Each "Changed" signature is the current signature in the code.
- Each caller in the spec exists in the file and the function that the spec names, and no caller is missing. Search the code for the callers.
- Each file path exists, or the spec marks it as new.
- The tests follow the test layout and the conventions of the repository.
- Each sub-item has a valid reason. Run `oversire ticket skill spec` and read "When to split". A sub-item with no valid reason, and a chain that fits in one ticket, are corrections: fold them into steps.

Ask the open questions (see below) while the checker runs.

### Apply the corrections

Apply the corrections to the spec files with small edits. When the list is long, or a correction changes the structure (for example a new sub-item), send the list to the planner (SendMessage, if it exists) and let it edit its files. Do not start a new agent to apply the corrections.

### Settle the open questions

If open questions remain, ask the user in one prompt (use AskUserQuestion when it exists). Put each answer into the spec files. Do not ask about a point that the code or the brief settles. If no question remains, write "None." under "Open questions".
{{end}}

{{define "todo"}}### Set the plan to Todo

A plan that the user asked for is approved. The planned ticket and its sub-items go to Todo, so that OverSire ships them with no "Plan first" question.

- Set an item to Todo with `oversire item status <KEY> todo`. The daemon picks the first Todo state of the project. To see the states and their groups (Backlog, Triage), run `oversire project statuses <PROJECT> --json`.
- Move only items in the state groups `backlog` or `triage`. Do not move an item that is in progress or closed.
{{end}}
