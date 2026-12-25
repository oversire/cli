# Runbooks

A runbook takes one item through fixed steps (OVERSIRE-349). Each runbook ends at a review gate in Work › Review (OVERSIRE-365). The agent of a runbook step does not merge. (Only the `ship` command of the `oversire` skill merges, and the daemon for autopilot. See [review.md](review.md).) You review the diff or the plan, and you merge from OverSire. Each step is a new agent session in the workspace of the item. The daemon of the sessions machine runs the steps. You answer the questions and approve the gates in Needs you.

The daemon side (routes, the engine, `oversire step done`) is in the README of the CLI, section "Runbooks". The wire bodies are in `contract/schema/runbook.json`.

## A runbook

A runbook is a list of steps. Each step has:

- an id and a name, for example `review` and "Review Implementation",
- an agent: a name of the agents (`/ui/settings/agents`),
- a prompt with `{done}`: the agent runs `{done}` to end the step,
- `pauseBefore`: a gate. The run waits for your approval before the step,
- `review`: the step is a review. Its verdict is `pass` or `gaps`. `fix` names the fix step after it, and `rounds` is the fix round limit.

The prompt can use `{key}`, `{url}`, `{title}`, `{item}`, `{workspace}`, `{project}`, `{round}`, `{notes}`, `{group}`, `{worktree}` and `{done}`. `{notes}` holds the notes of the start and the note of each step before. `{group}` is the worktree group of the item, `.wt/<key>`. `{worktree}` is the old name of `{group}`.

## Plan and Ship

A new config has three runbooks (OVERSIRE-373, OVERSIRE-640). You can change them.

| Runbook | Steps | Ends with |
|---|---|---|
| Plan | Plan, Review Plan, Implement Plan Fixes | `oversire review ready --kind plan`: the plan waits in Work › Review › Plans to approve. |
| Ship | Implement, Review Implementation, Implement Fixes | `oversire review ready --kind code`: the group waits in Work › Review › Code to review. |
| Fix | Make the change, Review the change, Fix the gaps, Hand off | A PR, or `oversire review ready --kind code`, by the Review line of the project. |

A step that names an agent that does not exist is a warning, not an error (OVERSIRE-1080). The step runs the default agent. `oversire runbook check ID` shows the warning and its fixes.

- **Plan** writes no code. The agent writes the plan to `.oversire/plans/<KEY>.md`, with a `##` heading for each part, makes the sub-items and posts the plan as a comment. When you approve the plan, OverSire sets the item and its sub-items to Todo.
- **Ship** works in the group `.wt/<parent key>`. It does the sub-items one after the other, in the plan order, in the same group. Each commit has an `Item: <KEY>` line, so that the review shows the sub-item of each commit.
- **Fix** starts from a finding of Insights (`/ui/insights/findings`). The item body holds the finding. The agent changes only the CI or setup files and runs `oversire verify` before each commit. An old config gets Fix one time.
- The review step of Plan and Ship runs `oversire review ready` when it finds no gaps. The fix step runs it at its end.

**Plan** on an item or an intake item starts the same plan as a talk: one session with the start key `plan:<KEY>`. On an intake item, the agent accepts the item first, with the same ID. See [enhance.md](enhance.md) for the ladder Enhance, Plan, Ship.

### Plan many items together

A chain of items that share decisions gets one plan (OVERSIRE-1088). On the Map of a project, select the items and click **Plan N together**. A human can also run `oversire session plan CAR-165 CAR-166 CAR-167 CAR-168 --why "<one sentence>"`.

- It is one interactive session, not a runbook run. The agent of step 1 of the Plan runbook of the project plans each item, in the order that you give. It takes at most 20 items of one project.
- The session is the pane "Plan · CAR-165 +3" in the tab of the epic of the items. With no shared epic, it opens in its own tab of that name. A toast says where.
- The agent writes one plan file for each item, edits each item, and hands off each plan with `oversire review ready`. Each plan comes to Work › Review on its own. A plan comment goes back to this session.
- An item with a live session stays out. Stop that session first.

### The move from Full

A config from before OVERSIRE-373 has Full, Small and Plan only. The first start moves them:

- Full becomes Ship: the steps from Implement on. The gate before Implement goes, because the plan review is the gate now.
- Plan only becomes Plan.
- Small goes when it has the old default steps, because Ship is the same. An edited Small stays.
- A step prompt that is the old default gets the new default. An edited prompt stays.
- A queue entry or a project that names `full`, `small` or `plan-only` gets Ship or Plan.

## How a run goes

1. You start a run: **Start a run** on the item page or in the menu of an item, or a queue entry with a runbook. The command is `oversire runbook start KEY`.
2. The daemon starts the first step in the Orca workspace of the item key. Each step gets a new terminal.
3. The agent does the work and runs `oversire step done --verdict <verdict> --note "<one line>"`. The daemon starts the next step.
4. A review with `gaps` starts its fix step, and then the review again as round 2. A review with `pass` skips its fix step.
5. The run is done after the last step.

A run stops and asks for you in these cases:

| Card in Needs you | Why | What you can do |
|---|---|---|
| ◆ Approve | The next step has a gate. | **Approve** starts the step at once, also when no queue slot is free. |
| ▲ Review gaps | The review still finds gaps after `rounds` fix rounds. | **Retry** runs the step again. **Mark as passed** skips the review, and the run goes on after the fix step. |
| ! Step ended | The session ended with no verdict, or the start failed. | **Mark done** gives the verdict for the agent. **Retry** starts a new round. Open the session. |
| ! Blocked | The agent gave the verdict `blocked`. | **Retry**, or open the session. |

A run that you pause has no card. The Runbook tab of the item shows it.

Each card has the item key and the step name. The glyph and the word tell the kind, not only the color. The status light of the shim lights for a run that waits. One notice comes for each gate or pause, after the delay of the question notice (`/ui/settings/agents`).

A question of a step session shows the step name, for example "Review Implementation · round 2: Keep the rows?".

## The Runbook tab

The item page has a Runbook tab (`/ui/item/<KEY>/runbook`). It shows:

- the state of the run and Approve, Pause, Resume or Stop,
- each step with its rounds, its verdict and its note,
- for the steps: **Mark done**, **Mark as passed**, **Mark gaps**, **Retry** and **Skip**.

## The queue

Add to queue asks for the runbook: Run <runbook> or One session. The queue starts a run for an entry with a runbook.

The queue does not ship an item in the Plane state groups `backlog` or `triage`. It waits in its lane with **◇ Plan first · Backlog**. Approve its plan, or set it to Todo, and the queue takes it. An item in Todo or In Progress ships. An entry with the Plan runbook starts in each state.

A run holds a queue slot only while a step starts, works or asks. A run at a gate or paused frees its slot. The running card of the lane shows a step bar: a filled square for each done step, a ring on the current step, and "n/N · step name".

With autopilot on, the queue starts the next entry when a slot is free. An item with no spec gets Plan, then Ship. A plan that passes its review goes on to Ship (a setting of the project). With autopilot off, paused or all paused, a free slot stays free: you start an entry with **Start now**. See [autopilot.md](autopilot.md).

## The Runbooks page

`/ui/settings/runbooks` shows the runbooks, with their steps and the projects that ship with each one. **New runbook**, **Edit** and **Duplicate** open the editor.

- In the editor, change the name and the steps: the step name, the agent, the prompt, the gate and the review. Move, add and delete steps.
- **Check** lists the problems. An error, for example a prompt with no `{done}` or a fix step before its review, stops a start. A warning, for example an agent that does not exist, does not.
- `oversire runbook check ID` lists the problems and their fixes. `oversire runbook fix ID --step STEP [--pick N]` applies one fix, and `--all` applies the first fix of each problem.
- Each change is a runbook action of the daemon. The daemon refuses a change with an error, and the page tells why.
- **Undo the last change** reverts the last runbook change, from the page or from a command. The daemon keeps 20 changes, and a restart drops them.

### Plan with and Ship with

Each project has two runbooks. **Plan with** plans an item of the project. **Ship with** ships it. With no setting, a project uses Plan and Ship. The settings of the project (`/ui/project/<KEY>/settings`) set **Plan with**, **Ship with**, **One session agent** and **An item with no spec**. Each pick runs `project.setRunbooks`, so Undo reverts it. `oversire project runbooks P` shows the values. `oversire project runbooks P --plan ID --ship ID` sets them.
