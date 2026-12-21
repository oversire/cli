# oversire ship <KEY> [--slots N]: plan, work, merge and close a ticket

Goal: one run takes a ticket from its text to {{if eq .Review.Mode "pr"}}a merged pull request{{else}}a local merge{{end}} and Done. The user asked for the plan and the merge. Do not ask for approval. Stop only for the stops at the end of this text.

## Rules

{{if eq .Review.Mode "pr" -}}
- Do not push by hand. Only `oversire review ready` pushes. Do not run `git push`, `git merge` into a base, `gh pr create`, `gh pr merge` or `git rebase` on a base. The only merge is `oversire review merge`.
- The one exception: in step 3, merge each sub-item branch into the parent branch `<key>`, in the parent group, as `oversire ticket skill work` tells.
{{else -}}
- Never push. Do not run `git push`, `git merge` into a base, `gh pr merge` or `git rebase` on a base. The only merge is `oversire review merge`.
- The one exception: in step 3, merge each sub-item branch into the parent branch `<key>`, in the parent group, as `oversire ticket skill work` tells.
{{end -}}
- `oversire review ready` prints "Do not merge." That line is for the other commands. In `ship`, step 5 merges.
- Work in this session. Do not use `oversire ticket skill delegate`. Subagents in this session are allowed.
- Run `ship` from the workspace root. Before the merge, go to the root. If this session started in the group folder, do not give `--remove-group`. Tell the user that the group stays.
- Ask only about open design decisions, in one prompt (use AskUserQuestion when it exists).
- Never run `oversire ticket stop` on your own session. In-process sub-agents have no daemon session. If `oversire review merge` says the session of the ticket works and it is this session, do not stop it: run `oversire review ready` and hand off.
- Follow the rules of the root and of each repository: the worktree group `.wt/<key>/`, the build, the tests and the commit trailer `Item: <KEY>`. The test scope of `work` replaces their rule to run the full suite before the hand-off.

## 1. Load the ticket

- Run `oversire ticket work <KEY>`. It binds this session and gives it the start key `work:<KEY>`.
- Read the ticket with `oversire item show <KEY>`. For the sub-items, run `oversire item show <KEY> --json` and read `subItems`.

## 2. Plan

- If the description has `## Changes` with signatures and `## Tests`, skip this step.
- Else run `oversire ticket skill plan`. Do only steps 2 to 4 of "One ticket": the brief, the planner and checker subagents, the open questions, `oversire item edit`, `oversire item create ... --parent <KEY>` for the sub-items, and `oversire item relate <SUB> --blocked-by <OTHER>` for their relations. Skip its step 1 (this session is bound) and its step 5 (the report). "Set the plan to Todo" is optional here.
- Stop S1 applies to the open questions.

## 3. Work

- Run `oversire ticket skill work`. Do only its step 2:
  - `oversire item start <KEY>`.
  - The parent group `.wt/<key>/` on the branch `<key>` from the base.
  - One group `.wt/<sub>/` for each sub-item, on the branch `<sub>` from the parent branch.
  - At most N subagents at one time on sub-items that are not blocked and share no file. N is the `--slots N` of the arguments, else 3 (1 to 4), or the number that the user gives.
  - In the group of each sub-item, only the smallest test set: the tests of its spec by name, and a build of the changed packages. No whole package and no full suite.
  - A read of each diff, the merge of each sub-item into the parent branch, the removal of its group, and `oversire item done <SUB>`.
  - The tests on the parent branch, one time, when all sub-items are merged: localized tests by default, the full suite only when the diff needs it ("The tests of the parent branch" of `work`).
- Commit all changes in the parent group. The hand-off and the merge use only the parent group.
- Stop S2 applies.

## 4. Hand off

{{if eq .Review.Mode "pr" -}}
- Run `oversire review ready --key <KEY> --kind code --note "<what changed>"`. It pushes the branch of each repo and opens or updates one ready PR for each repo{{if .Review.Base}} into {{.Review.Base}}{{end}}. To follow the PR rules of the repository, give `--title` and `--body-file`.
- If it prints comments with no answer, answer each one with `oversire review reply`. Then run `oversire review ready` again.
{{else -}}
- Run `oversire review ready --key <KEY> --kind code --note "<what changed>"`. It names the root for the daemon and shows the review in OverSire.
- If it prints comments with no answer, answer each one with `oversire review reply`. Then run `oversire review ready` again.
{{end -}}

## 5. Merge

{{if eq .Review.Mode "pr" -}}
{{if .Review.ShipMerges -}}
- Go to the workspace root. Run `oversire review merge <KEY>{{if .Review.Cleanup}} --remove-group{{end}}`. It waits for CI on each PR, then merges the PRs in order.
- Read the exit code:
  - Exit 0: the PRs are merged. Go on.
  - Exit 5: CI failed. Run `oversire ci why <run>`, fix the cause, commit, run `oversire review ready` again, and run this step again. Do this at most three times, then stop S7.
  - Exit 6: CI did not finish. Run this step again one time, then stop S8.
  - Exit 4: stop S9.
  - Exit 1: stop.
{{else -}}
- Go to the workspace root. Run `oversire review merge <KEY> --ci-only`. It waits for CI on each PR and does not merge.
- Read the exit code as above. When CI passes, tell the user "A person merges the PR on GitHub." and end here.
{{end -}}
{{else -}}
- Go to the workspace root. Run `oversire review merge <KEY> --remove-group`.
- Read the exit code:
  - Exit 0: the merge is done. Go on.
  - Exit 4: stop S3.
  - Exit 1: read the text. If it names a worktree of the group with changes that are not committed, commit them and run the merge one more time. Else stop S4.
- For each repo with the result `rebased`, run the test commands of the parent branch step again in its primary checkout `<root>/<repo>`. Run the full suite only when the new base commits change the same packages or targets. Stop S5 applies.
{{end -}}

## 6. Close

- Run `oversire ticket skill done`. Do its steps 2 to 4:
  - Post the result comment: `oversire item comment <KEY> --body-file <file>`.
  - Set the ticket to Done: `oversire item done <KEY>`.
  - Each sub-item is Done since its merge into the parent branch. For a sub-item that is not Done, run `oversire item comment <SUB> --body-file -`, then `oversire item done <SUB>`.
  - Run `oversire ticket done <KEY>`. Delete the old transcript attachments with `oversire vendor run --project <PROJECT> -- wi attachment list|delete`. Upload the new files with `oversire item attach`.
{{if eq .Review.Mode "pr" -}}
- OverSire sets Done after the PR merge. Check the state with `oversire item show <KEY>`. Set Done only if it is not Done. Do not set Done for an open PR.
{{else -}}
- OverSire does not set Done after `oversire review merge`. This step sets it. Ignore the rule of `done` about a different tool that sets Done.
{{end -}}

## 7. Report

{{if eq .Review.Mode "pr" -}}
- Give the URL of the ticket and the URL of each PR.
{{if not .Review.ShipMerges -}}
- Tell the user that a person merges each PR on GitHub.
{{end -}}
{{else -}}
- Give the URL, the merged head of each repo, and the "Not pushed" lines.
- Tell the user which bases to push. Do not push. Follow the release rules of the root: for example, a push or a tag can start a release.
{{end -}}

## Stops

- S1. The planner returns open design questions. Ask them in one prompt. Put the answers into the spec. Then go on. This is the only question to the user.
- S2. A test still fails after two fix rounds, a test of the base fails before the change, or a merge of a sub-item into the parent branch has a conflict that you cannot fix. Stop before the hand-off. Tell the user the test, the error and what you tried. The item stays In Progress.
- S3. The merge has a conflict (exit 4). Nothing is merged. Tell the user the repo and the conflict files. Do not fix it with git on the base. The user picks "Fix with agent" in OverSire, or tells you to rebase the group.
- S4. The daemon refuses the merge for a reason outside your group: another session works, the primary checkout has changes in files of the branch, no group, or an old daemon. Tell the user the text. Do not change the primary checkout. If the working session is your own session, do not stop it: run `oversire review ready` and hand off.
- S5. The tests fail in the base after a rebased merge. Do not reset the base. Tell the user. The merge is local and not pushed.
- S6. An `oversire item` command exits with 3 (no app). Tell the user to open the OverSire app.
{{if eq .Review.Mode "pr" -}}
- S7. CI still fails after three fix rounds. Tell the user the PR, the failed job and what you tried. The item stays In Review.
- S8. CI did not finish in the time of the merge command. Tell the user the PR. The PR stays open.
- S9. GitHub refused the merge: <reason>. Tell the user the reason. Do not merge by hand.
{{end -}}
