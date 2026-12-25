# Review gate

An agent ends a task with commits in its worktree group. It does not merge. The `ship` command of the `oversire` skill is the one exception: it merges with `oversire review merge` after its own tests pass. The daemon also merges for autopilot (see "Autopilot merges"). You review the diff in OverSire from any of your machines, comment in batches, and merge on the machine of the session (OVERSIRE-365). A plan gets the same gate before the code starts.

The daemon of the session machine does the work: it computes the diff, keeps the comments and the rounds, sends each round to the agent, and merges. The web UI reads it over `/v1` on loopback or Tailscale. The daemon never pushes. The routes and the commands are in the README of the CLI, section "Reviews". The wire bodies are in `contract/schema/review.json`.

## The flow

1. The agent commits in `.wt/<KEY>/` and runs `oversire review ready --note "<one line>"`. For a plan, it runs `oversire review ready --key <KEY> --kind plan --plan .oversire/plans/<KEY>.md`.
2. The daemon sends `review.ready`. The group shows in Work › Review.
3. You open it. You add comments to a pending batch. Nothing goes to the agent yet.
4. You click **Submit review** and pick a verdict:
   - **Request changes** sends the batch as one prompt to the session of the key. This is one round.
   - **Approve** on code opens the Merge dialog. **Approve** on a plan sets the item and its sub-items to Todo.
5. The agent answers each comment with `oversire review reply <id>`, fixes the code or the plan, and runs `oversire review ready` again. The next round starts.

## Work › Review

The Review tab of the Work page has these groups:

| Group | What it holds |
|---|---|
| Plans to approve | Plans that wait for you. |
| Code to review | Groups that wait for you. |
| Waiting for the agent | Rounds that went to the agent and have no answer yet. |
| Conflict | Merges that stopped on a conflict. |
| Merged and not pushed | Base branches with local commits that the remote does not have. Push them yourself. |

The Status card of an item shows a base that is not pushed only when its commits name the item or a sub-item. A commit names an item in its message (`(OVERSIRE-383)` or the trailer `Item: KEY`), or the base reflog names a merged branch such as `oversire-383`.

Each row shows the key, the title, the machine, the round, the number of pending comments, the repositories with their `+added −removed`, and the merge mode. The glyph and the word tell the state, not only the color.

## Code review

The review page (`/ui/work/review/<KEY>`) shows the files of each repository of the group: added, modified, deleted and renamed files, and the files that are not committed yet.

- The page shows only the changed lines, with their numbers and signs, and no code colors.
- Click a line, or extend the selection over lines, to add a comment. The comment goes to the pending batch.
- **Show the full file** shows all lines. **Open in Arbor** opens the file in Arbor.
- A binary file and a very large diff show a note in place of the lines.

The keys are: N and P for the next and the previous change, C to write a note, ] and [ for the next and the previous file, and V to mark the file as read. Press ? for the list.

### Read files

- **Mark as read** marks the file. The daemon keeps a hash of the file with the mark. When the file changes, the mark goes, and the file shows "Changed since you read it".
- Each mark writes a `review.viewed` row. An unmark writes a `review.unviewed` row. When a change clears the mark, the actor of the `review.unviewed` row is `system`.

## Plan review

The review page of a plan shows the plan in blocks, one block for each `##` heading, and the sub-items that the plan proposes. Comment on a block. Approve sets the item and its sub-items to Todo, so that the queue can take them.

## Rounds and delivery

A round goes to the session of the key:

| Session | Delivery |
|---|---|
| Idle | The prompt goes at once (`sent`). |
| Working | The prompt waits for the end of the turn (`queued`). |
| Ended, or none | A new session starts in the same place: the group for code, the project root for a plan (`newSession`). |

A second batch waits behind the first. When a delivery fails, the round shows the error, and the comments stay with the round. A round also repeats each comment of an earlier round that went to the agent and has no answer, for example when the session ended in the round.

The code session has the start key `work:<KEY>`. The plan session has the start key `plan:<KEY>`. Thus plan comments go to the Plan session and code comments go to the work session. One Plan session of many items has the start key `plan:<KEY>+<KEY>`: the plan comments of each item go to it (OVERSIRE-1087).

**Also post the round on the tracker item** in the Submit dialog posts the round as a comment on the item.

## Merge

The Merge dialog shows the merge mode of each repository:

| Mode | Meaning |
|---|---|
| Fast-forward | The base did not move. The daemon moves the base branch to the branch of the group. |
| Rebase | The base moved, and `git merge-tree` finds no conflict. The daemon rebases the branch, then fast-forwards. |
| Conflict | The rebase has conflicts. **Fix the conflict** sends the conflict files to the session. The agent rebases and runs `oversire review ready` again. |

The merge is all or none: when one repository fails, the daemon merges none. The repositories merge in the order of `review.order` in the daemon config, for example `["agent-binder", "cli", "oversire", "cloud"]`. A repository that is not in the list merges after them, in alphabetic order. **Remove the worktree group** removes the worktrees and the links of `.wt/<KEY>/` after the merge. A file that is not a link, for example `.wt/<KEY>/.claude/`, keeps the folder: the merge is done, and OverSire tells you that the group stays. After a merge from the web UI, OverSire sets the item to Done. The daemon never pushes: the base branch shows under "Merged and not pushed".

### Merge from the CLI

`oversire review merge <KEY>` uses the same engine. The merge order, the all-or-none rule, the rebase and the group removal are the same. The calling agent session names itself in `caller`. The merge check skips that session only. Another working session of the key still stops the merge. The rows `git.merge` and `item.shipped` have `actorType: agent`. OverSire does not set Done for this merge: the agent does. Nothing is pushed.

### Autopilot merges

When autopilot is on for a project, the daemon of home merges each item of the project whose code review passes (see [autopilot.md](autopilot.md)). It uses the same engine, the merge order, the all-or-none rule and the rebase, in local mode only. The daemon writes the same `git.merge` and `item.shipped` rows as for a merge from Work › Review. OverSire sets the item to Done. Nothing is pushed.

## After the merge

A local merge keeps its changes in git. The daemon copies no diff. For each repo it saves the range of the merge: the path of the primary checkout, the base, the head of the base before the merge (`from`) and after it (`to`), the commit count, and the mode. A hidden ref `refs/oversire/landed/<key in lower case>/<repo>` points at `to`. The ref keeps the commits, also when the base moves or the branch goes.

- The Changes of a merged review come from `from..to` in the primary checkout. They work after the group is gone. If a commit is gone, the daemon says so, and the counts stay.
- `GET /v1/reviews?merged=1` lists the merged reviews. `pushed` is true when `to` is on `origin/<base>`. The daemon reads only the last known origin and does no fetch. A read of the detail refreshes the value.
- A merged review is read only. The daemon refuses a comment, a viewed mark and a submit.
- The `source` of a range tells how sure it is. `merge`: saved at the merge. `reflog`: found in the reflog of the base. The range is exact. `count`: an estimate from the commit count, checked with `git rev-list`. `none`: no range.

Each daemon backfills its own old merges at start, one time for each record. It reads the `git.merge` rows of the item and the reflogs. It also makes a small merged record for a `git.merge` row with an item and no record, when the row merges the branch `<key>`, `<key>/<slug>` or `<prefix>/<key>`. `oversire review backfill --dry-run` shows what it finds. The rows keep the commit and the base in their id, so the backfill works when the payload is gone after 90 days.

## Pull request mode

A project reviews its code in one of two modes (OVERSIRE-615). The setting is in the settings of the project, **Code review**. The daemon keeps it, not the tracker.

| Setting | Meaning |
|---|---|
| Auto | OverSire reads the workspace folder. One git repo is pull request mode. A folder of many repos is review in OverSire. No folder is unknown. |
| In OverSire | The flow above. Work › Review merges locally. Nothing is pushed. |
| Pull request | Agents push the branch and open a pull request on GitHub. The team reviews and merges there. |

The extra settings of pull request mode are the base branch of each repo, the merge method (squash, merge commit or rebase), "Ship merges the PR when CI passes" and "Remove the worktree after the merge". An empty base uses the default branch on GitHub. "Review sub-items in the parent" has no effect in this mode: each item has one PR.

Autopilot refuses to turn on for a project in pull request mode, because it merges on the home only (see [autopilot.md](autopilot.md)).

The steps of an agent:

1. `oversire review ready` pushes the branch. The daemon opens the pull request with `review.openPR`, or it updates the open one. It adds the link to the item and sets the item to In review. The repo must be in the GitHub links of the project settings, or add it with `oversire project links --add OWNER/REPO`.
2. CI runs on GitHub. Work › Review shows "Pull request #N" for each PR and opens it on GitHub. The Merge button does not show for a review in pull request mode. A merge from Work › Review fails with a message that tells you to merge on GitHub or with ship.
3. `ship` calls `review.mergePR` when "Ship merges the PR when CI passes" is on. The call checks that the head commit is the one that the review checked. A refusal of GitHub (for example a missing approval) returns `Refused: <reason>`. When the setting is off, an agent cannot merge: a person merges on GitHub.
4. A PR that merges, on GitHub or with `review.mergePR`, makes the daemon of home set the item to Done. A review with many PRs waits until all are merged. When one machine of the group does not answer, the daemon tries again each 5 minutes. The daemon then tells the daemon of the review, which removes the worktree group when "Remove the worktree after the merge" is on. The group stays when a session works in it, when it has changes that are not committed, or when a branch is not at the pull request head. A restart of the daemon does not lose a merge: it reads each open PR again.

The daemon of home sees a merge on GitHub only while it owns the automations. 

`oversire ticket skill` prints one line "Review: ..." in the section "This session". The line follows the setting:

- `- Review: pull request. Base: main. Merge: squash. Ship merges: yes.`
- `- Review: in OverSire. Ship merges locally. No push.`
- `- Review: unknown. Set the workspace folder in the settings of the project, or run: oversire project links --root DIR.`

The settings of the project show the folder, the repos and the mode that the home daemon gives.

`oversire project review` gives the same line and changes the setting. `oversire project links` shows and changes the links of the project: the GitHub links, the workspace folder and the branch template.

## Two machines

The comments and the rounds live on the daemon of the session machine. Each machine of the group sees the same reviews, the same pending batch and the same rounds. A machine with no access to the daemon (no Tailscale) sees no reviews of that machine.
