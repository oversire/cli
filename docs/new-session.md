# New session

The New session dialog of the web UI starts a coding agent from one place. Select a project, type a prompt, attach files, and press ⌘↩. The command is `oversire session new` (see `oversire help session new`).

## Flow

1. Open `/ui/sessions/new`, or press N on a page of the web UI. On the home Mac, the hotkey of the shim (⌃⌥⌘N) opens it from any app.
2. Select the project. Type to filter the list. The last project is the default.
3. Type the prompt. Enter adds a new line. An item key as the full prompt starts the session of that item.
4. Paste, drop or select screenshots and files.
5. Select or clear **Also create an intake item in KEY**. The browser keeps the last value.
6. Optional: select another **Agent** or **Machine**. The pick applies to this start only.
7. Click **Start session**, or press ⌘↩ or Ctrl+Enter. OverSire starts the agent in the folder of the project and sends the prompt. The page of the session opens.

**Create intake** makes the intake item only, with no session.

## Agents

An agent is a name, a program (a base CLI), a model, an effort and a mode. Examples: `claude`, `claude-max` (Opus 5.5, max), `claude-fast` (Sonnet 5.5, low). Make them on `/ui/settings/agents`.

- The model list comes from the daemon of the machine (`GET /v1/agents/{agent}/models`).
- An empty model adds no flag: the program uses its own default.
- Orca gets the model and the effort as flags on the command. The `oversire` runtime gets them as fields. When the command has `--model` or `--effort` already, the command wins.
- An agent with no program is "Terminal only". Only a terminal runtime (Orca) can start it.
- The session page of an item shows the agent, the model and the effort of a session that OverSire started.

### Shared agents, env and secrets (OVERSIRE-399)

The home daemon keeps the agents and their accounts. Each agent has env rows, and **Env for all agents** has rows for each agent. The env of an agent wins on the same key. A value takes `{name}`, `{KEY}`, `{key}` and `{title}`.

- A **Secret** row keeps its value only on the home daemon. You can set, replace or remove the value. No page or command reads it back. The start sends a reference, and the runner gets the value from home.
- **Runs on** is each machine, or a list of machines.
- `/ui/settings/machines` shows which machine can start each agent.

## The two routes

| Intake | Result |
|---|---|
| On (the default) | OverSire makes one intake item. The prompt is its description, and the files go on the item. The agent gets the prompt and the item key. |
| Off | No item. The files go to the machine of the session, into a folder that its daemon chooses, and the prompt gets their paths. With no files, the prompt goes to the agent as typed. |

The route with intake off also works on a remote machine. The total size of the files has a limit (10 MB by default). For more, turn on intake.

## Settings

- `/ui/settings/general`: **Create an intake item by default**, **File limit without intake**, **Prompt with an intake item** and **Prompt with files only**.
- `/ui/settings/agents`: the agents.
- The shim: the hotkeys.

Placeholders of the intake prompt: `{text}` the prompt, `{key}` item key, `{item}` item id, `{intake}` intake id, `{workspace}`, `{project}`. With no files, the lines of the prompt that hold `{item}` drop. Placeholders of the files prompt: `{text}` and `{paths}`, one path on each line. A placeholder in the typed prompt stays as it is.

## Failures

- A project with no folder shows "Set the folder of KEY in the project settings." **Start session** stays off.
- A file that does not upload to the item shows in a toast. The session still starts.
- When the session does not start after the item is made, the error names the item key.

## Privacy

The files go only to the tracker (intake on) or to the machine of the session (intake off).
