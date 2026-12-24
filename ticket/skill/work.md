# oversire work <KEY> [--slots N]: work a ticket

Goal: do the spec of the ticket. The spec is the plan. Do not plan again.

## 1. Load the ticket

- If this session made the ticket, you have its context. Skip the digest.
- Else run `oversire ticket work <KEY>`. It binds this session and prints the earlier sessions and a digest of the last session. If the transcript is on a different machine, the output tells how to get it.
- Read the ticket with `oversire item show <KEY>`: the description, the comments and the links. For the sub-items, run `oversire item show <KEY> --json` and read `subItems`.
- If the spec is thin (no Changes with signatures, or no Tests), tell the user and do `oversire ticket skill plan` first, unless the user said to work it as it is.

## 2. Work

- Set the ticket to In Progress: `oversire item start <KEY>`. It also assigns the ticket to you.
- Never run `oversire ticket stop` on your own session. In-process sub-agents have no daemon session. If `oversire review merge` waits for the session of this ticket and it is this session, do not stop it: run `oversire review ready` and hand off.
- Follow the rules of the root and of each repository: worktrees, build, tests, commits. For the scope of the tests, follow "The tests of the parent branch" below. It replaces the rule of the root and of the repositories to run the full suite before the hand-off.

### Slots

- Run at most N subagents at one time. N is the `--slots N` of the arguments of the skill, else 3. N is 1 to 4.
- If the user gives a different number, or says "one at a time" (N = 1), do what the user says.

### The parent group

- Make the parent group `.wt/<key>/` (the key in lower case) with the rules of the root. Each repo of the ticket and of its sub-items gets a git worktree on the branch `<key>` from the base. The repos of a sub-item are the first path parts of the file headings in the Changes section of its spec.
- The parent branch collects the work. Only this session merges into it. Never merge into the base by hand: the hand-off and `oversire review merge` do that.

### No sub-items

- If the ticket has no sub-items, start one subagent in the parent group with the full spec. If you do not have the Agent tool, do the work yourself.
- When the spec has Steps, the subagent does them in order. It runs the tests of a step and makes one commit for each step.
- Then go to "The tests of the parent branch".

### One group for each sub-item

- Give each sub-item to a subagent. Call the Agent tool with `model: sonnet`. If you do not have the Agent tool, do the work yourself, one sub-item at a time, with the same groups.
- A sub-item can start only when it is open and not blocked. For each open sub-item, run `oversire item context <SUB>`. It prints JSON. `blockers` holds the keys of the open `blockedBy` items. A sub-item with a key in `blockers` waits. If the JSON has no `relations` key, the relations did not load. Then run that sub-item alone.
- A blocker is Done only after its merge into the parent branch. So a sub-item that starts always has the code of its blockers.
- For each sub-item that starts, make its group `.wt/<sub>/` (the sub-item key in lower case). For each repo of the sub-item, cut the branch `<sub>` from the parent branch, not from the base: `git -C <root>/<repo> worktree add -b <sub> <root>/.wt/<sub>/<repo> <key>`. Link each other entry of the parent group into the group of the sub-item with `ln -s` (for example `AGENTS.md`, `CLAUDE.md` and the repos that the sub-item does not change).
- Find the files of each sub-item: the file headings in the Changes section of its spec. Two sub-items that change the same file make a merge conflict in the parent branch. Do not run them at the same time.
- Make the first wave: at most N sub-items that are not blocked and that share no file. Start the subagents of the wave in the background. When one subagent ends, merge its sub-item (see below). Then start the next sub-item that is not blocked and that shares no file with the sub-items that run. If you cannot start subagents in the background, start all subagents of a wave in one message. Start the next wave when all of them end.
- If no sub-item can start and no subagent runs, stop. Tell the user the open sub-items and their blockers.
- The prompt of the subagent holds:
  - The spec of the sub-item (Overview and Technical plan), and the parts of the parent spec that it needs. Do not include the OverSire block.
  - Your decisions from this session that the spec does not hold, and the work that is done.
  - The absolute path of the group of the sub-item, the build and test commands, and the commit trailer `Item: <SUB>`.
  - The keys of the other sub-items that run, their files, and the names that they add (functions, methods, types, flags, commands). Do not add a name that another sub-item adds.
  - The rules: write the code and the tests of the spec, run the tests, commit, do not push or merge, do not use the tracker. Report the commits, the test result and each change from the spec.
  - Run only the smallest test set that proves the sub-item, through `oversire verify -- CMD`: the tests of the spec and the tests that you changed, by name (for example `go test ./ticket/ -run 'TestA|TestB'` or `swift test --filter 'TestA|TestB'`), and a build of the changed Go packages (`go vet ./ticket/...`). Do not run a whole package, a whole test target or a full suite. The parent branch runs the wider tests. Keep pipes outside of Verify (`oversire verify -- go test ./ticket/ | tail`), because a pipe or `; echo $?` in `sh -c` hides a failure.
  - Work only in the group of the sub-item. Do not edit a file in a linked entry.
  - Do not make a shared generated file again (for example `cli-access.json`). Report the command that makes it. Main runs it one time on the parent branch.
  - Tests use fakes for the services of this machine. A test must not connect to a real local service, for example the OverSire daemon on port 7690.

### Merge a sub-item into the parent branch

- When a subagent ends, read its diff and its test result. Run its tests yourself only when the report shows no pass, or when you changed its code. If a test fails or the diff does not agree with the spec, send the subagent the problem, or fix it yourself in the group of the sub-item.
- Then merge it in each repo of the sub-item: `git -C <root>/.wt/<key>/<repo> merge --no-ff <sub> -m "Merge branch '<sub>' into <key>" -m "Item: <SUB>"`.
- On a conflict, fix it in the parent group, commit, and run the tests of the packages of the conflict files. If you cannot fix it, run `git merge --abort` and stop. Tell the user the repo and the files.
- Remove the group of the sub-item: `git -C <root>/<repo> worktree remove <root>/.wt/<sub>/<repo>` and `git -C <root>/<repo> branch -d <sub>` for each repo, then remove the links and the folder `.wt/<sub>/`.
- Run `oversire item comment <SUB> --body-file -` with a comment that names the merge commit, then `oversire item done <SUB>`. The sub-items that it blocks can then start.

### The tests of the parent branch

- When all sub-items are merged, make the shared generated files one time in the parent group and commit.
- Read the diff of the parent branch against the base in each repo (`git diff --stat <base>...<key>`). Then choose the scope. This rule is the same for each project and each language.
- Localized tests are the default. Run them one time for each repo, through `oversire verify -- CMD`, with pipes outside of Verify:
  - The compile check or type check of the whole repo when it is fast: for example `go vet ./...`, `tsc --noEmit` or `cargo check`. `swift test --filter` builds all Swift targets.
  - The tests of each package, module or target that the diff changes, and of each one that calls a changed exported name. For example `go test ./ticket/ ./cmd/oversire/`, `swift test --filter OverSireAppTests`, or the test files of the changed modules.
- Run the full suite of a repo only when its diff has one of these:
  - A change of a wire contract, an API schema, a database schema or a migration.
  - A changed exported name, interface or protocol with callers in more than three packages, modules or targets.
  - A change of the build or of the tools: a manifest or a lock file (for example `go.mod`, `Package.swift`, `package.json`, `Cargo.toml`), a tool pin, a CI workflow.
  - A change of shared test helpers, fixtures or fakes.
  - More than five packages or modules, or more than two targets.
  - A localized test that fails because of code outside the diff.
- Run the full suite through `oversire verify -- CMD`, with no `--full`: `--full` stops the test selection of Verify. Use `--full` only when the user asks.
- The rules files of a repository can name more cases that need the full suite. Follow them.
- Write the scope and the reason in the hand-off note and in the result comment. For example: "Tests: localized (cli: ticket, cmd/oversire). No full run: no contract or shared API change."
- If a test fails, fix it in the parent group and commit with the trailer `Item: <KEY>`.
- Make sure that the tests of the spec exist.
- If the code must be different from the spec, change the spec in the description and add a comment with the reason. The description must agree with the code.

## 3. Finish

Tell the user the result in a few lines. If the user asked to close the ticket, run `oversire ticket skill done` and continue. Else hand off{{if eq .Review.Mode "pr"}}:

- Run `oversire review ready --key <KEY> --note "<what changed>"`. It pushes the branch and opens a ready PR into {{if .Review.Base}}{{.Review.Base}}{{else}}the base branch{{end}}. To follow the PR rules of the repository, give `--title` and `--body-file`.
- Do not run `git push`, `gh pr create` or `gh pr merge`. Do not merge: a person merges the PR, or `ship` does.{{else}} as the rules of the repository tell.{{end}}
