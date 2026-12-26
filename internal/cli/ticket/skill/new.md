# oversire new: make a planned ticket

Goal: one ticket with a full spec at the interface level, made from the work of this session.

## 1. Write the brief

Write `brief.md`. It holds what this session knows and a fresh agent does not:

- The problem or the idea, in the words of the user.
- The repro steps and the evidence: errors, logs, `file:line` references.
- The root cause, if you found it. Mark a guess as a guess.
- The decisions that the user made in this session, and the constraints.
- The repositories and the files that you read.

If the session has no investigation (the user only gave an idea), the brief is the idea and the folder.

## 2. Plan

{{template "planning" .}}
## 3. Make the ticket

- Title: short, in the imperative, says the change.
- Description: the spec file of the planner (`--body-file`), with the Overview at the top and the Technical plan below it.
- State: Todo (see below). Use "In Progress" only if the user said to work it now.
- Follow the rules of the user for the lead and the assignee.
- Make the ticket with `oversire item create --project <PROJECT> --title <T> --body-file <file> --status todo`. It prints the key. Add `--priority <name>` or `--label <name>` when they apply and the tracker has them.
- Sub-items: make one for each part that the spec proposes. Each sub-item holds its own short Overview, Changes and Tests. This works on Plane and on Big Timer. Make the ticket, the sub-items and the blocked-by relations of the spec in one `oversire item batch` file, not with single commands. "Make the epic and the tickets" of `oversire ticket skill epic` shows the form of the file. To add one relation later, run `oversire item relate <SUB> --blocked-by <OTHER>`.
- Epic: if the work is a part of a larger goal, list the epics (`oversire epic list --project <PROJECT>`). Put the ticket in the epic that the user names, or ask when one epic fits clearly. After you make the ticket, add it with `oversire epic add "<epic>" <KEY>`. Skip this when the project has no epics, or when the command exits with 3 (the daemon does not answer or is not ready).

{{template "todo" .}}
Then run `oversire ticket new <KEY>`. It binds this session to the ticket, and Work in the web UI then uses this session.

## 4. Report

Give the URL of the ticket, the keys of the sub-items, and the Problem and Solution lines of the Overview. Do not paste the Technical plan.

If the user said to work it now, run `oversire ticket skill work` and continue. Else stop.
