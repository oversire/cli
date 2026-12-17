# oversire work <KEY>: work a ticket

Goal: do the spec of the ticket. The spec is the plan. Do not plan again.

## 1. Load the ticket

- If this session made the ticket, you have its context. Skip the digest.
- Else run `oversire ticket work <KEY>`. It binds this session and prints the earlier sessions and a digest of the last session. If the transcript is on a different machine, the output tells how to get it.
- Read the ticket with `oversire item show <KEY>`: the description, the comments and the links. For the sub-items, run `oversire item show <KEY> --json` and read `subItems`.
- If the spec is thin (no Changes with signatures, or no Tests), tell the user and do `oversire ticket skill plan` first, unless the user said to work it as it is.

## 2. Work

- Set the ticket to In Progress: `oversire item start <KEY>`. It also assigns the ticket to you.
- Never run `oversire ticket stop` on your own session. In-process sub-agents have no daemon session. If `oversire review merge` waits for the session of this ticket and it is this session, do not stop it: run `oversire review ready` and hand off.
- Follow the rules of the root and of each repository: worktrees, build, tests, commits.
- Give each sub-item to a subagent. Call the Agent tool with `model: sonnet`. If the ticket has one sub-item or no sub-items, start one subagent. When the ticket has no sub-items, that subagent gets the full spec. If you do not have the Agent tool, do the work yourself.
- Run at most 3 subagents at one time. If the user gives a different number, or says "one at a time", do what the user says.
- A sub-item can start only when it is open and not blocked. For each open sub-item, run `oversire item context <SUB>`. It prints JSON. `blockers` holds the keys of the open `blockedBy` items. A sub-item with a key in `blockers` waits. If the JSON has no `relations` key, the relations did not load. Then run that sub-item alone.
- Find the files of each sub-item: the file headings in the Changes section of its spec. Two sub-items that change the same file conflict. Do not run them at the same time.
- Make the first wave: at most 3 sub-items that are not blocked and that share no file. Start the subagents of the wave in the background. When one subagent ends, read its diff and run the tests (see below). Then start the next sub-item that is not blocked and that shares no file with the sub-items that run. If you cannot start subagents in the background, start all subagents of a wave in one message. Start the next wave when all of them end.
- If no sub-item can start and no subagent runs, stop. Tell the user the open sub-items and their blockers.
- The prompt of the subagent holds:
  - The spec of the sub-item (Overview and Technical plan), and the parts of the parent spec that it needs. Do not include the OverSire block.
  - Your decisions from this session that the spec does not hold, and the work that is done.
  - The absolute path of the worktree group, the build and test commands, and the commit trailer `Item: <KEY>`.
  - The keys of the other sub-items that run, their files, and the names that they add (functions, methods, types, flags, commands). Do not add a name that another sub-item adds.
  - The rules: write the code and the tests of the spec, run the tests, commit, do not push or merge, do not use the tracker. Report the commits, the test result and each change from the spec.
  - The rules for a worktree group with more agents:
    - Commit only your files: `git commit -m <message> -- <paths>`. Do not use `git commit` without paths, `git commit -a` or `git add -A`.
    - Do not edit a file of another sub-item. If the build breaks in a file of another sub-item, wait and run the test again. If it still breaks, report it. Do not fix it.
    - Do not make a shared generated file again (for example `cli-access.json`). Report the command that makes it. Main runs it one time at the end.
    - Tests use only fake daemons. A test must not connect to the real daemon on port 7690.
- When a subagent ends, read its diff and run the tests yourself. A test can fail on a half-written file of a sub-item that runs. Then run the test again when that subagent ends. If a test fails or the diff does not agree with the spec, send the subagent the problem, or fix it yourself. Commit your fixes with `-- <paths>` too.
- When the tests pass, run `oversire item comment <SUB> --body-file -` with a comment that names the commit, then `oversire item done <SUB>`. The sub-items that it blocks can then start.
- When all sub-items are done, make the shared generated files one time, run the tests and commit.
- Make sure that the tests of the spec exist. Run them and the tests of the repository.
- If the code must be different from the spec, change the spec in the description and add a comment with the reason. The description must agree with the code.

## 3. Finish

Tell the user the result in a few lines. If the user asked to close the ticket, run `oversire ticket skill done` and continue. Else hand off{{if eq .Review.Mode "pr"}}:

- Run `oversire review ready --key <KEY> --note "<what changed>"`. It pushes the branch and opens a ready PR into {{if .Review.Base}}{{.Review.Base}}{{else}}the base branch{{end}}. To follow the PR rules of the repository, give `--title` and `--body-file`.
- Do not run `git push`, `gh pr create` or `gh pr merge`. Do not merge: a person merges the PR, or `ship` does.{{else}} as the rules of the repository tell.{{end}}
