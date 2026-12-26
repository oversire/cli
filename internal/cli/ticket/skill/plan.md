# oversire plan [KEY...]: plan one ticket or a batch

Goal: an existing ticket (for example from Intake) gets the same full spec as a new ticket.

Choose the mode. With one key, do "One ticket". With no key, or with two or more keys, do "Many tickets".

## One ticket

### 1. Read the ticket

- Run `oversire ticket plan <KEY>`. It binds this session, and Work in the web UI then uses this session. It also prints the earlier sessions of the ticket.
- Read the ticket with `oversire item show <KEY>`: the description, the comments and the links. For the sub-items, run `oversire item show <KEY> --json` and read `subItems`.

### 2. Write the brief

Write `brief.md` from the ticket: the request, the facts from the comments and the links, and the earlier sessions. Read the code that the ticket names only as far as the brief needs it. The planner reads the rest.

If the ticket already has a full spec (Changes with signatures, and Tests), tell the user and stop, unless the user asked to plan again. If that spec has no "## Overview", first write one from the spec (see `oversire ticket skill spec`). Put it at the top, add `---` and "## Technical plan" above the old spec, and write the description. Before you stop, set the ticket to Todo if it is in Backlog or Triage (see step 4).

### 3. Plan

{{template "planning" .}}
### 4. Update the ticket

- Write the new description: the spec (Overview, then Technical plan), then the old text under "## Original request". Keep the OverSire block at the end. Join the spec file and the old text with shell commands (`cat`). Do not type the spec again.
- Write the description with `oversire item edit <KEY> --body-file <file>`.
- Make the sub-items that the spec proposes, with `oversire item create --project <PROJECT> --title <T> --body-file <sub-n.md> --status todo --parent <KEY>`. If the ticket has sub-items, update them with `oversire item edit`. Do not make a second copy of a sub-item.
- Add the blocked-by relations among the sub-items that the spec proposes: `oversire item relate <SUB> --blocked-by <OTHER>`. It takes keys.
- Set the ticket to Todo if it is in Backlog or Triage: `oversire item status <KEY> todo`.
- Move the existing sub-items in Backlog or Triage to Todo. Read `subItems` from `oversire item show <KEY> --json` and the group of each status from `oversire project statuses <PROJECT> --json`. Then run `oversire item status <SUB> todo` on each.
- Add a comment: "Planned: <one line>. Set to Todo."

{{template "todo" .}}

### 5. Report

Give the URL, the keys of the sub-items, and two or three lines about the plan.

## Many tickets

### 1. Choose the scope

If the arguments (or Groom) give the keys, skip this step. Else ask with AskUserQuestion. The options are "Created today", "Since yesterday", "Last 7 days" and "All not planned".

### 2. Find the candidates

- Read the work items with `oversire item list --project <PROJECT> --group todo --limit 200`. For a date scope, add `--created-since <YYYY-MM-DD>`. It filters the loaded items. An OverSire project also gives its closed items with `--group done`. For older closed items of a linked tracker, use the pass-through (see the rules).
- Add the pending intake items: `oversire intake list --project <PROJECT> --limit 200 --json`. When it answers "<Tracker> has no intake", skip this step.
- Keep only the items whose description has no Changes heading and no Tests heading (`## Changes` in old specs, `### Changes` in new specs).
- Show a numbered table: #, key, title, created, state.
- The user types `all`, `1-5,8` or `all but 3`. Tell back the selected keys.
- Above 20 keys, ask the user to split the batch.

### 3. Bind

Run `oversire ticket plan <KEY> <KEY>...`. It binds this session to each key and prints one line of earlier sessions for each key.

### 4. Write the group brief

- Write one brief for each item, as in "One ticket" step 2.
- Add one shared part to each brief: the list of all items of the batch (key, title, one line), and the repositories and files that they share.

### 5. Plan

Before the start, tell the user: "N tickets: about 2N agents, at most 5 at a time."

Do "One ticket" step 3 for each item, with these changes:

- Each planner gets its own output folder and the shared part.
- Tell each planner to name overlaps with the other items, and to propose `blocked_by` relations to keys of the batch.
- Run at most 5 agents at one time. Start the next agent when one ends.
- Start the checker of an item when its planner ends. Do not wait for the other planners.
- Do not ask the questions of each item. Step 6 asks them for all items.

### 6. Settle the open questions in one round

- Combine the same questions of different items.
- Ask with AskUserQuestion: at most 4 questions in one call, and more calls if necessary.
- Put each answer into each spec file that it touches.

### 7. Update the tickets

- Do "One ticket" step 4 for each item.
- Add the agreed relations with `oversire item relate <KEY> --blocked-by <OTHER>`. It takes keys.

### 8. Report

Give one table: key, one line, sub-items, new relations. Then give the URLs.
