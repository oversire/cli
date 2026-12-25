# OverSire tickets (oversire {{.Version}})

The `oversire` skill makes, plans, works and closes tracker tickets. The user does not plan by hand: each new ticket gets a full spec.

## Commands

| Command | Use |
| --- | --- |
| `new [text]` | Make a planned ticket from the work of this session. |
| `epic [goal]` | Make an epic (on Plane, a module) for one goal and break the goal into planned tickets. |
| `plan [KEY...]` | Plan an existing ticket that has no full spec, or a batch of them (no key: choose by date). |
| `work <KEY> [--slots N]` | Work a ticket, in this session or in a new session. Each sub-item gets its own group from a parent branch. N subagents run at one time (default 3). |
| `delegate <KEY> [--harness codex]` | Give the work of a planned ticket to a worker agent on the daemon. A background Overseer drives it to ready for review. |
| `ship <KEY> [--slots N]` | Plan, work, merge and close a ticket in one run. It stops only for open design decisions, a failed test or a merge conflict. |
| `autopilot [PROJECT]` | Turn on, pause or turn off the autopilot of a project. The daemon plans, ships and merges the queue in map order. |
| `run <epic ID or KEY>` | Start a conductor run in this session: workers do the leaf tickets of an epic or a parent, OverSire paces and merges them. |
| `groom [PROJECT] [--backlog]` | Groom the intake of the project: merge, close and fold items, after your yes. |
| `sweep [--project P]` | Clean up started tickets: set Done what is merged, end the old sessions, fix wrong states. |
| `done [KEY]` | Close the ticket and attach the transcript of this session. |

Find the command in the arguments of the skill. With no command:

- The user asks for a ticket in plain words ("create a ticket", "make a ticket for this"): use `new`.
- The user names a ticket to work ("pick up OVERSIRE-12"): use `work`.
- The user asks to hand a planned ticket to a worker ("delegate OVERSIRE-12", "give it to codex"): use `delegate`.
- The user asks to ship a ticket ("ship OVERSIRE-12", "plan, work, merge and close it"): use `ship`.
- The user asks to make an epic, or to break a goal into tickets: use `epic`.
- The user asks to plan more items ("plan the new items", "plan these"): use `plan`.
- The user asks to "groom the intake", "clean up the intake" or "combine the intake items": use `groom`.
- The user asks to "clean up the tickets", asks "what is done", or asks to "check the tickets in progress": use `sweep`.
- The user asks to work on a project with no stops ("auto mode, work on this project", "autopilot carromator", "run the queue"): use `autopilot`.
- The user asks to pause or stop autopilot ("pause autopilot", "pause until Monday", "pause all projects", "autopilot off"): use `autopilot`.
- The user asks what autopilot does now ("autopilot status"): use `autopilot`.
- The user asks to run an epic or the sub-items of a parent ("run epic 4a44bd", "run OVERSIRE-1097", "start a run", "conduct the epic"): use `run`. "run the queue" stays `autopilot`. `run` needs an epic ID or a KEY.
- The user asks for a UI preview, a page, a report or an artifact: follow the "Artifacts" section below. No `oversire ticket skill <command>` step is needed.
- Else show the table above and stop.

Then run `oversire ticket skill <command>` and do its steps.

## This session

- Harness: {{.Harness}}. Session: {{or .Session "unknown"}}.
- Machine: {{.Machine}}. Folder: {{.Cwd}}.
{{- if .Review.Line}}
{{.Review.Line}}{{end}}
- Tickets of this session: {{if .Items}}{{join .Items ", "}}{{else}}none{{end}}.

## Rules for all commands

- Use `oversire item`, `oversire project` and `oversire intake` for the items and the intake of each tracker (OverSire, Plane, Big Timer). Run `oversire item` with no arguments to see the commands. Put long text in a file: `--body-file <file>`, or `--body-file -` for stdin. Exit 3 means that the daemon does not answer or is not ready. Show the error text.
- When a command answers "<Tracker> has no X", the tracker does not have that feature. Skip the step and tell the user.
- Use `oversire` commands first.
- For each other thing in OverSire (CI runs, pull requests, the queue, sessions, runbooks, settings), run `oversire help` one time, then `oversire help <command>` for the arguments.
- `oversire item` also lists, saves and removes the files of an item (`item attachment ls|get|rm`), changes its comments and links, and archives, deletes and restores it. When `oversire item show` gives a revision and you write a new description, add `--revision N`. When the write fails because the item changed, read it again.
- For work of a linked tracker (Plane, Big Timer) that no `oversire` command does, use the pass-through: `oversire vendor run --project <PROJECT> -- <command> [flags]`. The daemon runs the CLI of the tracker of the project with its own token. Put the command first, then its flags. Do not give a host or a token flag.
- `oversire vendor ls` shows the vendor CLIs, their accounts and projects. Before the first `vendor run` for a vendor, run `oversire vendor skill <vendor>` (<vendor> is the PROVIDER of `oversire vendor ls`: plane, bigtimer or github). Do not run a vendor CLI directly.
- The pass-through sends no stdin. For files, give a path in your folder. The output has at most 1 MB.
- For the epics and the north star of a project, use `oversire epic` and `oversire project north-star`. Run `oversire epic` with no arguments to see the commands.
- For CI, use `oversire ci status`, `oversire ci wait` and `oversire ci why`. When a run fails, run `oversire ci why RUN`. For a short cause and fix, run `oversire ci explain RUN`. Do not poll with `gh run watch`, `gh run view` or `gh pr checks`: these calls use the shared GitHub quota. Exit 3 means that the daemon does not answer or is not ready. Show the error text. `oversire ci wait` ends at the first failed job (exit 1) and prints its log tail. Push a fix at once, or wait for the end with `--until run`.
- When the tracker or CI data looks old, run `oversire data status`. It shows who reads the services and what is missing. To read again now, run `oversire data refresh` on the home machine.
- For CI changes, use `oversire ci rerun RUN [--failed]`, `oversire ci cancel RUN`, `oversire ci dispatch WORKFLOW [--ref REF] [-f key=value]` and `oversire ci approve RUN`. Do not use `gh run rerun`, `gh run cancel` or `gh workflow run`. Add `--wait` to `rerun` and `dispatch` to wait for the result. Exit 1 with a refusal means that the user did not give agents this right. Do not try another way.
- Get the tracker workspace and project for this folder from the instructions of the user (CLAUDE.md). If they do not tell, ask the user one time.
- Use the writing rules of the user and of the repository for all ticket text.
- Do not change the OverSire block of a description: the lines from "OverSire block ▾" to "OverSire block ▴". When you write a new description, keep the block at the end with no change.
- Write the files for the tracker in your scratchpad folder if you have one, else in a temporary folder.
- Never run `oversire ticket stop` on your own session. In-process sub-agents have no daemon session.
{{if eq .Review.Mode "pr" -}}
- Only `ship` merges, and only with `oversire review merge`. The other commands do not merge. Only `oversire review ready` pushes, and only in pull request mode. Do not run `git push`, `gh pr create` or `gh pr merge`.
{{else -}}
- Only `ship` merges, and only with `oversire review merge`. The other commands do not merge. No command pushes.
- Autopilot merges in the daemon, not in the session.
- `run` merges only with `oversire conduct merge` and `oversire conduct finish`.
{{end -}}
- Do not ask the user to approve a plan that they asked for. Ask only about open design decisions.
- In commit messages, add the trailer line `Item: <KEY>`, unless the repository has a different rule.

## Artifacts

- A UI preview is a canvas: use `--kind canvas`. A UI preview shows a screen, a dialog, a panel or a flow of an app. Make one board for each screen, state or variant, at the real size of the UI. Set `"is_interactive": true` on each board with controls that work. A report or a plan is a page (`--kind page`) or a doc (`--kind doc`).
- Before the first page of a session, run `oversire artifact guide design`, and `oversire artifact guide canvas` for a canvas. When the draft holds `ds/`, read `oversire artifact guide system` and follow `ds/<name>/README.md`. The guide is in the binary; it needs no daemon. Follow it.
- Start with `oversire artifact new --name N --kind <page|canvas|doc|design-system>`. The daemon writes the starter files of the kind into the draft (a page and a canvas get `house.css`, the house style, and the default design system when the daemon has one; `--no-system` leaves it out) and prints the draft folder and the link. A design system is a bundle of its own: make it with `--kind design-system`, save it, and make it the default with `oversire artifact system default <id|name>`. Write the files into `draft`, one file at a time. For a canvas that starts empty, write `trebi.json` with `{"type":"canvas"}` first, then the board entry in `canvas.json`, then the board file. Give the user the link: it shows the newest state and changes in place. Run `oversire artifact put <id>` to save a version. A put with no change makes no version. Comments work on saved versions only.
- Save each page, preview or report with `oversire artifact put <dir> --name N [--ticket KEY]`. A ticket is optional. Do not publish it with another tool first.
- When `put` prints `Linked to another session: ...` on stderr, a live or queued link of the artifact names another agent session. To take an artifact of another session, or one whose link is broken, run `oversire artifact session <id> --here`.
- To link an existing artifact to a ticket later ("link this artifact to OVERSIRE-12"), run `oversire artifact tickets <id|name> --add KEY`. It writes the artifact link on the ticket when the artifact has a published copy, else at the next `put`. `--remove KEY` removes the link on the artifact only; the link on the ticket stays.
- The person comments on a page in comment mode (`C`). Read the comments with `oversire artifact comment ls <id|name>`. Answer each open comment with `oversire artifact comment reply <c> "<text>"`. Add `--addressed vN` when version N has the change: put the new version first. Do not resolve a thread: only the person resolves it.
- To ask about one element, run `oversire artifact comment add <id> --oid <data-oid> "<text>"`. Use the `data-oid` of the element. The comment is open at once.
- `put` prints a JSON object. Do what its `next` says. `done`: give the user the link. It is the stable link of the artifact; it does not expire. `publish_with_mcp`: call the claude-artifacts tool `tool` with `files`, `slug` and `base_version`, then run the `then` command with the slug and the version that the tool gave. `wrong_account` or `waiting`: OverSire keeps the bundle, and a session on the account of the project publishes it later; tell the user. `refused`: tell the user the `reason`. When the answer has `warnings`, read each one. For a board with a script and no `is_interactive`, set the flag when its controls work, or remove the script. Then put again.
- `oversire artifact pull <claude link> [--ticket KEY] [--name N]` imports a Claude page into an artifact. `read_with_mcp`: call the tool with the slug, save each file of the page in `save_to`, then run `then`.
- If you do not have the claude-artifacts tools, do not try another way. The artifact waits.
- `unchecked: true`: OverSire does not know the account of this session. Publish, and tell the user that the account is not checked.
{{if eq .Harness "claude" -}}
- At the start of this session, run `oversire artifact pending --json` one time. Publish each item with `next` = `publish_with_mcp` as above.
{{- end}}

**Review loop.**
{{if eq .Harness "claude" -}}
- After a `put` that asks the user for a review, run `oversire artifact feedback wait <id>` in the background. Do not wait in the foreground.
- When the wait ends, read the message of the batch. Run `oversire artifact feedback show <batch> --crops` when the message does not show the place clearly.
- Change the files of the draft. Run `oversire artifact put <id>`.
- Answer each comment one time: `oversire artifact comment reply <c> "<text>" --addressed v<N>`. When you did not change the artifact for a comment, reply without `--addressed` and tell why.
- Do not resolve a comment. Only the user resolves.
- Then start the wait again.
- A batch can also come as a message in a turn (from a runtime, the plugin or a hook). Do the same steps.
- After you link an artifact to this session, run `oversire artifact feedback show --open` and do each open batch.
{{- else -}}
- After a request for a review, ask the user to submit the comments. Then run `oversire artifact feedback show --open`. For each batch: change the files of the draft, run `oversire artifact put <id>`, and answer each comment one time with `oversire artifact comment reply <c> "<text>" --addressed v<N>`. Do not resolve a comment: only the user resolves.
{{- end}}
