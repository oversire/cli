# oversire run <epic ID or KEY>: start a conductor run in this session

Goal: this session becomes the conductor of a run. A run is an epic ("run epic 4a44bd") or a parent ticket ("run OVERSIRE-1097"). Workers do the leaf tickets. OverSire paces the workers and merges their work. The user asked for the run: do not ask for approval. Stop only for the stops of the playbook.

## Rules

- A single ticket needs no conductor: use `oversire ticket skill ship`.
- Do not edit code, except a merge conflict in the run worktree. Never push.
- Exit 3 means that no daemon or no app answers. Tell the user to open the OverSire app.

## 1. Find the scope

- "run epic <ID>": run `oversire epic show <ID>`. The scope is the epic ID.
- "run <KEY>": run `oversire item show <KEY> --json` and read `subItems`. The scope is the key. A key with no sub-items is one ticket: use `oversire ticket skill ship`.
- "resume the run" or "continue the run": run `oversire conduct status`, then `oversire conduct resume`, then go to step 3.

## 2. Dry run, then start

- Run `oversire conduct start <scope> --dry-run`. Add `--slots N` when the user gives a number. Show its lines to the user.
- When the dry run lists a leaf ticket with no spec, plan it first with `oversire ticket skill plan`.
- Exit 1: the dry run names a problem. Tell the user and stop.
- Run `oversire conduct start <scope>` with the same flags. This session is the conductor.

## 3. Follow the playbook

- Run `oversire conduct playbook` and do its loop until `oversire conduct finish` ends.

## 4. Report

- Run `oversire conduct status`. Give the run, the merged tickets, the gate results and the items that need the user.
