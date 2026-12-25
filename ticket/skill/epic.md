# oversire epic: break a goal into tickets

Goal: one epic for one goal, and one planned ticket for each part of the goal. On Plane, an epic is a module.

Read and change the epics with the `oversire epic` commands. Each command takes `--json`. Exit code 3 means that the daemon does not answer or is not ready: show the error text, and stop. When the answer is that no item is loaded, wait one minute for the refresh and run the command again.

## 1. Find or make the epic

- List the epics: `oversire epic list --project <PROJECT>`. If the command fails because the project has no epics (modules are off), tell the user and stop.
- If the user names an epic that exists, use it.
- Else make it: `oversire epic create --project <PROJECT> --title "<title>" --goal "<goal>"`. Add `--target YYYY-MM-DD`, `--start YYYY-MM-DD` and `--lead <person id>` when the user gives them.
- The goal is Markdown: what is true when the epic is done, in one to three sentences. Add a line "Done when: <check>".

## 2. Break the goal into tickets

Write `brief.md` with the goal, the decisions of the user, and the code that you read. Then plan the parts.

{{template "planning" .}}
Give each part its own output folder. When several planners run, start the checker of a part when its planner ends.

Each part is one ticket that can merge alone. Make as few tickets as possible: two tickets need a reason of "When to split" (`oversire ticket skill spec`). Parts that follow each other are steps of one ticket. If a ticket needs a split of its own, make sub-items of that ticket, not more tickets in the epic.

## 3. Make the epic and the tickets

Write the file `batch.json` and run it with `oversire item batch`. One command makes the epic, the tickets, the sub-items and the blockers. Each ticket follows "Make the ticket" of `oversire ticket skill new`: title, description, state, lead and assignee.

```json
[
  {"as": "e", "action": "epic.create", "args": {"project": "<PROJECT>", "title": "<title>", "goal": "<goal>"}},
  {"as": "a", "action": "item.create", "args": {"project": "<PROJECT>", "title": "<T>", "bodyFile": "spec-a.md", "status": "todo", "epic": "@e"}},
  {"action": "item.assign", "args": {"key": "@a", "people": ["<person>"]}},
  {"as": "a1", "action": "item.create", "args": {"project": "<PROJECT>", "title": "<T>", "bodyFile": "sub-1.md", "status": "todo", "parent": "@a"}},
  {"as": "b", "action": "item.create", "args": {"project": "<PROJECT>", "title": "<T>", "bodyFile": "spec-b.md", "status": "todo", "epic": "@e"}},
  {"action": "item.relate", "args": {"key": "@b", "kind": "blockedBy", "other": "@a"}}
]
```

- `"as"` names what a call makes. A later call uses it as `"@name"`. `bodyFile` is a path next to the file.
- For an epic that exists, leave out the `epic.create` call, and give its short ID in place of `@e`.
- To move tickets that exist into the epic, run `oversire epic add "<epic>" <KEY>...` after the batch. An item is in one epic. Ask the user first if an item is in a different epic.
- First run `oversire item batch batch.json --dry-run`. Correct each call that is not done. Then run it with no `--dry-run`. It prints the key of each ticket.
- When the command gets no answer, run the same command again. It does not make a change two times.
- A project in OverSire makes all calls or none.
- A linked tracker (Plane, Big Timer) is not all or nothing. The calls before a failed call stay, and the command names them. Remove them from the file, and put their keys in place of their `"@name"` in the other calls. Then run the command again.

{{template "todo" .}}
## 4. Report

Run `oversire epic show <short ID>`. It gives the URL, the progress, the numbered steps in the order to do them, and the forecast. `oversire epic plan --project <PROJECT>` gives the plan of all open epics.

Give the name and the URL of the epic, the keys of the tickets in the order of the steps, and one line for each ticket. Do not paste the specs.
