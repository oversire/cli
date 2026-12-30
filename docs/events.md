# Events

Each change in the work of an item makes one row in the `events` table of the home daemon (OVERSIRE-377). The Status recap and the Timeline tab of the item page read these rows.

## Rules for each change

When you add or change a feature, add its events in the same change.

- A new action of a human, an agent, the system or a provider needs an event kind. Add the kind to `contract/schema/event-kinds.json` in the `oversire/cli` repo first, with its fixture `contract/fixtures/event/<kind>.json`, then copy the contract.
- Each row has `item`, `actorType` and `actor`. Set `parentItem` when you know it.
- The id is `<source>:<native id>`. A poll and a webhook of the same change give the same id.
- Prompt text and `payload` are private. Only `summary` leaves the home daemon.
- A new provider adapter maps its activity to rows. See `docs/adding-a-provider.md` in the `oversire/cli` repo.
- A new runtime driver gives session, turn and wait rows. See `docs/adding-a-runtime.md` in the `oversire/cli` repo.
- Fold tool calls into `turn.ended`. Do not write one row for each tool call.
- A kind that is not in the catalog fails the event tests of the cli repo and `scripts/event-kinds-check.sh`.

## The table

The table is SQLite, in `<data>/core.db` of each daemon (see "The two files"). The home daemon holds all the rows of the group.

| Column | Use |
|---|---|
| `seq` | The order on this daemon. A reader pages with `after`. |
| `id` | `<source>:<native id>`. Unique. The daemon drops a repeat. |
| `at` | The time of the change. `seen_at` is the time that the daemon wrote the row. |
| `kind` | A kind of the catalog. |
| `item`, `parent_item` | The item key, for example `OVERSIRE-380`, and its parent. |
| `project`, `repo`, `machine`, `provider` | The place of the change. |
| `session`, `corr` | The agent session. `corr` joins a start row and its end row, for example `turn.started` and `turn.ended`. |
| `actor_type`, `actor`, `on_behalf`, `via` | Who did it (`human`, `agent`, `system`, `provider`), and through which program. |
| `summary` | One short line. |
| `payload` | Small JSON. Its fields are in the catalog. |
| `private` | The summary holds prompt text. |
| `trace` | The request or the job that made the row, as hex characters. A copied row keeps its trace. An old row has none. |
| `cause` | The id of the event that caused the row. Most rows have none. |

`oversire events ls --trace ID` and `GET /v1/events/rows?trace=ID` give the rows of one trace. `ID` is the trace or its first 6 characters or more. `oversire why ID` shows these rows together with the log lines of the trace.

The table `item_links` keeps the parent of each item. The daemon gets the links from the tracker (`POST /v1/events/links` takes them too). A row with no `parent_item` gets the parent from this table.

An `epic.*` row has the epic as its `parent_item`. The key of the epic is `Epic.eventKey`: the tracker key of the epic, else `EPIC-` and 12 hex characters of a SHA-256 of the project and the epic id. A links update does not change the `parent_item` of an `epic.*` row. The daemon writes `epic.updated` when it changes an epic. An epic update with a health writes `epic.updated` with the fields `health` and `note`. A health change from the poll writes `epic.updated` with the fields `health`. The poll writes the other `epic.*` rows. A change from an `oversire` command names the agent as the actor. `tree=1` on the key of an epic gives the epic rows of all its items.

## The two files

The daemon keeps its rows in two SQLite files in `<data>`. Thus the many usage and span rows do not slow the events.

| File | Tables |
|---|---|
| `core.db` | `events`, `item_links`, the cursors of the events (also the outbox to the home), `hints` |
| `telemetry.db` | `usage`, `spans`, `usage_outbox`, `spans_outbox` |

Both files also have the tables `docs` and `copies` (`internal/core/store/docs.go`). `docs` holds small JSON state of the modules, by kind and id. `copies` names each old file of `<data>` whose content is in the database. Such a file moves to `<data>/old` 3 days or more after its copy, when a good backup is newer than the copy. The daemon deletes it 14 days after the move (see "Old data files" in the README). `core.db` keeps the time of each move, in the documents of the kind `store.moved`.

`core.db` also has the Verify ledger (`verify_*`), the findings (`finding_*`) and the test maps (`testmap_*`). The first start copies `verify.db`, `findings.db`, `testmaps.db` and `testmaps-cache.json` of an older release into it. No daemon writes the old files again.

`telemetry.db` also has the CI history (`ci_*`). The first start copies `ci.db` of an older release into it, with the same rule.

An older daemon kept all tables in `<data>/events.db`. A daemon moves this file one time, at its start, before it opens the port.

- Each seq and each event id stays the same. The rows that wait for the home still wait.
- The move needs free space of more than 1.2 times the size of `events.db`. With less, the daemon does not start. The log tells how much space is necessary.
- No other process can have `events.db` open. Else the daemon does not start.
- A move that stops continues at the next start. The log has one line at the start and one at the end of each part, with the bytes, the rows and the time.
- `events.db` stays for 14 days after the last copy of a new row. The first start after that time removes it.

**An older version after a downgrade.** It reads and writes `events.db`. It has all rows up to the move, but not the rows that came after the move. These rows come back with the next update, and the new rows of the older version move too. After the 14 days, the older version starts with an empty table. Write this in the release notes of the version with the move.

## The kinds

`contract/schema/event-kinds.json` holds the catalog. A star marks a private kind.

| Domain | Kinds |
|---|---|
| agent | `session.started`, `session.ended`, `session.claimed`, `turn.started`, `turn.ended`, `turn.interrupted`, `wait.started`, `wait.ended`, `context.compacted`, `subagent.ended`, `review.ready`, `groom.applied`, `groom.undone`, `sweep.applied`, `worker.started`, `worker.answered`, `worker.nudged`, `worker.escalated`, `worker.done`, `conduct.worker_started`, `conduct.worker_reported`, `conduct.merged`, `conduct.finished` |
| human | `agent.changed`, `agent.removed`, `account.changed`, `account.removed`, `account.secret_set`, `price.changed`, `verify.finding.changed`, `verify.map.changed`, `prompt.submitted`*, `question.answered`, `review.submitted`, `review.approved`, `review.unapproved`, `review.viewed`, `review.unviewed`, `item.shipped`, `plan.started`, `item.state_changed`, `item.areas_set`, `item.time_tied`, `item.time_untied`, `item.viewed`, `item.favorited`, `item.unfavorited`, `project.settings_changed`, `link.opened`, `alert.channel_added`, `alert.channel_removed`, `alert.channel_tested`, `group.home_changed`, `group.home_recovered`, `limits.acknowledged`, `queue.pinned`, `queue.added`, `runbook.changed`, `autopilot.turned_on`, `autopilot.turned_off`, `autopilot.paused`, `autopilot.resumed`, `autopilot.declined`, `autopilot.paused_all`, `autopilot.resumed_all`, `autopilot.item_skipped`, `conduct.started`, `conduct.paused`, `conduct.resumed` |
| git | `worktree.added`, `worktree.removed`, `git.commit`, `git.rebase`, `git.reset`, `git.merge`, `git.push` |
| ci | `ci.queued`, `ci.started`, `ci.completed`, `ci.rerun`, `ci.cancelled`, `ci.dispatched`, `ci.approved`, `ci.stuck`, `verify.run.ended`, `verify.run.stalled`, `verify.status.posted`, `verify.toolchain.installed`, `verify.deps.installed` |
| codehost | `pr.opened`, `pr.updated`, `pr.merged`, `pr.closed`, `release.published` |
| tracker | `item.created`, `item.updated`, `comment.created`, `item.link_added`, `item.attachment_added`, `intake.created`, `intake.accepted`, `intake.declined`, `intake.snoozed`, `intake.duplicated`, `intake.deleted`, `intake.updated`, `epic.created`, `epic.item_added`, `epic.item_removed`, `epic.closed`, `epic.updated`, `item.archived`, `item.deleted`, `item.restored`, `comment.updated`, `comment.deleted`, `project.created`, `project.archived`, `item.change_refused` (actor type `provider`), `vendor.call` |
| system | `verify.finding.opened`, `verify.toolchain.installed`, `verify.deps.installed`, `queue.picked`, `queue.held`, `runbook.step_started`, `runbook.step_ended`, `job.ran`, `automation.ran`, `vendor.installed`, `vendor.removed`, `settings.reloaded`, `app.opened`, `hooks.repaired`, `daemon.moved`, `daemon.updated`, `daemon.update_failed`, `item.state_changed` (actor `parent-guard`, payload `reason: open-sub-items`), `epic.closed` (actor `epic-auto-close`, payload `reason: all-items-done`), `epic.updated` (actor `epic-auto-close`, payload `reason: item-opened`), `alert.sent`, `alert.skipped`, `alert.channel_paused`, `limits.warned`, `limits.reached`, `limits.reset`, `approval.allowed`, `approval.held`, `keepgoing.answered`, `keepgoing.skipped`, `session.limited`, `session.resumed`, `session.resume_planned`, `session.resume_canceled`, `arbor.started`, `arbor.workspace_added`, `autopilot.item_started`, `autopilot.item_stopped`, `autopilot.item_merged`, `pace.changed`, `pace.held`, `backup.done`, `backup.failed` |

A reader keeps a row of a kind that it does not know.

The built-in tracker (provider `oversire`) writes its `item.*`, `comment.*`, `epic.*`, `intake.*` and `project.*` rows in the transaction of the change. The poll and the actions write no row of these kinds for it, so there is one row for each change. The kinds keep the payload keys of the rows of a linked tracker. `backup.done` and `backup.failed` are the rows of the nightly copy of the tickets.

The changes of the parts of an item of the built-in tracker write these rows. `item comment edit` writes `comment.updated` and `comment rm` writes `comment.deleted`. The removal of a file or of a link writes `item.updated`. `item archive` writes `item.archived`, also when the item comes back: the payload field `archived` tells which. `item delete` and `item restore` write `item.deleted` and `item.restored`. A delete of an intake item writes `intake.deleted`. `project create` writes `project.created`, and `project archive` writes `project.archived` with `archived`.

`queue.add` writes one `queue.added` row for each item that it puts in a lane, from the web UI or from `oversire queue add KEY [KEY...]`. The item is the key. The payload has `lane` (the identifier of the project), `position` (the place of the entry in its lane), `batch` (the count of keys of the call) and `runbook` when a runbook starts the item.

The `autopilot.*` rows come from the Autopilot switch of each project ([autopilot.md](autopilot.md)). The kinds of the `human` domain have the actor type `human` or `agent`. `autopilot.declined` has only `human`. `autopilot.turned_off`, `autopilot.resumed` and `autopilot.resumed_all` are also system rows, with the actor `autopilot`: a scope is done (`reason: scope-done`) or a pause ends (`reason: pause-ended`). The kinds `autopilot.item_started`, `autopilot.item_stopped` and `autopilot.item_merged` are always system rows, with the actor `autopilot`.

- The id of an action row is `app:<machine>:<item or ->:<verb>:<unix ms>`, for example `app:mbp:-:autopilot.on:1797844320000`. The verbs are `on`, `off`, `pause`, `resume`, `pause-all`, `resume-all`, `autopilot.decline` and `skip`.
- The id of an engine row is fixed, so that a second owner after a home move writes no second row: `autopilot:<KEY>:started:<step>:<run>`, `autopilot:<KEY>:stopped:<reason>:<run or start unix>`, `autopilot:<KEY>:merged:<unix>`, `autopilot:<project>:resumed:<until unix>`, `autopilot:<project>:off:scope:<since unix>` and `autopilot:all:resumed:<until unix>`.
- The `*_all` rows have no project. `autopilot.item_stopped` has a note of at most 200 characters and no agent text.
- The read path: `oversire autopilot log` reads `GET /v1/events/rows?kinds=autopilot.*`. The CLI keeps the rows of the project and the `*_all` rows.

A conductor run (`oversire conduct`, `conduct.json`) writes one `conduct.*` row for each step of its log that has a kind: the start, the start of a worker, the report of a worker, the merge of a ticket, a pause, a resume and the end. The item is the ticket of the step, else the epic or the parent of the run. The actor is the actor of the log line. The summary is a fixed text. The payload holds the counts of the run and of the ticket, and no note of an agent. The id is `conduct:<run>:<kind>:<ticket or ->:<Unix ns of the line>`, so a line that the daemon shows again after a restart writes no second row.

`item.time_tied` and `item.time_untied` record a manual tie and an untie (`POST /v1/spans/ties`, `AgentSpanTieRequest`). The item is the item of the tie. The payload holds `session`, the optional `agent`, `since` and `until`, and the counts `spans` and `usage` of the rows that changed.

`wait.started` has `atTurnEnd: true` when the agent asks a question at the end of its turn, with no tool. `wait.ended` has `cause`: `answer`, `prompt` (a new prompt), `agent` (the agent continued) or `sessionEnd`. An old row has no `cause`.

Cloud alerts (`alerts.json`) write the `alert.*` rows. The home daemon writes `alert.sent`, `alert.skipped` and `alert.channel_paused` from the outcomes in the answer of each wait report. The actor is `cloud-alerts` (type system), with `via: cloud`. `corr` is the wait id, and the row has the item of the wait. The daemon writes `alert.channel_added`, `alert.channel_removed` and `alert.channel_tested`, and `settings.changed` with `section: cloudAlerts`. No row holds a webhook URL or the request text.

The home daemon writes the `limits.*` rows of the agent accounts (`agent-account.json`). `limits.warned`, `limits.reached` and `limits.reset` have the actor `agent-limits` (type system), `via: daemon`, and `machine` set to the home machine. They have no `item` and no `session`. `limits.acknowledged` has the actor type `human` or `agent`.

- The id of `limits.warned` and `limits.reached` is `limits:<account>:<window>:<resetsAt>:<level>`. `<window>` is the `WindowRef` (`key` or `key/scope`). `<resetsAt>` is the Unix seconds of the `resetsAt` of the window, or `-` when it is absent.
- The id of `limits.reset` is `limits:<account>:<window>:<old resetsAt>:reset`.
- The id of `limits.acknowledged` is `limits:<account>:<window>:<resetsAt>:<level>:ack:<at Unix ms>`. An undo uses `unack` in place of `ack`, and the payload has `action: undone`.
- The summary names the harness, the plan, the short account (the last 4 characters of the id, for example `…3f2a`) and the window. For a secret origin with no login, it names the secret ref `scope/agent/KEY`. No summary holds an email, a token or the vendor account id.
- Home writes one row when a window goes up to a new level. A jump of two levels in one read writes one row, for the new level only.
- A refused call with no window at 100%: the window with the highest `usedPercent` becomes `reached`. With no windows, the window ref is `rejected`, and `<resetsAt>` is the Unix seconds of the first refused read.
- A change of the levels writes `settings.changed` with `section: limits`, `keys` from `warnAt` and `highAt`, and `from` (the machine of the change).

The home daemon computes the pace of each agent account: it compares the use of each window with a pace line. It writes `pace.changed` when the state of an account changes between `on_pace`, `ahead`, `at_reserve` and `failed`. The actor is `pace` (type system), `via: daemon`. The start gate writes `pace.held` when it holds a new automatic start.

- The id of `pace.changed` is `pace:<account>:<to>:<unix s of the change>`. `<to>` is the new state.
- The id of `pace.held` is `pace:held:<item>:<account>:<until unix s or ->`.
- A change of the pace settings writes `settings.changed` with `section: pace`, `keys` and `from` (the machine of the change).

The home daemon writes the rows of the agents and the defined accounts (`agents.json`, `store.json`). `agent.changed` has the actor type `human` or `agent`. Its `action` is `created`, `saved` or `moved`, and `fields` names the fields that changed. `agent.removed` replaces the old `agent.changed` with `action: removed`. An old row keeps that value. `account.changed` has `action` `created`, `saved`, `imported` or `loggedIn`. `account.removed` and `account.secret_set` have the actor type `human`.

- The id of `agent.changed` is `daemon:agent:<name>:<unix ms>`. An old row of the app has `app:agent:<name>:<s>`. The id of `agent.removed` is `daemon:agent:<name>:rm:<ms>`.
- The id of `account.changed` is `account:<id>:<ms>`, of `account.removed` `account:<id>:rm:<ms>`, and of `account.secret_set` `secret:account/<id>/<KEY>:<ms>`.
- No row holds a secret value, a base URL with a query, or a script path. `importedFrom` holds the script name only.
- `secret.resolved` has `account` when the start uses a defined account. `session.started` has `definedAccount`.

`account.changed` and `account.removed` have an optional `scope`: `agent`, `vendor` or `cloud`. A row with no `scope` is an `agent` row. `harness` is only in the rows of the `agent` scope. `secret` (boolean) tells that the change set a secret. `device` is the cloud device of a `cloud` row.

- The daemon writes the rows of the `vendor` scope for a Plane or Big Timer account, from the web UI and from `oversire vendor account add|rm`. The actor is the person.
- `account` is `<provider>:<id>`, for example `plane:acme`. `provider` is the provider id. `fields` names the non-secret fields that the change sets.
- `action` is `created` for a new account and `saved` for a replace. `secret` is `true` when the token is new.
- No row holds a token, a pairing code or a device token. `vendor account check` and `vendor account ls` write no row.

The daemon writes the rows of the `cloud` scope for the cloud connection of one machine, from `oversire cloud login|logout|on|off`. The actor is the person.

- `cloud login` writes `account.changed` with `scope: cloud`, `account: cloud:<host of the cloud URL>`, `provider: cloud`, `action: loggedIn`, `secret: true` and `device` (the device id). `cloud logout` writes `account.removed` with `scope`, `account`, `provider` and `device`. The ids are the same as for the `vendor` scope.
- `cloud on` and `cloud off` write `settings.changed` with `section: cloud`, `keys: [enabled]` and `from` (the machine of the change). A command that does not change the value writes no row.
- No row holds a pairing code or a device token.

The home daemon writes `price.changed` when a rate card or the pricing of an account changes (`prices.json`, `store.json`). Its actor type is `human` or `agent`. The daemon writes it with the actor `oversire` (type system) and `reason: account-removed` when it removes the pricing of a removed account. `target` is `card` or `account`. `action` is `created`, `saved`, `imported`, `removed` or `reset`. `models` names the models with a new, changed or removed row. `fields` names the changed fields.

- The id is `price:card:<card>:<unix ms>` or `price:account:<account>:<unix ms>`. The account id keeps its `:`.
- No row and no summary holds a fee, a rate or a cost.

The row `review.ready` has `mode` and the list `prs` (repo, number, url, state) for a review in pull request mode. An agent that opens or merges a PR (`review.openPR`, `review.mergePR`) writes `pr.opened`, `pr.updated` or `pr.merged` at once, with the agent as the actor. The later poll row has the same id and is a repeat. An epic that the automation closes writes `epic.closed` with the actor `epic-auto-close` (type system) and the payload `reason: all-items-done`. An epic that it opens again writes `epic.updated` with the same actor, the field `state` and the payload `reason: item-opened`. A change of the Epic auto-close setting writes `project.settings_changed` with the field `epicAutoClose`.

A merged PR that sets the item to Done writes one `item.state_changed` row with the actor `pr-landing` (type system) and the payload `reason: pr-merged`. A change of the review setting writes `project.settings_changed` with the field `reviewMode`, `reviewBases`, `reviewMerge`, `reviewShipMerges` or `reviewCleanup`.

The payload of `git.merge` has `from`, the head of the base before the merge. The review engine and the git watcher both write it. The backfill of the landed range reads the id and the summary of old rows, because retention clears the payload after 90 days.

A merge with `oversire review merge` from an agent session writes `git.merge` and `item.shipped` with `actorType: agent`, the actor of the session, `onBehalf` the user and `via: cli`.

The home daemon does the CI writes (`ci.rerun`, `ci.cancel`, `ci.dispatch`, `ci.approve`). A rerun by an agent names the agent in the `ci.rerun` row of the next read. `ci.cancelled`, `ci.dispatched` and `ci.approved` rows are written at once. The `ci.dispatched` payload has the input keys, never the values. A command from another machine of the group has `via` `cli@<machine>`.

Verify writes rows with `via` `verify`. `verify.run.ended` has one row for each run that executed. The counts `shared` and `cached` in its payload tell how many requests the run answered. The payload has `waitMs`, the time in the queue, and `path`, the folder from the repo root. Each field is absent when the run has no value for it. A cached answer writes no row. `verify.run.stalled` has one row for each stall of a running run: no output and no CPU time for 5 min. Only the machine that runs the command writes it. The id has the number of the stall (`verify:<run>:stalled:<n>`). The payload has `idleMs`, `episode` and, on macOS, `screenLocked`. `verify.toolchain.installed` has one row for each pinned tool that a machine installs before a run, with the tool, the version, the source and the time. `verify.deps.installed` has one row for each install of the project packages (or run of the prepare command) that a machine does for a run, with the manager, the lockfile and the time. `verify.status.posted` has one row for each commit status that the daemon posts. `verify.finding.opened` is a system row of a detector. `verify.finding.changed` has the old and the new state of a finding, for each action of a human, an agent or a detector. `verify.map.changed` has one row for each change of a test map. Its id has the revision, or the action and a time when the revision stays the same.

The kind `app.opened` and `settings.changed` with `section: startup` are in old rows only. The app that wrote them is gone.
The `turn.ended` payload counts the use of Verify. `testsVerified` counts the commands through `oversire verify`. `testsLocal` counts the test and build commands that the Verify gate knows, run without Verify. `verifyBypasses` is the part of `testsLocal` with `OVERSIRE_VERIFY=off`. `hookBypasses` counts the git commands that skip the git hooks (`-c core.hooksPath=...`, `--no-verify`, `commit -n`). The gate refuses them. A call with the `OVERSIRE_VERIFY=off` prefix passes and counts too. The calls of a background subagent have no open turn. The daemon keeps their counts and adds them to the next `turn.ended` row of the session. When the session ends first, the daemon writes one `turn.ended` row with these counts, with the last turn number, before `session.ended`. A daemon-made `turn.ended` row (`via: daemon`) has `runtime`: the hooks did not see that turn. `GET /v1/verify/stats` adds these counts in its `bypass` block.

The `turn.ended`, `subagent.ended` and `session.ended` payloads can have `tokens`: the six kinds of `TokenCounts` (`input`, `output`, `cacheRead`, `cacheWrite5m`, `cacheWrite1h`, `reasoning`). `reasoning` is a part of `output`. Do not add it to a total. `turn.ended` counts the messages of the main session in the turn. `subagent.ended` counts the messages of that subagent, and has `agentId` and `model`. `session.ended` counts all messages of the session, the subagents too. Thus a sum of the rows never counts a token two times. Each field is absent when the daemon has no usage for it.

The same three payloads can have `time`: the milliseconds of agent time for each kind (`model`, `machine`, `remote`, `you`, `tool`, as `AgentTimeSplit` of `agent-span.json`). The scope is the same as for `tokens`: `turn.ended` counts the main session in the turn, `subagent.ended` counts that subagent, and `session.ended` counts all agents of the session, the subagents too. The wait of a session on its subagent adds to no kind. The field is absent when the daemon has no spans for it.

The daemon writes one `hooks.repaired` row when it installs the hooks of a harness again, at start or in the hourly check. The payload has `harness`, `reason` (`outdated` or `exe-missing`) and `exe`.

The daemon writes one `daemon.moved` row when the `oversire` binary moves to another path. The daemon writes it when it cannot write in the folder of its binary and puts the new version in `~/.local/bin` (`reason: no-write-access`). An old row can have `reason: app-install`. The payload has `from`, `to` and `version`. The actor is `oversire` (type system).

The daemon writes one `daemon.updated` row at its first start with a new version, for each install path: the self-update, the installer and a manual copy. It compares its version with the version in `group.json` from the run before. The payload has `from`, `to` and `exe`. The actor is `oversire` (type system).

The daemon keeps the Arbor hub of its machine (`arbor.json`, OVERSIRE-1062). Its actor is `arbor-keeper` (type system), via `daemon`, and it writes rows only for the hub that the daemon runs itself, never for a hub of another owner. `arbor.started` has the `version`, the `pid` and the `trigger` (`boot` at the first start, `takeover` when another hub stopped, `retry` after a failure, `sync` from `POST /v1/arbor/sync`). `arbor.workspace_added` has the `root` and `took` (the old workspaces that the new root takes in). The payload is private. The summary of `arbor.workspace_added` has the count and no path. A change of `arbor.enabled` writes `settings.changed` with `section: arbor`, `keys: [enabled]` and `from`.

The daemon writes one `daemon.update_failed` row for each new error text of its update check, not one for each check. A good check, and then the same error again, writes a new row. The payload has `latest`, `error` and `fix`. `fix` is `move` when the folder of the binary is not writable. The actor is `oversire` (type system).

The home daemon writes one `group.home_changed` row when the home of the group moves to another machine (`oversire group home <machine>`, or **Make home** on `/ui/settings/machines`). Before the move, the new home copies the stores of the old home. The payload has `from`, `to` and `records`, the count of the records that the new home copied. The summary names the old and the new home, for example `Home moved from mbp to mini: 12 records moved`. The actor is the caller of the change (type `human` or `agent`). The route is loopback only, so `via` is `cli`. The id is `group:<group id>:home:<Unix ms>`. A POST for the current home copies nothing and writes no row.

A WORKER writes one `group.home_recovered` row when it becomes the home because the home machine is lost (`oversire group recover-home --from <machine>`). The old home does not answer and was silent for 15 min or more. The payload has `from`, `to`, `silentSeconds`, `forced` and `records`. `records` is 0. The summary is `<to> is the home; <from> was offline for <d>`. The actor is the caller (type `human`). The id is `group:<group id>:recovered:<Unix ms>`.

A change of the Verify placement writes `settings.changed` with `section: verify`. The home daemon writes the keys `order` and `place` for a change from any client, with `actorType: human` and `via` `app@<machine>` of the caller (a loopback caller is this machine). Old rows can have the keys `slots` and `takeRemote`.

The CI poll of the home daemon writes `ci.stuck` once for each run attempt that waits more than 1 h, or that a newer run of the same workflow and branch passed. The actor is `stuck-runs` (type system).

`oversire vendor run` writes one `vendor.call` row for each run of a vendor CLI. The summary has the CLI name, the subcommand words and the exit code, never the args. The daemon writes this row. A refused call writes no row.

`oversire vendor skill` is a read. It writes no row.

`oversire ticket new|plan|work` writes one `session.claimed` row when the start key of the session changes. A second bind with the same key writes no row.

`oversire vendor install` writes one `vendor.installed` row for a new or updated OverSire copy of a vendor CLI, and `oversire vendor remove` writes one `vendor.removed` row. An install of the version that is there already, or a remove with no OverSire copy, writes no row. The daemon writes these rows.

The daemon writes the vendor rows of the changes that it does: `oversire vendor account add|rm`. The id is `account:<machine>:<call id>`. The actor is the person of the CLI, with `via` `cli`.

`item.edit` (the title and description editor of the web UI, and the `oversire item edit` command) writes one `item.updated` row. The `fields` list has `title` and `body`, for each field that changed. The summary tells the size of the change, for example `Description (+71 characters)`. The row holds no title or body text. A write of dates only writes no edit row.

A write from an `oversire` command names the agent as the actor. This holds for `item.state_changed`, `item.link_added`, `item.attachment_added`, `item.areas_set`, the triage rows `intake.accepted`, `intake.declined`, `intake.snoozed`, `intake.duplicated`, `intake.deleted` and `intake.updated`, and the poll rows `item.created`, `item.updated`, `comment.created` and `intake.created` of that write. The daemon marks the item until the refresh after the write ends.

## The path

1. **The daemon.** `session.Writer` (`cli/internal/session`) writes the rows of the hook calls, the session book, the questions, the reviews, the runbook steps and the queue. `cli/internal/code/gitwatch` reads the reflogs and writes the git rows. A working session in a worktree makes its git rows agent rows.
2. **The actions.** Each action of the daemon writes the rows of its change. A button of a notice of the shim posts the same action.
   **The daemon reader.** The home daemon (`cli/internal/flow/poll`) reads the repos and the tracker projects, compares each answer with the stored state, and writes one row for each difference: `ci.*`, `pr.*`, `item.*`, `comment.created`, `intake.created` and `epic.*`. The ids are those of an action and of a webhook, so a repeat is dropped. A pull request or epic of a first read gives no row, and a run older than 3 days gives none. `VendorMark` of a refresh names the agent or the system as the actor.
3. **The outbox.** A member daemon sends its rows to `POST /v1/events` of the home daemon, in `seq` order, at least once. When the home does not answer, the rows wait and the outbox tries again: 2 s, then twice as long, at most 5 min. The home drops a repeat by its id. The `at` time stays the time of the change. An older home refuses `trace` and `cause` with 400. Then the outbox sends the rows again without them.
4. **The spool.** When the daemon does not answer a writer, the writer keeps the rows in `<data>/events.spool`. `oversire ticket applied` is such a writer. A refusal or a server error is not spooled. The daemon reads the spool at the start and each 10 s.
5. **The readers.** `GET /v1/items/{key}/events?tree=1&after=&kinds=&limit=` gives the rows of an item and its sub-items. With the key of an epic, it gives the rows of all items of the epic too. A new row also goes out as an `event` frame on `GET /v1/stream` to each client that watches a topic of the row. The frame has no summary and no payload. The web UI then reads the data again. `oversire events tail` prints each new row.
6. **The notices.** The notice desk of the home reads the rows after its cursor `notify.notices` in `core.db`. It moves the cursor after it makes the notices. After a restart, it takes each row that it did not take and that is not older than 10 minutes. A new cursor starts at the last row. A daemon that is not home moves the cursor and makes no notice. The second cursor `notify.finishes` is for the `turn.ended` rows. It takes a row 60 s after the log got it, so that the desk knows if the agent works again. It does not move past a row that is newer.
7. **The automations.** The daemon reads the rows after its cursor `flow.automation` and wakes the automation jobs. It reads `settings.changed` and `project.settings_changed` of all machines, and `review.*` and `runbook.*` of the other machines. A row is only a hint: each job reads the state itself. A job also looks at its start and each minute. A row that is older than 10 minutes wakes no job.

When the home moves to another daemon, the new home copies all rows of the old home (`GET /v1/events/rows`).

## Privacy

- `payload` and a private `summary` stay on the home daemon. Only `summary` of a row that is not private goes to the cloud, the AI recap or another client.
- The AI recap gets the kinds and the summaries. It gets no payload, and `(private)` in place of a private summary.
- A provider row holds no token and no body text. It holds ids, states and a short title.
- A `verify.*` row holds no command line and no test output. The summary names the tool, for example `go test`, never the arguments.

## Retention

- The rows stay.
- After 90 days, the daemon clears the `payload` of a row, and the `summary` of a private row. It does this at the start and then each day.
- The table keeps the last ProviderEvent hints (`GET /v1/events`) in its own table, `hints`.

Auto-approve and Keep going (`approvals.json`) write the `approval.*` and `keepgoing.*` rows. They have the actor `oversire` (type system). `approval.allowed` and `approval.held` come from the hook (`via: hook`). `keepgoing.answered` and `keepgoing.skipped` come from the daemon (`via: daemon`). The `input` and `question` fields of the payload stay on the home daemon.

A usage limit writes `session.limited`, `session.resumed`, `session.resume_planned` and `session.resume_canceled`. The actor is `auto-resume` (type system) through the hook or the daemon. `session.resume_planned` is a human row through the web UI or the CLI. The ids start with `limit:<session>:<resetsAt Unix or ->:`. The rest is `limited:<inRow>`, `resumed:<inRow>`, `planned:<resumeAt Unix>` or `canceled`. The summary has no prompt text.

## Usage rows

A usage row holds the tokens of one model message. It is not an event row: one row for each message would fill the Timeline. The rows are in the table `usage` of `telemetry.db`. The contract is `contract/schema/token-usage.json`.

| Field | Meaning |
|---|---|
| `id` | `<harness>:<message id>`. A harness with no message id: `<harness>:<harness session>:<seq>:<model>`. A repeat id is not a new row. |
| `at`, `machine`, `harness`, `model`, `session` | The time of the message, the daemon, the harness, the model and the harness session. |
| `tokens` | The six kinds of `TokenCounts`. `reasoning` is a part of `output`. |
| `phase` | `plan`, `specCheck`, `work`, `review`, `orchestration` or `other`. Open set. |
| `runtime`, `agent`, `role` | Where the session ran, the OverSire agent name and the session role. |
| `account`, `observedAccount` | The defined account (`<harness>:<id>`, for example `claude:btd`) and the account of the limits ledger. |
| `subagent`, `subagentType`, `subagentTask` | The subagent of the message. |
| `item`, `parentItem`, `project`, `repo` | The work of the session. A row with no item keeps its `repo`. |
| `tie` | How the daemon found the item. The same values as the `tie` of a span row. |

The path: the daemon of each machine writes its rows. A member daemon sends its new rows to the home daemon with `POST /v1/usage/rows` (`TokenUsageAppend`, at most 500 rows). The home daemon drops a repeat by its id and answers `GET /v1/usage` (`TokenUsagePage`) with the totals. A new home copies all rows of the old home with `GET /v1/usage/rows`.

Privacy: the rows stay in the group. No row and no `subagentTask` goes to the cloud or to the AI recap.

## Span rows

A span row holds one stretch of time of one agent, with a start and an end to the millisecond. It is not an event row: there are hundreds of spans each hour. The rows are in the table `spans` of `telemetry.db`, next to `usage`. The contract is `contract/schema/agent-span.json`.

| Field | Meaning |
|---|---|
| `id` | `<origin>:<native id>`. `claude:` a transcript span, `hook:` a hook span, `cmd:` a command report, `visor:` a visor span. A repeat id is not a new row. |
| `start`, `end` | The times, with milliseconds. |
| `machine`, `harness`, `session` | The daemon, the harness and the harness session. |
| `kind`, `sub` | The kind and the sub-kind. Open sets. |
| `name` | The tool name, or the command head of a shell command (for example `git push`). Never the arguments. At most 80 code points. |
| `host` | The other machine of a remote span, when known. |
| `approx` | True when the end of a `you` span is not the time of the decision. |
| `source` | `transcript`, `hook` or `daemon`. |
| `subagent`, `subagentType`, `model`, `turn`, `outputTokens`, `phase` | The agent and the turn of the span. No `subagent`: the main session. |
| `parent`, `waitsOn` | The span that holds this span. The subagent of a `subagent` span. |
| `runtime`, `agent`, `item`, `parentItem`, `project`, `repo`, `tie` | The work of the span. `tie` tells how the daemon found the item. |

The ties, in three groups:

| Group | Ties |
|---|---|
| Exact | `task`, `prompt`, `ledger`, `session`, `worktree` |
| Inferred | `parent`, `epic`, `action`, `keys`, `created`, `orchestrator`, `carry` |
| Manual | `manual` |

Inferred ties can change when new signals come. Exact and manual ties never change. The set is open: a reader treats a tie that it does not know as exact. A page shows words only for an exact tie.

The five counted kinds:

| Kind | Meaning | Sub-kinds |
|---|---|---|
| `model` | The wait on the LLM. | `response` |
| `machine` | A program on this machine. | `test`, `build`, `git`, `queue`, `background`, `other` |
| `remote` | A wait on another host. | `ci`, `verify`, `git`, `gh`, `http`, `ssh`, `deps`, `web`, `mcp`, `tracker`, `review` |
| `you` | The agent waits on the user. | `approval`, `question`, `plan` |
| `tool` | A tool that the harness runs itself. | `read`, `edit`, `search`, `mcp`, `other` |

The kind `subagent` marks the time that a session waits on its subagent. It is not agent time: only the spans of the subagent count. A span inside another span of the same agent takes that time from it. A reader keeps a kind that it does not know and counts it as no kind.

`approx`: the harness has no hook at the time of an approval. When the daemon does not know the time of the decision, the `you` span ends at the tool result or the refusal and includes the run of the tool. The UI shows this time with "≈".

The agent filter of the reads: absent or `""` gives all agents, `main` gives the main session, any other value gives that subagent.

The path: the daemon of each machine writes its rows. A member daemon sends its new rows to the home daemon with `POST /v1/spans/rows` (`AgentSpanAppend`, at most 500 rows). The home daemon drops a repeat by its id. A new home copies all rows of the old home with `GET /v1/spans/rows`.

Privacy: a row holds no arguments and no prompt text. The rows stay in the group. No row goes to the cloud or to the AI recap. The daemon clears `name` after 90 days. The times, the kinds and the ties stay.
