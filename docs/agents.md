# Agents, accounts and the Agents page

OverSire has three levels for coding agents (OVERSIRE-881). The web page `/ui/settings/agents` shows the agents, and `/ui/settings/accounts` shows the accounts.

## The levels

| Level   | What it is                                                                 | Example                  |
| ------- | -------------------------------------------------------------------------- | ------------------------ |
| Harness | The CLI that runs the session.                                             | `claude`, `codex`        |
| Account | Who pays and where the calls go: login, provider, base URL, model aliases. | `claude:btd`, `claude:zai` |
| Agent   | A named start setup: account, model, effort, mode, flags, machines.        | `claude-max`, `glm`      |

- An account id has the form `<harness>:<name>`. The harness is the part before the colon.
- An agent points at one account. Many agents can use one account.
- A login is `subscription` (the login of each machine), `oauth` (a token) or `api_key`.
- A model alias (`default`, `opus`, `sonnet`, `haiku`, `small`) maps to a model name of the provider.

## Where the data lives

- The home daemon keeps the agents, the accounts and the secret values. Each machine gets them from home.
- A secret value never leaves home except into the env of a session on an allowed machine. The web UI and the CLI show only the key and the day of the last change.
- A subscription login is not a secret of OverSire. Each machine keeps its own login.
- An account has a `machines` list. A session on another machine is refused.

## Agents

- Each row shows the account, model, effort, mode, the machines and what uses the agent.
- The editor shows the command that OverSire starts. A secret shows only as a key.
- **Test** runs one short turn with the env of the agent and its account.
- Each agent has env rows, and **Env for all agents** has rows for each agent. The env of an agent wins on the same key.

### Agents of Orca (OVERSIRE-1077)

- An agent kind that Orca detects on the sessions machine can start a session when no agent of OverSire starts it with a model: `opencode (Orca)`, `omp (Orca)`.
  `claude` stays out: OverSire starts it with a model.
- The name is `orca:<id>`, for example `orca:opencode`. The runtime starts the kind itself, so the start sends no command.
- `oversire project sessions P --agent orca:opencode --model M` sets the agent and the model of the sessions of a project.
- When Orca opens the agent in its own tab, because OverSire cannot give it the model or the effort, the answer of the start says why.

## Accounts

- An account shows the login, where the calls go, the models, the agents and the limit level.
- **Check login** reads the limits with the env and the secrets of the account.
- An account that an agent uses cannot be removed.

## Import

A wrapper script is a short shell file with `export KEY='value'` lines and a last line `exec claude "$@"`. The import:

1. Reads the scripts of the home machine.
2. Shows the plan: the script, the account, the provider, the login and the env keys. It shows no value.
3. Makes the accounts. The secret values go to home.
4. Optionally makes an agent for each script.

The import does not change or delete a script.

## Other settings pages

- Prices: `/ui/settings/prices`. See [prices.md](prices.md).
- Approvals: `/ui/settings/approvals`.
- Runbooks and queue: `/ui/settings/runbooks`. See [runbooks.md](runbooks.md).

## Commands

All commands are in the CLI. See the [README](../README.md).

| Command                                                  | Use                                       |
| -------------------------------------------------------- | ----------------------------------------- |
| `oversire agent ls`, `show`, `set`, `rm`, `test`         | The agents.                               |
| `oversire agent account ls`, `show`, `set`, `rm`, `check` | The accounts.                             |
| `oversire agent account import [--dry-run] [--agents]`   | Make accounts from the wrapper scripts.   |
| `oversire agent account limits [ack\|levels]`            | The limits, the acknowledges and the steps. |
| `oversire agent secret ls`, `set`, `rm`                  | The secrets. A value comes on stdin.      |
| `oversire agent usage`, `oversire agent account usage`   | The tokens.                               |

`oversire limits` and `oversire secrets` are old names. They print the new name and run it.
