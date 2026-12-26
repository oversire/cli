# oversire autopilot [PROJECT]: run the queue of a project with no stops

Goal: turn on the Autopilot switch of a project, or pause it, resume it or turn it off. When the switch is on, the OverSire daemon takes the ready items of the project in map order. For each item it plans (only an item with no spec), ships, merges on this machine and sets Done. This session does none of that work.

## Rules

- The daemon runs the runbooks and merges. For an autopilot item, do not run `oversire ticket work`, `oversire review merge` or `git push`. Do not start a session for it.
- Do not poll the state after the turn-on. The daemon does the work. The user sees the progress in the Queue page of the project.
- OverSire asks the user to confirm the turn-on of an agent. Do not ask a second time in the chat.
- Exit 3 means that the daemon does not answer or is not ready. Show the error text.

## 1. Find the project

- The project is the argument of the skill, for example `carromator`. Then give `--project <PROJECT>` on each command.
- With no argument, give no `--project`. The command takes the project of the working folder.

## 2. Pause, resume or off

When the user says pause, resume, off or "stop autopilot", run the command at once, show its state line, and stop. These commands need no dry run and no confirm.

- Pause one project: `oversire autopilot pause <spec>`. Resume it: `oversire autopilot resume`. Turn it off: `oversire autopilot off`. The running steps finish in each case.
- "Pause all", "pause autopilot everywhere" or "pause all projects": `oversire autopilot pause --all <spec>`. "Resume all": `oversire autopilot resume --all`.
- Map the words of the user to a spec: "for an hour" → `1h`, "until tomorrow" → `until tomorrow`, "until Monday" → `until mon`, "until 9" → `until 09:00`. The other forms are `Nh` (1 to 72), `Nd` (1 to 7), `until HH:MM` and `until mon` to `until sun`. A clock time that passed is tomorrow. A day name means 09:00.
- When the user gives no time, ask one time: 1 hour, 4 hours, until tomorrow 09:00, 1 day or until Monday 09:00.
- Exit 1: tell the user the text and stop. For example, a pause fails with "Autopilot is off for <project>." when the switch is off.

## 3. Status

- "status" or "what does autopilot do": run `oversire autopilot`. Show the head line and the sections RUNNING and NEEDS YOU.
- With no project for the working folder, the command shows all projects and the global pause. Show that table.
- "Autopilot everywhere" or "all projects": run `oversire autopilot --all`. Show the table.
- Stop.

{{if eq .Review.Mode "pr" -}}
## 4. Pull request mode: stop here

- This project reviews code in pull requests. Autopilot refuses to turn on for this project, because it merges only on this machine and never pushes. Tell the user: "Autopilot does not run on a project in pull request mode. It merges on this machine and never pushes." Then stop here. Do not run the dry run.
{{else -}}
## 4. The dry run

- Run `oversire autopilot on --dry-run` with the flags that the user gave: `--slots N`, `--epic E`, `--keys K,K` or `--plans auto|review`. A flag that the user did not give stays out: the daemon keeps its value.
- Show the plan in short form: the order (the first 5 items and the count of the ready items), the runbook of each item (Plan then Ship for an item with no spec, else Ship), the merge rule, the stop rules and the forecast.
- Exit 1: the daemon refuses. Show the text and the fix that it names. Stop. Do not try another way.

## 5. Turn it on

- Run `oversire autopilot on` with the same flags. Do not ask the user a second time: OverSire asks.
- When the command prints "Waits for your yes in OverSire", tell the user: "OverSire asks you to confirm. Answer Yes on the Queue page of the project." The command waits for the answer, for at most 10 min. Do not stop the command.
- When the project lets agents turn on autopilot, no question comes and the command ends at once.

## 6. Read the exit code

- Exit 0: show the state line. Tell the user: "Autopilot is on. The daemon does the work. You can end this session."
- Exit 1 with "You said no in OverSire.": tell the user and stop.
- Exit 1 with "No answer yet": tell the user that the question stays open in OverSire, and stop.
- Exit 1 with another text: the daemon refuses. The cause is one of these: the project reviews code in pull requests, it has no Orca workspace, it has no Ship runbook, or no daemon answers. Show the text and the fix that it names. Do not try another way.
- Exit 3 means that the daemon does not answer or is not ready. Show the error text.
{{end -}}