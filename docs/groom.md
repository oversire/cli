# Groom

Groom cleans up the intake and the backlog of one project in one session. A coding agent reads all open items and the code. It finds items about the same problem, items that the code already does, and items that are no longer valid. It asks you what the code cannot tell. You select the changes, and OverSire writes them to Plane.

Groom is not a mode of Enhance. Enhance writes a better description for one item. Groom works on the full list. Run Groom first, then Enhance the items that stay vague.

Groom runs on your machine, through your daemon. It is free.

## Flow

1. On the Intake page (`/ui/intake`), click **Groom all**. The Groom page (`/ui/groom`) opens. With more than one project, select the project in the head of the page.
2. The start form shows:
   - **Scope**: **Intake only**, or **Intake and backlog**. The second finds a new note that repeats an old item.
   - **Backlog items**: only the backlog items with one label. The intake always has all its items.
   - **Check items older than** 7, 14 or 30 days: the agent checks these items against git log, the PRs that name the key, and the code that the item names.
   - **Note**: more text for the prompt.
   - The estimate: the item count, the stale count, the skipped items and the time.
3. **Start Groom** asks the home daemon to start the run. The daemon writes the items to one JSON Lines file. Then it starts one session in place, in the main checkout of the project, with the Groom prompt. The start key is `groom:<PROJECT>`, for example `groom:TREBI`. The daemon keeps at most one live session for each key. It follows the run and saves the review, so the run also ends when no page is open.
4. The page shows **Groom runs** and the time of work. The time counts only the work, not the wait for an answer.
5. The agent asks with the `AskUserQuestion` tool, for example "Merge these 3 items into TREBI-329?". The question shows in the Inbox and in the session. Answer in either place.
6. The agent ends with one `oversire-result` block. It holds a list of proposals. Each proposal has a kind, the keys, a reason, the evidence and a confidence (`sure` or `maybe`).
7. The review shows the proposals in groups. OverSire selects the `sure` lines. Select or clear the other lines. Then click **Do N changes**.

## Kinds

| Kind | What Apply writes to Plane |
|---|---|
| ⇉ Merge | The kept item gets the new description. Each other item gets the comment "Merged into KEY", the duplicate relation and the Cancelled state. |
| ✓ Done | The Done state and a comment with the evidence. |
| ⊘ Obsolete | The Cancelled state and a comment with the reason. |
| ↳ Fold | The parent. The item stays open. |
| ↔ Relate | The relation, for example "blocked by". |
| ✦ Vague | Nothing. **Apply, then Enhance N vague** starts Enhance on these items. |

A merge does not delete or archive an item. The other items stay as Cancelled duplicates.

## Rules

- Nothing goes to Plane before **Do N changes**.
- Apply writes one item at a time. A failed line stays in the list with its error. **Try again** writes only that line.
- One run holds at most 200 items. With more, select **Intake only** or a label.
- Groom skips an item with a live session, an item in a queue lane and an item in a started state. The review lists them.
- **Ask again** sends a new turn to the same session. The agent checks its lines and sends a new result.
- The OverSire block in a description stays as it is.

## Undo

**Undo last Groom** puts back the states, descriptions and parents that the last Groom changed. OverSire keeps a journal of the old values for each project. When an item changed after Groom, Undo leaves that item as it is and names it. The comments stay.

## States

| State | Meaning |
|---|---|
| Groom runs | The agent works, or it waits for an answer. |
| Result | The proposals are ready to review. |
| Groom wrote 5 of 6 | Apply is done. A failed line shows with its error and **Try again**. |
| Failed | The agent gave no result, did not start, reached a usage limit, or worked 60 min with no result. The page has **Ask again** and the start form. |

## Command line

```bash
oversire groom start <PROJECT> [--intake-only] [--label L] [--stale-days N | --no-stale]
oversire groom ask-again <PROJECT>
oversire groom last [<PROJECT>]
```

`groom last` shows the reviews that wait and the Grooms that Undo can put back. Select the lines on the Groom page (`/ui/groom`).

## In the agent skill

- `/oversire groom` runs Groom in the agent session. The body is `cli/internal/cli/ticket/skill/groom.md`.
- The skill uses the kinds table above and the rules of `contract/prompts/groom.md`.
- It reads and triages the intake with `oversire intake`.
- It writes to the tracker only after a yes in the chat.
- `oversire ticket groom <PROJECT>` stops when a Groom of the daemon runs on this machine. It sets no key.
- The skill writes one `groom.applied` row for each item that it changes.
- The Groom page and **Undo last Groom** do not show the Groom of the skill.

## The prompt

`contract/prompts/groom.md` holds the default prompt. **Groom prompt** on `/ui/settings/agents` can change it. The values `{{project}}`, `{{file}}`, `{{scope}}` and `{{staleDays}}` come from the run.
