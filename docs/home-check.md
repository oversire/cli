# Check of a home with no app (OVERSIRE-1191)

This check shows that the daemon does all work of the home with no app, on macOS and on Linux. It also shows that a Windows machine cannot be the home.

Each step has the command and the answer. A step that gives a different answer is a gap. Make a ticket with the output, and put its key in the [result table](#results).

| Part | What it checks | Machine | Time |
| --- | --- | --- | --- |
| A | A test copy of the home | A Mac or a Linux machine | 30 min |
| B | A Mac home with the app closed | The home Mac (mbp) | 1 day |
| C | A Linux home | A new VM in a test group | 1 day |
| D | Windows | No machine: the tests | |

Replace `P` with a test project, `K` with an item key and `R` with a test repository. `<dir>` is a new empty folder.

Rules:

- Write only to the test project.
- Never print a token.
- A step with "(person)" must have a person.

## Part A: a test daemon

A test daemon uses no data of the live home. Set the automations to off before the first real account is there.

| Step | Do | Answer |
| --- | --- | --- |
| A1 | `mkdir -p <dir>/home`. Write `<dir>/config.json`: `{"roles":["serve"],"name":"check","serve":{"port":7790}}` | |
| A2 | In a terminal of its own: `env -u GH_TOKEN -u GITHUB_TOKEN HOME=<dir>/home OVERSIRE_DAEMON_HOME=<dir> oversire daemon run`. The new `HOME` hides the logins of the user. | The daemon stays. No `level=ERROR` line. `level=WARN` lines are correct. |
| A3 | `curl -s http://127.0.0.1:7790/v1/whoami` | `machine` is `check`, `home` is `check`, `features` has `actions`. |
| A4 | `curl -s http://127.0.0.1:7790/v1/state-owner` | `daemon`, at once. |
| A5 | `curl -s http://127.0.0.1:7790/v1/leases/automations` | `holderName` is `check`, after 5 s at most. |
| A6 | `curl -s http://127.0.0.1:7790/v1/health` | No source has the state failed. |
| A7 | `OVERSIRE_DAEMON_HOME=<dir> oversire settings show` | The defaults, exit 0. The AI engine is empty, also on a Mac with OverSire. |
| A8 | The four commands of [A8](#a8). | Each one: `... settings saved on check.` |
| A9 | Stop the daemon with Ctrl-C. Start it as in A2. Do A5 and `settings show` again. | The lease is there at once. The values of A8 stay. |
| A10 | The two commands of [A10](#a10). | After the first: `state-owner` is `app`. After the second: `none`, with a text. It stays `none` after 2 min and after a restart. The free lease alone starts nothing. |
| A11 | `OVERSIRE_DAEMON_HOME=<dir> oversire status`, then `... oversire item list` | `status` says that the automations wait for the OverSire app on `check`. `item list` exits 3, and its text names `oversire group take-state`. |
| A12 | `OVERSIRE_DAEMON_HOME=<dir> oversire group take-state --yes` | `state-owner` is `daemon`, A5 is good again, and the values of A8 are there. |
| A13 | `curl -s -X POST -H 'Content-Type: application/json' -d '{"args":{}}' http://127.0.0.1:7790/v1/actions/no.such` | HTTP 404. |
| A13b | `OVERSIRE_DAEMON_HOME=<dir> oversire help item`, then `curl -s -X POST -H 'Content-Type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' http://127.0.0.1:7790/v1/mcp` | The help shows `item.setStatus` with its args. MCP has the tools `item` and `ci`. No app opens. |
| A14 (person) | `OVERSIRE_DAEMON_HOME=<dir> oversire vendor account add plane --workspace W`, with the token on stdin. Then `... oversire vendor account check ACCOUNT` | The check is good. |
| A15 | `OVERSIRE_DAEMON_HOME=<dir> oversire project track ACCOUNT/P`. After 2 min: `... oversire item list --project P` | The items of `P`. `... oversire project ls --available` shows no other tracked project. |
| A16 | On the live home: `oversire item history K`, for an item that A15 shows. | No new row since A14. |

Rules for A14 to A16:

- `W` is a test workspace of the tracker, with only test projects. Track only `P`. Two automations have no switch for all projects: the close of done epics is on for each new project, and a merged pull request sets its item to Done (OVERSIRE-1270). With no test workspace, stop after A13b.
- Add no GitHub account to the test daemon. Then it runs no CI again and it lands nothing.
- Do not set autopilot to on. Add no AI key.

A test daemon cannot show these: the service at login, sleep and wake, the Orca sessions of the user, the Secret Service (a test daemon keeps each token in a file), the Keychain prompt of the signed binary, the roll back, and the clients on other machines.

### A8

Set `OVERSIRE_DAEMON_HOME=<dir>` for each command. Check the names of the keys with A7. `patch` replaces a full section, so run it first.

```sh
echo '{"settings":{"P":{"closeDoneEpics":false}}}' | oversire settings patch projects --file -
oversire settings set projects reopenOpenParents=false
oversire settings set agents writeBack.enabled=false startLabel= botUser= aiMode=off enhanceVague=false cleanup.auto=false
oversire settings set aiJobs flaky=false ciExplain=false sessionSummary=false agentChecks=false intakeAgent=false digest=false
```

### A10

These commands play an old app.

```sh
curl -s -X POST -H 'Content-Type: application/json' -d '{"holder":"old-app","holderName":"check","ttlSeconds":60}' http://127.0.0.1:7790/v1/leases/automations
curl -s -X DELETE -H 'Content-Type: application/json' 'http://127.0.0.1:7790/v1/leases/automations?holder=old-app'
```

## Part B: a Mac home with the app closed

Before the day (person): install the new daemon and app on mbp. Open the app one time. Wait until `curl -s http://127.0.0.1:7690/v1/state-owner` gives `daemon`. Before that, the answer `none` and the status line "Automations: wait for the OverSire app on mbp." are correct.

Start (person): quit OverSire on mbp and mba. Set `"app":{"autoOpen":false}` in the daemon config. `pgrep -fl oversire` shows only `oversire daemon run` and its helpers, and no `OverSire.app`.

| Step | When | Do | Answer |
| --- | --- | --- | --- |
| B1 | Start | `oversire group show`, and `GET /v1/state-owner` | The last line is `automations: mbp`. `daemon`, also with the app closed. |
| B2 | Each 2 h | `oversire status --json` | No source in `health.sources` is `failed`. |
| B3 | Each 2 h | `oversire item list --project P --json`, `oversire ci ls --repo R`, `oversire review ls` | Each one answers in 5 s. An item that changes in Plane shows after 2 min. |
| B4 | Morning | Each read command: `project ls --available`, `epic list`, `item list`, `intake list`, `people list`, `activity list`, `queue ls`, `plan ls`, `question ls`, `runbook ls`, `runbook runs`, `autopilot --all`, `agent ls`, `accounts`, `pace`, `settings show`, `verify ls`, `ci ls --repo R`, `review ls` | Exit 0. No "OverSire is not open" and no note that the app opens. |
| B5 | Morning | `oversire item create`, `edit`, `comment`, `label`, `status`, `done --sub-items`, `reopen` on `P` | Plane has each change. There is one event row for each, with the correct actor. |
| B6 | Morning | Add the start label to an item of `P`. | It is in `oversire queue ls` after 2 min, one time. |
| B7 | Morning (person) | `oversire autopilot on --project P --slots 1`, with two small items. | The first one starts, merges and is Done. Then the second one starts. |
| B8 | During B7 | `oversire autopilot pause --all 1h`, later `oversire autopilot resume --all` | The step ends. There is no new start. There is one row for each command. |
| B9 | During B7, not during a merge | `launchctl kickstart -k gui/$UID/com.oversire.daemon` | The run goes on. `oversire runbook status K` shows one run, not two. |
| B10 | Noon | Close a parent of `P` that has an open sub-item. Then close it again. | It opens one time, with one comment. The second close stays. |
| B11 | Noon | Finish the last item of a test epic. | The epic is done after 2 min. |
| B12 | Noon | Set `cleanup.auto=true` and `waitMinutes=5`. Finish two items: one clean, one with a new file in its worktree. | The clean worktree goes away. The other one stays with its file. There is one row `worktree.removed` with the actor `cleanup`. |
| B13 | Noon | Look in Plane at one item that has a session. | One OverSire block and one label `session:*`. Your text does not change. |
| B14 | Afternoon | Merge a pull request of `R` on github.com. | The item is Done after 2 min, with one comment. |
| B15 | Afternoon | Push a commit that fails CI. | `oversire ci why RUN` gives the reason of the failure, one time. |
| B16 | Afternoon | From mba (a paired CLI), answer a question of an agent with `oversire question answer`. | The agent goes on. |
| B17 | Afternoon | Set the Mac to sleep for 20 min. | 2 min after the wake, B2 and B3 are good. No row is there two times. |
| B18 | Evening | `oversire autopilot log --since today`, and `GET /v1/events/rows` for `P` | No id and no act is there two times. |
| B19 | Evening (person) | Open OverSire on mbp. | It shows the state of the day. The lease and the state stay with the daemon (B1). |
| B20 | Next morning | Look in the app at the CI digest and at the Enhance result of a vague intake item. | There is one of each from the night. |

The words of `queue` and `autopilot` come from the README. Check the words of `runbook`, `plan` and `question` on the day of the check.

## Part C: a Linux home

The Linux home is a new VM with systemd (Ubuntu or Debian) and a desktop keyring for the Secret Service. It never had OverSire. A person makes it. A container is not sufficient: it does not check the service, linger or the Secret Service.

| Step | Do | Answer |
| --- | --- | --- |
| C1 (person) | Make the VM. | |
| C2 | Install the release (the `.deb` or the archive). `oversire daemon install`, then `loginctl enable-linger $USER`. Log out and log in. | `systemctl --user status oversire-daemon` is active. |
| C3 | `curl -s http://127.0.0.1:7690/v1/state-owner`, then `oversire group show` | `daemon`, with no `take-state` and no app. `automations: <machine>`. No text names an app. |
| C4 (person) | Before the first account, do the commands of [A8](#a8) with no `OVERSIRE_DAEMON_HOME`. Then `gh auth login` as the same user, a tracker account as in A14, `oversire project track ACCOUNT/P` and `oversire repo track R`. Then set each automation to on before the step of part B that needs it. | With `secret-tool` in the `PATH`, the token is in the Secret Service. |
| C4b (person) | Remove the account. Remove the package that has `secret-tool`, start the daemon again, and add the account again. Then install the package, and add the account one more time. | With no `secret-tool`, the token file in `~/.local/share/oversire/vendor-secrets/` has the mode 0600. |
| C5 | Look at the first run after C3. | It does nothing two times. A parent that was opened again, and an epic that was closed, move one time at most (accepted in OVERSIRE-1257). |
| C6 | The machine made its own group. Do not move the live home to it. Join a second test machine: `oversire group invite`, then `oversire join <host> <code>`. | The second machine is a member. |
| C7 | `oversire status --json`, `oversire runbook ls`, `oversire vendor install plane`, `oversire vendor run --project P -- <a read command>`. Then do B1 to B15 and B18. Autopilot must start with the runtime `oversire`. In B9, use `systemctl --user restart oversire-daemon`. | `runtimes` has `oversire`, and `orca` only when its CLI is there. The runbooks are Plan, Ship and Fix. The vendor CLI is the Linux binary. No step names the Keychain, `launchctl` or `/Users`. |
| C8 | Move the home to the second machine and back: `oversire group home <machine>`. | After each move, `state-owner` on the new home is `daemon`. The settings, the queue, the accounts and the memory of the guards are there. A parent that the user closed again stays closed. |
| C9 | Look at the times. | `tonight`, the hour of the digest and `until tomorrow 09:00` use the time zone of the machine. |

Notes: the service of a user needs `loginctl enable-linger $USER`. `gh` can need `gh auth login --insecure-storage`.

## Part D: Windows

A Windows machine cannot be the home. The tests check this, and the CI job for Windows runs them: `TestWindowsCannotBeTheHome` (`group`), `TestGroupCommands`, `TestGroupShowPrintsRolesAndAutomations` and `TestGroupRecoverHomeCommand` (`cmd/oversire`).

On a real Windows machine in a test group (person):

| Step | Do | Answer |
| --- | --- | --- |
| D1 | On the home: `oversire group home <windows machine>` | Exit 1: "A Windows machine cannot be the home. The home is a macOS or a Linux machine." |
| D2 | On the Windows machine: `oversire group recover-home` | The same answer. |
| D3 | `oversire group show` | The home did not change. |

## Results

`mbp (test)` is a test daemon on port 7790 on mbp.

| Step | Machine | Result | Ticket of the gap |
| --- | --- | --- | --- |
| A1 to A7 | mbp (test) | pass, 2026-12-24 | |
| A8 | mbp (test) | pass, 2026-12-24 | |
| A9 | mbp (test) | pass, 2026-12-24 | |
| A10 | mbp (test) | pass, 2026-12-24 | |
| A11 to A13b | mbp (test) | pass, 2026-12-24 | |
| A14 to A16 | | not done | |
| B1 to B20 | | not done | |
| C1 to C9 | | not done | |
| D1 to D3 | | not done (the tests pass) | |

Gaps with no ticket, found in the code and on the test daemon:

- `oversire people list`, `people show`, `item search`, `insights` and `alerts` answer "Open the OverSire app." on a home with no app: the daemon does not register these actions. B4 fails for `people list`.
- `oversire group recover-home` says "This Mac" also on a Linux machine.
