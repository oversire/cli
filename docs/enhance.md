# Enhance

Enhance gives an intake item or a ticket a better description. A coding agent reads the code and the related items, asks you what the code cannot tell, and writes a new description. You check what goes to Plane.

To clean up the full list first (merge, close, fold), use Groom. See [groom.md](groom.md).

## The ladder

Each step of an item has one tool, and each tool has one stop:

| Step | Tool | What the agent does | Where it stops |
|---|---|---|---|
| 1 | **Enhance** | Rewrites the description. No talk, no plan. | The Enhance review: you apply the lines to Plane. |
| 2 | **Plan** | Accepts an intake item, asks you questions, writes the plan and the sub-items. No code. | **Work › Review**, list **Plans to approve**. Approve sets the item and its sub-items to Todo. |
| 3 | **Ship** | Implements the Todo item and its sub-items in `.wt/<KEY>`, one commit per sub-item. | Work › Review › Code to review. You merge from OverSire. |

Plan was Refine before OVERSIRE-373. See [runbooks.md](runbooks.md) for Plan and Ship as runbooks, and [review.md](review.md) for the review gate.

## Flow

1. Click **Enhance** on an intake row (`/ui/intake`) or on the menu of an item page, or run `oversire intake enhance <KEY>`. "Enhance vague items" (`/ui/settings/agents`) makes the home daemon start it for a new intake item with a short note.
2. The home daemon starts the session (action `enhance.start`). It starts `claude` in place, in the main checkout of the project, with the Enhance prompt. "Enhance in a scratch worktree" uses `.wt/enhance-<key>` instead.
3. The session has the start key `enhance:<KEY>`, for example `enhance:OVERSIRE-317`. The daemon keeps at most one live session for each key. A start of a key with a session that works or waits is refused. A done or failed session closes first.
4. The intake row shows **Enhance runs**. The session is a normal agent session: **Session** on the row opens it.
5. The agent asks with the `AskUserQuestion` tool, at most 4 questions in one round. The question shows in the Inbox and in the session. Answer in either place.
6. The agent ends with one message. The result is one fenced code block with the info string `oversire-result` and one JSON object: `verdict`, `description`, `priority`, `labels`, `relations` and `findings`.
7. OverSire reads the last message with `sessionHistory` and shows the review on `/ui/intake/enhance/<KEY>`. Select the lines to apply. **Accept** or **Accept and queue** (intake), or **Apply** (ticket), writes them to Plane. Then OverSire stops the session.

## States

| State on the intake row | Meaning |
|---|---|
| Enhance runs | The agent works, or it waits for an answer. **Look** opens the page of the run. |
| Review Enhance | The result is ready. The page shows the verdict, for example **Reproduced** or **Duplicate**, the findings and the changes. |
| Enhanced | OverSire wrote the result to Plane. |
| Enhance failed | The session ended with no result, did not show in 3 min, or worked 30 min with no result. The page has **Run again** and **Discard**. |

**Run again** stops the old session first. The stop frees the key, so the new start makes a new session. **Discard** also stops the session.

When the agent ends with no `oversire-result` block, OverSire tries the last JSON object in the message. Else the page shows the text of the agent.

The Enhance sessions do not show as the work agent of the item.

## The prompt

`contract/prompts/enhance.md` holds the default prompt. `/ui/settings/agents` can change it. A saved prompt from before version 3 asks for the old worker flow. OverSire replaces it with the default.
