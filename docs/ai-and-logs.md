# AI engines and logs

This page tells how OverSire runs its short AI jobs and how it logs its work.

## AI engines

The AI jobs are short text jobs: the session status, the summary, the CI failure cause, the digest, titles, triage and others. The daemon of the home machine runs them. See `oversire ai` in the [README](../README.md).

| Engine | What it uses | Setup |
|---|---|---|
| Local CLI (`local-cli`) | An agent CLI of the home machine, on the subscription of that CLI. Only `claude` can do a short job now. | Install the CLI and log in on the home machine. Select it on the page `/ui/settings/ai`, or run `oversire ai test --engine local-cli`. |
| API key (`api-key`) | The HTTP API of a vendor, in OpenAI or Anthropic format. | Put the key in on `/ui/settings/ai`, or run `oversire ai key set`. |

The key stays on the home machine, in its secret store. AI stays off until Test passes for the chosen engine.

## Logs

The daemon of each machine keeps its log in `<data>/logs/daemon.jsonl`. The log holds no token, password or prompt. The page `/ui/settings/logs` and `oversire logs` show it. See "Log" in the [README](../README.md).

### Problems

A problem is a part that does not work now. It comes from the present state of the part, never from a log line. The sources are the vendor accounts, the polls, the cloud connection, the cloud alerts, a failed update, the agent hooks, the AI engine and, on the home, a member daemon that does not answer for 10 minutes.

- A problem closes when the part works again.
- Dismiss hides an open problem until its message changes.

The page `/ui/settings/logs` lists the problems, and `oversire problems` does too. The status light and the notices of the shim show them.
