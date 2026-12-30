# oversire

OverSire shows and runs a developer's work in one place: CI runs, pull requests, tracker items and coding agent sessions. The product is the daemon `oversire`. The user works in the web UI that the daemon serves. On a Mac, a small menu bar app (the shim, [oversire/oversire](https://github.com/oversire/oversire)) adds the status light, the global hotkeys, the notices and the screen capture.

`oversire` is one Go binary that holds the daemon, the CLI and the web UI. It runs on each machine that runs coding agents (macOS first, also Linux and Windows).
The service runs `oversire daemon run`. The daemon has two roles:

- `serve`: it owns the data of this machine, and serves the web UI and the `/v1` API to OverSire clients, on loopback and on Tailscale.
- `runner`: it connects to the OverSire hub over one WebSocket, takes typed work orders and drives agent runtimes on the machine. The daemon dials out. The hub never connects in. There is no shell order.

A new install has the role `serve`. `oversire hub pair` adds the role `runner`.

There are two runtimes:

- `orca` starts agent sessions in Orca workspaces, reads them, sends text to them and closes them. The daemon has it when the Orca CLI is on the machine. The embedded agent-visor runs the Orca sessions through its `orca` backend: it starts them, follows the Orca agent cards, adopts the agent panes that it did not start, and keeps its sessions through a daemon restart (`oversire visor ls` shows them). One shared read of Orca (`worktree ps` and `terminal list`) serves the visor, the Orca watcher and the workspace list. It runs each 6 s while an agent works and each 30 s else. A hook of a new pane, or a command that changes Orca, makes it read at the next 2 s tick. For `sessionHistory`, the daemon finds the transcript of the agent through `orca search`. See [History](#history).
- `oversire` runs agent sessions without Orca. See [runtime:oversire](#runtimeoversire).

The daemon drives only the runtimes on its own machine. To add a runtime, see [docs/adding-a-runtime.md](docs/adding-a-runtime.md).

## Install

On macOS or Linux, one line installs the latest release:

```bash
curl -fsSL https://raw.githubusercontent.com/oversire/cli/main/install.sh | sh
```

The script finds the OS and the CPU, reads the latest tag, downloads the archive and `checksums.txt`, checks the sha256, and installs `oversire` with mode 0755 in `~/.local/bin`. It needs no `sudo`. `OVERSIRE_VERSION` installs another version, `OVERSIRE_INSTALL_DIR` another folder. When the folder is not in `PATH`, it prints the line to add.

On macOS, the script also installs the shim `OverSire.app` in `/Applications`, else in `~/Applications`, and opens it. It checks the signature before it installs the app, and it keeps an app that is there already. `OVERSIRE_NO_APP=1` installs no app. The web UI of the machine is at `http://127.0.0.1:7690/ui/`.

 Then pair the CLI with a daemon of your group (`oversire client pair <host>`, see [Client mode](#client-mode)), or start a daemon on this machine (`oversire daemon install`).

To install it by hand, download the archive for your platform from the [releases](https://github.com/oversire/cli/releases) and check it against `checksums.txt`:

```bash
tar -xzf oversire_<version>_darwin_arm64.tar.gz
sudo install oversire /usr/local/bin/
oversire daemon install
```

On Debian, Ubuntu, Fedora or RHEL, install the `.deb` or `.rpm` package from the release.
On Windows, extract the `.zip` and put `oversire.exe` in a folder of your choice.

The macOS binaries have a Developer ID signature and are notarized.

## Folders

The daemon uses the subfolder `daemon/` of `~/.config/oversire/`. The other files of that folder (`config.json`, `store/`) are from the old Mac app. They stay, and nothing uses them.

| Item | macOS, Linux | Windows |
|---|---|---|
| Config folder | `~/.config/oversire/daemon/` | `%AppData%\oversire\daemon\` |
| Data folder | `~/.local/share/oversire/` | `%LocalAppData%\oversire\` |

`OVERSIRE_DAEMON_HOME` sets another config folder. The data folder is then `$OVERSIRE_DAEMON_HOME/data`. The old name `OVERSIRE_RUNNER_HOME` works for one release.

`config.json` has the fields `roles`, `hub`, `device`, `account`, `name`, `keepAwake`, `maxSessions`, `dataDir`, `serve`, `log` and `arbor`. The file has mode 0600.

`name` is the machine name in the group. The daemon sets it at its first start: the name in `group.json`, else the host name up to the first dot. Do not change it in a group. A new name starts a new group, and the other machines must join again.

### Old data files

The daemon keeps its state in `<data>/core.db` and `<data>/telemetry.db`. It copies each old state file of an older release into them one time. Later it removes the old file in two steps:

- At a start, a file that the daemon copied 3 days ago or more moves to `<data>/old/`, with the same path. A database moves with its `-wal` and `-shm` files. `pace.json` of the config folder moves there too.
- 14 days after the move, the daemon deletes the file.

The daemon moves a file only when the last good backup is newer than the copy. With no backup folder, the old files stay. A machine that is not the home makes no backup, so its old files also stay. The log of each start tells why.

A file moves one time. A file that is in `<data>` again after the move stays there. The daemon does not copy it again, but for `store.db` (see [Home store](#home-store)). Files that the daemon does not know also stay.

**Go back to an older release.** You can do this until the daemon deletes the files.

1. Stop the daemon: `oversire daemon uninstall`.
2. Move the files of `<data>/old/` back to `<data>`. Move `pace.json` back to the config folder.
3. Install the older release with `OVERSIRE_VERSION` (see [Install](#install)), then run `oversire daemon install`.

The old files have the state of the day of the copy. The older release does not see later changes. An installed release checks for an update one minute after its start, and it installs the latest release when that one is newer.

**Restore a backup from before the copy.** Such a backup does not have the content of the old files, so some states start empty. Before you start the daemon, move the files of `<data>/old/` back. The daemon copies them again into `core.db`.

## Arbor

The daemon keeps the shared Arbor hub of the machine and gives its addresses to the web UI (OVERSIRE-1062). Arbor is a Go library in the binary. No separate Arbor install is necessary.

- The hub is the shared user hub: `ARBOR_HOME` of Arbor (default `~/.config/arbor`) and the port of the Arbor config (default 7691).
- When no hub runs, the daemon runs the hub in its own process with the owner `oversire`. It stops that hub when the daemon stops or when Arbor is off. It never stops, restarts or updates a hub of another owner.
- When a hub of the user runs, the daemon uses it. A hub older than 0.3.0 gives the state `old`: run `arbor server restart` to use 0.3.0 or newer.
- The daemon adds the review folders of the machine as Arbor workspaces and writes `arbor.workspace_added` for each new workspace. It never removes a workspace.
- The hidden command `oversire arbor worker` is one worker of the hub. The daemon starts it as a child process for each workspace. It makes no config folder. Do not run it yourself.
- `arbor.enabled` in `config.json` turns the keeper on or off (absent means on). `arbor.home` sets an own `ARBOR_HOME`; empty uses the shared hub. A test daemon (`OVERSIRE_DAEMON_HOME`) is off by default and turns on only with an own `arbor.home`.
- The daemon gives the loopback and tailnet addresses of the hub in `DaemonInfo.arbor` (`GET /v1/whoami`). A client uses the loopback address on this machine and the tailnet address for a remote machine.
- Windows has no Arbor hub. `GET /v1/arbor` answers the state `unsupported`.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/arbor` | member | The `ArborState`: `state`, `enabled`, `owner`, `version`, `pid`, `home`, `minVersion`, `loopback`, `tailnet`, `workspaces`, `folders`, `error` and `checkedAt`. A member can read the folders of the machine, as `GET /v1/reviews`. |
| `PUT /v1/arbor/settings` | loopback | Body `ArborSettings` `{enabled, via?}`. Writes `arbor.enabled` to `config.json` and answers `ArborState`. A change writes a `settings.changed` row (section `arbor`) and kicks the keeper. |
| `POST /v1/arbor/sync` | loopback | Runs one keeper pass now: starts the hub when none runs and adds the review folders. Answers `ArborState`. 502 with the error text when the pass fails. |

`oversire arbor status` prints the state, owner, version, addresses and folders. `oversire arbor on` and `off` change the setting; an agent cannot run them. `oversire arbor sync` runs a pass now. `oversire arbor link KEY [REPO/PATH[:LINE]] [--item SUB] [--old] [--machine M] [--json]` prints the Arbor address of the changes of a review, or of one file at a line. `--machine` names the machine of the group that has the review. Each command has `--json`, and the other commands act on the local machine in client mode.

## Web app

The daemon serves the web UI under `/ui/`, and `/` goes there. On this machine the address is `http://127.0.0.1:7690/ui/`.

- A browser on another machine pairs one time over Tailscale. See "Browser access".
- The source is in `web/`. To put the web UI in a local binary, run `cd web && npm ci && npm run build` before `go build`. Without a build, `/ui/` tells how to make one. `go build` and `go test` need no Node.
- To work on the web UI, start a test daemon (`OVERSIRE_DAEMON_HOME`, its own port). Then run `cd web && OVERSIRE_DEV_DAEMON=http://127.0.0.1:<port> npm run dev` and open `http://localhost:5173/ui/`. The development proxy gives the origin of the daemon to the calls of the dev page. Thus the daemon treats them as calls of its own page. Do not use the installed service.
- Node is pinned in `mise.toml`. `web/AGENTS.md` is the contract for the pages.

## Browser access

A browser on the home machine (loopback) needs no sign-in and has all rights. A browser on another machine reaches the home over Tailscale. It pairs one time, and then it has its own session.

The UI shows an artifact of its machine in a frame. Thus the owner page `/artifacts/{token}` (also `/v/{n}` and the waiting page) lets a page of the same origin frame it. No other page can frame it, also not a page of another port. `/share/{token}` and `/h/{cap}/` refuse each frame.

### Pair a browser

1. On the home machine, run `oversire web pair`. It shows 6 digits, an address and the end time.
2. Open the address in the browser. Type the 6 digits.
3. Choose "Full access" or "Read and answer".

One code is open at a time, and a new code replaces it. A code works one time, for 5 minutes. 5 wrong codes end it. One address can try 5 codes each minute.

| Command | What it does |
|---|---|
| `oversire web pair [--json]` | Make a pairing code. It runs only on the home. |
| `oversire web ls [--json]` | List the paired browsers, their access and their last use. |
| `oversire web access ID full\|answer` | Change the access of a browser. |
| `oversire web https [on\|off] [--json]` | Show or change the HTTPS address. |
| `oversire group remove ID` | Remove a browser. Its session ends and its sockets close at once. |

Only a person makes a code, changes an access or changes the HTTPS address. An agent gets a refusal.

A session works only on the home. It ends after 90 days with no use. When the home moves, the old home answers with a link to the new home, and the browser pairs again there. `group rotate` does not end a browser session.

### The two levels

| | Full access | Read and answer |
|---|---|---|
| Read the pages | Yes | Yes. Not the reads that start an AI job, run a program with a secret, or read the vendors again. |
| Answer the questions and permissions of agents | Yes | Yes |
| Each other write | Yes | No: 403 |
| Session stream | Read and type | Read only |
| Host-only routes | Read the vendors again, remove a browser, change the access of a browser, make and remove an access key of the MCP server | None: 404 |

The daemon checks the rights on each route and on each socket. No browser calls the protocol routes of the shims, the daemons and the hub, or `POST /v1/agent-secrets/resolve`: they give 404, also on loopback. The lists are in `internal/server/webrights.go`.

### Rules of a browser request

A `/v1` request is a browser request when it has `Origin`, when `Sec-Fetch-Site` names a page, or when it has the session cookie. It must pass all these rules, else it gets 403:

1. `Host` is a name of the listener. On loopback: `127.0.0.1`, `[::1]` or `localhost` with the port. On Tailscale: a tailnet address, the MagicDNS name or the short name, with the port.
2. `Origin` is absent, or it is the origin of the `Host`. A WebSocket must have it.
3. `Sec-Fetch-Site` is absent or `same-origin`.
4. Each request that is not a WebSocket has the header `X-OverSire-CSRF: 1`. The daemon sends no CORS header, so a page of another origin cannot send it.
5. A write has `Content-Type: application/json`. A route for images also takes `image/png` and `image/jpeg`.

The loopback listener refuses a request with a header of a proxy (`X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`, `Forwarded`, `Tailscale-User-Login`).

### The session

The session token is not a group credential. It is in a cookie with `HttpOnly`, `SameSite=Strict` and `Path=/v1`: `oversire_<port>`, and `__Secure-oversire_<port>` with `Secure` over HTTPS. A request with `Authorization` ignores the cookie. The home keeps the SHA-256 of each token and its access in `web-sessions.json` (mode 0600). The roster of the group has each browser as a device of kind `web`.

### HTTPS

`oversire web https on` gives `https://<MagicDNS name>:7443/ui/` through `tailscale serve`. **The name of the machine becomes public**: a certificate goes into the public certificate logs. The tailnet must have MagicDNS and HTTPS certificates.

`tailscale serve` sends the requests to a loopback port of the daemon (its port + 2). That port has the rules of the Tailscale listener, not of loopback. It refuses a client address that is not in the tailnet, so Tailscale Funnel gives no access. `on` fails when another program uses port 7443 in `tailscale serve`. `off` closes the port first, closes the browser sockets and then removes the `tailscale serve` entry of the daemon. The HTTP address still works.

### Accepted risks

- A local process has all rights. An agent that drives a browser on the home machine acts as a person.
- A cookie is not bound to a port. A server on another port of the home host gets it. Such a process has the rights of loopback already. A container is the exception.
- An artifact link is a right by itself. A "Read and answer" browser can read links, so it can use the writes under `/artifacts/{token}`: share, comment and send comments to a session.
- On plain HTTP, WireGuard of Tailscale is the only encryption.
- The home trusts each member daemon fully.
- Some `GET` routes start a program with a fixed command, for example the model list of an agent CLI. "Read and answer" can start them. They change nothing.

## Pair with the hub

1. In the OverSire console, make a pairing code with the role **runner**.
2. Pair the machine:

   ```bash
   oversire hub pair ABCD-1234 --hub https://<your hub> --name studio
   ```

   To keep the code out of argv, give `-` and write the code on stdin:

   ```bash
   echo ABCD-1234 | oversire hub pair - --hub https://<your hub>
   ```

The default name is the host name. A code for a client (an old Mac app) does not pair a runner. A reporter code pairs the daemon for cloud alerts (see below) and adds no role.
`hub pair` restarts the service when it is installed. It keeps the other fields of `config.json`, so a second `hub pair` needs no `--hub`. The environment variable `OVERSIRE_HUB` also gives the hub URL.
The hub role name stays `runner`.

### Cloud alerts (reporter)

With cloud alerts (paid, see `alerts.json` of the contract), the home daemon reports the open waits of the group to the hub. The hub keeps a timer for each wait and sends one alert when a wait stays open longer than the delay.

- Hints: with a sign-in of the home machine (see `cloud login`), else with a pairing, the home daemon listens on `GET /v1/connect` of the hub. A signal makes it read `GET /v1/events` and poll only the named repo or project. A repo with a webhook (`GET /v1/health`) then gets only the slow safety poll. Without the socket the daemon polls as before.
- The credential: the home daemon uses the token of a paired daemon (runner or reporter). Else, with the alerts on, it makes a reporter code with its cloud sign-in and pairs itself, at most one time in 10 min (OVERSIRE-1280). A failure shows in `DaemonAlerts.error`. An old app gives a code through `POST /v1/alerts/link` (internal, member access). The body is `AlertsLink` `{hub, code, name}`, the answer `DaemonAlerts`. A member that is not home gets 409 (`not home: <home>`). A code that the hub refuses gives 502. A daemon that has a credential already answers with its state and does not use the code. `oversire hub pair <reporter code>` also works: it keeps the roles and the machine name, stores the token and gives it to the running daemon. It restarts the service only when no daemon answers.
- Verify queues: before each report, the home checks the queued runs of each machine. A queue is stuck when its oldest run waits 15 min or more. It is clear when no run waits 5 min or more. A run that another machine asked for does not count. A stuck queue is one wait of the kind `verifyQueue`. Its text holds only counts and always goes in the report. `<data>/core.db` (kind `notify.alerts`) keeps the open queue waits.
- The report: `POST <hub>/v1/alerts/report` with a full snapshot of the open waits (`WaitReport`), on each change (2 s after a burst of rows) and each `everySec` of the answer (60 s with alerts on, 600 s with alerts off). A failed report retries after 30 s, then twice as long each time, at most 5 min. A 401 or 403 stops the reports until a new credential comes.
- The open waits come from the `wait.started`, `wait.ended` and `session.ended` rows of the events table (the last 24 h after a restart). Before each report, the daemon lists the sessions of each machine with open waits (`GET /v1/sessions` on a member). A wait of a session that is gone ends with `gone`. A machine that does not answer keeps its waits, and the report marks it `reachable: false`.
- Privacy: by default the report holds only ids, the request kind, the repo, the project, the item, the machine, the session, the start time and a `/go/item/<key>` link of the home daemon. The request text (at most 300 characters) goes only when the setting "Put the request text in the alert" is on. With alerts off, the report holds no waits.
- The answer gives the settings and the outcomes. The daemon writes one row for each outcome: `alert.sent`, `alert.skipped` or `alert.channel_paused` (actor `cloud-alerts`, via `cloud`), and acknowledges them in the next report. The same document keeps the last settings and the outcome cursor.
- `GET /v1/whoami` has the feature `cloud-alerts` and `alerts` (`DaemonAlerts`): `unpaired`, `reporting`, `off`, `silent`, `refused` or `notHome`. `oversire status` shows it.
- The settings and the channels: `oversire alerts show|set|channel|history` (see the command table). The home machine runs each one as an `alerts.*` action with its cloud sign-in (`oversire cloud login`). A webhook URL comes only on stdin, never in an argument.

The device token goes into the login Keychain as the service `oversire.daemon` (macOS) or the Secret Service through `secret-tool` (Linux).
When no keychain is available, and on Windows for now, the token goes into the file `token` (mode 0600) in the config folder.

## Client mode

A machine with no daemon (for example a second laptop) can send the commands of its CLI to a daemon of the group over Tailscale. The CLI pairs with that daemon as a device of kind `cli`. It needs no daemon and no service on its own machine.

| Command | What it does |
|---|---|
| `oversire client pair <host> [-] [--name M] [--port N]` | Pair this CLI with the daemon at host. It sends a join request and prints the confirm code. Approve it on host: `/ui/settings/machines`, or `oversire group approve <id>`. The command waits up to 5 minutes. With `-`, it reads an invite code (`oversire group invite` on the host) from stdin, never from argv. `--name` is the name of this machine (default: the host name). `--port` is the port of the daemon (default 7690). |
| `oversire client status [--json]` | Show the paired daemon, its addresses, the device, the group, and if the daemon answers and takes the credential. |
| `oversire client unpair` | Revoke the device of this CLI (`POST /v1/group/leave`) and forget the link. When the daemon does not answer, the link goes, and the text tells how to revoke the device on the daemon. |

The pair stops when a daemon answers on the loopback port of this machine (use `oversire group ask <host>`), when the CLI has a link already, or when the daemon at host has no feature `cli-clients` or no group. The link is `<config dir>/client.json` (mode 0600). The credential goes to the Keychain on macOS (service `oversire.client`), to the Secret Service on Linux, else to `<config dir>/client.token` (mode 0600).

Which daemon a command calls:

1. A local family, or `OVERSIRE_CLIENT=off` in the env: the daemon on loopback.
2. Else, with a client link: the paired daemon, with `Authorization: Bearer <credential>`. The CLI dials the first address of the link. When the dial fails, it tries the next one, and puts the address that answers first. When the credential is older than 30 minutes, the CLI renews it (`POST /v1/group/renew`) and reads fresh addresses (`GET /v1/group?devices=all`).
3. Else: the daemon on loopback.

The local families act on this machine: `daemon`, `status`, `hub`, `hooks`, `orca`, `join`, `update`, `client`, `arbor`, and also `hook`, `ticket`, `digest` and `visor`. The agent hooks and the sessions of this machine thus do not show on the paired daemon.

`oversire verify -- <command>` runs the command directly on this machine in client mode, as with no daemon, and writes one line about it on stderr. Other commands that send a folder of this machine stop in client mode, with the text "This command uses a folder of this machine. <target> cannot read it. Run it on <target>.": `testmap explain`, `review ready`, `worker start`, `item create|bind --worktree here|<absolute path>`, and `project links --root <folder>`. `vendor run` sends no working folder. The span report of a command does not go to the paired daemon.

The errors of client mode:

- No answer: "<target> does not answer at <address>. Make sure that Tailscale is on and the daemon runs on <target>. Run: oversire client status"
- 401: "<target> does not accept the credential of this CLI. Pair again: oversire client unpair, then oversire client pair <host>"
- A host-only route (a plain 404): "<target> does not run this command for a CLI client. Run it on <target>."

To revoke a paired CLI on the daemon, use `/ui/settings/machines`, or `oversire group remove <device>`. `oversire group show` lists the devices with the time of their last call.

`oversire status` shows the line `client: <target> (device <id>)` when the CLI has a link.

## Allow list

The "My machines" group is the trust boundary. The allow list applies only to orders from the cloud hub and to daemon callers.
Without the file, the daemon refuses all of these orders.
Write `allow.json` in the config folder:

```json
{
  "runtimes": ["orca", "oversire"],
  "repos": ["/Users/ada/Projects/app", "/Users/ada/work"],
  "agents": ["claude", "codex"]
}
```

| Field | Rule |
|---|---|
| `runtimes` | The runtime of each order must be in the list. |
| `repos` | A `sessionStart` repo must be a listed path or in a listed folder. The daemon cleans the path first. A remote URL must be the same text. |
| `agents` | A `sessionStart` agent must be in the list. |

The daemon reads the file again for each order. An edit applies without a restart.
Loopback (a client on this machine), and the machines and the shims of the group, do not use the list. They can use each runtime, repo and agent of each daemon in the group.
Hub orders and daemon callers use the list.
The daemon talks only to the runtimes on this machine. The old `environments` field has no effect, and the daemon writes one warning when it reads it.
The hub shows a summary of the list (the runtimes, the agents and the number of repos). The full list stays on the machine.

## runtime:oversire

The `oversire` runtime runs each session in an embedded [agent-visor](https://github.com/trebi-ai/agent-visor) (OVERSIRE-359). The visor drives the agent CLI through [agent-wire](https://github.com/trebi-ai/agent-wire), over the structured protocol of the CLI.
It uses the CLI and the login that are on the machine.
The visor keeps its state in `<data>/visor`, and it serves its API on `<data>/visor/visor.sock`. Each session runs in a holder process (`oversire visor hold`), so a session lives through a restart or an update of the daemon. At the start, the daemon reads the sessions of the visor again, and it fails each `oversire` session of the session book that the visor does not have.
`oversire visor` shows and controls the visor sessions, for example `oversire visor ls`. agent-visor does not run on Windows, so the daemon there has no `oversire` runtime.

| Topic | Rule |
|---|---|
| Agents | `claude`, `codex`, `opencode`, `opencode2`, `pi`, `copilot`, `cursor` and `gemini` (the agent-wire harness names). For a hub order, the allow list must also have the agent. |
| Worktree | Each item gets one visor workdir with the item key: a git worktree at `<data>/visor/worktrees/<repo name>-<project id>/<item key>`. The branch is the item key in lowercase, for example `towertail-2`. Without an item, the launch name is the key. A second launch for the same key uses the worktree and the branch again. `sessionStop` keeps the worktree. A worktree from before the visor, at `<data>/worktrees/<repo name>/<item key>`, stays in use. A start with `inPlace` works in the folder `repo` itself, as a folder workdir with no worktree: for example a worktree group of the review gate. A start with `tab` works in the folder `workDir` (else `repo`) in the same way: the daemon made that group before the start (feature `launch-tabs`). This runtime has no tabs, so it does not read `tab.key`. |
| Session | `sessionStart` gives the session at once. The workspace id is `<repo name>/<key>`, and the session id starts with `s-`. The state goes from `queued` to `starting` to `working`, then `waitingInput` at the end of each turn, and `done` or `failed` at the end. |
| Slots | At most `maxSessions` sessions run at the same time (default 2). A new session waits in `queued`. If the order expires before a slot is free, the session is `failed`. The order of a worker start stays valid for the time budget of the worker, so a worker start waits at most that long for a slot. |
| Permissions | The agent asks before it uses a tool. The session goes to `waitingPermission` with a prompt. Answer it with `sessionSend` and a `permission` answer. With no answer in 10 minutes, the daemon denies the request. |
| Transcript | `sessionRead` gives the last lines of the transcript. The daemon makes the transcript from the events of the visor, also after a restart. A session from before the visor reads `<data>/sessions/<session id>.log`. |
| History | `sessionHistory` reads the harness transcript of the session as a digest. The visor keeps the harness session id, so the order also works after a restart. See [History](#history). |
| Restart | The visor resumes a session whose agent stopped during a turn, and tells the agent that its last turn stopped. |
| Reports | Each change of state, summary or permission prompt goes to the hub as a `session` message. Without a connection, the daemon keeps the latest state and sends it after the next welcome. |

To change the data folder or the number of slots, set `dataDir` or `maxSessions` in `config.json`. `hub pair` keeps these fields.

## Tickets of OverSire

OverSire has its own ticket store (provider `oversire`, account `oversire:home`). It needs no vendor and no token. The home keeps it in `<data>/core.db`, and the bytes of the files in `<data>/tickets/files/`. These tickets have no other copy, thus set a backup folder.

```sh
oversire project create APP --name "My app"
oversire item create --project APP --title "First ticket"
oversire backup folder /Volumes/Backup/oversire
```

`item`, `epic`, `intake` and `project` work on these tickets as on a linked tracker. An item of a linked tracker and an item of the store can have a relation.

### Backup

Set the folder with `oversire backup folder PATH`. Use a disk that is not the disk of the data. `""` stops the backup.

The home makes one copy each day and checks it. It makes no daily copy when it has no item and a copy in the folder has items. `oversire backup now` makes one at once. The daemon keeps each copy of the last `backup.keepDays` days (14) and the newest copy of each of the last 8 weeks. A problem shows when there is no folder, when the last good copy is older than 48 hours, when a check failed, or when a file of a ticket has no bytes.

### Restore

1. Stop the daemon: `oversire daemon uninstall`, or end `oversire daemon run`.
2. Run `oversire backup ls`, then `oversire backup restore NAME`. The command checks the copy first. It changes nothing when the check fails.
3. Start the daemon: `oversire daemon install`.

The database from before stays next to the new one. The command prints its path. On a new machine, set the folder first: `oversire backup folder PATH`.

A backup has `core.db` and the files of the tickets. Thus it also has the home store, the leases, the Verify runs, the findings, the test maps, the runbook runs, the records of the snap baskets, the job memory, the conductor runs and the alert state. A restore puts back an older job memory, so a job can do an action one more time. It does not have the settings, the files of the conductor runs in `<data>/conduct-files`, or the pictures of the snap baskets in `<data>/snaps`. It has the records, the comments, the share links and the page data of the artifacts, but not their files in `<data>/artifacts`: the versions, the drafts, the uploads, the crops, `settings.json` and `link.key`. On a new machine, a restore gives the artifact records with no files. On a new machine, `oversire project ls` shows no project after the restore. Run `oversire project track home/KEY` for each project.

### Move of the home

`oversire group home <machine>` moves the tickets with the home. The new home copies the rows and the files. The old home refuses writes during the copy: "The home moves now. Try again in a minute." A new home with no ticket store cannot take the tickets.

When the old home is lost, `oversire group recover-home --force` makes this machine the home. The tickets are only on the lost machine, thus restore a backup after that.

## History

A `sessionHistory` order gives a `SessionDigest` (`contract/schema/session-digest.json`): the earlier turns in short, and the last turns with the full agent text.
The daemon reads the transcript file of the harness on this machine. Only the `claude` harness is supported. For other harnesses, the order fails with the reason.
The transcript of a Claude session is the newest `~/.claude/projects/*/<session id>.jsonl`.
The budget of the order has caps: 50 earlier turns, 10 last turns and 20000 characters for each last turn.

| Runtime | How the daemon finds the transcript |
|---|---|
| `oversire` | The visor gives the harness session id of the session. |
| `orca` | `orca terminal show` gives the agent, the workspace path and the title of the terminal. Then `orca search` gives the newest session of the agent at that path with the title as its name, and its transcript path. |

## Commands

| Command | What it does |
|---|---|
| `oversire daemon run` | Run the daemon. The service runs this. |
| `oversire daemon install [--keep-awake]` | Install and start the service. |
| `oversire daemon uninstall` | Stop and remove the service. |
| `oversire daemon status [--json]` | Show the version, the roles, the pairing, the connection, the service, the runtimes and the health of each source. `oversire status` is the short form. |
| `oversire arbor status [--json]` | Show the Arbor hub of this machine: state, owner, version, loopback and tailnet addresses, and the review folders. Bare `oversire arbor` is `status`. For an old hub it tells to run `arbor server restart`. On Windows the state is `unsupported`. |
| `oversire arbor on\|off [--json]` | Turn the Arbor hub of the daemon on or off (`arbor.enabled` in `config.json`). A person only: an agent gets a refusal. It does not stop a hub of another owner. |
| `oversire arbor sync [--json]` | Run one keeper pass now: start the Arbor hub when none runs, and add the review folders to it. |
| `oversire mcp` | Serve the MCP tools of the home on stdin and stdout, for Claude Desktop. See "MCP". |
| `oversire mcp key add\|ls\|rm` | Make, list or remove the access keys of the MCP server. See "MCP". |
| `oversire hub pair <code> [--hub URL] [--name NAME]` | Pair with a runner code, or with a reporter code for cloud alerts. A reporter code adds no role. |
| `oversire hub pair - [--hub URL] [--name NAME]` | Pair, and read the code from stdin. |
| `oversire hub pair --account [--hub URL] [--name NAME]` | Pair as a runner with a code that the home makes with its cloud account (`cloud.runnerCode`). A person only, on the home machine. |
| `oversire digest --harness claude|codex --session <id or file> [--markers] [--source S] [--earlier N] [--full N] [--max-chars N]` | Print the digest of a session as JSON. See below. |
| `oversire hooks install [--harness NAMES]` | Add or update the OverSire agent hooks. Other hooks stay. NAMES: `claude`, `codex`, `opencode`, `omp` (comma-separated). For OpenCode it also writes the screen plugin `oversire-hook-tui/tui.js` and its entry in the OpenCode screen config (`tui.jsonc` when it exists, else `tui.json`), and prints a warning for a screen config that it cannot read. After a new OpenCode plugin it prints: "OpenCode loads the plugin when a session starts. Restart the running sessions." |
| `oversire hooks remove [--harness NAMES]` | Remove only the OverSire agent hooks. The daemon does not install a removed harness again. |
| `oversire hooks status [--json]` | Show the hook state of each harness. With the role `serve`, it asks the local daemon (`GET /v1/hooks/install`), so it also shows a stale gate and the last hook call. When the daemon does not answer, it reads the files and tells that the stale check needs the daemon. A harness whose hooks call a missing binary is `outdated` with the line "The hooks call <exe>, which is missing". A stale harness has the line "No <harness> hook call for 15 min while <harness> sessions ran". `--json` has the fields `problem` (`exe-missing`, `stale` or `removed`), `exe` and `lastCall`. |
| `oversire hooks ci-redirect [on\|off]` | Show or set the refusal of `gh` and `glab` CI polls in the hooks. |
| `oversire hooks verify-redirect [on\|off]` | Show or set the refusal of test and build commands in the hooks. |
| `oversire ci status [REF] [--repo R] [--fresh] [--json]` | Show the CI state of a commit, a branch, a PR or a run. The default REF is `HEAD`. The default repo is the origin of the git folder. |
| `oversire ci ls [--all] [--branch B] [--sha S] [--pr N] [--workflow W] [--state S] [--limit N] [--json]` | List the CI runs of the repo. With `--all`, list the runs of all tracked repos. `--all` does not go with `--repo`, and `--pr` needs a repo. |
| `oversire ci show RUN [--jobs] [--attempt N] [--fresh] [--json]` | Show a run, with its jobs and failures. |
| `oversire ci why RUN [--json]` | Show why a run failed: job, step, messages and the end of the log. |
| `oversire ci explain RUN [--attempt N] [--job J] [--force \| --cached] [--json]` | Explain a failed run: cause, fix and confidence. `--cached` shows only a saved explanation and starts no AI task. It reads the saved explanation first. Else the daemon runs an AI task with the engine of the user (see `oversire ai`). While the daemon does not own the automatic work, the command fails and shows what to do. With the AI job setting `ciExplain` on, the daemon that owns the work also explains each new failed run that no session watches. It also writes the digest of the day (setting `digest`, after `digestHour`). `--force` asks the engine again, once in 10 min for each run attempt. Exit 4: the AI did not answer in 60 s; ask again later. Free with your own AI engine. |
| `oversire ci logs RUN\|JOB [--failed] [--lines N] [--fresh] [--json]` | Print the end of a job log. With `--failed`, the argument is a run. |
| `oversire ci workflows [--fresh] [--json]` | List the workflows of the repo. |
| `oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--newest [--before N]] [--trace ID] [--json]` | List the rows of the events table: time, kind, item, actor and summary. `--item` shows one item, `--tree` adds its sub-items, or all items of an epic with their sub-items. Without `--item` the list has all rows. `--project` keeps the rows of one project, with no regard to case. `--since` keeps the rows from the RFC 3339 time T. The two do not go with `--item`. When more rows exist, the output gives the `--after` value for the next page. `--newest` gives the newest rows first; `--before N` gives the rows older than the row N. `--trace` gives the rows of one request; it goes only with `--limit` and `--json`. Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon. |
| `oversire events tail [--item KEY [--tree]] [--kinds a,b] [--project P] [--json]` | Print each new row of the events table until Ctrl-C. `--tree` with an epic key also prints the rows of its items. It reads `GET /v1/stream` to know when to read, and it connects again after a loss. It tells on stderr when rows are not shown. A daemon with no live stream gives exit code 1. |
| `oversire why TRACE [--json]` | Show the events, the log lines and the web reports of one trace in the order of time. `TRACE` is the first 6 to 32 characters. See "Log". |
| `oversire ci wait [REF] [--timeout 30m] [--until job\|run\|all] [--settle 60s] [--workflow W]... [--log-lines 40] [--json\|--events]` | Block until the CI ends, or until the first failed job (`--until job`, the default). `--until run` ends at the first failed run. `--until all` waits for all runs and checks. A cancelled job does not end the wait. GitHub reruns failed jobs only after the run ends. The text output prints one line for each change of a run or a job: the local time, a symbol and a word (`·` queued, `▶` started, `✓` success, `✗` failure, `–` other end), and the workflow and job name. The time is the GitHub time of the change, when known. Then a progress line with the count of jobs and the open jobs. `--events` lines have `at` (RFC 3339). Exit 0: success. 1: failed or cancelled. 2: usage. 3: no daemon, or the daemon cannot answer. 4: timeout. 5: no run started. |
| `oversire ci wait [REF] --notify [--until job\|run\|all] [--timeout 30m] [--harness H] [--session S] [--json]` | End at once. OverSire types the result into this agent session when the runs end. Needs `OVERSIRE_SESSION` or `ORCA_PANE_KEY`. The harness session comes from `--harness` and `--session`, else from `$CLAUDE_CODE_SESSION_ID` (harness `claude`), else from `$CODEX_THREAD_ID` (harness `codex`), else from `$OPENCODE_SESSION_ID` (harness `opencode`). In OpenCode, OverSire does not use `$ORCA_PANE_KEY`. Exit 0: queued. If the runs have ended already, it works as `wait` (exit 0, 1 or 5). 2: usage, or the session cannot take text (a `cli` session). 3: no daemon, or the daemon cannot answer. `--timeout` is the time to live of the job (1 m to 2 h). |
| `oversire ci watches [--json]` | List the watches of the group and the notify jobs of this machine. |
| `oversire ci rerun RUN [--failed \| --job JOB] [--wait] [--timeout 30m] [--json]` | Run a CI run again: all jobs, only the failed jobs, or one job. A job URL as RUN reruns that job. See "CI writes". |
| `oversire ci cancel RUN [--json]` | Cancel a CI run. |
| `oversire ci dispatch WORKFLOW [--ref REF] [-f key=value]... [--wait] [--timeout 30m] [--json]` | Start a workflow on a ref. WORKFLOW is its id, name or file name. The default ref is the branch of the git folder when it has an upstream, else the default branch. The output shows the ref. |
| `oversire ci approve RUN [--env NAME]... [--comment TEXT] [--json]` | Approve the deployments that wait for a review on a run. The default is all environments that wait. |
| `oversire ci ignore RUN [--repo R] [--off] [--json]` | Hide a failed or stuck run from the status light. `--off` shows it again. The daemon keeps the mark (`run.ignore`). RUN is an id or a run URL. |
| `oversire ci stats [--repo R] [--days 7\|30] [--report] [--json]` | Show the CI use of the repos on home: runs, minutes, pass rate, median and p90 time, reruns, hung runs, and a table of repos and workflows. `--repo` limits the stats to its owner and the tables to the repo. `GET /v1/ci/stats`. `--report` prints a Markdown report for an agent (`?report=1`). |
| `oversire pr ls [--repo R] [--state S] [--mine] [--limit N] [--json]` | List the pull requests that OverSire loaded, with the item key of each. Without `--repo` it uses the origin of the git folder, or all repos. The daemon does it (`pr.list`). |
| `oversire pr show N [--repo R] [--json]` | Show a pull request: branches, review, size, labels, latest runs and body (`pr.get`). |
| `oversire pr approve\|request-changes\|comment N [--repo R] [--body-file F\|-]` | Approve, ask for changes or comment. `request-changes` and `comment` need `--body-file`. `-` reads stdin. |
| `oversire pr merge N [--repo R] [--method squash\|merge\|rebase]` | Merge a pull request. The default method is squash. |
| `oversire pr close N [--repo R]`, `oversire pr delete-branch N [--repo R]` | Close a pull request. Delete the head branch of a merged or closed pull request. |
| (note on `pr`) | An agent needs a right on `/ui/settings/agents`, section Pull requests, for each write: comment (on), review (off), merge (off), close (off), delete branch (on). An agent merge also needs Ship merges in the project. A person has no limit. |
| `oversire verify [--full] [--fresh] [--json] -- CMD` | Run a test or build command through the Verify broker of this machine. The output and the exit code are those of the command. 124: timeout. 130: stopped. A cached pass prints one line and exits 0. A new stall mark prints one line on stderr: `Verify: stalled on <machine>. <hint>`. `--fresh` runs again. `--json` prints the final answer only. With no daemon, or with `OVERSIRE_VERIFY=off`, the command runs directly. |
| `oversire verify ls [--repo R] [--state S] [--limit N] [--json]` | List the runs of the ledger, the newest first. A stalled run shows `running, stalled`. |
| `oversire verify show RUN [--log [--tail BYTES]] [--json]` | Show a run, or print its log. `--tail` prints only the last BYTES of the log. A stalled run has the line `stalled since <time> (<idle>) on <machine>: <hint>`. |
| `oversire verify cancel RUN` | Cancel a run. A run of another machine is cancelled there. |
| `oversire verify again RUN [--fresh] [--full]` | Run the command of a run that is over one more time, in the folder of its request. |
| `oversire verify slots [N] [--take-remote on\|off] [--all]` | Show or set the slots of this machine, and if other machines can send runs here. `--all` shows each machine of the group. A run that goes to another machine prints `Verify: runs on <machine>.`. |
| `oversire verify order [MACHINE...] [--clear] [--json]` | Show or set the machine order of the group for Verify runs. `--clear` gives the old rule. The setting is for the whole group. |
| `oversire verify place [heavy\|all\|none] [--json]` | Show or set which runs go to other machines: `heavy` (the default), `all` or `none`. |
| `oversire verify repo [--repo R] [--push-check warn\|block\|off] [--cover JOB=[DIR:]CMD]... [--uncover JOB] [--env NAME]... [--link OWNER/NAME\|../DIR\|none]... [--prepare CMD\|none] [--pin TOOL@VERSION\|none]... [--unpin TOOL]... [--wrap PATH\|none]... [--unwrap PATH]... [--os any\|mac\|linux\|windows[,...]\|none] [--json]` | Show the Verify settings of a repo, or change them. The default repo is the origin of the folder. `--cover` adds a command to a CI job, `--uncover` removes the job. `--env` and `--link` replace their lists, and `--link none` clears the links. `--prepare` sets the prepare command that a member runs after the installs (see Transfer), and `--prepare none` clears it. `--pin TOOL@VERSION` sets the pin of a tool (see Pins), `--unpin TOOL` removes it, and `--pin none` clears the pins. `--wrap PATH` adds a test script of the repo, `--unwrap PATH` removes it, and `--wrap none` clears the list (see Test scripts). `--os LIST` sets the systems on which a pass of a test counts for all of them, and `--os none` clears the list (see Systems). |
| `oversire verify statuses [REF] [--repo R] [--json]` | List the commit statuses `oversire/verify/<job>` that the daemons posted for a commit (default HEAD). |
| `oversire verify push-check <remote> <url>` | The pre-push hook runs it. It reads the refs on stdin and checks for a full pass of each pushed tree. See "CI attestation". |
| `oversire verify push-check status [--json]` | Show the pre-push hook of each repo: `installed`, `removed`, `foreign` (with the line to add) or `none`. |
| `oversire verify stats [--days 7\|30] [--org O] [--json]` | Show the use of Verify on home: requests, runs, cache hits, shared runs, time saved, waits, slots of each machine and a table of repos. `GET /v1/verify/stats`. The block `bypass` comes from the `turn.ended` rows of the events table: the test and build commands of the agents through Verify, local, with `OVERSIRE_VERIFY=off` (escapes, a part of local) and refused by the gate, and the Orca turns that no hook saw. The text has one line for the totals and a table for the agents and for the repos (at most 20 rows each). |
| `oversire verify findings fix ID [--mode item\|session] [--project P] [--json]` | Make a tracker item for a finding. The mode `session` (default) also starts the Fix runbook. The daemon on home does it (`finding.fix`). An agent cannot run it: the daemon refuses it. |
| `oversire testmap show [--repo R] [--json]` | Show the test map of a repo: the suites, the rules, the unit counts, the unmapped files and the map errors. The default repo is the origin of the git folder. |
| `oversire testmap explain [--json] -- CMD` | Show the units that the map selects for a test command in this folder, with the pass of each unit. It runs nothing. |
| `oversire testmap refresh [--repo R]` | Read the build graphs of the checkout of R on this machine again and send them to home. |
| `oversire testmap history [--repo R] [--limit N] [--json]` | List the revisions of the map, the newest first: revision, time, action, actor and summary. |
| `oversire testmap show --revision N [--repo R] [--json]` | Show one old revision: its action, its actor and its suites. |
| `oversire testmap outline [--repo R] [--json]` | List the paths of the checkout of R on this machine (no file text). Use it to write a draft. |
| `oversire testmap set --file F [--repo R] [--base N] [--project P] [--json]` | Write the map from a JSON file `{"state","suites"}` as a new revision. `-` reads stdin. `--base` is the revision that you edit; the default is the revision now. A newer revision gives a conflict (exit 1). |
| `oversire testmap restore N [--repo R] [--base N] [--project P] [--json]` | Write the map of revision N as a new revision. |
| `oversire testmap propose --file F --mode draft\|check [--repo R] [--base N] [--engine E] [--project P] [--json]` | Put a change up for approval. The file holds `suites` and optional `notes`. The map does not change until a decision. |
| `oversire testmap decide accept\|reject [--file F] [--repo R] [--base N] [--project P] [--json]` | Accept or reject the proposal. `--file` gives the edited `suites` for accept. |
| `oversire orca pair` | Read an Orca runtime pairing link on stdin and pair the live Orca view. The link is never an argument. |
| `oversire orca unpair` | Forget the Orca pairing. Remove the device in Orca › Settings too. |
| `oversire orca status [--json]` | Show the state of the live Orca view. |
| `oversire runtime ls [--json]` | List the agent runtimes of this machine: installed, reachable, version and the state of the live view. |
| `oversire runtime repos [--json]` | List the repos that the runtimes know. |
| `oversire runtime retry <id>` | Connect the live view of a runtime again and show its new state. |
| `oversire runtime models <agent> [--runtime R] [--repo DIR] [--json]` | List the models of an agent CLI. `--runtime R` lists the models that the runtime R gives for an agent kind of R, for example opencode in Orca. `--repo DIR` lists them for the Orca workspace of that repo; it needs `--runtime`. An empty list shows its reason. |
| `oversire runtime agents [<runtime>] [--json]` | List the agent kinds that a runtime detects and can start, for example opencode or omp in Orca. The default runtime is orca. An empty list shows its reason. |
| `oversire workspace ls [--json]` | List the workspaces of the runtimes. A runtime that fails shows as an error line. |
| `oversire workspace rm <id> [--runtime R] [--force] [--run-hooks] [--json]` | Remove a worktree workspace. This deletes its worktree folder from the disk and closes its terminals and sessions. A folder workspace closes, and its folder stays. The main checkout stays. A worktree with changes stays, unless `--force` deletes the changes. |
| `oversire worktree ls [--all] [--json]` | List the git worktrees on this machine, with the changes, the commits ahead and the likely item. `--all` lists those of each machine of the group (`worktree.list`). |
| `oversire worktree bindings [--key KEY \| --dir DIR] [--json]` | Show the worktree group of each item, or of one key or one folder. |
| `oversire worktree rm KEY [--force] [--line ID]...` | Remove the finished worktrees of an item, its Orca cards and panes, and its merged branches. The daemon on home does it. Only a human can run it: an agent gets a refusal. `--force` also removes the lines that are not safe. A worktree group goes only when `--line` names it, and only when it is safe, also with `--force`. |
| `oversire worktree rm KEY --dry-run` | Show each cleanup line with its id, if it is safe, and why. It removes nothing. An agent can run it. |
| `oversire group show [--json]` | Show the machines and the devices of the group (daemons, shims and CLIs), with the time of the last call of each device. Each machine shows its role: `home`, `worker` or `client`. The last line tells who runs the automations, or why they are paused. |
| `oversire group invite` | Make an invite code for a new machine. |
| `oversire group requests`, `approve <id>`, `deny <id>` | List and decide the join requests. |
| `oversire group request-code`, `admit <machine> <code>` | Join the other way: the new machine shows a code, and a member admits it. |
| `oversire group remove <machine or device>`, `rotate` | Remove a member, a shim or a CLI, or make a new group secret. |
| `oversire group home <machine>` | Move the home to a member. The command runs only on the home. It asks the new home to copy the stores first (`POST /v1/group/take-home`, internal). Then it moves the home and the automations. A new home that does not answer stops the move with 502. The tickets of OverSire move with the home (see "Tickets of OverSire"). A Windows machine cannot be the home, so it refuses the move. |
| `oversire group recover-home [--from <machine>] [--force] [--yes]` | Make this machine the home when the home machine is lost for good. The command runs on a WORKER: a member that is not the home. The daemon refuses when the old home answers `whoami`, or when its `lastSeen` in the roster is less than 15 min ago and there is no `--force`. The command prints the old home and asks you to type its name. `--yes` asks nothing and needs `--from`. The old home becomes a WORKER when it comes back. The move writes one `group.home_recovered` row. A Windows machine refuses. |
| `oversire group take-state [--yes]` | Give the state to the daemon of the home when an old app holds it and cannot run a new version. It asks one time: the daemon uses its own copy. Changes that only an old OverSire app has do not come to the daemon. An agent cannot run it. |
| `oversire backup now\|ls\|status`, `check [NAME]` | Copy the tickets of OverSire to the backup folder now, list the copies, show the last copy and fault, or check one (without NAME, the newest). |
| `oversire backup folder [PATH]` | Show or set the backup folder of the home. Only a person sets it. |
| `oversire backup restore NAME` | Put a copy back on this machine. The daemon must be off. Only a person runs it. |
| `oversire group peers [--json]` | List the daemons that answer on the tailnet: machine, version, group and address. Use the address as the host of `group ask` and `join`. |
| `oversire group ask <host>` | Ask the member at host to add this machine. It prints the request id and the confirm code. A member runs `group approve <id>`. Only a machine with no group can ask. |
| `oversire machine sessions M [--json]` | List the agent sessions on machine M of the group (`machine.sessions`). The daemon runs the `machine` commands. An offline machine gives a notice. |
| `oversire machine read M SESSION [--lines N] [--json]` | Show the state of a session on M and its last screen lines (1 to 200, default 40). |
| `oversire machine order M ID [--json]` | Show the state and the result of a work order on M. |
| `oversire machine ask M SESSION "<text>" [--timeout SEC] [--write] [--json]` | Type the text into a session on M and print the reply. Read-only unless `--write`. The timeout is 10 to 55 s (default 50). A human only: an agent gets a refusal. |
| `oversire machine start M KEY --repo PATH [--agent A] [--json]` | Start an agent for the item KEY on M. PATH is the repo path on M. A human only. |
| `oversire machine answer M QUESTION ("<text>" \| --choice LABEL...) --item I [--note N]` | Answer an agent question on M. Same as `question answer --machine M`. |
| `oversire join <host> <code>` | Join the group of the member at host. `-` reads the code from stdin. |
| `oversire client pair <host> [-] [--name M] [--port N]` | Pair this CLI, on a machine with no daemon, with the daemon at host. See "Client mode". |
| `oversire client status [--json]` | Show the paired daemon and the link. |
| `oversire client unpair` | Revoke the device of this CLI and forget the link. |
| `oversire step done --run <id> --step <step> --verdict pass\|gaps\|done\|skipped\|blocked [--note <text>]` | End a runbook step. The agent of the step runs it. See "Runbooks". |
| `oversire runbook ls \| show ID \| check (ID \| --file F\|-) [--json]` | List the runbooks, show the steps of one, or check a runbook and list its problems with their fixes. The daemon runs these and the change commands below. An unknown agent name is a warning (▲): the step runs the default agent. `check` exits with 1 only when it finds an error (!). |
| `oversire runbook create --file F\|-` | Make a runbook from a JSON file. |
| `oversire runbook update ID (--file F\|- \| --patch-file F\|-)` | Change a runbook: give the full runbook, or a JSON array of ops (`add`, `remove`, `move`, `set`, `rename`). |
| `oversire runbook default PROJECT ID` | Set the runbook that a project ships with. `oversire project runbooks` sets the Plan runbook too. |
| `oversire runbook undo` | Undo the last runbook change. A value that changed again stays. The daemon keeps 20 changes, and a restart drops them. |
| `oversire runbook fix ID (--step STEP [--pick N] \| --all)` | Fix a problem of a runbook: `--step` applies fix `pick` (default 0) of the problem of that step, `--all` the first fix of each problem that has one. A typo of an agent name becomes the near agent, or the strong agent `claude-max` is made (opus · max). `check` lists the fixes. |
| `oversire runbook rm ID` | Delete a runbook. Only a human can run it. |
| `oversire runbook start KEY [--runbook ID] [--at STEP] [--in tab\|workspace] [--root DIR]` | Start a run on an item. `--in tab` opens each step as a pane of the tab of the epic in the main workspace; `--in workspace` gives each step its own Orca workspace. With no flag, the setting of the project applies (`oversire project sessions`). `--root` gives the Orca workspace folder for a project with no saved one. Only a human can run it. |
| `oversire runbook status KEY` | Show the open run of an item, else its last run: its state and each step. |
| `oversire runbook approve\|pause\|resume KEY` | Open the gate of a run, pause it, or let it go on. |
| `oversire runbook stop KEY` | End a run for good. Only a human can run it. |
| `oversire runbook retry\|skip KEY [--step STEP]` | Run a step again, or skip it. The default is the current step. |
| `oversire runbook runs [RUN] [--item KEY] [--open] [--json]` | List the runs of the daemon, or show one run (`GET /v1/runbook-runs`). |
| `oversire runbook step RUN STEP [--agent A] [--prompt-file F\|-] [--launch-file F\|-]` | Change a step that did not start (`PATCH /v1/runbook-runs/{id}/steps/{step}`). |
| `oversire conduct status [RUN] [--json]` | Show a conductor run: its scope, branch, workers, gates, tickets and the last 10 log lines. With no RUN: the open run of this session, else the only open run. With many open runs, it lists them. See "Conductor runs". |
| `oversire conduct pause\|resume\|stop [RUN]` | Hold the new starts of a run, let it start again, or end the run (`POST /v1/runs/{id}/pause`, `resume`, `stop`). The workers that run go on. |
| `oversire conduct start <epic\|KEY> [--conductor HARNESS[:MODEL]] [--machine M] [--slots N] [--workers subagent\|session] [--agent A] [--worker-machines M,...] [--repos R,...] [--gate-merge touched\|each\|off] [--finish merge\|stop] [--finish-check REPO:CMD]... [--session ID] [--dry-run] [--json]` | Start a run: read the scope from the tracker, make the run branch from main in each repo, and post the run (`POST /v1/runs`). `--worker-machines` names the other machines of the group where the run lets session workers start (see "Workers on another machine"). `--dry-run` shows the plan, the allowed starts and the forecast, and makes nothing. The caller is the conductor. |
| `oversire conduct start <epic\|KEY> --launch [the flags above]` | Start a new conductor session for the run, on `--machine` (else **Run sessions on** of `/ui/settings/machines`). This session does not become the conductor. It runs the action `conduct.start` of home; `--dry-run` runs `conduct.preview`. Only a person runs it. The web page uses the same actions. |
| `oversire conduct next [--run R] [--json]` | Give the tickets that can start now, with their worktree groups and prompt files, and the held starts (`POST /v1/runs/{id}/next`). The command makes each group and writes each prompt, then marks the tickets started. |
| `oversire conduct bind <KEY> [--run R] [--session ID] [--subagent ID] [--state working\|parked\|open] [--until TIME] [--note TEXT]` | Tell the run which session or subagent works on a ticket, and move its state (`PATCH /v1/runs/{id}/workers/{key}`). |
| `oversire conduct merge <KEY> [--run R]` | Merge a ticket into the run branch: a merge commit with no fast forward in each repo of the ticket (`Kit.Merge`), then gate 2 (the suites of the test map whose root holds a file that the merge changed, through Verify), a comment on the ticket with the commits, gate 1, gate 2, the differences and the open points, the UI shots of `$RUN/shots/<KEY>`, the ticket Done, the parent Done after its last ticket of the run, and the removal of the worker group (`POST /v1/runs/{id}/workers/{key}/merge`). The command is safe to run again: a repo whose branch the run branch holds is skipped. Exit 4: a conflict (fix the run worktree, merge again). Exit 5: gate 2 failed (the merge stays and the run pauses; a fixed `conduct merge` passes and resumes the run). |
| `oversire conduct finish [--run R] [--merge]` | Finish the run (`POST /v1/runs/{id}/finish`): each ticket must be merged or skipped. It marks the start of the finish (the run is `finishing`), merges main into the run branch when main moved, runs gate 3 (each active suite of each repo, then the extra commands `--finish-check` as `sh -c`; Verify uses the earlier passes of units whose inputs did not change, except in a repo with covered CI jobs or the push check `block`, which gets a full run; the gate stops at the first suite that failed), then merges the run branch into main on this Mac with no fast forward (`Kit.ToMain`), or stops for the user with the setting `stop`. `--merge` goes to main also with the setting `stop`, and uses a passed gate 3 again when the trees did not change. Then the epic or the parent of the run closes. It never pushes. Exit 4: a conflict with main. Exit 5: gate 3 failed (the run waits). |
| `oversire conduct playbook [--harness H] [--run RUN]` | Print the conductor playbook for the harness (the session that runs the command by default): the loop and the rules of the conductor, with the steps of the harness to start a worker, to continue one after a park, and what happens to the workers when the conductor stops. It needs no daemon. OpenCode and Claude Code use subagents; Codex and the other harnesses use worker sessions. `oversire ticket skill run` starts a run from a session. |
| `oversire epic list [--project P]` | List the epics of a project, or of all projects, with the short ID, the progress, the late days and the next items. The daemon runs the `epic` commands (see "Work reads" and "Epic and project writes"). `epic usage` reads the usage totals. |
| `oversire epic show <epic> [--project P]` | Show an epic: the short ID, the state, the progress, the dates, the forecast, the goal, the URL and the numbered steps. `<epic>` is the short ID, the id, the key or the title. Without `--project`, the search covers all projects. |
| `oversire epic plan --project P`, `oversire epic plan <epic> [--project P]` | Show the plan of all open epics of a project, or of one epic: the ordered steps with the dates and the slack, and the critical path (`*`). |
| `oversire epic scope <epic\|KEY> [--project P] [--json]` | Show the run scope of an epic or of a parent item: its open leaf tickets in plan order, each with its parent, its blockers in the scope and its open blockers outside the scope. A ticket key names the parent item. A key of an epic names that epic. A key with no open sub-item is refused: one ticket is a Ship, not a run. |
| `oversire epic create --project P --title T [--goal G] [--start D] [--target D] [--lead ID]` | Make an epic. It prints the short ID and the full id. Dates are `YYYY-MM-DD`. |
| `oversire epic update <epic> [--project P] [--title T] [--goal G] [--state S] [--start D] [--target D] [--lead ID] [--health H] [--note-file F]` | Change the fields that you give. The state is `planned`, `active`, `paused`, `done` or `canceled`. The value `none` removes a date or the lead. `--health` (`on_track`, `at_risk` or `off_track`) or `--note-file` (a path, or `-` for stdin) posts an epic update. Only a tracker with epic health takes it (Big Timer). |
| `oversire epic close <epic> [--project P]` | Set the epic to done. An epic with open items does not close. |
| `oversire epic add <epic> KEY... [--project P]` | Put items in the epic. An item in another epic moves. Without `--project`, the project of the keys is used. |
| `oversire epic remove KEY... [--project P]` | Take items out of their epic. |
| `oversire epic auto-close [on\|off] [--project P]` | Show or set Epic auto-close for a project. On: the daemon sets an epic to done when all its items are done. It opens a done epic again when an item opens or an open item is added. The home does it. Off: the daemon does not change the state of an epic. |
| `oversire epic usage <epic> [--by item\|phase\|agent\|model\|day] [--since D] [--until D] [--cost] [--list] [--json]` | Show the tokens of an epic: the epic work and all its items. `<epic>` is a tracker key or an `EPIC-` key. Default `--by item`. See "Usage totals". |
| `oversire queue ls [--project P] [--json]` | List the queue lanes: slots, running items, the pins, and the entries in map order with their start condition, their pin and why each has its place (`pinned`, `critical`, `slack N d`, `not planned`). The daemon runs the `queue` and `plan` commands. |
| `oversire queue add KEY [KEY...] [--runbook ID]` | Put items in the queue lane of their project, in the given order: the first key goes to its priority place, each next key right after it. Keys that are in the queue stay where they are. The daemon writes one `queue.added` row for each item that joins the queue. |
| `oversire queue rm KEY` | Take an item out of the queue. |
| `oversire queue pin KEY [--off]` | Pin an item to the top of the queue of its project, before the map order. The item can be a ready item that is not in the queue. `--off` removes the pin. |
| `oversire queue move KEY [--by N]` | Move a pinned entry among the pins of its lane: -1 (the default) is one up, 1 is one down. An entry with no pin follows the map order (pins, critical items, least slack, most unblocked work, key): the daemon answers `KEY follows the map order. Pin it first: oversire queue pin KEY.` |
| `oversire queue start KEY [--root DIR]` | Start an entry now, also when no slot is free. A human only: an agent gets a refusal. |
| `oversire queue slots P N` | Set how many sessions of project P run at a time (1 to 4). |
| `oversire queue rules P [--start slot\|ci\|done\|tonight] [--after-plan ship\|stop]` | Set the queue rules of project P. `--start` is when the next item of the lane starts: it wins over the start condition of each entry. `--after-plan` is what happens to a plan that passes its review: `ship` goes on to Ship, `stop` waits for you. Give at least one. |
| `oversire autopilot [--project P] [--json]` | Show the Autopilot state of a project: on, paused until a time, or off, with what runs, what needs you, what merged today and what is next. With no `--project`, the command takes the project of the working folder. When no project has that folder, it shows all projects and the global pause. |
| `oversire autopilot --all [--json]` | Show all projects that have an Autopilot switch, and the global pause. |
| `oversire autopilot on [--project P] [--slots N] [--epic E \| --keys K,K...] [--plans auto\|review] [--dry-run]` | Turn autopilot on. It plans (only an item with no spec), ships, merges to main and closes the ready items of the map order, in N slots (1 to 4). It never pushes. `--epic` or `--keys` limit the items. `--plans auto` lets a plan that passes its review go on to Ship; `review` stops it for you. `--dry-run` prints the order, the runbooks, the merge rule, the stop rules and the forecast, and changes nothing. When an agent turns autopilot on, a question waits for you, unless the project lets agents do it: the command then waits for your answer, for at most 10 min. The question stays after that. |
| `oversire autopilot off [--project P]` | Turn autopilot off. No new item starts. The running steps finish. The order and the pins stay. |
| `oversire autopilot pause 1h\|4h\|1d\|until 09:00\|until tomorrow\|until mon [--project P]` | Pause the new starts of a project until a time: 1 h to 72 h, 1 d to 7 d, a clock time (`until HH:MM`; a time that passed is tomorrow), `until tomorrow` (09:00) or a weekday (`until mon` to `until sun`, 09:00). The running steps finish. Autopilot comes back at the time. |
| `oversire autopilot resume [--project P]` | End the pause of a project now. A global pause stays. |
| `oversire autopilot pause --all 1h\|4h\|1d\|until 09:00\|until tomorrow\|until mon` | Pause the new starts of all projects until a time. The switches stay, so autopilot comes back at the time. |
| `oversire autopilot resume --all` | End the global pause now. A project with its own pause stays paused. |
| `oversire autopilot skip KEY` | Autopilot no longer follows the item, until the next turn on. A running step goes on. |
| `oversire autopilot answer yes\|no\|always [--project P]` | Answer the agent that asks to turn autopilot on. `always` also lets agents turn it on with no question. An agent cannot run it. |
| `oversire autopilot agents on\|off [--project P]` | Let agents turn autopilot on for the project with no question. |
| `oversire autopilot log [--project P] [--since T] [--json]` | Show the autopilot event rows of a project, and the rows of the global pause, oldest first. `--since T` is `today` (the default), `Nh`, `Nd` or `YYYY-MM-DD`. It reads `GET /v1/events/rows`. |
| `oversire plan ls [--json]` | List the open Planner changes: the ID and the numbered lines of each. |
| `oversire plan accept ID [--drop N,...]` | Apply a Planner change. `--drop` gives the numbers of the lines to leave out. |
| `oversire plan dismiss ID` | Dismiss a Planner change. |
| `oversire area scan [PROJECT]` | Read the imports of the repo of a project, or of each project, and propose code areas to the Planner. Needs a cloud account. |
| `oversire project north-star --project P [--set TEXT]` | Show the north star of a project, or set it. |
| `oversire project statuses\|labels\|people [P] [--project P]` | List the statuses (name, group, category, id), the labels or the tracker members of a project. `people` marks you with `(you)`. A tracker without labels answers "<Tracker> has no labels." |
| `oversire project labels [P] --add NAME [--color #RRGGBB]` | Make a label in the tracker project. It prints the id. The default color is `#3B82F6`. `--color` needs `--add`. |
| `oversire project refresh [P] [--project P]` | Load the project from the tracker again. |
| `oversire project create KEY --name N`, `project archive KEY [--undo]` | Make a project of the tickets of OverSire, or take it out of the lists. |
| `oversire project statuses [P] --add NAME --group G` | Make a status. G is `backlog`, `unstarted`, `started`, `completed` or `cancelled`. |
| `oversire project review [P] [--project P] [--mode auto\|local\|pr] [--base REPO=BRANCH]... [--merge squash\|merge\|rebase] [--ship-merge on\|off] [--cleanup on\|off]` | Show or set the review mode of a project. With no flag it prints the setting, the mode in use, the mode that the daemon detects, the merge method, the ship and cleanup switches and the base of each repo. A flag sets the value. `--base REPO=` clears the base of a repo. The daemon runs it. See "Pull request mode". |
| `oversire project links [P] [--project P] [--add X]... [--remove X]... [--set X,Y\|--none] [--root DIR\|none] [--branch T\|none]` | Show or set the Links card of a project: the GitHub links (an org or `owner/repo`), the workspace folder and the branch name template. With no flag it prints the card and the repos of the workspace folder that no link covers. `--set` replaces all links, `--none` removes all. The value `none` clears `--root` and `--branch`. A bad link is a usage error. The daemon runs it and saves the change in its settings. |
| `oversire project artifacts [P] [--to mac\|claude:<name>\|none]` | Show or set where the new artifacts of a project go: This Mac (the default) or a defined account of Claude (`claude:<name>`, see `/ui/settings/accounts`). With no flag it prints the target and its title. `--to` changes the target; `none` goes back to This Mac. The old artifacts stay where they are: run `oversire artifact move --project P --to T` to move them. A bad target is a usage error. The daemon runs it. |
| `oversire project settings [P] [--name N] [--description-file F\|-] [--lead ID\|none] [--default-assignee ID\|none] [--patch-file F\|-]` | Change the settings of a project in its tracker. A missing flag keeps the value. `none` clears the lead or the default assignee. `--patch-file` takes a JSON object with the keys of `ProjectSettingsPatch` (also `logo`, `visibility`, `features` and `newLabels`). A flag wins over the file. The tracker must allow the change. |
| `oversire project runbooks [P] [--plan ID\|default] [--ship ID\|default] [--no-spec plan\|hold] [--agent A\|default]` | Show or set the runbooks of a project: the runbook that plans an item (`--plan`), the runbook that ships it (`--ship`), what happens to an item with no spec (`--no-spec`: `plan` plans it first, `hold` holds it) and the agent of one session (`--agent`). With no flag it prints the four values. `default` goes back to the default of OverSire. The daemon runs it and saves the change at once. |
| `oversire project sessions [P] [--open-in tab\|workspace] [--agent A\|default] [--model M\|default]` | Show or set where the sessions of a project open, and with which agent and model. `tab` (the default): each session is a pane of the tab of its epic, else of its parent item, in the main workspace, and the code goes to the group `.wt/<key>`. `workspace`: an own Orca workspace for each item. With no flag it prints the setting, the workspace, the group, the agent and the model. `--agent` sets the agent of the sessions: an agent name, or `orca:<id>` for an agent kind of Orca, for example `orca:opencode`. `--model` sets its model; `default` clears a value. The daemon runs it and saves the change in its settings. |
| `oversire intake create --project P --title T [--body-file F\|-] [--priority X]` | Make an intake item. It prints the key. A tracker without intake answers "<Tracker> has no intake." The poll row `intake.created` names the agent. |
| `oversire intake list [--project P] [--status pending\|snoozed\|all] [--detail] [--limit N]` | List the intake items with their keys. `--status all` means pending and snoozed. `--detail` adds the body and the labels to the JSON. |
| `oversire intake show <KEY> [--project P]` | Show one intake item with its body. `<KEY>` is the key of the work item, a number with `--project`, or an intake id with `--project`. |
| `oversire intake accept\|decline <KEY> [--comment-file F\|-]` | Accept or decline the item. A comment goes on the work item first. A failed comment stops the triage. The row `intake.accepted` or `intake.declined` names the agent. |
| `oversire intake accept <KEY> --queue` | Set the start label of the settings on the item, then accept it. The work queue takes it. With no start label, the command refuses. |
| `oversire intake snooze <KEY> --until YYYY-MM-DD \| --days N [--comment-file F\|-]` | Snooze the item. `--until` means 09:00 local time on that day. A past or bad date is a usage error. |
| `oversire intake duplicate <KEY> --of KEEP [--comment-file F\|-]` | Close the item as a duplicate of `KEEP`. |
| `oversire intake edit <KEY> [--title T] [--body-file F\|-] [--priority X] [--parent KEY\|none] [--blocks\|--blocked-by\|--relates-to\|--duplicate-of OTHER] [--comment-file F\|-]` | Change the item and keep it in the intake. |
| `oversire intake enhance <ID\|KEY> [--project P]` | Start the Enhance agent for one intake item or item. An agent can run it. `ID` needs `--project`. |
| `oversire intake enhance <ID\|KEY> --show` | Show the result of the last Enhance run and the changes that `intake apply` can write. |
| `oversire intake apply <ID\|KEY> [--skip F]... [--accept] [--queue]` | Write the result: the description with the original text, the priority, the labels and the relations. F is an id of `--show`. `--accept` also accepts an intake item; `--queue` also sets the start label. With nothing to write and no accept, it discards the result. An agent cannot run it. |
| `oversire intake triage-all <PROJECT>` | Start an Enhance session for each pending intake item of the project. |
| `oversire intake delete <KEY>` | Delete the intake item and its work item. A person or an agent runs it. |
| `oversire snap add FILE\|- [--basket ID] [--project P]` | Put a PNG or a JPEG into the open basket of the project on the home. Snap basket keeps screenshots there until you send them. The web page `/ui/snap` shows and edits them. |
| `oversire snap ls`, `snap show ID`, `snap export ID DIR` | List the baskets, print one with the text of its ticket, or write its pictures with their crops and boxes. |
| `oversire snap set ID --file F\|-`, `snap rm ID` | Replace the project, the notes, the crops and the boxes of a basket, or remove it. |
| `oversire snap send ID [--to intake\|agent\|item\|session] [--key K] [--session S]` | Make an intake item, make one and start an agent, add the basket to an item, or type it into a session. With no `--to`, the send mode of the settings (`snap.sendMode`). Only a person sends to an agent or a session. A sent basket stays for `snap.keepDays` days. |
| `oversire people list [--project P] [--json]` | List the people: NAME, LOGIN, SOURCES, MACHINES and ID. Without `--project` the list has all projects, the code host collaborators and the owners of the machines. The email is only in `--json`. |
| `oversire people show <ID> [--json]` | Show one person from the id of `people list`, with the email. |
| `oversire insights [--json]` | Show the counters of Home and Insights: runs, CI pass rate of 7 days, PRs, reviews, your items and the session hours of the week. |
| `oversire ai status [--json]` | Show the AI engine of the home daemon: which engine is on, why one waits, and the tasks and tokens of today. |
| `oversire ai clis [--refresh] [--json]` | List the agent CLIs of the home machine. Only Claude Code can do a short AI job: it runs with its tools off. |
| `oversire ai test [--engine api-key\|local-cli] [--json]` | Send a short call to an AI engine. A pass turns the engine on and tells the daemon to trust the address of the AI service. A person only. |
| `oversire ai key set` and `oversire ai key rm` `[--json]` | Keep or delete the API key of the AI service on this machine. `set` reads the key from stdin, never from an argument. A person only. |
| `oversire cloud status [--json]` | Show the OverSire Cloud state that the home machine holds: on or off, the connection, the hub health and devices, and the state sync. It does not call the cloud. It runs on the home machine. |
| `oversire cloud login [--url URL] [--open] [--json]` | Connect the home machine to OverSire Cloud, also on Linux. The pairing code, or a device token, comes on stdin, never in an argument: a terminal gets a prompt with no echo, and a hint to sign in at `<URL>/console`. The command refuses a code in the arguments (exit 2). With no `--url`, it uses the URL that `cloud status` shows. There is no default URL, so a machine with no URL needs `--url` (exit 2). `--open` opens the console in the browser. The daemon pairs, checks the token, registers the machine, and only then saves the token in the secret store. A failure saves nothing and shows its reason. When the call times out, the daemon can still end the login: run `oversire cloud status`. A person only, on the home machine: an agent and a client machine get a refusal. |
| `oversire cloud logout [--json]` | Delete the device token of the home machine, which then polls. The webhooks and the other machines stay. It asks no confirm. A person only. |
| `oversire cloud on` and `oversire cloud off` `[--json]` | Turn the live updates from the cloud on or off. `on` needs a login. A call that does not change the value writes no event row. A person only. |
| `oversire cloud hooks [--json]` | Show the webhook of each repo and Plane workspace that you follow: `live`, `waiting` (no delivery yet), `pollingOnly` (no admin access, or a tracker with no webhooks), `error` or `unknown`. The home machine asks GitHub and Plane, and keeps the answer for 60 s. |
| `oversire cloud hooks repair [TARGET...] [--json]` | Make or repair webhooks. A `TARGET` is `owner/repo` or a workspace. With no `TARGET` it repairs each webhook that is not live. A person only, on the home machine. |
| `oversire cloud retention HOURS [--json]` | Set how many hours the cloud keeps the events, 1 to 720. A person or an agent runs it. |
| `oversire accounts [--json]` | List the vendor accounts (`vendorAccount.list`), the cloud connection of this Mac (`cloud.status`) and the defined agent accounts (`GET /v1/agent-accounts`) in one table: `KIND` (`vendor`, `cloud`, `agent`), `ACCOUNT`, `PROVIDER`, `STATE` and `DETAIL`. A Mac with no cloud URL shows `cloud` with the state `loggedOut`. It only reads: it checks no account and shows no secret. When a part fails, the other rows print, one line for each failed part goes to stderr, and the exit code is 1. `--json` prints `{"accounts":[...],"errors":{}}`, and `errors` names each failed part (`vendor`, `cloud`, `agent`). Exit 3 when no daemon answers. An agent may run it. |
| `oversire artifact new [--name N] [--title T] [--kind page\|canvas\|doc\|design-system] [--no-system] [--ticket KEY]... [--project P] [--json]` | Make a new artifact and print `Created <name> (<id>).`, then its draft folder (`Draft: <path>`) and its link (`Link: <url>`). `--kind` makes the daemon write the starter files of that kind into the draft: a page (`index.html` with one headline to replace, and `house.css`), a canvas (`trebi.json`, an empty `canvas.json`, and `house.css`), a doc (`trebi.json` and `doc.md`) or a design system (`README.md`, `tokens.json`, `tokens.css` and the preview `index.html`). The title goes into each starter. Without `--kind` the draft is empty. A page or a canvas gets the default design system of the daemon (`ds/<name>/` in the draft, and `designSystems` in the `canvas.json` of a canvas) when there is one; `--no-system` leaves the draft without it. Write the files into the draft folder, on the machine of the daemon. The link shows the newest state and changes in place while the agent writes; an empty draft gets a waiting page. A put of the draft makes the first version. From a Claude Code or OpenCode session, the artifact links to that session, as `put` does. An unknown kind is a usage error. A paired CLI cannot run it: the daemon makes the folder. An agent may run it. |
| `oversire artifact guide [design\|canvas\|page\|doc\|system\|all]` | Print the craft guide of a topic: `design` (the rules of text, type, color, controls, motion and sizes, and the kind of each artifact: a UI preview is a canvas), `canvas` (the shape of `canvas.json` with `is_interactive`, the way to write a board, and the rules of a UI preview), `page` or `doc` (the fences of the library), or `system` (how to write a design system, and how to use one in a page or a canvas). With no topic it prints `design`; `all` prints each topic in that order. The guide is in the binary, so the command needs no daemon. An unknown topic is a usage error (exit 2) that lists the topics. An agent runs `guide design` before the first page of a session, `guide canvas` for a canvas, and `guide system` when the draft holds `ds/`. |
| `oversire artifact system ls [--json]` | List the design systems of the daemon: the artifacts of the kind `design-system`, in the table of `artifact ls`. `--json` prints `ArtifactsPage`. |
| `oversire artifact system default [<id\|name>\|none] [--json]` | With no positional, print the default design system of the daemon: `Default design system: <id>.` or `No default design system.` An id or a name makes it the default: each new page and canvas gets it, unless `new --no-system`. The system must have one saved version (409 else). `none` clears the default. `--json` prints `ArtifactSettings`. The setting is on the daemon: a paired CLI changes the setting of the paired machine. |
| `oversire artifact system install <system> <id\|name> [--json]` | Install the latest version of the design system `<system>` into the draft of the page or the canvas `<id\|name>`: the daemon copies `README.md`, `tokens.json` and `tokens.css` into `ds/<name>/` of the draft, and adds the system to `designSystems` of a canvas. A draft holds 8 systems at most (400 for a 9th). 409: the system has no saved version, or the artifact is not a page or a canvas. Prints `Installed <system> into <name>.` `--json` prints the row. The install writes into a draft on the machine of the daemon: a paired CLI cannot run it. An agent may run it. |
| `oversire artifact put [<id\|name>] <dir> [--name N] [--title T] [--ticket KEY]... [--project P] [--to mac\|claude\|claude:<name>] [--json]` | Store the folder `dir` of this machine as a new version of the artifact that `<id\|name>` names, else a new artifact, then publish it. With no `<dir>`, `<id\|name>` names an artifact that has a draft: the draft folder becomes the new version. An artifact has its own id (`login-flow-7k2q`) and a name that is unique on the daemon. `--name` defaults to the name of the folder, in lower case with hyphens; a taken name gets `-2`, `-3`, ... `--ticket` links the artifact to zero or more tickets; a ticket is optional. `--to` picks the target; without it the daemon takes the target of the existing copy, the project setting, or This Mac. A put with no change makes no version: the answer has `unchanged: true` and `version` is the newest version, and the command prints `No change: <name> stays at v<n>.`. The session of the agent comes only from `--session` or `$CLAUDE_CODE_SESSION_ID`. From a Claude Code or OpenCode session, the command also links the artifact to that session when the artifact has no link, or its link is broken. It then prints `Linked to this session.` on stderr. A live or queued link to another session stays. The command prints `Linked to another session: <harness> “<title>” (<state>). To take it, run: oversire artifact session <id> --here`. The command prints one line on stderr (`Saved ui-preview v3 of ACME-142. Target: Claude · btd.`) and the `next` object on stdout; `--json` prints the whole answer. The check of the bundle can give warnings. The command prints each one on stderr as `Warning: <text>`. The warnings do not stop the save. To This Mac, `next.link` is the stable link of the artifact, so it does not expire. To a Claude account, `next` is the MCP call that the agent makes (`publish_with_mcp`, with the files and the `then` command), or `waiting` when no Claude session runs the put. Exit 0: published (`done`) or ready for the MCP publish. Exit 4: saved but not published (`refused`, `waiting` or `wrong_account`; the reason is on stderr). Exit 2: usage. Exit 3: no daemon. A paired CLI cannot run it: the daemon reads the folder. An agent may run it. The old form stays: `put <KEY> <dir>` means `put <dir> --ticket KEY --name <the base of dir>`. |
| `oversire artifact snapshot <id\|name> [--json]` | Save the newest state of the draft as a version with the label `snapshot`. Comment mode in the browser uses the same route to freeze a view. The author is the agent, or `you` for a person. The daemon publishes nothing: the copies stay on their versions. Prints `Saved ui-preview v5 (snapshot).`, or `No change: ui-preview stays at v4.` when the draft is the newest version (then no version is made and no event is written). `--json` prints `ArtifactAnswer`. 400: the artifact has no draft, the draft waits for its first edit, or the draft is not a bundle. Exit 2 for a refusal; exit 3 when no daemon answers. An agent may run it. |
| `oversire artifact ls [<id\|name>] [--ticket KEY]... [--project P] [--state S] [--limit N] [--all] [--machine M] [--json]` | List the artifacts, newest first, as a table: `ID`, `NAME`, `TICKETS`, `TARGET`, `STATE`, `VERSION`, `UPDATED`. With no filter the daemon gives the 20 newest; `--limit` caps the list (1 to 500). With an id or a name, the versions too: `VERSION`, `AT`, `BY`, `FILES`, `BYTES`, `TIER`, `LABEL`, `LOCAL` (`LABEL` is `snapshot` for a version that a snapshot made, else `-`), a `DRAFT` line with the files, the bytes and the last change of the draft, and a `SESSION` line with the state of the link to an agent session, its session and the reason, when the artifact has a link. `--json` prints the page or the detail. Exit 3 when no daemon answers. The old form stays: `ls <KEY> [<name>]` means `ls --ticket KEY`, or `ls <name>`. `--all` adds the artifacts of the other machines of the group and a `MACHINE` column (`GET /v1/artifacts?all=1`, only the home does it; a member has 5 s, and one that does not answer gets a line on stderr). `--machine M` reads one artifact of the machine `M`. `publish`, `move`, `shared`, `session` and `share` take `--machine M` too: the home passes the call to that daemon (`?machine=`), and it answers 403 to a write of an agent. |
| `oversire artifact open <id\|name> [--local\|--live]` | Open the published copy in the browser: for This Mac that is the stable link of the artifact. `--local` opens the stable This Mac link, which shows the newest state; `--live` is an alias of `--local`. Exit 1 when the artifact has no link. |
| `oversire artifact publish <id\|name> [--json]` | Publish the latest version again to its target. The same output and exit codes as `put`. To a Claude account it makes a new offer with no session: the copy waits, and the next Claude session gets it from `pending`. |
| `oversire artifact move --project P [--json] --to T` or `oversire artifact move <id\|name> --to T` | Move each artifact of a project, or one artifact, to another target: the daemon publishes the latest version again there (This Mac at once, `claude:<name>` as an offer that waits for the next Claude session), writes the link of the new target on the ticket, and keeps the old copies. A page that the new target cannot serve stays on its old target: the line says `kept` with the reason. Prints one line for each artifact (`moved` or `kept: <reason>`) then a count. Exit 0 when each artifact moved; exit 4 when at least one is kept; exit 2 for a bad target or a bare `claude` (a move has no session to name the account). |
| `oversire artifact link <id\|name> --claude <slug\|url> --version <v> [--account <org>] [--bundle] [--json]` | Report the publish that the agent of a Claude session made on claude.ai, with the command that `put` gave in `then`. `--claude` is the slug of the claude.ai artifact or its URL; `--version` is the version that the agent published (`v3` or `3`). `--account` names the Claude account that published; `--bundle` says that the agent published one bundle file of a static copy. The session comes only from `--session` or `$CLAUDE_CODE_SESSION_ID`. Prints `Linked ui-preview v3 of ACME-142: <url>`. Exit 4 when the session runs another account than the target (`wrong_account`); exit 2 when no offer waits or the version is not the one of the offer. An agent may run it. |
| `oversire artifact pending [--json]` | List the artifacts whose Claude copy waits for this session: `ID`, `NAME`, `ACCOUNT`, `NEXT`, the ones that the session can publish first. `--json` prints `ArtifactPending`. The offers are on the daemon of this Mac, so a paired CLI cannot read them. An agent may run it. |
| `oversire artifact pull <link> [--ticket KEY]... [--name N] [--dir D] [--json]` | Import a claude.ai page into an artifact. Without `--dir` the daemon answers `read_with_mcp`: the claude-artifacts MCP call that reads the page (`tool`, `slug` and `save_to`, the empty inbox folder `<data>/artifacts/inbox/pull-<slug>/` of this Mac where the agent saves each file of the page) and `then`, the pull that imports them. With `--dir` the daemon checks the folder (a plain HTML page, tier A, only), stores it as a new version of the artifact, records the Claude page as its published copy (`unchecked: true` when the session named no account), writes the link on the tickets and removes the inbox folder. `--ticket` is optional; `--name` defaults to the slug of the page. The session comes only from `--session` or `$CLAUDE_CODE_SESSION_ID`. From a Claude Code or OpenCode session, the command also links the artifact to that session, as `put` does. Prints `Pulled flow v1 of ACME-142. Target: Claude · btd.` and the `next` object. Exit 0 for `read_with_mcp` and `done`; exit 4 for `refused`; exit 2 for a bad link, key, name or folder. An agent may run it. |
| `oversire artifact export <id\|name> [--format pdf\|png\|html\|md\|docx] [--version N\|--draft] [--board PATH] [--paper letter\|a4] [-o FILE] [--json]` | Save the artifact as a file. `--format` is `pdf`, `png`, `html`, `md` or `docx`; the default is the first format of its kind: a doc gives `pdf`, `docx`, `md` and `html`; a page, a canvas or a React page gives `pdf`, `png` and `html` (a page that needs a host gives `pdf` and `png`). `--version` takes one saved version and `--draft` the draft folder; with neither, the latest version. `--board` is one board of a canvas, for `png` (else each board goes into one zip); `--paper` is `letter` (the default) or `a4`, for a pdf. The file goes to `-o`, else to the current folder under the name of the export (`<name>-v<n>.<format>`, or `<name>-draft.<format>`); `-o -` writes the bytes to stdout. `--json` prints `{file, bytes, format}`. PDF and PNG need Chrome or Chromium on the machine of the daemon, which makes one file at a time. Each export writes `artifact.exported`. Exit 2 for a bad flag, format or board; exit 4 for no browser or an export that runs (503). An agent may run it. |
| `oversire artifact shared <id\|name> [--json]` | Mark the Claude page of the artifact as shared: a person confirms the share in claude.ai first, then runs this. The daemon answers 403 to an agent. `--json` prints the row. |
| `oversire artifact share new <id\|name> [--version N] [--label L] [--reuse] [--json]` | Make a read-only share link of the artifact on the tailnet of this Mac and print it. `--version` takes one saved version; the default follows the latest. `--label` names the share. `--reuse` gives the active share of the same scope and version in place of a new one. `--json` prints the share. Each new share writes `artifact.share_created`. Exit 2 when the artifact has no version ("Save a version first") or the version is unknown; exit 4 when the scope is off (503): the tailnet when Tailscale is off on this Mac. |
| `oversire artifact share ls <id\|name> [--json]` | List the share links of the artifact with the revoked ones: id, scope, version, state and link, with the count. `--json` prints `{shares, scopes}`, each scope with `available` and `reason`. |
| `oversire artifact share revoke <id\|name> <share> [--json]` | End the share link `<share>`; the link stops at the next load. `--json` prints the share with `revokedAt`. Each revoke writes `artifact.share_revoked`. `share` is not the Claude page mark of `shared`. |
| `oversire artifact tickets <id\|name> [--add KEY]... [--remove KEY]... [--json]` | Link the artifact to tickets (`--add`) or remove the links (`--remove`). A removed ticket keeps its tracker link: OverSire has no unlink. `--json` prints the row. Exit 2 with no flag. |
| `oversire artifact comment ls <id\|name> [--state pending\|open\|addressed\|resolved] [--version N] [--in vN] [--json]` | List the comments of the artifact as a table: `ID`, `STATE`, `VERSION`, `ANCHOR`, `PLACE`, `AUTHOR`, `TEXT`, with each reply under its thread. `VERSION` is the version where the thread starts (`from v3`). `ANCHOR` says where the anchor of the thread is in the version of `--in`: `same`, `changed (text)`, `not in v5`, `checking` (a script builds the place, or the daemon has no row), or `later` (the thread starts after that version). `--in` takes `v5` or `5`; with no `--in`, it is the latest version. `TEXT` is the first line of the text. `--state` keeps one state and `--version` the threads that start at one saved version; the two flags combine. With no comment the command prints `No comments.` `--json` prints `{comments: [Comment], batches?: [Batch]}` of the trebi-artifacts library; each root has `match`. Exit 2 for an unknown state or version; exit 3 when no daemon answers. |
| `oversire artifact comment add <id\|name> --oid O "<text>" [--version N] [--json]` | Add a comment on the element with the data-oid `O` of a saved version (`--version`; the default is the latest). `--board B` puts the comment on the board `B` of a canvas, in place of `--oid`. An agent writes an open comment. A person writes a pending comment: Submit on the page sends it. Prints `Added c16 (open) on ui-preview-7k2q v4.` `--json` prints the comment. Writes `artifact.comment.added`. Exit 2 when the artifact has no version, or the version or the board is unknown; exit 3 when no daemon answers. |
| `oversire artifact comment reply <c> "<text>" [--addressed vN] [--json]` | Answer the thread `<c>` as the agent. The answer shows in the tray of the page with no reload. `--addressed vN` says that version `N` has the change: the thread becomes `addressed`. Prints `Answered c12 with c15 (addressed in v5).` `--json` prints the reply. Writes `artifact.comment.replied`. Exit 1 when the thread is pending or resolved, or the comment or the version is unknown; exit 3 when no daemon answers. An agent may run it. |
| `oversire artifact comment resolve <c> [--json]` | End the thread `<c>`. Only a person resolves a thread: the daemon answers 403 to an agent, and the command exits 1 with the reason. Prints `Resolved c12 on ui-preview-7k2q v4.` `--json` prints the comment. Writes `artifact.comment.resolved`. Exit 1 when the thread is pending or resolved, or `<c>` is a reply or is unknown; exit 3 when no daemon answers. |
| `oversire artifact feedback wait <id\|name> [--timeout 2h] [--session S] [--json]` | Wait for a batch of comments on the artifact, then print its message. Without `--session`, the session is the agent session that runs the command. When the wait takes a batch, the artifact links to that session. The daemon holds each call for 25 s, so the command calls it again until the timeout (2 h; 24 h at most). A daemon that does not answer gets new tries for a minute. At the end of the timeout, the command prints `No feedback on <id\|name> in <timeout>.` and exits 5. The message holds the text of the comments, the command to read more and the command to answer each comment. `--json` prints `ArtifactFeedbackPage`. Exit 2 for a bad timeout; exit 3 when no daemon answers. An agent may run it. Run it in the background. |
| `oversire artifact feedback show [<batch> \| --open] [--crops] [--json]` | Print the message of one batch, or of each batch that has open comments (`--open`, oldest first), with a blank line between two. With no open batch, the command prints `No open feedback.` `--crops` also gets the crop of each comment of the batch: it writes the PNG to `<temp>/oversire-crops/<batch>/<comment>.png` and prints `<comment> <path>`. A crop in the queue prints `<comment> crop in the queue; run the command again`. A comment with no crop prints `<comment> no crop: <reason>`. The command only reads. `--json` prints `ArtifactFeedbackPage`. Exit 2 for a batch with `--open`, or for neither; exit 1 when the batch is unknown; exit 3 when no daemon answers. An agent may run it. |

| `oversire artifact session <id\|name> [--here \| --set S \| --clear] [--json]` | Show the link of the artifact to one agent session, or change it. With no flag, the command prints `SESSION <state> · <harness> “<title>”` and the reason when the link is not live, then the closed links (`LINKED AT`, `UNTIL`, `BY`, `CAUSE`, `VERSION`, `SESSION`), then the running sessions that a person can pick (`ID`, `HARNESS`, `TITLE`, `FOLDER`). The states are `Linked · live` (the session is at rest, and the daemon can type into it), `Linked · queued` (the session works or waits, or the daemon cannot type into it: a batch goes in at its next turn), `Link broken` (the session ended or failed, or the daemon does not see it) and `Not linked`. `--here` links the artifact to the agent session that runs the command. Run it to take an artifact of another session, or an artifact whose link is broken. `--set S` links the session of an id of the session book, or of a harness session id. `--clear` removes the link. The same session again changes nothing. `--json` prints `ArtifactSessionPage` `{artifact, link, history, sessions}`. Only Claude Code and OpenCode sessions link. Exit 2: two flags, no `<id\|name>`, `--here` out of an agent session, or another harness. Exit 1: a session that ended, or that the daemon does not see (the message of the daemon). Exit 3: no daemon. An agent may run it. |
| `oversire alerts show [--json]` | Show the cloud alerts: the status line, the plan, the settings, the reporter and the channels with masked URLs. The home machine calls the cloud. Cloud alerts are in the paid plans. |
| `oversire alerts set [--on\|--off] [--after MIN] [--for permission,question,plan,turnQuestion,verifyQueue] [--text on\|off]` | Change the cloud alert settings. Give only the fields to change. MIN is 1 to 1440. `--text on` puts the question text or the command in the alert. A person or an agent runs it. |
| `oversire alerts channel add --kind discord --name NAME` | Add an alert channel. The webhook URL comes on stdin (`pbpaste \| oversire alerts channel add --kind discord --name NAME`). A terminal gets one line with no echo. A URL in an argument is a usage error (exit 2). A human runs it. |
| `oversire alerts channel test <id> \| --kind discord` | Send a test message to a channel, or with `--kind` to the webhook URL on stdin before the add. The cloud does not keep that URL. A human runs it. |
| `oversire alerts channel remove <id>` | Remove an alert channel. The cloud deletes its sealed URL. A human runs it. |
| `oversire alerts history [--days N] [--json]` | List the alerts of the last N days (1 to 7, default 7), newest first, with the reason for each alert that did not go out. |
| `oversire limits ...`, `oversire secrets ...` | Old names of `oversire agent account limits ...` and `oversire agent secret ...`. They print the new name on stderr, then run it. They go away two releases after OVERSIRE-885. |
| `oversire agent ls [--json]` | List the agents: name, harness, account, model, effort, mode, machines and live sessions. |
| `oversire agent show NAME [--json]` | Show one agent: the account, the start command (derived or saved), the machines, and the env keys with their origin (`account`, `all agents`, `agent`) and kind (`plain`, `secret, set`, `secret, missing`). It never prints a value. |
| `oversire agent set NAME [--harness H] [--account ID\|--no-account] [--model M] [--effort E] [--mode ask\|plan\|acceptEdits\|skip] [--flag F]... [--no-flags] [--command T\|--no-command] [--runs-on M,M\|--any-machine] [--env KEY=VALUE]... [--env-secret KEY]... [--unset-env KEY]...` | Make an agent, or change the given fields of one (it reads the agent, changes it, writes it with its `updatedAt`, and tries again once on 409). `--flag` adds a flag; `--no-flags` removes the flags first. `--model ""` clears a value. An agent session may run it. A secret value is set with `agent secret set`. |
| `oversire agent rm NAME` | Remove an agent. A person only. |
| `oversire agent test NAME [--json]` | Run one short turn with the env of the agent and its account. Exit 1 when the test fails. |
| `oversire agent account ls [--json]` | List the defined accounts: harness, provider, login, secret (`set on DATE`, `missing`, `none`), agents and the level of the linked observed account. |
| `oversire agent account show ID [--json]` | Show an account and the env that a session gets. A secret row shows `«secret on home»`. ID is the full id (`claude:btd`) or the name after the colon when one account has it (exit 2 when two do). |
| `oversire agent account set ID [--provider P] [--login subscription\|oauth\|api_key] [--secret-key KEY] [--base-url URL] [--region R] [--model ALIAS=MODEL]... [--env KEY=VALUE]... [--env-secret KEY]... [--unset-env KEY]... [--machines M,M\|--all-machines] [--label TEXT]` | Make an account, or change the given fields of one. A new account needs the full id; the harness is the part before the colon, the provider follows the harness, and the login is `subscription`. `--model opus=` removes the alias `opus`. An agent session may run it. |
| `oversire agent account rm ID` | Remove an account that no agent uses (409 and the agent names otherwise). A person only. |
| `oversire agent account check ID [--machine M] [--json]` | Read the limits of the account with its env and secrets in the child env. Exit 1 when it fails. |
| `oversire agent account import [--from PATH]... [--dry-run] [--agents] [--name SCRIPT=ID]... [--agent-name SCRIPT=NAME]... [--json]` | Read the wrapper scripts of this Mac and make accounts from them. A wrapper script is a short `sh`, `bash` or `zsh` file (at most 64 KB) with `export KEY='value'` lines and a last line `exec claude "$@"` (or `codex`). A script with an `if`, a `$(...)`, a pipe or a `source` is skipped with a reason. Without `--from`, it reads the programs of the agent commands and each file in `~/.local/bin`. The secret values go to the home daemon (`account/<id>/<KEY>`). `--dry-run` shows the plan: script, account, provider, login, secret key, the host of the base URL, the model aliases, the plain env keys and the agent. It never shows a value. Two scripts with the same secret make one account. An agent whose command runs the script gets the account, and its command goes back to the derived command. `--agents` also makes an agent for each script (`--agent-name` sets the name; the default is the script name). The import does not change or delete a script; it names the scripts that still hold a secret. A person only: an agent session may use `--dry-run`. Exit 1 when a script fails. |
| `oversire agent account limits [ACCOUNT] [--refresh] [--json]` | Show the agent accounts of the group: the level (`▲ Warn`, `◆ High`, `■ Reached`, `ok`, `unknown`), the harness, the plan, the short id, the machines, "acknowledged", and one line for each window with the use, the reset time and "full in ~N". `--refresh` reads each machine now (time limit 40 s). `--json` prints the page. ACCOUNT filters the list: a defined account shows its linked accounts. Exit 1 on a member that is not home (it prints "mini is home"), 3 when no daemon answers. |
| `oversire agent account limits ack [ACCOUNT] [--window W] [--undo] [--harness H] [--session ID]` | Acknowledge the level of an account until its window resets or goes higher. ACCOUNT is the full id, its last 4 or more characters, or the secret `scope/agent/KEY`. No account: all accounts. With `--window`, only the level that shows now. `--undo` removes the acknowledges. An agent session (`CLAUDE_CODE_SESSION_ID`, `CODEX_THREAD_ID` or `OPENCODE_SESSION_ID`, or `--harness` and `--session`) acknowledges as the agent. Exit 2 when ACCOUNT matches two accounts. |
| `oversire agent account limits levels [--warn N] [--high N]` | Show or set Warn at (1 to 98) and High at (2 to 99), in percent, for the whole group. Warn at is below High at, else exit 2. The change applies at once. |
| `oversire agent usage [NAME] [--item KEY \| --epic KEY \| --project P] [--by agent\|phase\|model\|item\|day\|session] [--since D] [--until D] [--cost] [--list] [--json]` | Show the tokens of all agents, or of the agent NAME. Default `--by agent`, and `phase` with NAME. See "Usage totals". |
| `oversire agent account usage [ACCOUNT] [--item KEY \| --epic KEY \| --project P] [--by account\|agent\|model\|phase\|day] [--since D] [--until D] [--cost] [--list] [--json]` | Show the tokens of all agent accounts, or of one. ACCOUNT is a defined account (`claude:personal`), an observed account (the full id, its last 4 or more characters, or the secret `scope/agent/KEY`) or `unknown`. Default `--by account`, and `agent` with ACCOUNT. |
| `oversire agent account price ACCOUNT [--subscription FEE [--period monthly\|yearly] [--renews DAY\|MM-DD] [--weigh CARD] \| --card CARD [--discount PCT] \| --none] [--json]` | Show or set the price of an account. No flag shows the pricing, the period, the tokens, the list value and the cost. For a subscription it also shows the math: list value, fee, factor and the item with the most work. `--subscription` keeps the period, the renew day and the weigh card that the account has, unless a flag changes them. `--renews` is a day (1 to 31) for a monthly fee and `MM-DD` for a yearly fee. `--discount` is for `--card` only. ACCOUNT can be `<harness>:login` (for example `claude:login`): the Mac login, the usage of the sessions with no account. A bare `login` is an error of usage. An agent session may run it. |
| `oversire agent prices ls [--json]` | Show two tables, the accounts and the Mac logins (pricing, period, tokens, list value, estimated cost, and the fee divided by the list value; a row with no price shows its value at the reference card and `not priced`) and the rate cards (models, dates, discount, accounts), then a line for each model with tokens in the last 30 days and no price on any card. |
| `oversire agent prices show CARD [--at DATE] [--json]` | Show the row with the latest date of each model of a card, or the rows in force on `--at`, and the list of dates. |
| `oversire agent prices set CARD MODEL [--input N] [--output N] [--write-5m N] [--write-1h N] [--cache-read N] [--from DATE] [--note TEXT]` | Change one row, or add one. Each N is USD for each 1M tokens. Without `--from`, it changes the row with the latest date of the model; a new model goes to the latest date of the card (today for an empty card). With `--from`, it uses the row of that date, or adds one. A new row needs all five prices (exit 2). It tries once more after a 409. An agent session may run it. |
| `oversire agent prices rm CARD MODEL [--from DATE]` | Remove all rows of a model, or the row of one date. Exit 1 when no row matches. |
| `oversire agent prices import CARD FILE\|-` | Replace the rows of a card with a `RateCard` JSON file (`-` reads stdin). It checks the card first (exit 1). The `id` in the file is absent or CARD (exit 2). A card that does not exist is made. |
| `oversire agent prices export CARD` | Print the card as JSON, with no `updatedBy`. `export` then `import` gives the same card. |
| `oversire agent prices card add CARD --name TEXT [--provider P] [--discount PCT] [--copy CARD2]` | Make a card, empty or a copy of CARD2. Exit 1 when the card exists. |
| `oversire agent prices card set CARD [--name TEXT] [--provider P] [--discount PCT\|none] [--base MODEL]` | Change the fields of a card. |
| `oversire agent prices card rm CARD` | Remove a card that no account uses (exit 1 and the account names otherwise). `anthropic-api` goes back to the built-in rows. A person only. |
| `oversire agent secret ls [--agent A\|--account ID] [--json]` | List the secrets on the home daemon: agent or account, scope, key and set time. It never shows a value. `--account ID` lists the secrets of a defined account. |
| `oversire agent secret set KEY (--agent A [--scope S]\|--account ID)` | Set a secret. The value comes on stdin, never in an argument. A terminal gets one line with no echo. The scope is `shared` (default) or the scope of one machine. The agent `*` is the env of all agents. `--account ID` sets a secret of a defined account (`/v1/agent-secrets/account/<id>/<KEY>`). A person only. |
| `oversire agent secret rm KEY (--agent A [--scope S]\|--account ID)` | Remove a secret. A person only. |
| `oversire approvals show [--local] [--json]` | Show the auto-approve rules, the always-ask groups, the Keep going settings and the usage limit resume settings, each with its value and its revision. `--local` reads the copy on this machine and needs no daemon. Exit 3 when no daemon answers. |
| `oversire approvals set auto on\|off` | Turn auto-approve on or off. It is off on a new install. The change goes to home and reaches each daemon in 30 s. |
| `oversire approvals set rule worktree-bash\|worktree-edits\|tests-builds\|all-bash on\|off` | Turn one preset rule on or off. |
| `oversire approvals set ask push\|deploy\|merge\|delete-work\|system\|secrets on\|off` | Turn one always-ask group on or off. A group that is on always waits for the user. |
| `oversire approvals set keep-going on\|off` | Turn Keep going on or off. |
| `oversire approvals set answer-after now\|2m\|5m\|10m` | Set the delay before Keep going sends its reply. |
| `oversire approvals set reply "<text>"` | Set the reply of Keep going: one line of 1 to 500 characters. |
| `oversire approvals set stop-after 1\|3\|5\|none` | Set the number of Keep going replies in a row. `none`: no limit. |
| `oversire approvals set limit-resume on\|off` | Turn auto-resume after a usage limit on or off. |
| `oversire approvals set limit-wait 30s\|1m\|5m` | Set the wait after the reset time. |
| `oversire approvals set limit-text "<text>"` | Set the message that resumes a limited session: one line of 1 to 500 characters. |
| `oversire approvals set limit-cap 1\|3\|5` | Set the resumes in a row after a usage limit. |
| `oversire approvals recent [--since today\|24h] [--limit N] [--json]` | List the counts of automatic decisions and the latest rows (`approval.allowed`, `approval.held`, `keepgoing.answered`, `keepgoing.skipped`), newest first. N is 1 to 50. |
| `oversire approvals check [--cwd DIR] [--tool Bash\|Edit\|Write\|MultiEdit\|NotebookEdit] [--json] -- "<command or path>"` | Run the check of the hook on one tool call with the local settings, and print the verdict, the rule or group, and the reason. It makes no call and needs no daemon. `--cwd` defaults to this folder. |
| `oversire pace [ACCOUNT] [--json]` | Show the pace of each agent account of the group (OVERSIRE-1144): the state (`● On pace`, `▲ Ahead`, `‖ At reserve`, `○ Off`, `? Not read`, `? Read failed`), the harness, the plan, the short id, the machines, and one line for each window with the use, the pace line, the reset time, when it is on pace again and when it reaches the reserve. The pace line is the part of the window that automatic work may use by now: (100% − reserve) × time gone ÷ window length. The last line counts the accounts on which new automatic starts wait. ACCOUNT filters the list as `oversire agent account limits` does. `--json` prints the page. Exit 1 on a member that is not home, 3 when no daemon answers. |
| `oversire pace set [--account A] [--reserve] KIND=N... [--margin N] [--at-reserve park\|hold] [--wake pace\|reset] [--for runs,autopilot,delegated]` | Change the settings. KIND is `5h`, `week` or `month`, and N is 0 to 90: the reserve that automatic work keeps for you. The pairs can stand after `--reserve` or alone. `--margin` is 0 to 20 points: a window is ahead only when its use is over the line by more than the margin. `--at-reserve` is `park` (phase 2 parks the workers at the reserve) or `hold` (only new starts wait). `--wake` is `pace` or `reset`. `--for` lists the works that pacing holds; a work that is not listed is free. With `--account A`, only `--reserve` is allowed: the account keeps its own reserve. Exit 2 for a bad value. It tries once more after a 409. |
| `oversire pace on\|off [--account A]` | Turn pacing on or off for all accounts, or for one account. `on` for an account removes its own setting: it follows the settings again. |
| `oversire pace gate [--account ID] [--json]` | Ask the pace at a safe point (OVERSIRE-1147). A worker that OverSire started runs it after a commit and before a test run. The answer is `go`, `go, slow` (start no test or build run and no subagent) or `park`. Exit 0: go. Exit 4: park: end the turn with the result PARKED. `--account ID` names the account when the daemon cannot know it. `--json` prints the answer. When no daemon answers, or the daemon has no gate, the answer is go. Exit 2 for a bad use. |
| `oversire pace wait [--session ID] [--timeout 8m] [--json]` | Block until the pace says go to the conductor of parked subagents (OVERSIRE-1148). A subagent that got `park` ends its turn with the result PARKED; the conductor runs this command, then continues each subagent of the list by its id with the prompt of the line. `--session ID` is the session id of the conductor (default: the session id of the env; with no id, each parked subagent counts). The answer is `go` with a `continue` line for each subagent to continue and a `needs you` line for a subagent that did no work after the continues of the pace, or `wait` with the wake time. Exit 0: go. Exit 3: the timeout, after the wait line. `--json` prints the answer. Exit 2 for a bad use, 3 when no daemon answers. |
| `oversire groom show [PROJECT] [--json]` | Show the projects. With a project, show the review, what a run reads, the session and the Groom to undo. |
| `oversire groom start <PROJECT> --dry-run` | Show what a run reads. Start no run. |
| `oversire groom apply <PROJECT> --lines F\|- [--json]` | Write lines of a review. F holds a JSON array of lines: `.review.result.proposals` of `groom show --json`. An agent cannot run it. |
| `oversire groom start <PROJECT> [--intake-only] [--label L] [--stale-days N \| --no-stale] [--json]` | Start a Groom: an agent reads the pending intake items and the todo items, and proposes a cleanup. It changes nothing. The daemon saves the review, and the user selects the lines on the Groom page. |
| `oversire groom ask-again <PROJECT> [--json]` | The agent of the last review checks its lines again. |
| `oversire groom undo <PROJECT> [--json]` | Put back the items that the last Groom of the project changed. The Groom comments stay. It names the items that changed after Groom and stay as they are. |
| `oversire groom last [PROJECT] [--json]` | Show the projects with a Groom to undo or with a review that waits. With a project, show the items that changed after its Groom. The daemon keeps the old values in `core.db`. |
| `oversire activity list [--project P] [--unread] [--limit N] [--json]` | List the tracker activity, newest first: AT, KEY, ACTOR and TEXT. A star marks an unread row. N is 1 to 200; the default is 30. |
| `oversire item list [--project P] [--epic E] [--group G[,G]] [--mine] [--label L] [--text T] [--created-since DATE] [--updated-since D] [--limit N] [--offset N]` | List items as a table: KEY, STATUS, ASSIGNEES, TITLE. It lists the loaded items: each open item and the newest closed ones. With `--project` of an OverSire project, or with `--updated-since`, it also lists all closed items of OverSire projects, the newest first. `--offset` gives the next page. DUE and EST columns show when an item has them. `--created-since` keeps the items made on that day (YYYY-MM-DD) or later. It drops an item with no creation time. `--group` takes `todo`, `progress`, `review`, `blocked` or `done`, separated by commas. `--mine` keeps your items. `--epic` lists only the members of an epic (the short ID, id or title), also the closed ones. With `--json`, each row then also has `doneAt`, `blockedBy` and `blocks`. |
| `oversire item search <text> [--project P] [--limit N]` | Search the items of the trackers. It also finds items that the daemon has not read. It prints KEY, STATUS and TITLE. |
| `oversire item show <KEY>... [--project P] [--json]` | Print items and their comments as Markdown. `--project` lets you give only the number. `--json` prints the item object of `item.get`; with more keys, `{items, missing}`. Exit 1: a key has no item. An OverSire item opens also when it is old or archived. A call with one key also reads an item of a linked tracker that is not loaded. A call with more keys does not. The daemon answers: it reads the comments from the tracker. It gives the revision when the tracker has one. It also takes the old address of a moved ticket, as `item context` does. See "Work reads". |
| `oversire item history <KEY> [--limit N]` | Print the timeline of an item, oldest first: time, actor and change. `--limit` keeps the newest N entries. The tracker must have a timeline. |
| `oversire item create --project P --title T [--body-file F\|-] [--status S] [--priority X] [--parent KEY] [--label L]... [--epic E] [--worktree DIR\|here] [--share-parent-group] [--make-group]` | Make an item. It prints the key, then the worktree lines: `Worktree: .wt/acme-9 on mbp`, `Branch:` and `Review in:` (the parent). The daemon binds each new item to a worktree folder, by default `.wt/{key}`. `--worktree here` binds the working folder. `--share-parent-group` puts a sub-item in the group of its parent. `--make-group` makes the folder on this Mac. Status, priority and label names map to ids in the daemon. |
| `oversire item bind <KEY> [--worktree DIR\|here] [--share-parent-group]` | Bind an item to a worktree folder. The review of the item then reads that folder, also when it is outside `.wt/`. |
| `oversire item edit <KEY> [--title T] [--body-file F\|-] [--start DATE] [--due DATE] [--estimate E] [--revision N]` | Change the title, the Markdown description, the start day, the due day or the estimate. A DATE is YYYY-MM-DD. `none` removes a value. A bad date exits with code 2. The tracker must support dates or estimates. With `--revision`, the write fails when the title or the description changed after that revision. |
| `oversire item status <KEY>... <status> [--force] [--sub-items]` | Set the status. The status is an id, a name, or `todo`, `progress`, `review`, `blocked` or `done`. `--force` closes a parent that has open sub-items. `--sub-items` sets the open sub-items at all levels to the same status. |
| `oversire item start <KEY>...`, `done <KEY>... [--force] [--sub-items]`, `reopen <KEY>` | Set the item in progress and assign it to you, set it to done, or move it back to in progress. With more keys, `status`, `start` and `done` send one batch and print what each call did. |
| `oversire item assign <KEY> --me \| PERSON... \| --none` | `--me` adds you and keeps the others. A person is an id, a name or `me`. A list replaces the assignees. `--none` removes all. |
| `oversire item priority <KEY> <name>` | Set the priority. |
| `oversire item label <KEY> --add\|--remove\|--set NAME... \| --none` | Add labels, remove labels, set exactly these labels, or remove all. A name is a label name or id. An unknown name gives the list of the labels. |
| `oversire item areas <KEY> AREA... \| --none` | Set the code areas of the item. An area has 1 to 32 lower-case letters, digits or hyphens. An item has at most 6 areas. The queue does not start two items with the same area at a time. |
| `oversire item comment <KEY> --body-file F\|-` | Add a Markdown comment. |
| `oversire item relate <KEY> (--blocks\|--blocked-by\|--relates-to\|--duplicate-of OTHER)... [--remove]` | Add or remove relations. A flag can come many times, and the kinds can mix. More than one relation goes as one batch. |
| `oversire item parent <KEY> <PARENT\|none>` | Set the parent, or remove it with `none`. |
| `oversire item link <KEY> <URL> [--title T]` | Add a web link. The URL is http or https. |
| `oversire item attach <KEY> <FILE>... [--name N]` | Upload files of at most 100 MB each, for a linked tracker 10 MB. `--name` goes with one file. |
| `oversire item batch [FILE\|-] [--id ID] [--dry-run] [--json]` | Make many changes of items, epics and intake in one call. See "Batches". |
| `oversire item attachment ls KEY...`, `get KEY ID --out FILE`, `rm KEY ID` | List the files of an item, save one, or remove one. Plane and Big Timer do not remove a file. |
| `oversire item comments KEY...`, `comment edit KEY ID --body-file F\|-`, `comment rm KEY ID` | List the comments with their ids, change one, or remove one. |
| `oversire item links KEY...`, `unlink KEY URL` | List the web links, or remove one. |
| `oversire item archive KEY... [--undo]` | Take items out of the lists, or bring them back. An item with a live session stays. |
| `oversire item delete KEY...`, `restore KEY...` | Delete items, or bring them back in 30 days. An item with sub-items or with a live session stays. An agent needs the approval for a delete. |
| `oversire item context <KEY> [--json]` | Show all that OverSire knows about an item: sub-items, relations, areas, branch, PRs, runs, sessions, questions and the queue state. It prints JSON. The daemon answers. |
| `oversire item usage <KEY> [--tree] [--by phase\|agent\|model\|session\|day] [--since D] [--until D] [--cost] [--list] [--json]` | Show the tokens of an item. Default `--by phase`. `--tree` adds the sub-items. See "Usage totals". |
| `oversire item time <KEY> [--tree] [--wall] [--spans] [--agent main\|ID] [--since T] [--until T] [--json]` | Show the agent time of an item: model, machine, remote, you and tools, the phases, the agents, the waits on you, the commands and the longest spans. `--tree` adds the sub-items (or the items of an epic) with one row for each item. `--wall` adds the wall time. `--spans` lists the spans. See "Agent time". |
| `oversire item time tie <KEY> --session S [--agent main\|ID] [--since T] [--until T] [--json]` | Agent time: tie time by hand. Tie the time of a session, or of one agent of it, to an item. `--session` takes the id or its first 8 or more characters. With no bound, the window is the full session. See "Manual ties". |
| `oversire item time untie --session S [--agent main\|ID] [--since T] [--until T] [--json]` | Agent time: remove a manual tie. The inferred rules tie the time again. |
| `oversire item time untied [--project P] [--repo R] [--days N] [--limit N] [--json]` | Agent time: list the sessions with the most untied time, the largest first. |
| `oversire item favorite <KEY> [--off]` | Add the item to Favorites, or remove it with `--off`. |
| `oversire item read <KEY>` | Clear the unread mark of the item. A human runs it. |
| `oversire item epic <KEY> <EPIC\|none>` | Put the item in an epic (the short ID, id, key or title), or take it out with `none`. |
| `oversire item close-sub-items <KEY> [--only KEY]...` | Set the open sub-items to done, each with a comment. The parent stays open. `item done --sub-items` also closes the parent. A human runs it. |
| `oversire item send <KEY> [ID]` | Send the changes of a Plane or Big Timer item that the tracker does not have yet. With `ID` it also tries a refused change again. `--epic EPIC` in place of the key sends those of an epic. See "Unsent changes" in `docs/adding-a-provider.md`. |
| `oversire item drop-change <KEY> <ID>` | Delete a change that the tracker does not have, or that it refused. `item show` gives the ids. `--epic EPIC` in place of the key deletes a change of an epic, and `epic show` gives its ids. |
| `oversire app run <action> ['<json args>']` | Run one action of the daemon (`POST /v1/actions/{id}`), with its args as a JSON object. |
| `oversire app open [<KEY\|route>] [--on <machine>] [--json]` | The same as `oversire open`. With no page, it opens the start page. |
| `oversire app login-item [on\|off\|status]` | Open the shim at login, or show the state. The command runs the app of 2.0 or later in `/Applications` or `~/Applications`. With an older app it changes nothing and exits with 1. Exit 3: the app is not on this Mac. |
| `oversire app auto-open [on\|off]` | No command opens the app now. It exits with 1. |
| `oversire vendor ls [--json]` | List the vendor CLIs that OverSire can run (`plane-cli`, `big-timer-cli`, `gh`), with the columns `PROVIDER`, `BINARY`, `VERSION`, `SOURCE` (`oversire` or `path`), `STATE` (`ok`, `old` or `missing`), `PATH`, `ACCOUNTS` and `PROJECTS`. A line after the table tells how to fix each `old` or `missing` row. `STATE` shows a running job, for example `missing (installing)`. `SOURCE` `path (oversire 0.2.1 old)` tells that the PATH copy wins over an old OverSire copy. See "Vendor commands". |
| `oversire vendor run [--project P \| --account A] [--json] -- <command> [flags]` | Run the vendor CLI of an account with its token on the home machine. `--project` picks the tracker account of the project. `--account` is `<provider>:<id>` or `<id>`. Give exactly one. The command and its flags follow `--`. Help (`help`, `--help` or `-h`) can come first. On Plane OverSire refuses `-w` and `--workspace`, and with `--project` also `-p` and `--project`. Exit code 1 also covers a vendor exit that is not 0. |
| `oversire vendor skill <vendor> [--json]` | Print how to use the vendor CLI through OverSire: a header with the run forms, the env that OverSire sets, the refused flags and commands, the accounts, the projects and the binary, then the skill text of the vendor CLI. `<vendor>` is the `PROVIDER` of `vendor ls`: `plane`, `bigtimer` or `github`. Run it before the first `vendor run` for a vendor. |
| `oversire vendor install <vendor> [--json]` | Install the newest checked vendor CLI in `~/.config/oversire/vendors/<vendor>/<version>/`. `plane` comes from the signed Trebi catalog, `bigtimer` from its GitHub release with `checksums.txt`. Install `gh` with Homebrew. A second install of the same version changes nothing. The call waits at most 50 s. A longer install goes on, and the command exits with 1: run `oversire vendor ls` later. |
| `oversire vendor remove <vendor> [--json]` | Delete the OverSire copy of the vendor CLI. The PATH copy stays. |
| `oversire vendor account ls [--json]` | List the vendor accounts (Plane, Big Timer and GitHub, not the daemon accounts) with the columns `ACCOUNT` (`<provider>:<id>`), `PROVIDER`, `STATE` (`ok`, `failed`, `checking` or `notChecked`), `USER`, `PROJECTS` and `DETAIL` (the error of a failed check, the non-secret fields, `no token`, the live feed, which can be absent). It does not check the accounts. It shows no secret. A client Mac asks the home Mac. An agent may run it. |
| `oversire vendor account add PROVIDER [--workspace W] [--host URL] [--server URL] [--field KEY=VALUE]... [--replace] [--json]` | Add a Plane (`--workspace`, optional `--host`) or Big Timer (`--server`) account. The token comes on stdin, never in an argument: a terminal gets a prompt with no echo. The command refuses `--token`, `--api-key` and a `--field` with a secret name (exit 2). The daemon of the home machine tests the token with the vendor and then saves the account. The token goes to the Keychain on a Mac and to the secret store on Linux. A failed test saves nothing. The id comes from the provider: the workspace slug for Plane, the host of the server URL for Big Timer. An account that exists needs `--replace`, which tests and replaces its values and its token. GitHub accounts follow the repo picker: the command refuses them. A person only, on the home machine: an agent and a client Mac get a refusal. |
| `oversire vendor account check ACCOUNT [--json]` | Test the token of an account (`<provider>:<id>` or `<id>`), and keep the result for `ls`. Exit 1 with the reason when the test fails. An agent may run it. |
| `oversire vendor account rm ACCOUNT [--json]` | Remove a Plane or Big Timer account, its token, its Plane webhook and its picked projects. It asks no confirm. A person only, on the home machine. |
| `oversire data status [--json]` | Show who reads the vendor data (`daemon` or `none`), what stops the daemon, and for each account the last read, a block and an error. The daemon reads when it is ready. Exit 1 when nobody reads, 3 when no daemon answers. |
| `oversire data refresh [--project KEY] [--repo org/name] [--wait SECONDS] [--json]` | Let the daemon read again now: each project and repo, or only the named ones. `--wait` is 0 to 60 (default 30). Run it on the home machine. Exit 1 when the daemon does not poll or a read failed. |
| `oversire review ready [--key K] [--kind code\|plan] [--note <text>] [--plan <file.md>] [--title <text>] [--body-file <file.md>]` | Hand off a worktree group or a plan for review. In PR mode, it pushes each branch and opens a pull request. The agent runs it. See "Reviews". |
| `oversire review reply [--key K] <comment id> "<text>"` | Answer a review comment. The agent runs it. |
| `oversire review ls [--kind code\|plan] [--merged] [--all] [--json]` | Show the reviews of this machine. `--merged` adds the merged reviews. `--all` adds the reviews of the other machines of the group, and names each machine that does not answer. |
| `oversire review backfill [--key K] [--dry-run] [--json]` | Find the landed range of old merges on this machine. The daemon runs it at start. `--key` checks one review again. `--dry-run` writes nothing. Exit 3: no daemon. |
| `oversire review merge <KEY> [--sub-items] [--remove-group] [--ci-only] [--timeout 30m] [--session ID] [--set-done] [--machine M] [--json]` | Local mode: merge the group locally through the daemon, as the web UI does. PR mode: wait for the CI, then merge each pull request (`review.mergePR`). The `ship` agent runs it. Exit 4: conflict, or a refusal. 5: the CI failed. 6: the CI is pending at the timeout. `--set-done` comments on each merged item of a local merge and sets it to done. See "Reviews". |
| `oversire review show <KEY> [--kind code\|plan] [--json] [--machine M]` | Show the summary, the repos, the files, the comments and the rounds of a review. |
| `oversire review diff <KEY> [--repo R] [--path P] [--full] [--json] [--machine M]` | Show the diff of the changed files of a code review. `--full` shows the whole file. |
| `oversire review comment <KEY> --file F --line N --body-file F\|- [--repo R] [--from N] [--side old\|new] [--machine M]` | Add a pending comment to a code review. With one repo in the review, `--repo` is optional. For a plan, use `--kind plan --block B` in place of `--file` and `--line`. |
| `oversire review comment edit <KEY> <comment id> --body-file F\|- [--machine M]` | Change the text of a comment. |
| `oversire review comment rm <KEY> <comment id> [--kind code\|plan] [--machine M]` | Delete a comment. |
| `oversire review submit <KEY> --verdict approve\|changes [--kind code\|plan] [--body-file F\|-] [--post-to-tracker] [--machine M]` | Send the pending comments as one round (`changes`), or approve. `--body-file` is the summary of the round. A daemon of the group refuses it: only the web UI, a paired device or the home changes a review. After the round, the home writes the comment of `--post-to-tracker` to the item, and sets an approved plan to todo. |
| `oversire review fix <KEY> [--machine M]` | Send the merge conflicts of a code review to its session, as the Fix button does. |
| `oversire review unapprove <KEY> [--machine M]` | Withdraw the approval of a code review. The round stays. Exit 1: no approval, or the review is merged. |
| `oversire open <KEY\|route> [--on <machine>] [--json] [--harness H --session ID]` | Open a page where the user is (a shim, an old app or a page with the latest input), on the machine of `--on`, or else in the browser of this machine. The argument is a key, a route (`item/KEY/changes#SUB-KEY`), an `oversire://` link or a `/go/` link. See "Links". |
| `oversire worker start <KEY> (--harness H \| --agent A) [--model M] [--dir D] [--plan FILE] [--session ID] [--budget-time 3h] [--run R] [--machine M] [--root PATH]` | Start the worker session of an item on the `oversire` runtime, in place in the folder `--dir` (default `<workspace root>/.wt/<key>`), with the start key `work:<KEY>`. The prompt is the plan file and the worker contract. `--agent` is an agent of the daemon: it gives the CLI, the model, the effort and the account. `--session` is the session id of the overseer (default `$CLAUDE_CODE_SESSION_ID`, else `$CODEX_THREAD_ID`, else `$OPENCODE_SESSION_ID`). A second start for a live worker only sets the new overseer. With `--run`, the item is a ticket of a conductor run in the state `starting`: the folder defaults to the group of the run, the plan to `<Files>/prompts/<KEY>.md` and the agent to the agent of the run; the run then learns the session. With `--machine M` for another machine of the group, the worker runs there (see "Workers on another machine"): `--root PATH` names the workspace root on M, the default is the root of the run, and `--dir` is a usage error. Exit 1: the run does not list the machine. Exit 4: the pace of the account holds the start; the output says until when. See "Workers". |
| `oversire worker send <id or KEY> "<text>"` | Give a text to the worker. The turn has the origin `overseer`. |
| `oversire worker answer <id or KEY> --permission P --allow\|--deny` or `--question Q "<text>"` | Answer the open permission or question of the worker. The text goes in the first item of the question as free text. |
| `oversire worker interrupt <id or KEY>` | Stop the current turn of the worker. The session stays open. |
| `oversire worker escalate <id or KEY> ["<question>"]` | Ask the user. The question shows in "Needs you", and the answer of the user goes to the worker. With no question, the open ask of the worker shows there. |
| `oversire worker stop <id or KEY>` | End the worker session. |
| `oversire worker done --verdict done\|blocked [--note <text>] [--report-file FILE]` | The worker runs it in its group `.wt/<key>` to report the end of the work. The note has 300 characters at most. When the key is a ticket of an open run, `--report-file` is necessary: the JSON report (commits, tests, differences, shots, open points) goes to the run (`POST /v1/runs/{id}/workers/{key}/report`) and frees the slot of the ticket. The command sends the agent header, so the rows of the report name the worker. |
| `oversire worker read <id or KEY> [--reader NAME] [--limit N] [--json]` | Show the turns of a worker session since the last read of the reader, as a short fold. `--json` prints the raw turns. See "Workers". |
| `oversire worker wait (<id or KEY> \| --run R) [--reader NAME] [--timeout 8m]` | Block until the worker needs an action, then print the new turns as `worker read` does and move the cursor. With `--run`, the command waits on each session worker of the run that works or is parked: the first wake wins, and the key of the ticket comes before the turns. A worker on another machine has no record here: the command reads the run until its ticket leaves `working`, then prints the new state of the ticket. The timeout is at most 9m. Exit code 0 is a wake, 3 is the end of the timeout (it prints only the header), 2 is bad usage. After a stall wake, the output starts with a `Stalled:` line. |
| `oversire worker brief <id or KEY>` | Print the summary of a run for a new overseer: the plan, the decisions, the last report, the failed tools, the open request and the diff. It moves no cursor. |
| `oversire session ls [--machine M] [--json]` | List the sessions of the daemon (`GET /v1/sessions`). With `--machine` for another machine, the daemon asks each machine of the group (`session.list`). |
| `oversire session show <id\|KEY> [--json]` | Show one session (`GET /v1/sessions/{id}`). A KEY finds the live session of that item, else the newest one. |
| `oversire session ask <id\|KEY> "<text>" [--timeout 3m] [--write] [--json]` | Send a text and print the reply of the turn (`POST /v1/sessions/{id}/ask`). The agent answers read-only unless `--write`. The timeout is 10 min at most. |
| `oversire session turns <id\|KEY> [--after N] [--limit N] [--json]` | Show one page of the turns of a chat session (`GET /v1/sessions/{id}/turns`). |
| `oversire session watch <id\|KEY> [--view chat\|terminal] [--after N]` | Print the live stream of a session (`GET /v1/sessions/{id}/stream`, WebSocket) until Ctrl-C or the end of the session. |
| `oversire session handover <id\|KEY> --view chat\|terminal` | Move a session to the chat or the terminal view (`POST /v1/sessions/{id}/handover`). |
| `oversire session answer <id> --permission P --allow\|--deny` or `--question Q --item I ("<text>" \| --choice LABEL...) [--note N]` | Answer the open permission or question of a session of a direct order (`POST /v1/runner-sessions/{id}/permission` and `/answer`). |
| `oversire session start KEY [--root DIR] [--agent A] [--model M] [--in tab\|workspace] [--note TEXT]` | The daemon starts the session (`session.start`). `--note` goes after the prompt. `--agent` is an agent name, or `orca:<id>` for an agent kind of Orca; `--model` is the model of that start. A second start gets the live session of the item. It runs only when a human runs the command. |
| `oversire session send KEY "<text>"` | The daemon types the text into the session of the item, on the machine where it runs (`session.send`). It runs only when a human runs the command. |
| `oversire session options [--json]` | The projects, agents and machines that a new session can have, and the defaults (`session.options`). |
| `oversire session new --project P [--title T] [--agent A] [--machine M] [--intake] [--file PATH]... ["<prompt>"]` | The daemon starts a session with no item in the folder of the project (`session.new`). With `--intake`, it first makes an intake item with the prompt and the files. Without it, the files go to the machine of the session, and their size has a limit. It runs only when a human runs the command. |
| `oversire session plan KEY [KEY...] [--why TEXT]` | The daemon starts one Plan session (`session.plan`, OVERSIRE-1088) for many items of one project, in the given order (1 to 20 keys). The agent of step 1 of the Plan runbook of the project plans each item, and each plan comes to Work › Review. `--why` is one sentence in the prompt. It runs only when a human runs the command. |
| `oversire session send --id <session> [--machine M] "<text>"` | The same for a session with no item. The id is that of `oversire session ls`. The default machine is this machine. |
| `oversire session reveal KEY`, `session history KEY [--json]`, `session tail KEY [--lines N]` | The daemon runs `session.reveal`, `session.history` and `session.tail`. `reveal` shows the terminal in Orca, only on the machine of the session. |
| `oversire session keep-going <id\|KEY> [on\|off] [--json]` | Turn Keep going on or off for one session (`PUT /v1/sessions/{id}/keep-going`). With no `on` or `off`, print the state and the counts (`GET /v1/sessions/{id}`). |
| `oversire session resume <id\|KEY> [--at <HH:MM\|RFC 3339>] [--json]` | Resume a limited session now, or plan a resume at a time (`POST /v1/sessions/{id}/resume`). |
| `oversire session result approve\|ask\|hold\|blocked\|snooze KEY` | Act on the end-of-turn result of a session (`status.approve`, `ask`, `hold`, `markBlocked`, `snooze`). The home daemon runs them. |
| `oversire session refresh KEY... \| --all` | Read the sessions again with AI and write their status (`status.refresh`), also while a session works. The daemon also does this at each turn end, after your decision, and after `agents.quietMinutes` with the same screen (`aiJobs.agentChecks`). |
| `oversire needs ls [--json]` | List what waits for you: questions, gates, sessions, results, failed runs, reviews and mentions, one row for each item, the most urgent first (`GET /v1/needs`). The home daemon runs it. |
| `oversire needs snooze ID [--hours N]` | Hide one row of `needs ls` for one day, or for N hours. A new event shows again (`POST /v1/needs/snooze`). |
| `oversire notice ls\|press ID BUTTON [--text T]\|test` | The open notices of the home, a press of one button (a person only), and a test notice. See "Notices". |
| `oversire light [--json]` | The status light of the menu bar (`GET /v1/status-light`). |
| `oversire popover [--tab now\|runs\|work\|limits] [--json]` | The rows of the menu bar popover (`GET /v1/popover`). `notice press ROW BUTTON` presses the button of a row. |
| `oversire open-in finder\|terminal (KEY\|--session ID\|--artifact ID\|--logs) [--file F]` | Show a folder of this machine in the file manager or a terminal (`POST /v1/open-in`, loopback only). |
| `oversire item catch-up KEY [--recap] [--json]` | Show where the item and its sub-items stand, from the event rows: the Now line, the sub-items, the pending points, what is new since your last look, your last words and decisions, and the status of the session (`GET /v1/items/{key}/catch-up`). `--recap` asks the AI for a short text of the new rows first (`POST /v1/items/{key}/catch-up/recap`). |
| `oversire item confirm KEY ID` | Confirm one choice that an agent made alone (`POST /v1/items/{key}/catch-up/confirm`). Only a person runs it. |
| `oversire item seen KEY` | Set your last look at the item, and write the row `item.viewed` (`POST /v1/items/{key}/seen`). Only a person runs it. |
| `oversire item draft [--title T] [--body-file F\|-] [--tidy] [--key KEY] [--project P]` | With AI, draft a title, fields and project of a new item, or tidy a description. It writes nothing. |
| `oversire item image KEY ID --out FILE` | Save a picture of an item. `--intake INTAKE --project P` in place of KEY reads a picture of an intake item. |
| `oversire item list --updated-since D` | List the items that changed from D, a day or an RFC 3339 time. |
| `oversire item show KEY --full --json` | Print all parts of the item page: sub-items, comments, links, attachments, relations and picture paths. |
| `oversire project ls` | List the projects with their counts of open, in progress and blocked items. |
| `oversire ci digest [--json]` | Show the digest of the morning. |
| `oversire question ls [--all] [--json]` | List the open questions of the daemon (`GET /v1/questions`). `--all` asks all machines of the group (`question.list`), and adds the answered ones. |
| `oversire question show <id> [--json]` | Show the answer that the user gave to a question (`GET /v1/questions/{id}/given`). |
| `oversire question answer <id> ("<text>" \| --choice LABEL...) [--item I] [--note N] [--app] [--json]` | Answer an open question (`POST /v1/questions/{id}/answer`). A text that is an option label picks that option. `--app` runs `question.answer`. |
| `oversire question dismiss <id>` | Hide an open question in OverSire (`question.dismiss`). The agent still waits. |
| `oversire question hold <id> [--json]` | Stop Keep going for one question of this machine (`POST /v1/questions/{id}/hold`). The question waits for you. Exit 1 when the question has no plan that waits. |
| `oversire visor ls\|session\|workdir\|project\|harness\|status` | Show and control the agent sessions of the `oversire` runtime. See "runtime:oversire". |
| `oversire ticket skill [new\|epic\|plan\|work\|delegate\|ship\|run\|done\|groom\|sweep\|autopilot\|spec]` | Print the body of the `oversire` agent skill. See "Ticket skill". |
| `oversire ticket skill --install\|--refresh [--harness claude,codex]` | Install the skill file, or update the installed files. |
| `oversire ticket new\|work <KEY> [--session ID] [--harness H]` | Bind the agent session to a ticket. `work` prints the earlier sessions and a digest. With one key, it also gives this Orca or OverSire session the start key `work:<KEY>`, so Work in OverSire reuses it. In OpenCode, OverSire does not use `$ORCA_PANE_KEY`. The agent runs it. |
| `oversire ticket plan <KEY>... [--session ID] [--harness H]` | Bind the agent session to one ticket or a batch of at most 20. With one key it prints the earlier sessions and a digest. With more keys it prints one line for each key. With one key, it also gives this Orca or OverSire session the start key `work:<KEY>`, so Work in OverSire reuses it. In OpenCode, OverSire does not use `$ORCA_PANE_KEY`. With more keys, it gives no start key. The agent runs it. |
| `oversire ticket groom <PROJECT> [--session ID]` | Check that no Groom of the project runs on this daemon (key `groom:<PROJECT>`), and list the items of the project with a live session. It sets no key. The agent runs it. |
| `oversire ticket applied groom\|sweep --file F [--project P] [--session ID]` | Write one event row for each item that the skill changed (`groom.applied`, `sweep.applied`). The agent runs it. |
| `oversire ticket sweep [KEY...] [--project P] [--root DIR] [--stale DAYS] [--json] [--session ID]` | The facts of the started tickets: the sessions (daemon and ledger), the code review, the worktree group, the commits on the base branches, and a signal (merged, conflict, approved, ready, working, stalled, open, none). Each session has `self: true` when it is the session of the caller; the table has a `SELF` column. With no key it finds the keys of the local work. The agent runs it. |
| `oversire ticket stop <SESSION> [--session ID] [--force]` | End a daemon session (runtime `orca` or `oversire`) with a sessionStop order. It refuses a `cli` session and the session of the caller by pane, terminal, OverSire session or harness session id. `--force` overrides only the self check. |
| `oversire ticket done [KEY] [--session ID] [--harness H] [--out DIR]` | Pack the transcript of the session as gzip files for the ticket. The agent runs it. Claude and Codex transcripts. |
| `oversire update` | Install the latest release now. The running daemon does the update and restarts. Without a daemon, the command updates the binary itself. |
| `oversire help [COMMAND] [--json]` | Show the usage text, or the usage lines and the operations of a command with their args. |
| `oversire version` | Show the version. |

`digest` reads a session id (the newest transcript with that id) or the path of a transcript file.
It needs no pairing.
The defaults are `--source file`, `--earlier 12`, `--full 3` and `--max-chars 4000`.
With `--markers`, it prints `OVERSIRE-DIGEST-BEGIN`, the gzip and base64 of the JSON in lines of 76 characters, then `OVERSIRE-DIGEST-END`.
On an error with `--markers`, it prints `OVERSIRE-DIGEST-ERROR <message>` and the exit code is 1.

```bash
oversire digest --harness claude|codex --session 5b6e0f3a-1c2d-4e5f-8a9b-0c1d2e3f4a5b
oversire digest --session ~/.claude/projects/-Users-ada-app/5b6e0f3a-1c2d-4e5f-8a9b-0c1d2e3f4a5b.jsonl --markers
```

`daemon run` writes `state.json` in the config folder. `daemon status` reads it.
`daemon status --json` prints:

```json
{
  "version": "0.4.0",
  "roles": ["serve", "runner"],
  "paired": true,
  "device": "0A1B2C3D4E5F6071",
  "hub": "https://hub.example.com",
  "connected": true,
  "since": "2026-10-17T09:00:00Z",
  "lastError": "",
  "service": { "installed": true, "running": true },
  "runtimes": ["orca", "oversire"],
  "serve": { "loopback": "127.0.0.1:7690", "tailscale": "100.97.81.23:7690", "group": "3f9c0a1b2c3d4e5f", "home": "mbp" },
  "health": { "uptime": 3700, "sources": { "hooks": "live", "orca": "off", "hub": "live" } }
}
```

`serve` comes from `GET /v1/whoami` of the running daemon. Its fields are empty when the daemon does not answer.
`health` comes from `GET /v1/health`. It has the state of each source (`live`, `off` or `failed: <reason>`) and the uptime in seconds. The hooks have two more states: `broken` (a hook calls a missing binary) and `stale` (sessions of a harness ended turns, but no hook call came for 15 min). The key is missing when the daemon does not answer. The text output has the line `health:`.

## Local API

With the role `serve`, `daemon run` serves the API `/v1` of the local hub. The port is 7690. `serve.port` in `config.json` changes it.

| Listener | Address | Auth |
|---|---|---|
| Loopback | `127.0.0.1` and `[::1]` | None. The daemon gives 403 to a request with a header of a proxy, a `Host` that is not `127.0.0.1`, `[::1]` or `localhost` with the port, or a POST, PUT or DELETE that is not `application/json` (a `DELETE` of `/v1/mcp` needs none). A request of a web page also has the rules of "Browser access". |
| Tailscale | Each tailnet address (`tailscale ip`, else the interface addresses in `100.64.0.0/10` and `fd7a:115c:a1e0::/48`) | `Authorization: Bearer <group credential>`, or the session cookie of a paired browser, except `GET /v1/whoami`, the join routes and `/v1/web/session` and `/v1/web/pair`. `POST /v1/mcp` also takes an access key (see "MCP"). A bad or revoked credential gets 401. Loopback-only routes take only a `cli` credential (see below). Host-only routes get 404. |

Each route has one of four access modes:

| Access | Loopback | Tailscale |
|---|---|---|
| Public | Yes | Yes, with no credential: `GET /v1/whoami` and the join routes. |
| Member | Yes | A group credential of any kind. Else 401. |
| Loopback only | Yes | Only the credential of a paired CLI (device kind `cli`). No `Authorization` header: 404. A bad or revoked credential: 401. A valid credential of a daemon or a shim: 404. |
| Host only | Yes | Never: 404 for each caller. |

A paired CLI is an `oversire` CLI on another machine with no daemon of its own (feature `cli-clients` in `GET /v1/whoami`). It joins the group as a device of kind `cli` (`POST /v1/group/requests` or `POST /v1/group/join` with `"kind":"cli"`). It gets a credential, but no secret and no roster entry. Its name is "oversire CLI on <machine>". With its credential it has the rights of loopback on the daemon, except the host-only routes. The host-only routes stay on the machine of the daemon:

- the hook ingest `POST /v1/hooks/{harness}`;
- the access keys of the MCP server: `POST /v1/mcp-keys` and `DELETE /v1/mcp-keys/{name}`;
- the vendor accounts `GET /v1/vendor-accounts` (a new home copies them);
- the group admin routes: `POST /v1/group/devices`, `DELETE /v1/group/members/{machine}`, `DELETE /v1/group/devices/{id}`, `POST /v1/group/home`, `POST /v1/group/rotate`, `GET /v1/group/peers`, `POST /v1/group/invites`, `POST /v1/group/offers`, `GET /v1/group/requests`, `POST /v1/group/requests/{id}/approve` and `/deny`, `POST /v1/group/enter`, `POST /v1/group/ask` and `POST /v1/group/admit`.

A handler sees a paired CLI as a caller that is not on loopback. The rows of its calls have the via `cli@<machine>`. Each call with a valid credential sets the `lastSeen` of the device in the roster. The time moves in steps of 1 min, and the daemon writes `group.json` for it at most each 5 min, with no new roster version.

`GET /v1/sessions` and `GET /v1/sessions/{id}` take `?schema=3`. No schema or `2` gives a `limited` session as `done` with `error` and keeps `limit`. `3` gives the state `limited`. Any other value gets 400.

The daemon looks for the tailnet addresses again each 30 s. It never binds `0.0.0.0`. `serve.tailscale: false` stops the Tailscale listener.

`GET /v1/stream` is the live WebSocket of a page of the browser and of `oversire events tail`. The messages are in `contract/schema/stream.json`. The client sends `{"sub":[<topic>],"after":<seq>,"epoch":"<epoch>","state":true}` and the text `ping`. A topic is `item/<KEY>`, `session/<id>`, `project/<KEY>`, `machine/<name>`, `kind/<kind>`, `kind/<domain>.*` or `kind/*`. The daemon sends `hello`, then one `event` for each new row of a topic. An `event` has no summary, payload or actor. A `state` frame tells that data with no event row changed. A `gap` frame tells that the client must read its data again. A `client` frame is a message for one client: a notice or a link. A frame is a hint: the client reads the data with `GET`. A revoked credential closes the socket with code 4001.

`GET /v1/connect` is the WebSocket of the shim. It sends the frames `statusLight`, `notice`, `noticeRemoved`, `openRoute` and `group`, and it answers `ping` with `pong`. A revoked credential closes it with code 4001.

`POST /v1/web-reports` takes the failures that a page of the browser reports of itself. The body is `WebReports` in `contract/schema/web.json`. Only a browser calls it, also one with the level "Read and answer". The daemon masks each text and writes one log line for each report.

`GET /v1/traces/{trace}` gives the events and the log lines of one trace (`TracePage` in `contract/schema/logs.json`), at most 1,000 rows. As `GET /v1/logs`, it needs full access.

### Hooks and questions

The agent hooks call `oversire hook <harness>` with the event on stdin. The command posts it to `POST /v1/hooks/{harness}` and ends at once. A call that needs an answer (see below) posts first, then the command prints the answer of the daemon. In a visor session (the env has `AGENT_VISOR_SESSION` and `AGENT_VISOR_SOCKET`), the command gives the event to the visor of the session and not to the daemon, so the session book gets no second session. When that visor does not answer, the event goes to the spool of the visor. When the daemon does not answer, it writes the event to a spool file, and the daemon reads the spool each 10 s. A poll of the plugin writes no spool line, because it asks again. `GET`, `POST` and `DELETE /v1/hooks/install`, body `{"harnesses":[...]}` (loopback only), read, install and remove the hooks.

The hooks also refuse CI polls (OVERSIRE-555). The hook table has a `PreToolUse` entry with the matcher `Bash` for Claude and Codex. The hook command reads the payload first. When the shell command polls CI, the command prints a deny reply and the agent does not run the command. The reply names the `oversire ci` command that replaces it. The decision is local to the hook process. It adds no daemon call. The hook table is version 2. The daemon installs the Claude hooks again at start and each hour when their state is `outdated`: an old hook table, or a hook command that calls a missing binary (`problem: exe-missing`). Each repair writes a `hooks.repaired` row. A daemon with `OVERSIRE_DAEMON_HOME` or `OVERSIRE_RUNNER_HOME` never edits the hooks. Codex needs the trust of the user for the new entry.

| Command | Replacement |
|---|---|
| `gh run watch [RUN]` | `oversire ci wait [RUN]` |
| `gh run view RUN` | `oversire ci show RUN`. With `--log-failed`: `why RUN`. With `--log`: `logs RUN`. With `--job J`: `logs J`. With `--json`: `show RUN --json`. |
| `gh run view` (no RUN) | `oversire ci status` |
| `gh run list` | `oversire ci ls`. The flags `-b -w -L -c -s -R` map to `--branch --workflow --limit --sha --state --repo`. |
| `gh pr checks [N]` | `oversire ci status '#N'`. With `--watch`: `oversire ci wait '#N' --until all`. With `--watch --fail-fast`: `oversire ci wait '#N'`. |
| `glab ci status`, `glab ci view` | `oversire ci status [BRANCH]`. With `--live`: `oversire ci wait [BRANCH]`. |

The hook refuses every poll, also for a repo that OverSire does not track. A command with the env prefix `OVERSIRE_CI_REDIRECT=0` passes. The deny text names this prefix. A command that does not parse (an open quote) passes. The switch is `hooks.ciRedirect` in `config.json` (absent means on). Set it with `oversire hooks ci-redirect on|off`, or with `GET` and `PUT /v1/hooks/settings`, body `{"ciRedirect":true}` (loopback only). `oversire hooks status` shows it. A refused call counts in `ciRedirects` of the `turn.ended` row. The feature `ci-redirect` in `GET /v1/whoami` tells that the routes exist.

The hooks also refuse test and build commands (OVERSIRE-634). The hook has two gates in a fixed order: CI, then Verify. The first refusal wins. The Verify gate refuses `go test|build|vet`, `swift test|build`, `xcodebuild test|build|build-for-testing|test-without-building`, `cargo test|build|nextest run`, `npm|pnpm|yarn|bun test` and the scripts `test`, `build` and `check`, `npx vitest|jest|playwright test`, `vitest`, `jest`, `pytest`, and `make test|check|build`. A command with a watch flag, `--help` or `-h` passes. A command with the env prefix `OVERSIRE_VERIFY=off` passes. This escape is for humans. The deny text does not name it. Only the error text of a broken Verify (no daemon, or a broker error) names it, and tells the agent to ask the user. A line that does not parse passes. The Verify gate also refuses a `git` command that skips the git hooks: `-c core.hooksPath=...` (any value), `--no-verify` for `commit`, `push` and `merge`, and `commit -n`. The deny text tells the agent to fix the cause that the hook shows, or to ask the user. The prefix `OVERSIRE_VERIFY=off` lets such a command pass. The daemon pushes with `--no-verify` on its own, and this call does not go through the gate. The deny text for a test or build command gives the replacement `oversire verify -- <command>`, and the rest of the line (`cd`, pipes) stays. The switch is `hooks.verifyRedirect` in `config.json` (absent means on). Set it with `oversire hooks verify-redirect on|off`, or with `PUT /v1/hooks/settings`, body `{"verifyRedirect":true}` (loopback only; a missing field keeps the stored value). A refused call counts in `verifyRedirects` of the `turn.ended` row. A call that runs counts in `testsVerified` (through `oversire verify`) or `testsLocal` (without Verify). `verifyBypasses` is the part of `testsLocal` with `OVERSIRE_VERIFY=off`. `hookBypasses` counts the git commands that skip the git hooks, refused or not. A refused one does not count in `verifyRedirects`. `oversire verify stats` shows it next to the escapes. A background subagent runs after its turn ends. The daemon keeps the counts of its calls for each session and adds them to the next `turn.ended` row. When the session ends first, it writes one `turn.ended` row with these counts before `session.ended`. A `turn.ended` row that the daemon makes for a session without hooks has the field `runtime`. The feature `verify` in `GET /v1/whoami` tells that the routes exist.

OpenCode has no hook table. OverSire writes the plugin `~/.config/opencode/plugins/oversire-hook.js` (OVERSIRE-1032). Line 1 of the file is a marker, and the file holds the path of the `oversire` binary. Before each shell command, the plugin runs `oversire hook opencode` and refuses with the deny text of the CI and Verify gates. The plugin also reports the events of the session: a root session starts, a prompt, the shell and question tools before they run, each tool after it runs, a permission request, the end of a turn (`session idle`) and the end of the session. A child session sends its calls with the root `session_id` and its own `agent_id`. Orca runs OpenCode 2 as the agent `opencode2`. The plugin then calls `oversire hook opencode2`, and the sessions have that harness name. `hooks status` has no row for `opencode2`: it has no install. A file at the plugin path that OverSire did not write is never replaced (`hooks install` fails with an error). The daemon adds the OpenCode plugin by itself (reason `added` in the `hooks.repaired` row) when the folder `~/.config/opencode` exists, the Claude or Codex hooks are installed, and the user did not remove the OpenCode plugin. `oversire hooks remove` deletes the plugin file and records the harness in `hooks.removed` of `config.json`. The daemon then keeps it out, and `hooks status` shows the problem `removed`. `hooks install --harness opencode` clears the record. OpenCode loads plugins at the start of a session, so a running session needs a restart. Keep going does not answer OpenCode sessions.

OverSire also writes the OpenCode screen plugin `~/.config/opencode/plugins/oversire-hook-tui/tui.js` and adds it to the OpenCode screen config (`tui.jsonc` when it exists, else `tui.json`). The screen plugin runs in each pane's screen process, so it has that pane's `ORCA_PANE_KEY`. It sends `PaneSession` with the session id that the pane shows. OverSire books each OpenCode hook call on the pane that holds its `session_id`, not on the pane key of the shared OpenCode service. A call whose session has no pane yet waits up to 30 s for `PaneSession`; after that it books on `cli:<session>`. Calls that need an answer (`StopFailure`, `LimitPending`, `LimitResume`, `FeedbackPending`) do not wait. A one-time cleanup removes the OpenCode pane ids that old hook calls wrote, marked by `<data>/opencode-pane-ids.cleared`. `PaneSession` does not go to the visor.

`POST /v1/hooks/{harness}` answers the calls that need an answer. The hook command posts them first and prints the answer as one line of JSON. The usage limit calls of OpenCode are `StopFailure` with the provider error, `LimitPending` at the start and each 10 min, and `LimitResume` each 30 s while a session is limited. The feedback calls carry a text to a session (OVERSIRE-1141). The Claude `Stop` answers `decision` `block` with the `reason`: the agent goes on with the text. The Claude `UserPromptSubmit` answers `hookSpecificOutput.additionalContext`: the text is more context of the prompt. `FeedbackPending` of the OpenCode plugin comes each 30 s while a root session runs, and at the end of a turn. It answers `feedback {batch, sessionId, text}`. The plugin prompts the session with the text, then sends `FeedbackSettled {batch, ok, error?}`. Each answer is a `HookAnswer`. An empty answer is `{}`. The other calls keep the local reply and post after the print. The two Claude formats come from the Claude Code hook docs. A live run did not check them yet.

omp has no hook table either. OverSire writes the extension for omp (oh-my-pi) to `~/.omp/agent/extensions/oversire-hook.ts` (OVERSIRE-1033). Before each `bash` call, the extension asks `oversire hook omp`. This is the same gate as for Claude. The gate refuses plain test, build and CI poll commands. A refused call gets the same text as in Claude. The extension allows the call when the hook fails or takes more than 5 s. The extension sends `agent_start` as a sign of life for the stale check. omp sends no session events yet, so Orca and the daemon keep the omp session rows. The daemon adds the extension when `~/.omp/agent` exists and the Claude or Codex hooks are installed. It does not add the extension again after `oversire hooks remove --harness omp`. `oversire hooks status` lists `omp` when `~/.omp/agent` exists.

The daemon finds the open questions of the agent sessions: forms and permission prompts on the Orca screen, and a turn that ends with a question. `GET /v1/questions` lists them, and `?all=1` adds the hidden and closed ones with their state. `POST /v1/questions/{id}/dismiss` hides one. `POST /v1/questions/{id}/answer` types the answer into the terminal. `GET /v1/questions/{id}/given` tells the answer that the user gave in the terminal.

`POST /v1/sessions/{id}/ask` (member access) sends a question to a session and waits for the end of its turn. The body is a `SessionAsk` `{text, timeoutSec?, readOnly?}` and the answer a `SessionAskReply` of `contract/schema/daemon.json`. With `readOnly` (the default) the daemon adds the line "Answer only. Do not change files." The daemon types the text into the Orca terminal, or gives it to an `oversire` session as a `sessionSend`. The turn ends when the session book shows the session out of `working` after the send (a `Stop` hook or a runtime report). The wait is `timeoutSec`, default 180 s, at most 600 s.

| Status | Body |
|---|---|
| 200 | `{reply, turnEndedAt, screenTail?}`. `reply` is the last agent message (at most 16000 characters). `screenTail` is the last 40 lines of the screen or transcript (at most 8000 characters). |
| 400 | `error: badRequest`. |
| 404 | `error: noSession`. |
| 409 | `error: busy`, with `screenTail`: a turn is active and the runtime takes no steering (Orca). An `oversire` session adds the text to the active turn. `error: unsupported`: the session has no input path (a `cli` session, or an Orca session with no terminal). |
| 410 | `error: gone`: the session went away during the wait. |
| 502 | `error: sendFailed`. |
| 504 | `error: timeout`, with `screenTail`. |

### Group

The machines of one user form a group. Each member keeps the roster and the group secret. A member that joins gets a group credential for the Tailscale listener. The roster syncs between members each 60 s, and at once after a `poke`. The home member keeps the shared store (see below). After two syncs with no answer, the daemon does not read from that member (for example its sessions and questions) until a sync works or the member calls.

Each member writes its CLI version into its own roster entry (`version`). A client compares the versions of the members.

The roster has the devices of kind `daemon`, `app`, `cli` and `web` (a paired browser, see "Browser access"). A join request gets 400 for `web` and for each unknown kind. `GET /v1/group` hides the `cli` devices from an `app` device or a CLI, because an old app cannot read that kind. `GET /v1/group?devices=all` gives all devices. A daemon caller always gets all devices. A merge of two rosters keeps the later `lastSeen` of a device, and a different `lastSeen` alone is no change of the roster.

Each machine of the group has one role. The home is the machine that `home` of the roster names. A worker is another member: a machine with a daemon. A client is a machine with a shim or a CLI and no daemon. `oversire group show` prints the role of each machine.

A merge of two rosters takes `name` and `cloud` from the side with the higher `version`. It takes `home` and `homeEpoch` from the side with the higher `homeEpoch`. `homeEpoch` goes up at each change of the home: `oversire group home` and a recovery. Thus an old home that was cut off does not set its stale `home` again, also when it raised its own `version` while it was away. When a pull moves the home away from a daemon, the daemon logs `<new> is the home now (epoch N). This machine is a WORKER.`

| Route | Access | What it does |
|---|---|---|
| `POST /v1/group/leave` | Member, over Tailscale | The `app` or `cli` device of the credential revokes itself. Answers `{"ok":true}`. Loopback: 404. A daemon credential: 403 (a daemon leaves through `group remove` on a member). Writes `device.revoked` with `by: "leave"`. |
| `POST /v1/group/home` | Host only | Body `{machine}`. Moves the home to that member. Only the home daemon accepts the call. Another daemon answers 409 `{"error":"Only <home> can change the home.","home":"<home>"}` and changes nothing. When `machine` is another member, the home first asks it to copy the stores (`POST /v1/group/take-home`). Then it moves the home and the automations. A member that does not answer gives 502 `<machine> does not answer. The home does not change.` A member with an older `oversire` gives 502 `<machine> runs an old oversire. Update it, then make it the home.` A failed copy gives 502 with the error of the copy. In each case the home does not change. The answer is `{ok, records, offline}`. A move writes one `group.home_changed` row (id `group:<groupId>:home:<ms>`) with `from`, `to` and `records`. A POST for the current home copies nothing and writes no row. |
| `POST /v1/group/recover-home` | Host only | Body `{from, force}`. A WORKER (a member that is not the home) makes itself the home in place of `from`, the home that is lost. The guards, in order: this daemon is a member and is not the home; the group has no cloud (409 `A group with a cloud recovers through the hub.`); `from` is the home; no address of the old home answers `GET /v1/whoami` in 5 s (409 `<from> answers. Use Make home on <from>.`); the `lastSeen` of the old home in the roster of this daemon is 15 min ago or more, or `force` is true (409 with the time that is left). Each 409 changes nothing and has `error` and `home`. Then the takers run with a limit of 20 s. The old home does not answer, so each taker gives `offline`. Then `homeEpoch` goes up. The answer is `{ok, records, silentSeconds}`. `records` is 0. The move writes one `group.home_recovered` row (id `group:<groupId>:recovered:<ms>`) with `from`, `to`, `silentSeconds`, `forced` and `records`. |
| `POST /v1/group/take-home` | Member | Internal: only the home daemon calls it, before it moves the home. The caller must be a daemon, and its machine must be the home. Each other caller gets 403. The caller copies the store, the events, the ledgers and the test maps of the old home, and answers `{ok, records, offline}`. It does not set the home: the home daemon sets it, so the roster has one writer. |

The admitting daemon writes `device.paired` (id `device:<deviceId>:paired`) when a device joins: with `by: "code"` and the actor system for a code, with `by: "approval"` and the person for an approved request. `DELETE /v1/group/devices/{id}` writes `device.revoked` (id `device:<deviceId>:revoked`) with `by: "remove"`. A paired browser writes `device.paired` with the kind `web` and its access. A change of its access writes `device.access_changed`. An access key of the MCP server writes `device.paired` and `device.revoked` with the kind `mcp`. The use of a key writes no row.

### Updates

`GET /v1/whoami` has `update`, the last self-update check: `checkedAt`, `latest`, `installed` and `error`. It is absent before the first check. `POST /v1/update` (member access) checks and installs now, and answers the same object. After an install, the daemon restarts with the new version. `POST /v1/update?hint=1` only asks for a check and answers `202 {"ok":true}` at once. An old daemon ignores the query and checks at once.

### Home store

The home member of a group without cloud keeps the synced store of the group in `<data>/core.db` (the tables `fleet_records`, `fleet_ops` and `fleet_meta`). It has the API and the rules of the cloud hub: `POST /v1/store/ops` (at most 100 ops) and `GET /v1/store/ops?after=&limit=`. Last write wins for each collection and id, by HLC. A delete is a tombstone for 30 days, and the daemon prunes each day. A client gets 400 for a write to a collection that only the hub writes. An accepted op sends `{"type":"store","head":N}`.

At its start, a daemon copies the old files `store.db`, `leases.json`, `owner.json` and `cloud-sync.json` of the data folder into `core.db` one time. After a downgrade, an older daemon writes to `store.db` again, or makes a new one. The next start of a new daemon then takes the newer records of that file, but no other old state. The old files move away later (see [Old data files](#old-data-files)).

#### State sync with the cloud

With a sign-in (`cloud login`), the home daemon syncs this store with the cloud (OVERSIRE-1258). The program that owns the automations syncs: the daemon syncs only while it holds the lease `automations`. An old app that takes the lease syncs by itself.

- Both directions: `queue-lanes`, `queue-triggers`, `queue-autopilot`, `queue-autopilot-items`, `queue-autopilot-global`, `planner-settings`, `suggestions`, `item-areas`, `area-catalog`, `area-candidates`, `changed-paths`, `pins`, `snoozes`, `notes`, `memory`, `jobs`, `agent-links`, `ignored-failures`, `ai-outputs` and `worktree-bindings`. Only from the cloud: `billing`, `work-orders`, `runners`, `runner-sessions` and `area-claims`. Each other collection stays on the home.
- A round reads from the cloud, then sends. A round runs before the automatic work starts (at most 60 s), 2 s after a change, at each `store` frame and connect of the hints, and each 5 minutes. After an error it waits 1 s to 5 min, or the time of `Retry-After`. After 401, 402 or 403 it waits one hour, or until the account changes.
- `<data>/core.db` keeps the hub, the device, the two positions and the records that the cloud refuses. It never keeps the token. Another hub or device starts at 0. The refused records go again at the next start of the daemon.
- `cloud status` shows the state (`sync`): `off`, `ok`, `offline`, `signedOut` or `plan`, the number of changes that wait, and the refused records.

The daemon keeps the `worktree-bindings` records of the store in memory (package `internal/code/binding`). Each one binds an item key to a folder on one machine. `GET /v1/worktree-bindings` gives them all, or `?key=K`, `?parent=P` (the sub-items) or `?dir=/abs/path` (the binding of this machine whose folder holds the path). A member has no home store. The home daemon sends all bindings to each member with `PUT /v1/worktree-bindings`, at each change. A member keeps them in `<data>/core.db`. A binding of the home store wins. The review engine finds the group of a key through its binding first, then through `<root>/.wt/<key>`. A bound folder that is one git worktree is a group with one repo. A sub-item in `parent` mode uses the group of its parent. `oversire review ready` in a bound folder finds the key through the binding. The runbook placeholder `{group}` gives the bound group.

`GET /v1/worktrees` gives the linked git worktrees that the git watcher found (`?changed=1`: only the worktrees with files not committed or commits not on the base branch; `?dir=/abs/path`: only the worktrees in that folder). Each row has the counts, the session in the folder, and a guess of the item: the session key or a prompt that names one key (`prompt`), then the path (`cwd`), then the branch (`branch`). The answer has no prompt text. The daemon keeps a read for 30 s. A new read runs git only on a worktree that is new, whose HEAD, index, reflog or base ref changed, or whose session changed. It also reads again up to 16 worktrees with no read in 10 min. A worktree whose folder is gone is not in the answer. The web UI shows the rows with no binding.

A member that is not home answers 409 `{"error":"<machine> is home","home":"<machine>"}`. When the group has cloud, each member answers 409 `{"error":"the cloud is home","cloud":{...}}`. `POST /v1/group/home` with this machine copies all records of the old home before it sets home. When the old home does not answer, the move goes on and the answer has `"offline":true`.

### Agent env and secrets

A `sessionStart` order (a `LaunchRequest`) can carry the env of the agent (OVERSIRE-401):

- `env`: env key to value. These are the plain values of the agent definition.
- `envSecrets`: env key to `{agent, scope}`. The value is a secret on home. `scope` is `shared` (all machines) or the name of one machine. `agent` is the agent name, or `*` for the env of all agents.

An env key matches `^[A-Za-z_][A-Za-z0-9_]*$` and has at most 200 characters. The keys `OVERSIRE_*`, `AGENT_VISOR_*` and `ORCA_PANE_KEY` are reserved. An order has at most 64 keys, and a value has at most 8192 characters. A key cannot be in `env` and in `envSecrets`. `POST /v1/orders` answers 400 to a bad key.

`GET /v1/whoami` has `features`, for example `launch-env`, `agent-secrets` and `ci`. A client sends `env` and `envSecrets` only to a daemon with the first two features.

The home daemon keeps the secret values in the Keychain (service `oversire.agent-env`, account `<scope>/<agent>/<KEY>`). The value goes to `security -i` on stdin, as base64, so quotes and new lines are safe. On Linux the store is the Secret Service, else a 0600 file for each account in `<data>/agent-secrets/`. `<data>/core.db` holds the index: the keys and their `setAt`, no value. The index also keeps the agent account id of a login token (agent-wire `TokenAccount`), never the value.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/agent-secrets` | Member: a paired device of the group, or loopback | Answers `{secrets: [{scope, agent, key, setAt}]}`. It never gives a value. |
| `PUT /v1/agent-secrets/{scope}/{agent}/{key}` | Member: a paired device of the group, or loopback | Body `{value}` with 1 to 8192 characters. Answers 200 with the index row. Writes `secret.set` with `action: "set"`. |
| `DELETE /v1/agent-secrets/{scope}/{agent}/{key}` | Member: a paired device of the group, or loopback | Removes the value and answers 204. Writes `secret.set` with `action: "removed"` when the key was there. |
| `POST /v1/agent-secrets/resolve` | Only a daemon credential of the group, over Tailscale | Body `{order?, machine, account?, refs}`. `machine` must be the machine of the credential. With `account`, `refs` can be empty. Answers `{env}` with the values. Writes `secret.resolved` with the keys only. |

- A client percent-escapes each path segment. The agent can be `*` (`%2A`). A scope or an agent name has 1 to 200 characters, and no `/` or control character.
- A daemon credential gets 403 on `GET`, `PUT` and `DELETE`. Loopback and `app` device credentials get 403 on `resolve`: no client reads a value back.
- `resolve` checks the `runsOn` list of the `agents` record of each shared agent. The agent `*` and a secret of one machine have no such check. A machine that is not on the list gets 403 `"claude cannot run on build-box. Its Runs on list is mbp, mba."`. A missing value gets 404 `"mini has no value for ANTHROPIC_AUTH_TOKEN of claude. Type it again in Settings › Agents."`.
- With `account`, home reads the `agent-accounts` record and checks its `machines` list against `machine`: 403 `"claude:zai cannot run on mini. Its machines are mbp, mba."`. The answer has the plain env of the account (`StartEnv`) and the value of each secret key at scope `account`. A missing value gives 404 `"mini has no value for ANTHROPIC_AUTH_TOKEN of claude:zai. Set it with: oversire agent secret set ANTHROPIC_AUTH_TOKEN --account claude:zai"`. An unknown account gives 404. The account env wins over a ref of the same key. `secret.resolved` has `account`. A subscription account with no secret writes no row.
- A daemon that is not home answers 409 `{"error":"<machine> is home","home":"<machine>"}`, as the home store does.
- When the home store deletes an `agents` record, home removes each `shared/<agent>/*` secret.

At a launch, the daemon checks the env keys. Then it gets the secret values: on home in process, else from `resolve` on home with the group credential. It merges the values into `env` in memory, and the order goes to the runtime with no `envSecrets`. The values do not go into the order journal, a log line, an event or an error. A failed resolve fails the order with one of these reasons:

- `mini (home) is offline. claude needs the secret ANTHROPIC_AUTH_TOKEN.`
- `mba cannot reach mini (home). A secret needs a route to home.`
- the 403 or 404 text of home, above.

An order with `definedAccount` makes the same call, with `account`, even when it has no `envSecrets`. The env that the daemon builds has this order: `env` of the order, then the env of the account, which wins on the same key. The log names the key that the account replaced, never a value. A daemon with no route to home answers `This daemon has no route to the account claude:zai.`. Each start path gives the field: the keyed sessions, the queue, Work, the runbook steps (`AgentLaunch.Apply`), the review sessions and `oversire agent test`. The `orca` runtime with no visor refuses an order with `definedAccount`. The `oversire` runtime maps `mode`: `skip` is auto, `acceptEdits` is auto edit, `plan` keeps the harness mode and adds `--permission-mode plan` (claude only; another harness refuses `plan`), and `ask` or no mode is ask. An overseer worker stays auto.

How the env gets to the agent:

- `oversire` runtime: agent-visor sets the env of the agent process (not argv). `OVERSIRE_SESSION` comes last, so the order cannot change it. agent-visor keeps the start spec, with the env, in `<data>/visor/sessions/<id>/spec.json` (0600) to restart and resume the session.
- `orca` runtime with the visor: the Orca backend writes the env into a 0700 start script that removes itself. The terminal gets only `sh <script>`, so no value is in argv or in the scrollback. The `orca` runtime with no visor refuses an order with an env.

The session book keeps the env keys (not the values) and the defined account of a session. `session.started` has `agent` (the OverSire agent name), `definedAccount` and `envKeys`. The link of a session to its observed account uses the secret of its defined account first.

### Actions

The daemon has one table of actions (OVERSIRE-1252, `ActionBook` in `internal/server`). Each entry has an id, a kind, the command words, its args and a method. The bodies are in `contract/schema/app-call.json`. The feature is `actions` in `GET /v1/whoami`. The table has the `vendor.*` actions (see "Vendor commands") the reads of items, activity, intake, projects, epics and plans (see "Work reads"), the writes of one item (see "Item writes"), the writes of epics and project facts (see "Epic and project writes"), and the writes of the intake (see "Intake writes").

| Route | Access | What it does |
|---|---|---|
| `GET /v1/actions` | member | The `ActionsPage` of the table, sorted by id. |
| `POST /v1/actions/{id}` | loopback, a paired CLI, or a member daemon that forwards the call of its CLI | Body `ActionRequest` `{args, agent?, command?}`, at most 16 MiB. Answers 200 with the `AppCallResult`. 404: the table has no such id. 409: this machine is not the home, and the call came from another machine or the action runs only on home. 503: the daemon does not own the actions, and the text tells what to do. 502, 503 and 504 can also be the answers of the home. 504: the action did not end in 60 s. |
| `PUT /v1/cloud/account` | loopback, a person only | Body `CloudHandover` `{hub, device, token, on}`: the sign-in of an old app of the home. 200 with `CloudHandoverAnswer` `{taken, signedOut}`. 409: this machine is not the home. 400: not an https URL. |

A command posts `/v1/actions/{id}`. No command opens the app. The body limit is 16 MiB. One file of at most 10 MB goes in `args` as base64 text. More files, or a larger one, go up first (see "Batches"). A tracker that lacks a feature answers `notAllowed` with "<Tracker> has no X." (for example Big Timer has no links, attachments, labels, priority or intake).

A daemon that is not the home sends the call of its machine to `POST /v1/actions/{id}` on the home, with the group credential and the headers `X-OverSire-Forwarded: 1`, `X-OverSire-Via: cli@<machine>` and `X-OverSire-Agent`. A forwarded call and the call of a paired CLI do not go on (no second hop). An action that runs only on home does not leave the machine, because its args can hold a secret. The daemon waits 95 s for the home, and the CLI waits 100 s. There is no retry, because a change must not run two times.

| Status | When | Text |
|---|---|---|
| 503 | The home does not take the connection. | `<home> (home) is offline.` |
| 503 | The home runs an old `oversire` with no such route or action. | `Update oversire on <home>.` |
| 502 | This machine has no route to the home, the name of the home does not resolve, or the home refuses the credential. | `<self> cannot reach <home> (home).` |
| 502 | The home sent an answer that is not a valid `AppCallResult`. | `<home> (home) sent an answer that is not valid.` |
| The status of the home | The home refuses the call. | `<home> (home): <text of the home>` |
| 504 | The request left and the home gave no answer in 95 s. | `<home> (home) did not answer in time.` For a read action, then "Try again.". For a change action, the text says that the change can be made already, and gives a command to check it before a retry. |

The routes of an older `oversire`, `POST /v1/app-calls` and `PUT /v1/app/settings` (loopback only), answer 503 `This oversire is older than the daemon. Run: oversire update`.

`oversire help <command>` shows the usage lines of a command and each operation of the table for it, with the args. For example `oversire help item` or `oversire help item status`. `--json` gives the `ActionsPage` of these operations.

#### MCP

An AI client connects to the daemon with MCP over HTTP (OVERSIRE-1291), or it starts the command `oversire mcp`. An agent with a terminal can use the commands: they also tell the daemon which session calls. Nothing installs MCP: each MCP server costs tokens in each chat. Settings › MCP in the web app gives the steps for each client.

| Client | How it connects | Key |
|---|---|---|
| A program on the home, or on a machine with its own daemon | `http://127.0.0.1:7690/v1/mcp`. The daemon of a member sends the call to the home. | None |
| A program on another machine of your tailnet | `http://<home>:7690/v1/mcp` | An access key |
| Claude Desktop | It starts `oversire mcp`. | None |
| claude.ai, ChatGPT | Not possible: they run on the internet. | |

```
claude mcp add --transport http oversire http://127.0.0.1:7690/v1/mcp
claude mcp add --transport http oversire http://<home>:7690/v1/mcp --header "Authorization: Bearer <key>"
```

**The command `oversire mcp`.** Claude Desktop starts only local programs. The command reads one JSON-RPC message from each line of stdin and sends it to `POST /v1/mcp` with the access of its machine: loopback, or the pair of a CLI (`oversire client pair`). A request that fails gets a JSON-RPC error with the code -32000. The command does not send a message two times.

```json
{"mcpServers": {"oversire": {"command": "/usr/local/bin/oversire", "args": ["mcp"]}}}
```

**Access keys.** A key is for one machine or client.

| Command | What it does |
|---|---|
| `oversire mcp key add NAME [--json]` | Make a key. It shows one time. |
| `oversire mcp key ls [--json]` | Show the addresses, the keys and their last use. |
| `oversire mcp key rm NAME` | Remove a key. It stops at once. |

Only a person makes or removes a key, on the home or in a paired browser with full access. An agent gets a refusal. The home keeps the SHA-256 of each key in `mcp-keys.json` (mode 0600). A key has no end time. All keys end when the home moves or its machine leaves the group.

A key opens only `POST /v1/mcp`, on the Tailscale listener and on the HTTPS address. It runs the read actions and the changes of the list `keyActions` in `internal/server/webrights.go`: items, epics, plans, the intake, the queue lanes, the labels, states and memory of a project, pull requests and CI runs. `agents.ci` and `agents.pr` still apply. A key does not run an action of a person or of the home machine, `account.check` or `conduct.preview`. It cannot change settings, accounts or agents, run a vendor command, answer a question or a permission, or approve a step. It cannot give some args, for example a worktree of a new item or a file of an attachment. `tools/list` names only what the key can run. The rows of its changes have the via `mcp@<name>`.

Text that a key writes can reach an agent: an item, the memory of a project, an item in a queue lane. With the autopilot on, a queue lane starts an agent. Give a key only to a client that you trust.

| Route | Access | What it does |
|---|---|---|
| `POST /v1/mcp` | loopback, a paired CLI, a member daemon that forwards the call of its CLI, or an access key | JSON-RPC: `initialize`, `ping`, `tools/list` and `tools/call`. A notification gets 202. A request with `Origin` or `Sec-Fetch-Site` gets 403. `GET` and `DELETE` get 405. |
| `GET /v1/mcp-keys` | member | `McpServer` (`contract/schema/mcp.json`): the addresses, the count of the tools and the keys, with no values. |
| `POST /v1/mcp-keys` | Host only, a person | Body `McpKeyNew`. 200 with `McpKeyMade`, the only answer with the value. 400: a bad name. 409: the name is in use, or this machine is not the home. |
| `DELETE /v1/mcp-keys/{name}` | Host only, a person | 404: no such key. 409: this machine is not the home. |

There is one tool for each family of ids (`item`, `ci`, `queue`). The input is `{action, input}`. `{"action": "docs"}` gives the operations of the family with their args. A call follows the rules of a command, and the caller is always an agent. Its name is the header `X-OverSire-Agent`, else the name of the client. An operation that only a person runs gives a refusal. The result is the summary and then the data as JSON, at most 24,000 bytes of data.

#### Work reads

The daemon answers `item.get`, `item.markdown`, `item.history`, `item.list`, `activity.list`, `intake.list`, `project.northStar`, `project.statuses`, `project.labels`, `project.people`, `epic.list`, `epic.show`, `epic.plan` and `epic.scope` from the data that it loaded (OVERSIRE-1259). The board loads each open item and the newest closed ones. An item of OverSire that is not loaded comes from the ticket store, with its parent and its sub-items. A call of a person or an agent for one key of a linked tracker reads an item that is not loaded, one time. `item.get` and `item.markdown` take `keys` in place of `key`, at most 200: the answer is `{items, missing, more}`. `item.get`, `item.markdown`, `item.history`, `project.labels`, `project.people` and some `intake.list` calls also read the tracker. The data of a read has at most 24,000 bytes, and 256,000 bytes for `item.markdown` and `item.list` of a command.

The plans and the run scope use the relations of the items. The daemon of the home reads them in the background and keeps them in `<data>/telemetry.db` (the documents of the kind `tracker.relations`, one for each item), for 24 hours or until the item changes. The first start after an update copies `<data>/relations.json` into them one time. An `epic` read waits at most 20 s for the first 20 keys with no record. A summary tells when not all relations are loaded.

#### Item writes

The daemon runs the writes of one item (OVERSIRE-1264): `item.setStatus`, `item.setPriority`, `item.setLabels`, `item.update`, `item.edit`, `item.comment`, `item.assignMe`, `item.assign`, `item.start`, `item.reopen`, `item.closeSubItems`, `item.relate`, `item.link`, `item.attach`, `item.setAreas`, `item.favorite` and `item.markRead`. A person runs `item.closeSubItems` and `item.markRead`; an agent does not.

The daemon also makes items (`item.create`) and binds their folders (`item.bindWorktree`). It does all checks before the first write. After the item is there, a failed epic or folder does not fail the call: the summary tells it. The default folder is `.wt/{key}` of the workspace root, and the default branch is the branch template of the project (`{key}/{slug}`). Two items with their own folder do not share one. The home sends the bindings to each member.

A write runs to its end also when the caller leaves. A repeat of `item.create`, `item.comment` or `item.attach` does not write two times: it waits for the first call, or it gets the answer that no caller saw, for 10 minutes. The next read shows the write before the tracker read has it.

A status write to a parent with open sub-items gives `notAllowed`, unless `force` or `subItems` is set.

#### Epic and project writes

The daemon runs `item.setEpic`, `epic.create`, `epic.update`, `epic.close`, `epic.autoClose`, `epic.addItems`, `epic.removeItems`, `project.setNorthStar`, `project.updateSettings`, `project.addLabel` and `project.refresh` (OVERSIRE-1266). An agent can run each of them. A repeat of `epic.create`, or of an `epic.update` with a health or a note, does not write two times. When an item of `epic.addItems` or `epic.removeItems` does not move, the call stops and tells how many items moved before it. `project.refresh` waits at most 60 s for the read.

#### Batches

`item.batch` takes many calls of the table: `{id, calls: [{action, args, as?}], dryRun?}`, at most 500 calls. It holds changes of items, epics and intake, and no action that needs an approval. `"@name"` in the args of a call is what the earlier call with that `as` made. All items of a batch are in projects of one tracker account.

For a project in OverSire, all calls are made or none. For a linked tracker, the calls run one after the other. The calls before a failed call stay, and a call that uses the failed one does not run. No new call starts after 35 s: the answer has `more`, and the same batch with the same id goes on. The daemon keeps the answer of an id for 7 days, so a second send makes no change. A new item gets its default worktree binding after the changes.

`oversire item batch` reads a JSON file: a list of calls, or `{"id", "calls"}`. In the file, `bodyFile` gives a `body` from a file, and `files` of `item.attach` can be a list of paths. A path is next to the file. With no id, the id comes from the calls and the agent session.

A large file goes to the home before the call that attaches it: `PUT /v1/item-files/{sha256}`, then `item.attach` with `files: [{name, mimeType, sha256}]`. The home keeps bytes that no item uses for 24 hours.

#### Intake writes

The daemon runs `intake.create`, `intake.accept`, `intake.decline`, `intake.snooze`, `intake.merge`, `intake.edit` and `intake.delete` (OVERSIRE-1266). An agent cannot run `intake.delete`. A comment goes to the work item first: when it fails, the item stays as it is. An accepted item gets a worktree binding when the project has a workspace root. The call answers when the tracker took the change, and the daemon reads the project after that. A repeat of a call that did not get its answer does not write two times. The daemon also runs `intake.triageAll` and `enhance.start` (OVERSIRE-1287). It starts the Enhance agent with the start key `enhance:<KEY>`, one live session for each key. With the Enhance agent and "Enhance vague items" on, it also starts it for a pending intake item that is less than 24 hours old and has fewer than 25 words. It runs at most 2 Enhance sessions this way, one time for each item, and only when the daemon holds the automation lease. `core.db` holds the items that it tried.

#### Vendor commands

`vendor.list` and `vendor.skill` are reads. `vendor.run`, `vendor.install` and `vendor.remove` are changes. A member client runs none of them. `vendor.install` and `vendor.remove` run only from a CLI on the home machine.

`vendor.run` runs the vendor CLI of the account with its token in an env var, so the token never enters the shell of the agent. The daemon removes the token value from stdout and stderr. The vendor CLI has no TTY and 45 s to end. After 45 s the daemon stops it, and the result is `failed` with the partial output. The output has 1 MB at most, and the daemon marks a cut output with `truncated`. It refuses the host and token flags, the login and config commands, and the stream commands. It also refuses a missing binary or a binary older than the minVersion of the vendor. It reads `<binary> --version` once for each file. The result data is `VendorRunOutput`. A vendor exit that is not 0 still gives `ok`, with `exit` in the data. `oversire vendor run` writes the stdout and the stderr of the vendor CLI as they are, and exits with 1 when the vendor exit is not 0.

`vendor.skill` writes no event. It runs `<binary> skill` with the managed env only (no token, no host, no workspace), with the same 45 s and 1 MB limits. When the vendor has no skill command (`gh`), or the command fails, times out or gives no text, the reference part tells the agent to read the help. The result data is `VendorSkillOutput`.

`vendor.install` and `vendor.remove` (args `VendorActionArgs`, data `VendorChange`) check the SHA-256 of the archive against the signed Trebi catalog or the `checksums.txt` of the release. They unpack only the binary, check its `--version`, and move the version folder in with one rename. `vendor.run` uses the OverSire copy first, and the PATH copy only when the OverSire copy is old and the PATH copy is not. Each one writes one `vendor.installed` or `vendor.removed` event row. The copies are in `~/.config/oversire/vendors`. With `OVERSIRE_DAEMON_HOME`, the folder is `<that folder>/vendors`. On Linux, `vendor install` needs a release for the platform of the machine.

The daemon holds the accounts (see "Vendor accounts"). The projects of an account come from the project catalog.

**The owner.** The daemon of the home owns the actions when the state of the app is there (a mark in `<data>/core.db`) and no app holds the lease `automations`. Then the daemon holds the lease with the holder `daemon` and `reads=daemon`. An app that takes the lease clears the mark. An old app gives its state with `POST /v1/state-owner`, or a person runs `oversire group take-state`. A home that never had an app owns at once. A move of the home needs the state on the old home.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/state-owner` | member, on the home | `StateOwner` `{owner, text?}`. `owner` is `daemon`, `app` or `none`. `oversire status` shows `text`. |
| `POST /v1/state-owner` | the caller that can hold the lease, no agent | Gives the state to the daemon. 409 while an app holds the lease. |

The review commands in PR mode use four actions: `project.review` (a read), `project.setReview`, `review.openPR` and `review.mergePR`. `project.review` takes `{dirs, key?, project?}` and gives `ProjectReview`. `project.setReview` takes `{project, mode?, bases?, merge?, shipMerges?, cleanup?}`. `review.openPR` takes `{key, remote, folder, branch, title, body, headSha, base?}` and gives a `ReviewPR`. `review.mergePR` takes `{key, repo, number, headSha, caller?}`. It sends no merge method: the daemon uses the setting of the project.

The `vendor account` commands run the actions `vendorAccount.list` and `vendorAccount.check` (reads, so an agent may run them) and `vendorAccount.add` and `vendorAccount.remove` (settings, a person only) of the daemon (see Actions). The home daemon holds the accounts, so each works with no page open. The account form of `/ui/settings/vendors` runs the same actions. The data of `list`, `check` and `add` is `VendorAccountRow` (no token). The args of `add` are `VendorAccountAddArgs`. With `replace` or `replacing` and no token, `add` uses the stored token. `replacing` names the account that a form changes: when the new values give another id, `add` saves the new account and then removes the old one. `remove` deletes the Plane webhook, then the account and its token, then the picked projects of the account. The token is in the args of the call, and the daemon logs no args. `add` and `remove` run only on the home machine: an agent gets `notAllowed`, a paired CLI gets "runs only from a CLI on <home>" and a call from a client Mac gets "This Mac is a client". Each change writes one `account.changed` or `account.removed` event row with `scope: vendor`. A row holds no token. `check` and `ls` write no row.

The `cloud` commands run the actions `cloud.status`, `cloud.login`, `cloud.logout` and `cloud.setEnabled` of the daemon (see Actions). `oversire hub pair --account` runs `cloud.runnerCode`. The home daemon holds the sign-in: `<data>/core.db` (the URL, the device id, on or off) and the token in the secret store (service `oversire.cloud`). The sign-in is a device of the role `client`, apart from the runner or reporter pairing of `hub pair`. `cloud login`, `logout`, `on` and `off` run only on the home machine: a call from a client Mac gets "This Mac is a client", and a paired CLI gets "runs only from a CLI on <home>". `cloud login` and `cloud logout` write one `account.changed` or `account.removed` event row with `scope: cloud`. `cloud on` and `cloud off` write one `settings.changed` row with `section: cloud` when the value changes. A row holds no pairing code and no device token. `oversire accounts` runs no action of its own: it reads `vendorAccount.list`, `cloud.status` and `GET /v1/agent-accounts`.

The home daemon keeps the webhooks (`cloud.hooks`, `cloud.repairHooks`, `cloud.setRetention`, `internal/vendors/webhooks.go`). While it owns the automatic work and the live updates are on, it makes a webhook for each repo or Plane workspace that you follow after a change, and it removes the webhook of one that you left, when no other machine follows it. A change waits 5 s. It does nothing while the list is not complete: a settings file that is bad or missing, or an organization or tracker account with no list in the catalog. The stored sign-in keeps the list of the last run as `hooked`. A login to another account makes no webhook for what you follow already: `cloud login` and `cloud status` then give the number with no webhook (`missingHooks`), and `cloud hooks repair` makes them. The automatic work writes no event row. It goes to the daemon log.

At its first start with an earlier sign-in, an old app of the home gives it to the daemon with `PUT /v1/cloud/account` (internal, loopback only, person only; `CloudHandover` and `CloudHandoverAnswer` of `account.json`). The daemon does not take it when it has a sign-in, or when a person signed that device out or replaced it here (`signedOut`: the app then turns its live updates off). The first connect checks the token.

The `autopilot` commands run eleven actions of the daemon. The reads are `autopilot.get` (args `project`, or `dirs`), `autopilot.preview` and `autopilot.list`. The changes are `autopilot.set` (`on`, with `slots`, `epic`, `keys` and `plans`), `autopilot.pause` and `autopilot.pauseAll` (`for`), `autopilot.resume`, `autopilot.resumeAll`, `autopilot.skip` (`key`), `autopilot.answer` (`answer`) and `autopilot.agents` (`on`). `project` and `dirs` are as for `project.review`, with no `key`: with no `--project`, the command sends the working folder and its main checkout. The data of `get`, `set`, `pause` and `resume` is `AutopilotStatus`; of `preview` it is `AutopilotPreview`; of `list`, `pauseAll` and `resumeAll` it is `AutopilotOverview`. When an agent calls `autopilot.set`, the switch stays and the record gets the field `ask`, unless the project lets agents do it. The status shows the ask, the Queue tab of the project shows it, and a person answers with `autopilot.answer`. `oversire autopilot on` polls `autopilot.get` for at most 10 min. A person turns autopilot on at once. `autopilot.preview` changes nothing. `autopilot.pauseAll` and `autopilot.resumeAll` need no confirm. Each change writes an `autopilot.*` event row. `oversire autopilot log` reads `GET /v1/events/rows?kinds=autopilot.*` and keeps the rows of the project and the rows of the global pause.

`agent` is `<harness> <session>`. The commands take it from `--harness` and `--session`, else from `$CLAUDE_CODE_SESSION_ID` (harness `claude`), else from `$CODEX_THREAD_ID` (harness `codex`), else from `$OPENCODE_SESSION_ID` (harness `opencode`), else from `$OVERSIRE_SESSION` (harness `agent`). When both harness vars are set, Claude wins. With none of these, the agent is absent: a human ran the command.

The text output is the summary of the result, then a table for `epic list`, `epic show`, `epic plan` and `epic scope`. `item show` prints the Markdown after the summary. `--json` prints the whole `AppCallResult`, with `data` as the daemon sent it. `item show --json` prints only `data` of `item.get`, the item object. The exit code is 0 for `ok`, 1 for `failed` or `notAllowed` (and for a timeout), 2 for bad usage, and 3 when no daemon answers, the daemon is not ready (503), this machine cannot reach the home (502 and 503), or the daemon is older than the command.

### Shared settings

The daemon of the home keeps the settings that all clients share, in `settings.json` (OVERSIRE-1253, package `internal/settings`). The sections: `repos`, `ci`, `projects`, `linking`, `agents`, `aiJobs`, `sessions`, `engine`, `snap`, `notices` and `backup`. A new file starts with the defaults.

| Command | What it does |
|---|---|
| `oversire settings show [SECTION] [--json]` | Print the values of the sections (`settings.show`). `--json` also gives the hash of each section. |
| `oversire settings set SECTION KEY=VALUE... [--json]` | Change keys of one section (`settings.set`). KEY is a path, for example `ci.approve`. |
| `oversire settings patch SECTION --file F\|- [--json]` | Replace one section (`settings.patch`). It refuses when the section changed after it read it. |

An agent may change each section. It may not remove a runbook. Each change writes a `settings.changed` row. `GET /v1/settings` (member) gives the sections of the file with their hashes. A new home copies them with it.

The commands `project links`, `sessions`, `review` and `artifacts` change `projects.settings` in the daemon, and each change writes a `project.settings_changed` row. The home sends the artifact targets of the projects to each member.

### Project and repo catalog

The daemon of the home reads the projects of each tracker account and the repos of each GitHub owner, one time each day and on request (package `internal/code/catalog`). It keeps them in `catalog.json` and writes the document `code.catalog`. The web UI shows this list.

| Command | What it does |
|---|---|
| `oversire project ls --available [ACCOUNT] [--json]` | List the projects of the tracker accounts, and which are tracked (`project.available`). |
| `oversire project track\|untrack ACCOUNT/KEY` | Track a project, or stop. `ACCOUNT --all` tracks all projects of an account, also new ones. |
| `oversire project catalog-refresh [ACCOUNT]` | Read the projects again. |
| `oversire repo ls --available [OWNER] [--json]` | List the repos of the owners, and which are tracked (`repo.available`). |
| `oversire repo track\|untrack OWNER/NAME` | Track a repo, or stop. `OWNER --all` tracks all repos of an owner, also new ones. |
| `oversire repo catalog-refresh [OWNER]` | Read the owners and their repos again. |

### Vendor accounts

The home daemon owns the tracker accounts and their tokens. Each tracker account comes from `vendorAccount.add`. GitHub and GitHub Actions have one account for each owner of a picked repo or organization, and `gh` keeps the login.

A move of the home copies the accounts with `GET /v1/vendor-accounts` of the old home, with no token. The new home keeps the token of an account with the same values. `oversire group home` names each account with no token.

The tokens go to the secret store of the machine (service `oversire.vendor`, account `<provider>:<id>`), else to a 0600 file for each account in `<data>/vendor-secrets/`. `<data>/core.db` holds the tracker accounts, with no token. The daemon keeps no GitHub token.

### Events

The daemon keeps the events table in `<data>/core.db` (SQLite, OVERSIRE-377). The usage and span rows are in `<data>/telemetry.db`. A daemon moves an old `<data>/events.db` to these two files at its start (see "The two files" in `docs/events.md`). Each change in the work makes one row: agent sessions, turns, waits, prompts, git, CI, provider activity, automation. The schema is `contract/schema/event.json` and the kinds are in `contract/schema/event-kinds.json`. The home member holds the full table. Each other member keeps a local copy and sends its new rows to the home through an outbox, with backoff from 2 s to 5 min. Without a group, or with cloud, each daemon keeps its own rows.

| Route | Access | What it does |
|---|---|---|
| `POST /v1/events` | member | Body `EventAppend` (at most 500 drafts). The answer is `{accepted, head}`. A repeat `id` is a no-op. A bad draft gets 400 and no row is written. |
| `POST /v1/events/links` | member | Body `ItemLinks` (at most 2000). Sets the parent of each item and changes `parentItem` on the old rows. |
| `GET /v1/items/{key}/events?tree=1&after=&kinds=&limit=` | member | The rows of an item in seq order. `tree=1` adds the rows of its sub-items. With the key of an epic, it adds the rows of all items of the epic and of their sub-items. `kinds` is a comma list, and `git.*` takes a domain. `limit` is 1 to 1000, default 500. |
| `GET /v1/events/rows?after=&kinds=&limit=&project=&since=&newest=&before=` | member | All rows in seq order, for a home move and `oversire events ls`. `newest=1` gives the newest rows first; then `before` is the seq of the oldest row that the caller has, and `next` is the value for the next page. `kinds` is as for the item route. `project` keeps the rows of one project, with no regard to case. `since` is an RFC 3339 time: it keeps the rows from that time. A bad `since` gets 400. `trace` (6 to 32 hex characters) gives the rows of one trace, oldest first, with no next page. It goes only with `limit`. |

The daemon keeps the row and its summary. After 90 days it clears the payload and the text of a private row (`prompt.submitted`). When the daemon does not answer, `oversire ticket applied` puts the drafts in `<data>/events.spool` (JSONL). The daemon reads the spool at the start and each 10 s. `POST /v1/group/home` also copies the rows of the old home.

`GET /v1/events` (the ProviderEvent hints) keeps its last 2000 entries in `core.db`, so the feed lives through a restart.

The daemon writes these rows itself (`session.Writer`, OVERSIRE-380):

| Source | Rows |
|---|---|
| Hook calls (Claude) | `session.*`, `turn.*` with the counts of the turn (tools, files edited, tests run and failed, tool errors), `wait.*`, `prompt.submitted` (private), `context.compacted`, `subagent.ended`. The Claude hooks now include `PostToolUse` for all tools, `PreCompact` and `SubagentStop`: run `oversire hooks install` again. |
| The session book | The same session, turn and wait rows for a session with no hooks (the Orca screen, the `oversire` runtime). |
| Questions | `question.answered` when the user answers through the daemon. |
| Reviews | `review.ready`, `review.submitted`, `review.approved`, `review.unapproved`. A merge gives `git.merge` for each repository (id `git:<sha>:refs/heads/<base>`, the same id as the git watcher) and `item.shipped`. |
| Claims | `session.claimed` when `oversire ticket new\|plan\|work` sets the key of a session. |
| Runbooks | `plan.started` for each run, `runbook.step_started` and `runbook.step_ended` for each step round. |
| Git (package `internal/code/gitwatch`) | `worktree.added`, `worktree.removed`, `git.commit`, `git.rebase`, `git.reset`, `git.merge` and `git.push`, from the reflogs of the branches. No git hooks. |

The git watcher reads the repos of the runtimes and the checkouts in the folder roots of the reviews. On macOS, kqueue tells when a ref folder changes; the watcher reads 2 s later, and each minute. On other systems it reads each 2 s. A read only stats the reflog files and reads their new lines. The cursors are in `<data>/core.db`. The first read of a repository writes no rows. The id of a row is `git:<sha>:<ref>`, so a merge of the review engine and the same merge in the reflog give one row. A working session in the worktree makes an agent row. Else the row is human, with the email of the reflog line.

A row gets its item from the session key, then the `.wt/<key>/` path, then the branch, then the `Item:` trailer of a commit. The actor of a human row is the `git config --global user.email` of the machine. The queue rows (`queue.picked`, `queue.held`) come from the daemon.

### Usage capture

The daemon reads the Claude Code transcripts in `~/.claude/projects` (package `internal/usage/transcript`, OVERSIRE-877) and writes one usage row for each model message to the `usage` table of `telemetry.db`. It also reads the Codex rollout files in `~/.codex/sessions`, the omp session files in `~/.omp/agent/sessions` and the OpenCode database (read-only) through agent-wire. It reads main sessions and subagents, for Orca, `oversire` and hand-started sessions alike. A message id gives one row: the last line of the id holds the final counts. Codex, omp and OpenCode rows use the message id of the session file, with the id prefix `codex:`, `omp:` or `opencode:` (both OpenCode harnesses use `opencode:`). A sub-agent row has the root session as `session` and the sub-agent session as `subagent`. The reader holds back the last message of a file until the file is quiet for 10 min, or until `Capture.Sync` or `Capture.SyncTranscript` reads it. An `oversire` runtime session keeps its visor rows. Each row gets its item with the rules of the spans: the task of the subagent, its prompts, the ticket ledger (`<config>/tickets`), the session key, the cwd, the edited files and the main session, in that order. It gets the phase (`plan`, `specCheck`, `work`, `review`, `orchestration`, `other`) from the table in `internal/usage/transcript/phase.go`. A plan word at the start of a subagent task (`plan`, `planning`, `plans`, `design`, `spec`, `specs`, `research`, `settle`) gives `plan`, except for a subagent of type `Explore`. The first start reads the files of the last 30 days. The offsets are in `telemetry.db`, one document of the kind `usage.transcripts` for each file. The rows of a read, its spans and its offset go in one transaction. To read again, stop the daemon, delete the documents of the kinds `usage.transcripts` and `usage.capture` and start it: the store drops the repeats. A daemon with `OVERSIRE_DAEMON_HOME` does not read the transcripts.

### Usage totals

`GET /v1/usage` gives the token totals of the usage rows (`usage.TokenUsagePage`, `token-usage.json`). Home answers from its rows. A member that is not home sends the request to home with the group token and the header `X-OverSire-Forwarded`: 503 when home is offline, 502 when it has no route to home, 409 when a forwarded request reaches a member. With no group, or with a cloud home, the daemon answers from its own rows. Access: member (loopback, a paired device or a daemon of the group). The feature is `usage`.

The reads of the UI (usage, spans, time, event pages) use a pool of 8 query-only connections, so the 8 reads of the Usage tab run at the same time. The writes keep one connection. Home keeps the last 64 answers of `GET /v1/usage` for 10 min (OVERSIRE-925). A new usage row, a moved item link, a new epic row, a change of the rate cards or of the pricing, or a new link to a defined account makes them old. Two equal reads at the same time run the query one time.

| Parameter | Value |
| --- | --- |
| `by` | 0 to 2 dimensions, comma separated: `agent`, `account`, `item`, `epic`, `project`, `model`, `phase`, `day`, `session`, `subagent`, `harness`, `machine`, `scope`. No `by` gives only `total`. |
| `agent`, `account`, `item`, `epic`, `project`, `model`, `phase`, `harness`, `machine`, `session`, `scope` | A filter on one value. `agent=-` and `project=-` select the rows with none. `account=unknown` selects the rows with no account. `scope` is `main` or `subagent`. |
| `tree` | `1`: `item` also selects the sub-items. |
| `day` | `YYYY-MM-DD`, one day in `tz`. |
| `since`, `until` | RFC 3339 or `YYYY-MM-DD`. A date is the start of the day in `tz`, and a date in `until` includes that day. Default: the last 30 days. |
| `tz` | An IANA zone for `day` and for the dates. Default: the zone of home. |
| `limit` | 1 to 1000 groups. Default 200. `more` tells that groups were cut. |
| `cost` | `1` adds `cost` to `total` and to each group (see "Prices"). `list` adds `cost` at the list price of the API, for each account. Another value except `0` gives 400. |

The account of a row is `account`, else the defined account that is linked to `observedAccount`, else `observedAccount`, else `unknown`. `epic=KEY` selects the epic item, its items by the last `epic.item_added` and `epic.item_removed` rows, their sub-items at up to 4 levels (`item_links`), and the rows whose `parent_item` is one of them. Groups are sorted by total tokens, and by day with `day`. 400: a bad dimension, more than two dimensions, a bad date, zone or limit, or `tree` without `item`.

The commands print one row for each group with the columns `INPUT`, `CACHE WRITE` (5m and 1h), `CACHE READ`, `OUTPUT`, `TOTAL` and `MSGS`, and a total line. `--cost` adds `LIST` and `EST. COST` after `TOTAL`: the value at list price and the estimated cost in USD. A value with `≈` is not final (a subscription before the end of its period). A group with tokens that no card prices shows `+ N not priced` in `EST. COST`. A home with no prices prints a hint on stderr, and the table has no cost columns. `--list` adds the same columns at the list price of the API, also for an account with no price (`cost=list`). Numbers use `K`, `M` and `B`. `--since` takes `30d`, `7d`, `24h`, `2w`, `today`, a date or an RFC 3339 time. `--json` prints the page as the daemon gave it. A group with no agent shows `(no agent)`, with no account `unknown`, and with no project `Other`. `--cost` answers that prices are not set yet. Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.

### Agent time

The daemon keeps one span row for each stretch of time of an agent in the `spans` table of `telemetry.db` (`usage.AgentSpan`, `agent-span.json`). Two reads give the time of an item (OVERSIRE-919). They go to home as `GET /v1/usage` does: home answers from its rows, a member sends the read to home with the header `X-OverSire-Forwarded` (503, 502 or 409 as for usage). Access: member. The feature is `agent-time`.

| Route | Answer |
| --- | --- |
| `GET /v1/items/{key}/time?tree=&wall=&agent=&since=&until=` | `usage.AgentTimePage`: the split of the five kinds (a wait on a subagent is not counted), the phases, one lane for each agent, the item rows, Machine by command, Remote by source, the waits on you and the ten longest spans that hold no other span. |
| `GET /v1/items/{key}/spans?tree=&agent=&since=&until=&after=&limit=` | `usage.AgentSpanPage`: the spans one by one. A page holds the rows after the seq `after` (default limit 500, at most 1000) in start order. `next` is the `after` of the next page. |

| Parameter | Value |
| --- | --- |
| `tree` | `1`: also the sub-items, the items of an epic (by the last `epic.item_added` and `epic.item_removed` rows and `item_links`), the rows with `parent_item` = key, and the spans with no item of the same sessions inside the window of each session. |
| `wall` | `1`: adds `wall`, and `wallMs` and `aloneMs` to each item row. Each millisecond counts once; when n agents are at work, each gets 1/n. |
| `agent` | Empty: all agents. `main`: the main session. Another value: one subagent id. |
| `since`, `until` | RFC 3339. The segments are clipped to `[since, until)`. |

The row of a span is its item, else its parent item, else the row `""` (not tied). With `tree`, the row `""` holds only the untied spans of a session that overlap its window. The window of a session starts at the first start and stops at the last end of its spans on the tree. The agent rows of the session (actor `<harness> <session>`) on the tree extend the window. Home computes the page on each read. `oversire item time` prints the same numbers. A time with `≈` includes the run of the tool after an approval. Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.

The `tie` of a span or a usage row tells how the daemon found its item (OVERSIRE-928). The capture gives the exact ties: `task`, `prompt`, `ledger`, `session` and `worktree`. Then the home daemon ties the other spans of a session with these rules, in this order. The first rule that applies wins. Main session: `manual`, `action`, `created`, `orchestrator`, `carry`. Subagent: `manual`, `epic`, `keys`, `parent`, `action`, `created`, `orchestrator`, `carry`.

- `manual`: the last `item.time_tied` row of the session that covers the agent and the start. An `item.time_untied` row removes it.
- `epic`, `keys`: the task text of the subagent names one epic (`EPIC-<hex>`, or the last 6 or more hex digits of its id), or 2 or more keys with one common epic or parent.
- `parent`: the item of the main-session span that waits on the subagent.
- `action`: the agent item rows of the session (actor `<harness> <session>`) within 30 min of the span. More items give their common epic or parent, else the item with the most rows.
- `created`: the next `item.created` or `epic.created` of the session, when no span of another item comes between. A batch in 5 min gives its common epic or parent.
- `orchestrator`: the time from the first `epic.created` or `epic.item_added` row of the session to the last of those rows, or to its last span on the epic. It gives the epic of the nearest row.
- `carry`: the nearest tied span of the same agent, when the gap is less than 30 min. A subagent with no tied span carries from the main session.
- A number at the start of the task text (`1346: move the code`, three or more digits) wins over each tie of a subagent except `task`, `prompt` and `manual`. The ticket must be in the epic of the item that the other rules give, or have the same parent. The tie is `task`. A range such as `417-419` gives nothing.

The rules run again 5 s after new spans, new usage rows, agent item rows or manual tie rows of a session (at most 1 min after the first). A new version of the rules runs once over all stored sessions; the document `usage.retie` of `telemetry.db` keeps the version. A new version of the phase rules also runs once on home over the stored subagent rows; the same document keeps that version in `phases`. A home move also ends with a full pass. A usage row takes the item and the tie of the span with the same id, else of the shortest span of its agent that holds its time. A usage row with an exact tie changes only when its span has a different item. The exact and manual ties of a span never change, except by a number at the start of the task text. The pass skips a session whose last span ended more than 90 days ago, because the retention removed its clues. A member keeps the ties of its capture, and the pass sends no row to the outbox.

#### Manual ties

Two routes tie the time by hand and list the untied time (OVERSIRE-930). They go to home as the time routes do. A member sends the body and the header `X-OverSire-Agent` too. Access: member. The feature is `agent-time-tie`.

| Route | Answer |
| --- | --- |
| `POST /v1/spans/ties` | Body `usage.AgentSpanTieRequest` (at most 4 KB). `item` is required unless `untie`; an untie takes no item. `session` is the harness session id, or a unique prefix of 8 or more characters. `agent` is empty (all agents), `main` or a subagent id. `since` and `until` are optional, and `since` must be before `until`. Home writes `item.time_tied` or `item.time_untied` (id `tie:<session>:<at ms>`, the actor of the call) and ties the session again. Answer `usage.AgentSpanTieResult`: the full session id and the count of the spans and the usage rows that changed and are now manual (for an untie: that were manual). The item of an untie is the manual item that it removed. 400 for a bad body, a short or shared prefix, or a session that ended more than 90 days ago. 404 for a session or an agent with no span. |
| `GET /v1/spans/untied?project=&repo=&days=&limit=` | `usage.AgentUntiedPage`: the sessions with the most untied time since `days` (default 30, 1 to 365), the largest first, at most `limit` (default 20, at most 200). A span with no item and no parent item is untied. Each lane is flat with all its spans, so a tied span inside an untied span takes its time. `activeMs` counts all sessions that agree, also the ones after the limit. `project` keeps a session with tied spans of the project, or with a repo that has tied spans of it. `repo` keeps the untied spans of that repo. 400 for a bad value. |

The spans come from three sources (OVERSIRE-917, OVERSIRE-918):

- `transcript`: the session files of all four harness families through agent-wire: Claude transcripts, Codex rollouts, omp session files and the OpenCode database (model, tool, machine, remote, and the questions and plans of a tool). A Codex shell reports no daemon span. A Codex hook span from inside a sub-agent thread can stay held until it expires.
- `hook`: the waits on you that the hooks see. An approval that a rule did not allow opens a `you`/`approval` span. It ends at your answer through OverSire or Keep going, at the refusal of the call, or at the start of the approved oversire command. Else it ends at the next hook call of the same agent and has `approx`. A question at the end of a turn gives a `you`/`question` span until the next prompt. An approval and a command span wait in the document `held` of the kind `usage.capture` for the tool span that holds them, for at most one hour. Then they get the item of their session.
- `daemon`: `POST /v1/spans` (internal, loopback only, body `usage.AgentSpanReport` of at most 4 KB, answer `202 {"accepted": 1}`, 400 for a missing field or an empty `name`). In a Claude shell (`CLAUDE_CODE_SESSION_ID`), these commands report their own wait: `oversire ci wait` (`remote`/`ci`), `oversire verify` (`remote`/`verify` with the host of a run on another machine, else `machine`/`queue` for a queue of 1 s or more), the tracker calls `oversire item|epic|intake ...` (`remote`/`tracker`) and `oversire review ready|merge` (`remote`/`review`). The span goes inside the shell span of the command. A failed report changes no exit code. A Codex shell reports no span.

`turn.ended`, `subagent.ended` and `session.ended` get a `time` block (`usage.AgentTimeSplit`, ms of each kind) when their spans have time: the main session in the window of the turn, one subagent, or all agents of the session.

### Prices

Home keeps the rate cards (store collection `rate-cards`) and the pricing of each account (`agent-prices`), and it calculates the cost when a reader asks. It never stores a cost. The package is `internal/usage/prices`, the types are in `internal/usage/price_types.go`, the routes are in `internal/server/routes_prices.go`, the feature is `prices`. A member forwards each route to home, with the query. The built-in card `anthropic-api` is in the code; a record with the same id replaces it, and a delete of that record resets it. Each write sends a `price.changed` row (`target`: `card` or `account`). Money is USD, at most 6 decimals.

| Route | Access | Meaning |
| --- | --- | --- |
| `GET /v1/prices` | Member | `PricesPage`: the cards, the accounts with their cost in the period, the Mac login rows (`macLogin`, id `<harness>:login`), the price of each agent and the models with no price. A row with no price has `referenceUsd` and `referenceCard`. |
| `GET /v1/prices/cards/{card}[?at=YYYY-MM-DD]` | Member | `RateCardView`. With `at`, `inForce` holds the row of that day for each model. 400 for a bad day, 404 for no card. |
| `PUT /v1/prices/cards/{card}[?via=import]` | Member, no daemon | Body `RateCard`. The `id` in the body is absent or equal to the path (400 else). 400 for a bad card, 409 when `updatedAt` is older than the stored card. An agent may write it. `via=import` writes the action `imported`. |
| `DELETE /v1/prices/cards/{card}` | Member, no agent | 204. 409 and the account names when an account uses the card. |
| `GET /v1/agent-accounts/{id}/price` | Member | `AccountPriceView`: the pricing, the period, the tokens, the cost, and for a subscription `factor`, `weighedUsd` and `example`. The id `<harness>:login` gives the Mac login row. 404 for an account that is not defined. |
| `PUT /v1/agent-accounts/{id}/price` | Member, no daemon | Body `AccountPricing`. The `account` in the body is absent or equal to the path. 400 for a bad pricing or an unknown card, 409 when stale. An agent may write it. |

`GET /v1/usage?cost=1` adds `cost` (`UsageCost`) to the total and to each group. A subscription spreads its fee over the work of its period by list value, so its cost is `provisional` until the period ends.

The Mac login: a usage row with no defined account (no account, or an observed account with no link) belongs to `<harness>:login`. Its pricing record has that id, and the engine prices those rows with it. The name `login` is reserved: a defined account cannot be `<harness>:login`. See [docs/prices.md](docs/prices.md).

### Leases

The home member of the group keeps named leases in `<data>/core.db`, also when the group has a cloud. Only the daemon that owns the actions (see Actions), or an old app on the home machine, holds the lease `automations`. The holder runs the automatic actions (auto start, Enhance, cleanup, Plane write-back and the AI jobs). The bodies are `LeaseRequest` and `Lease` of `contract/schema/daemon.json`.

| Route | What it does |
| --- | --- |
| `POST /v1/leases/{name}` | Body `{holder, holderName, ttlSeconds}`, `ttlSeconds` 30 to 600. The route ignores `take`: an app before OVERSIRE-1019 sends it. Gets or renews the lease and answers 200 with the `Lease`. Only loopback and an `app` device credential of the home machine pass. Each other caller gets 403 `{"error":"Only the app on <home> runs the automations.","home":"<home>"}`, also when nobody holds the lease: a daemon credential, a CLI credential, an app of another machine, or a call with no caller. The route always takes the lease. Thus the app on the home machine replaces a holder from before OVERSIRE-1022 at once. Two apps on the home Mac have the same holder id, so they do not pass the lease back and forth. `epoch` increases at each new holder. |
| `DELETE /v1/leases/{name}?holder=` | Ends the lease of the holder at once and answers 204. A free or expired lease gives 204 too. Another holder gets 403. |
| `GET /v1/leases/{name}` | Answers the `Lease`. 404: nobody holds it. Each member can read the holder. `oversire group show` uses it. |

The routes need member access. A member that is not home answers 409 `{"error":"<machine> is home","home":"<machine>"}`, as the store routes do. Each new holder changes the signal `group` of the live stream. An old app renews each 30 s with a time limit of 90 s. It gives the lease back when its Mac sleeps or when it quits.

### Automations

The daemon of the home runs the automatic work while it holds the lease `automations` (package `internal/flow/automation`). Each job looks at the start, after a change of the work and each minute. A job uses only a project that the daemon read after the start of the jobs.

| Job | What it does | Switch (default) |
| --- | --- | --- |
| Parent guard | A Done parent with open sub-items that closed less than 7 days ago goes back to its last open state, with one comment. It does so one time until the item is finished, at most for 30 days. | `oversire settings set projects reopenOpenParents=false` (on) |
| Epic auto-close | An open epic with all items done goes to Done. It does so one time until an item of the epic opens, at most for 30 days. A done epic with a new open item becomes active again. | `oversire epic auto-close off --project P` (on) |
| Flaky re-run | A workflow is flaky when it failed and then passed on one commit, or passed on a later attempt. A mark holds 14 days. A new failure of attempt 1 of a flaky workflow gets one run of the failed jobs, when no agent session works on its item. It gets no AI reason. | `oversire settings set aiJobs flaky=false` (on) |
| Write-back | An open item with an agent session gets links to its pull requests and runs one time, the label `session:*`, and the OverSire block in its text. An item with a new worktree binding gets the block too. The block and the status get at most one write in 2 minutes. | `oversire settings set agents writeBack.enabled=false` (on). Parts: `writeBack.links`, `writeBack.labels`, `writeBack.block` (on) and `writeBack.moveToReview` (off) |
| Session summary | A session that ends its work gets one AI comment on its item. One item gets one comment. | `oversire settings set agents writeBack.sessionComment=false` and `oversire settings set aiJobs sessionSummary=false` (both on) |
| Binds | A worktree of a machine of the group with changes and a sure guess of its item is bound to it. A guess from a branch name alone does not count. It also binds the review folders of the sub-items and writes the parents again. | None |

Each job keeps what it did in `<data>/core.db` (the documents of the kind `flow.jobs`, one for each job: `guard`, `epics`, `flaky`, `writeback`, `held` and `pilot`). The marks of the flaky workflows are records `ci-flaky` of `ai-outputs`. It writes the memory before it writes to the tracker. A memory that is not valid stops its job, and the log names the job. A new home copies the memory with `GET /v1/automations/memory` (member, daemons only, internal).

A home that never had the old app starts with the defaults. They act when the first tracker account is there: the parent guard, the close of done epics, the flaky re-run (`oversire settings set aiJobs flaky=false`), the write-back (`oversire settings set agents writeBack.enabled=false`) and the start label `agent` (`oversire settings set agents startLabel=`).

### Agent accounts

Each daemon reads the plan limits (5 h, weekly, monthly) of the agent accounts on its machine: the harness logins and the live sessions with their own token. It reads with no new process when a session is live, each 10 min, and each 2 min at Warn or higher. It never reads a harness that is not installed or not logged in. An outbox sends the rows to home after each change and each 10 min, with backoff from 2 s to 5 min. Home merges the rows of all machines into one list, finds the level of each window, and writes the `limits.*` rows.

A token secret on home (for example `CLAUDE_CODE_OAUTH_TOKEN` of an agent) is an account too. Home gives it an id from the token when the user sets it (agent-wire `TokenAccount`) and keeps only the id. A session with that token on another machine gets the same id, so the numbers join one account. Home reads the numbers of a secret only when the harness is installed on home. Else they come only from the sessions that use the token.

An API key gets no numbers from its harness. A key of the z.ai GLM Coding Plan is the exception: the daemon asks the z.ai quota endpoint (`/api/monitor/usage/quota/limit` on `api.z.ai`, or on `open.bigmodel.cn` in China). z.ai does not document this endpoint. Home reads it for a defined account with the provider `zai` or a z.ai base URL, also on `oversire agent account check`. Each daemon reads it for the user's OpenCode login when the OpenCode `auth.json` has a `zai-coding-plan` or `zhipuai-coding-plan` key. The plan is `GLM Coding <level>`. The windows are `five_hour`, `weekly` when z.ai sends it, and `monthly/mcp` for the MCP tool calls. z.ai gives no account id, so two keys of one z.ai account give two rows. Home merges two GLM Coding rows into one when they share a window with the same reset time, to the millisecond. The row with a secret origin keeps its id.

Home keeps the levels, the acknowledges and the use history in `<data>/core.db`. The levels are for the whole group: Warn at 70 % and High at 90 % by default. Reached is 100 %, or a call that the vendor refused. An acknowledge holds until the window resets or goes to a higher level. A member that is not home answers 409 `{"error":"<machine> is home","home":"<machine>"}`. Without a group, or with a cloud, each daemon keeps its own list, as the events table does. A new home copies the levels and the acknowledges from the old home.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/agent-accounts[?refresh=1]` | Member: loopback, a paired device or a daemon of the group | Answers `AgentAccountsPage`. `refresh=1` reads home, the secrets and each member first (time limit 25 s). A member that does not answer keeps its last rows. |
| `POST /v1/agent-accounts/ack` | Member: loopback or a paired device (a daemon gets 403) | Body `AgentAccountAckRequest`, answers `AgentAccountAckResult`. 400: a bad body, id or window ref. 404: no such account or window. With `agent`, the row has the actor type agent. |
| `PUT /v1/agent-accounts/levels` | Member: loopback or a paired device (a daemon gets 403) | Body `AgentLimitLevels` with `via`. Answers the levels with no `via`. 400 when the values are out of range. |
| `POST /v1/agent-accounts/report` | Internal: only a daemon credential, for its own machine | Body `AgentAccountReport`, at most 100 accounts and 1 MiB. Answers the page. |
| `POST /v1/agent-accounts/read` | Internal: only the daemon credential of home | Reads this machine now and answers its `AgentAccountReport`. |

The rows:

| Kind | When | Actor |
|---|---|---|
| `limits.warned` | A window goes to Warn or High. | system `agent-limits`, via `daemon` |
| `limits.reached` | A window goes to Reached. | system `agent-limits`, via `daemon` |
| `limits.reset` | A window at Warn or higher resets. | system `agent-limits`, via `daemon` |
| `limits.acknowledged` | An acknowledge is added or removed (`action: acknowledged \| undone`). | the human (name with no email), or the agent `harness/session` |
| `settings.changed` | The levels change (`section: limits`, `keys`, `from`). | the human |

The ack and levels rows have `via`: `cli` for loopback, else `app@<machine>`, or the `via` of the body.

### Agent definitions and defined accounts

The home store keeps the agent definitions (collection `agents`, id is the name) and the defined accounts (collection `agent-accounts`, id `<harness>:<name>`). A defined account has no price field yet. An agent points to one account of its own harness. The old local agent list moves to the store. Last write wins by HLC. A put with no change writes no op and no event.

A member forwards each route to home. A caller with the `X-OverSire-Agent` header is an AI agent: it may set all fields. Only a person may remove an agent or an account (403 for an agent), set or delete a secret, and run import. A secret value never shows in a reply, a log, an event, an error or `argv`.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/agents` | Member | Answers the agents with `usedBy` (sessions on home with that profile). |
| `GET /v1/agents/{name}` | Member | One agent. 404 when it is not there. |
| `PUT /v1/agents/{name}` | Member | Body `AgentDef`. 400 for a bad name, cli, mode, flags, env or account. 409 when `rev` is stale. |
| `DELETE /v1/agents/{name}` | Member, no agent | Removes the agent. |
| `GET /v1/agent-accounts/{id}` | Member | One defined account with its agents and linked observed accounts. |
| `PUT /v1/agent-accounts/{id}` | Member | Body `AgentAccountDef`. The `zai` and `openrouter` providers fill the base URL. 400 for a bad field, 409 for a stale `rev`. |
| `DELETE /v1/agent-accounts/{id}` | Member, no agent | 409 `in use` and the agent names when an agent uses it. Drops the secrets of the account. |
| `POST /v1/agents/{name}/test` | Member, no daemon | Body `{machine?, prompt?}` (optional). Runs on this daemon, with no forward. A `machine` that is not this machine gives 400 `Run the test on that machine`. Reads the agent from home, makes a new folder, starts the session `test:<name>` on the `oversire` runtime (mode `plan` for a harness that has it, the account env, the agent env), waits up to 90 s for the end of the first turn, and stops the session. Answers an `AgentTestResult` with `ok`, `model`, `observed` and the first 200 characters of `text`. A start that fails, a failed session and a turn that does not end give `ok: false` and `error`, with status 200. 404 for an unknown agent, 400 for an agent with no `cli` or with a `runsOn` list that has no such machine. |
| `POST /v1/agent-accounts/{id}/check` | Member | Body `{"machine":"..."}` (optional). Reads the limits with the account env and secrets in the child env. An api_key login starts no child. |
| `POST /v1/agent-accounts/import` | Loopback only | Body `AgentAccountImportRequest`, answers `AgentAccountImportResult`. Runs on the daemon of the caller, because the scripts are on that machine. It reads the agents and the accounts from home, and it writes through the routes of this daemon (`PUT /v1/agent-accounts/{id}`, `PUT /v1/agent-secrets/account/{id}/{KEY}`, `PUT /v1/agents/{name}`), so a member forwards the writes to home. `dryRun: true` answers the plan in `plan` with empty lists, to each caller. Else 403 with the agent header. 400 for a `from` file that is not a wrapper script. The result names the failed scripts; one failure does not stop the others. No answer, event or log line holds a secret value. |

`GET /v1/agent-accounts` also answers `defined`, and each observed account has `defined` when a defined account links to it.

Rows: `agent.changed`, `agent.removed`, `account.changed` (`action: created | saved | imported`; `imported` when a write sets `importedFrom` for the first time), `account.removed` and `account.secret_set` (`action: set | deleted`). The actor is the human, or the agent `harness/session`. A row never holds a secret, a value or a URL query. A secret with scope `account` needs an existing account and a secret key of its login.

### Approvals

Auto-approve answers a tool permission prompt for the user when a preset rule matches and no always-ask group matches. Keep going answers a simple go on question at the end of a turn. The contract is `approvals.json`.

The home daemon keeps the settings in `<config>/approvals.json` (0600). Each other daemon copies them from home every 30 s into the same file, with the group credential. A daemon that cannot reach home keeps its last copy. The hook command reads only this file, with no network. A missing file gives the defaults: auto-approve off. `<config>/approvals-sessions.json` holds the session ids with Keep going off.

A PUT must send the revision that it read. Home raises the revision and sets `updatedAt` and `updatedBy`. An old revision gets 409 with the current settings. A change writes one `settings.changed` row (`section: approvals`, `keys`, `from`).

| Route | Access | What it does |
|---|---|---|
| `GET /v1/approvals/settings` | Member; a member daemon forwards it to home | Answers `ApprovalSettings`. |
| `PUT /v1/approvals/settings[?by=cli]` | Member; forwarded to home | Body `ApprovalSettings`. Answers the new value. 409 `{error, current}` for an old revision, 400 for a value that is not allowed. |
| `GET /v1/approvals/activity?since=&limit=` | Member; forwarded to home | Answers `ApprovalActivity`: the counts of `approval.allowed` by rule, the Keep going replies, and the latest rows of the four kinds (`limit` up to 50, newest first). `since` is an RFC 3339 time, default 24 h ago. |

The daemon has the feature `approvals`.

### Pacing

The home daemon computes the pace of each agent account: for each plan limit window it compares the use with a pace line, the part of the window that automatic work may use by now. `line = (100 − reserve) × time gone ÷ window length`. The worst window sets the state of the account: `on_pace`, `ahead`, `at_reserve`, `off`, `unread` or `failed`. A window is ahead when its use is over the line by more than the margin, and it is on pace again when its use is at or under the line. New automatic starts wait on `ahead`, `at_reserve` and `failed`. Work that runs goes on.

The settings are in `<data>/core.db`, on home only. `oversire pace set`, `on` and `off` change them. The defaults: pacing on; a reserve of 20 % for windows of up to 1 day and 10 % for week and month windows; margin 5; at the reserve park; wake on pace; each kind of work. An account can be off, or keep its own reserve. A PUT must send the revision that it read. An old revision gets 409 with the current settings. A change writes `settings.changed` with `section: pace`, `keys` and `from`.

The daemon keeps the last state of each account in `<data>/core.db`. It evaluates each minute and on each read of the page. When the state of an account changes between `on_pace`, `ahead`, `at_reserve` and `failed`, it writes `pace.changed` (actor `pace`, type system, via `daemon`). The id is `pace:<account>:<new state>:<unix s>`. The start gate (OVERSIRE-1145) writes `pace.held` when it holds a new automatic start.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/pace[?account=ID]` | Member; a member daemon forwards it to home | Answers `PacePage`: the settings and the `PaceState` of each account, the worst first. `account` keeps one account id. 400 for a bad id. |
| `PUT /v1/pace/settings[?by=cli]` | Member: loopback or a paired device (a daemon gets 403); forwarded to home | Body `PaceSettings`. Answers the new value. 409 `{error, current}` for an old revision, 400 for a value that is not allowed. |
| `POST /v1/pace/gate` | Loopback | Body `PaceGateRequest`: `harness`, `session`, `oversireSession`, `paneKey`, `cwd`, `key`, `account`. Registers the caller in the pace registry and answers `PaceGateAnswer`: `verdict` (`go` or `park`), `slow`, the account, the use in percent, the reserve, `until`, `wakeBy`, and `registered` on the first call. 400 for a bad body or a call with no session id. |
| `GET /v1/pace/wait[?max=25s&session=ID]` | Loopback | Blocks for at most `max` (25 s at most) until the pace says go to the conductor `session`. Answers `PaceWakeAnswer`: `verdict` (`go` or `wait`), `accounts` (the `PaceState` of the accounts of its parked subagents, or of the conductor), `continue` (the `PaceContinue` of each subagent that woke: `key`, `session`, `parent`, `commit`, `refused`, `prompt`, `parkedAt`, `continues`), `needsYou` (the subagents that did no work after the continues of the pace) and `until` (the wake time). 400 for a bad `max`. The command is `oversire pace wait`. |

### Keep going

Keep going answers a plain go on question at the end of a turn, for example "Shall I run the full tests now?". The daemon reads the last sentence of the question. It needs a phrase such as "shall I" or "want me to", no " or ", no list of options and no question word at the start. The daemon plans the answer for "Answer after" seconds after the question. When the same question is still open, the daemon types the reply of the settings into the terminal. A session gets at most "Stop after" replies in a row. A prompt from a human resets the count.

Keep going answers only a session that the daemon can type into: an Orca terminal on this machine. Another question gets the reason `notAnswerable`. A turn question gets the plan in `DaemonQuestion.keepGoing` and a session gets the counts in `DaemonSession.auto`.

Keep going also does not answer when the last prompt of the user in the turn was a question (reason `inquiry`). A request such as "Can you fix X?" is a task, not a question.

| Route | Access | What it does |
|---|---|---|
| `POST /v1/questions/{id}/dismiss` | Member | Hide an open question. The agent still waits. 404: no such open question. |
| `POST /v1/questions/{id}/hold` | Member | Stop Keep going for this question. Answers the `KeepGoingPlan` with the state `held`. 404: the question has no plan that waits. |
| `PUT /v1/sessions/{id}/keep-going` | Member | Body `KeepGoingSwitch` `{on}`. Turns Keep going on or off for the session and answers its `SessionAuto`. 404: no such session. 400: a bad body. |

The daemon has the feature `keep-going`. The reply that the daemon types writes no `prompt.submitted` row. It ends the wait as the system (`wait.ended`, cause `prompt`). Each answer writes `keepgoing.answered`. A question that Keep going does not answer writes `keepgoing.skipped` with the reason. A human answer, a question that is gone, and Keep going off write no row.

**After a usage limit.** A session that stops at a provider usage limit gets the state `limited` and `DaemonSession.limit`. The Z.AI rule reads code `1308` and the time in UTC+8. The daemon plans a resume at `resetsAt + waitSec`. The plan is `unknownReset`, `outOfRange`, `off` or `stopped` when it cannot resume. The OpenCode plugin asks each 30 s and sends the text once when `go` is true. A prompt from the user cancels the plan. A turn end after a resume clears the limit and the count. The settings are `afterLimit` in `approvals.json`: default on, 60 s, "continue", cap 3. `GET /v1/sessions` and `GET /v1/sessions/{id}` take `?schema=3`: an old reader gets a limited session as `done` with `error` and keeps `limit`. Each call has the feature `usage-limit`. The rows are `session.limited`, `session.resume_planned`, `session.resumed` and `session.resume_canceled`.

The hook command checks each Claude `PermissionRequest` before it answers. With auto-approve on, it reads the command with a shell parser. When an on rule matches and no on always-ask group matches, it prints the allow reply, and the daemon writes `approval.allowed`. A group that matches keeps the prompt, and the daemon writes `approval.held`. A line that the parser cannot read for sure keeps the prompt: a parse error, `eval`, `source`, `local`, `readonly`, `alias`, `fish -c`, an unknown variable or input in `rm` or `git` (also from `find -exec`), a shell that reads a script that is not in the line (`… | sh`, an unquoted here-document, `xargs -I{} sh -c '{}'`), `env -S`, arithmetic on a value or a subscript that is not a number or a name (`((x))`, `[[ -v 'a[$(…)]' ]]`), braces that `sh` or `dash` can keep as text in a program or group, or braces that make more than 256 words. A variable that the line sets, and that the check cannot read, is unknown. An unquoted value with a space or a glob character is unknown too, because bash splits it and zsh does not. After a `cd` with a redirect that can fail, the folder is unknown. The check expands braces as bash and zsh do, and it reads the commands of `find -exec`. `find -delete` follows the rule of `rm -rf` for its start folders. Codex keeps its reply. Use `oversire approvals check` to see a decision.

### Vendor documents

The home daemon keeps a copy of the data of the vendors (projects, items, CI runs, pull requests, activity and the catalog) in the table `docs` of `<data>/telemetry.db`. The daemon reads it again from the vendors, so the backup does not copy it. A new home starts with no documents and reads the data again. An equal document writes nothing and gives no signal. A write that changes a document changes the signal `feed` of the live stream.

The first start after an update copies the documents of `<data>/mirror.db` one time. The file moves away later (see [Old data files](#old-data-files)). Until then, an older daemon that starts again reads it and polls.

The CI kinds are `checks.jobs` (id `<owner>/<repo>/<run>/<attempt>`), `checks.commits` (id `<owner>/<repo>/<sha>`), `checks.history` (id `<owner>/<repo>/<day>`, see Verify findings) and `checks.state` (id `home`). The other kinds are `tracker.item`, `tracker.project`, `tracker.activity`, `code.prs`, `code.catalog` and `checks.runs`.

### CI

The daemon at home answers CI questions from the documents that it writes (see Vendor documents). The feature is `ci` in `GET /v1/whoami`. The routes need member access. A question about a repo that the daemon does not track gives 404. The index keeps the documents in memory. The tables `ci_*` of `<data>/telemetry.db` keep the run history (35 days), the job logs and the workflow lists. The backup does not copy them. The first start after an update copies `<data>/ci.db` into them one time, without the logs. When that copy fails, the daemon starts, the history has only what the documents hold, and each later start tries the copy again. Every answer has the flat fields `asOf`, `source` (`webhook` or `poll`), `stale` and `degraded`. `stale` is true when the daemon does not read the CI data, or when the data is more than 15 min old. `degraded` is true when the GitHub quota is low.

| Route | What it does |
| --- | --- |
| `GET /v1/ci/status?repo=&ref=[&fresh=1]` | Answers the `CIRollup` of the commit that `ref` names: `state` (`failure`, `running`, `pending`, `cancelled`, `success` or `none`), `done`, `rev`, the runs and the other checks. `ref` is a SHA, a branch, `#PR`, a PR URL, a run id or a run URL. `rev` is the first 12 hex digits of a SHA-256 of the state, the runs and the checks. It does not change with the clock. |
| `GET /v1/ci/wait?repo=&ref=&since=&timeout=&settle=&started=&until=&workflow=` | Holds the request until `rev` differs from `since`, the state is final, or `timeout` (1 to 300 s, default 60) ends. `settle` (0 to 600 s, default 60) is how long a ref with no run can stay `none`. After that, `done` is true. A run or PR that the index does not have counts as `none` for the settle time. After that, the answer is 404. `started` (Unix seconds) keeps the settle time over many calls. `until` is `job` (the default: the first failed job ends the wait, and `done` is true, also while other jobs run), `run` (the first failed run) or `all`. Another value gives 400. `workflow` (repeatable) limits the runs. The server has no write timeout. |
| `GET /v1/ci/runs?repo=&branch=&sha=&pr=&workflow=&state=&limit=` | Answers a `CIRunsPage`, newest first. `limit` is 1 to 200 (default 30). With no `repo`, it has the runs of all tracked repos, and `pr` gives 400. Each row has `repo`, `number`, `title`, `item`, `ignored` and `flaky`. |
| `GET /v1/ci/runs/{id}?repo=&attempt=&fresh=1` | Answers a `CIRunAnswer` with the jobs. When the daemon has no jobs, it reads them (`ci.jobs`). |
| `GET /v1/ci/runs/{id}/failures?repo=&attempt=` | Answers a `CIFailuresAnswer`: job, step, messages and log tail of each failed job. |
| `GET /v1/ci/jobs/{id}/log?repo=&lines=&fresh=1` | Answers a `CILogView` with the last `lines` lines (1 to 2000, default 200). A complete log stays in the cache. An open log is good for 20 s. Many callers of one log share one fetch. |
| `GET /v1/ci/workflows?repo=&fresh=1` | Answers the `CIWorkflows` of the repo. |
| `GET /v1/ci/stats?days=7\|30&org=` | Answers the `CIStats` of the last 7 or 30 UTC days against the days before, from the CI history of the Book. Another `days` gives 400. `repos[].findings` counts the active findings. |
| `GET /v1/ci/runs/{id}/explain?repo=&attempt=&job=` | Answers the saved `CIExplanation`. It starts no AI task. A run that did not fail, or has no saved explanation, gives 404. |
| `POST /v1/ci/runs/{id}/explain` | Body: `CIExplainRequest` (`repo`, `attempt`, `job`, `force`, `agent`). Answers a `CIExplanation` of a failed run. The daemon reads the shared cache (store collection `ai-outputs`, id `ci-explanation:<run url>#<attempt>`) first: `source` is `cache`. On a miss, while the daemon owns the automatic work, it runs the AI task itself and saves the result to the cache: `source` is `ai`. Else it answers 502 with the text of the daemon that tells what to do. Two requests for one run attempt share one call. `force` skips the cache and is allowed once in 10 min for each run attempt. |
| `PUT /v1/ai/key` | only on the machine itself, a person only | Body `AIKeySet` `{key, format, baseURL}`: the API key of the AI service. An empty key deletes it. `format` and `baseURL` come together: the daemon then sends the key to that address. 204. |
| `POST /v1/ci/watches` | Body `CIWatchRequest` (`repo`, `ref`, `ttl` 60 to 7200 s, default 1800). Adds or extends the watch of the commit that `ref` names. The daemon polls a watched commit at the active interval. Answers `CIWatchAnswer`. If the rollup has ended, `done` is true and there is no watch. A run or PR that the index does not have gives a `none` rollup and no watch. The key is `repo@sha` (`repo@branch` before a sha is known), and the later end wins. At most 50 watches: the next one drops the watch that ends first. Home keeps the watches in memory. `wait` adds its watch again at most each 2 min. It ignores `until`. |
| `GET /v1/ci/watches` | Answers the list of `CIWatch`. |
| `POST /v1/ci/notify` | Loopback only. Body `CIWatchRequest` with `notify` (`session` from `OVERSIRE_SESSION`, or `paneKey` from `ORCA_PANE_KEY`). Adds the watch at home and queues a job on this daemon. The job waits for the end of the runs and types a one-line result into the session. A run or PR that home still does not know after 1 min ends the job with the text of the 404. It sends no event row. The optional `until` field (`job`, the default, `run` or `all`) tells when the job ends. A bad value gives 400. 422: the session is not known, or OverSire cannot send text into it. 429: 20 jobs run already. |
| `GET /v1/ci/notify` | Loopback only. Answers the notify jobs of this daemon. |

A log, the jobs of a run and the workflows are the actions `ci.log`, `ci.jobs` and `ci.workflows` of the daemon. A `fresh=1` call reads the provider at most one time in 20 s for each repo, run, job or list. An earlier call gives 429 with `Retry-After`. The errors are:

- 400: a bad `repo`, `ref`, number or `state`.
- 404: the repo is not tracked, or the run, PR or job is not known.
- 422: the CI provider of the repo does not have the capability (for example `logs`), or the daemon does not allow the action, for example while it does not read the CI. For `explain`: the run did not fail, or no AI engine is set.
- 429: the `fresh` window is not over.
- 502: the action failed.
- 503: the daemon has no CI data.
- 504: the daemon did not answer in time. For `explain` the text is "The AI did not answer in 60 s. Ask again in a minute. The answer is then in the cache."

Which sessions get the message: an `oversire` session takes it as a steer turn. An Orca session gets it as typed text, after the session is not `working` (at most 10 min). A plain `cli` session cannot take input. The jobs are in `<data>/core.db` (the document kind `checks.notify`) and start again after a restart of the daemon. The first start after an update copies `<data>/ci/notify.json` one time. A job that ends in the time to live without an end of the runs sends a timeout message.

A member daemon sends each `/v1/ci` request to home with the group token and the header `X-OverSire-Forwarded`. A POST keeps its body and its `Content-Type`. Home answers a forwarded request that it cannot serve with 409 `{"error":"<machine> is home","home":"<machine>"}`. A group with a cloud still has a mirror home, so a member forwards also then.

#### CI writes

The feature is `ci-actions` in `GET /v1/whoami`. The home daemon does each write itself. It checks the agent rights (`agent` in the body names the agent), skips a repeat (`noop`), calls the CI provider and writes the event row. The body is a `CIActionRequest` (`repo`, `run`, `job`, `failedOnly`, `workflow`, `ref`, `inputs`, `environments`, `comment`, `agent`). The `{id}` of the path wins over `run` or `job` in the body. The answer is the `CIActionResult` `{ok, noop, summary, run?, url?}`.

| Route | Action | Body |
| --- | --- | --- |
| `POST /v1/ci/runs/{id}/rerun` | `ci.rerun` | `repo`, `failedOnly` |
| `POST /v1/ci/jobs/{id}/rerun` | `ci.rerunJob` | `repo`, `run` (required) |
| `POST /v1/ci/runs/{id}/cancel` | `ci.cancel` | `repo` |
| `POST /v1/ci/dispatch` | `ci.dispatch` | `repo`, `workflow`, `ref` (both required), `inputs` |
| `POST /v1/ci/runs/{id}/approve` | `ci.approve` | `repo`, `environments`, `comment` |

`from` is this machine on loopback, else the device of the credential. These routes take a daemon credential, so `from.machine` of a forwarded write is the machine of the CLI. After a rerun that is not a `noop`, the run shows as `queued` in `status` and `wait` until the CI data has the next attempt, at most 2 min. Thus a wait does not end on the old attempt. The answers are 200 (also for a `noop`), 400 (a bad body, no `repo`, no `run` for a job, no `workflow` or `ref` for a dispatch), 404 (the repo is not tracked), 422 (the daemon does not allow it, for example "Agents may not cancel runs."), 502 (the provider failed) and 503 (home is offline).

The agent rights are the `ci` keys of the `agents` settings (`/ui/settings/agents`). By default an agent can rerun, cancel and dispatch. It cannot approve a deployment. A human can do all of them.

`oversire review merge` in PR mode waits on `GET /v1/ci/wait` for the ref `#N` of each pull request, before it runs `review.mergePR`. See "Pull request mode".

`oversire ci rerun|cancel|dispatch|approve` call these routes. They take `--json`, `--harness H` and `--session ID` as `oversire item` does. The agent goes in `agent`. RUN is a run id, a run URL or a job URL. The repo comes from the URL, then `--repo`, then the origin of the git folder. The text output is the summary of the write, for example "Run 123 attempt 2 is already running. No new rerun.". `--json` prints the `CIActionResult`. `rerun --wait` and `dispatch --wait` then wait on the run of the result, as `oversire ci wait` does, and use its exit codes. They wait with `--until job`. With `--json` they print the result, then the last rollup. The exit codes are:

| Code | When |
| --- | --- |
| 0 | ok, also a `noop` |
| 1 | refused or failed: 404 for a repo that is not tracked, 409, 422, 429, 502, 504 |
| 2 | usage |
| 3 | no daemon; 503 (the daemon is not ready, or home offline); a 404 with no JSON error (an old daemon: "Update it: oversire update") |
| 4, 5 | only with `--wait`: timeout, or no run started |

### Verify

The Verify broker runs the test and build commands of all agents on this machine through one queue (OVERSIRE-634). It lives in `internal/checks/verify/`. `oversire verify -- CMD` is the client. The PreToolUse hook sends the agents there (see "Hooks and questions").

**Queue.** A FIFO queue with `verify.slots` slots (default 2). Each run takes one slot, also a build. A run in the queue shows `queued` and its place in the load (`GET /v1/verify/load`). A run that can go to another machine gets a new choice of machine each 10 s while it waits, the oldest run first (OVERSIRE-1214). One pass asks each member one time for its load. A run can move when its request went through the placement: a heavy run, or each run with `place all`. A build never moves, because its product stays in the folder. `go build` with a pattern that ends in `...` and no `-o` is a compile check: it moves, and it is cached, as `go vet` (OVERSIRE-1218). When the pattern matches one single main package, Go writes a binary: use `go build .` or `-o` to get it. Before a move, the broker reads the repo again. A changed head, tree, link or ignored file keeps the run here. A run that moves keeps its place in the queue: when the member says `No free slot.` or `The disk of <machine> is almost full.`, the run waits at its old place and can move again. After another refusal or a loss, it stays here. Each change of machine writes the record at once. A new request can go to a free machine before older waiting runs. A run uses a low priority: `taskpolicy -c utility` on macOS (it can use the performance cores), `nice -n 10` on Linux, and none on Windows. A run has its own process group. A stop sends SIGTERM, then SIGKILL after 10 s, to the group and to each process that descends from the command, also a child in its own process group (OVERSIRE-741). The daemon reads the tree with `ps` before the first signal. Windows stops only the command. The limit of a run is `verify.timeoutMin` (default 60). Its state is then `timedOut`. A run in a slot of a target that ends with a link error (`Undefined symbols`, `symbol(s) not found`, `undefined reference to`) with a Swift command starts again one time, after the daemon removes the `.build` folder of the command folder in the slot (OVERSIRE-742). The log has the line `Verify: link error in the slot. ...`. A run in the folder of the user never does this. A checkout of a slot writes each changed file with a new modification time, so SwiftPM and Go see the change. Each run gets `OVERSIRE_VERIFY_RUN=<id>` and `NO_RESTART=1` in its env. Thus a build script does not restart an app.

**Stall.** The broker checks each running command one time each minute (OVERSIRE-954). One `ps -Ao pid=,ppid=,pgid=,time=` call gives the CPU time of each process tree: the command, the processes that descend from it, and its process group. When the command writes no output and its tree uses no CPU time for 5 min, the run gets the field `stall` with `since` and a `hint`. A new process counts as CPU use. A process that ends does not. The broker does not stop the run: `verify.timeoutMin` stays the only limit. On macOS the hint tells if the screen is locked (`ioreg -n Root -d1 -a`, `screenLocked`), because a privacy prompt behind the lock screen can block a command. The mark goes away at the next check after new output or CPU use, and at the end of the run. Each stall writes one `verify.run.stalled` row (id `verify:<run>:stalled:<n>`). Windows has no stall check. For a placed run, the target finds the stall and writes the row, and the requester copies the mark. An older home refuses the field with 400. Then the daemon sends the record again without it.

**Disk (OVERSIRE-1490).** The daemon cleans the Go build cache of its machine at start, then each 30 min. The folder is `go env GOCACHE`. It removes only the files in the folders `00` to `ff`, the oldest first, until they are at most 60 GB, or 20 GB when less than 10 % of the disk is free. A file that is younger than 2 hours stays. A machine with less than 5 GB or 2 % free on the disk of its data folder or of the cache takes no run of another machine: it cleans one time, then it refuses. `verify slots --all` shows why. A test daemon (`OVERSIRE_DAEMON_HOME`) does not clean and does not check.

**Key.** The key is the sha256 of these fields: the command, the folder inside the repo, the repo (`owner/name` of origin), the working tree ID, the versions of the toolchains (`go`, `swift`, `xcodebuild`, `node` and its package manager, `rustc`, found from the marker files of the folder, and the OS and architecture of the daemon) with the `source` of a version that a file of the repo pins (see Pins), the blob IDs of the lock files, the tree IDs of linked repos (`replace` and `use` in Go, `file:` in `package.json`, `.package(path:)` in Swift), the hashes of the env vars in `verify.env`, and `full`. A system list of the repo replaces the OS and architecture of the daemon (see Systems). The working tree ID is the git tree of the working tree, from a copy of the index in a temp file (`git add -A` and `git write-tree`). The real index stays as it is. An ignored file is not in the tree ID. The key also has the blob ID of each file that git ignores and does not track, of the names `go.mod`, `go.work`, `go.work.sum`, `package.json`, `Package.swift` and the lock files, in the folder and in the repo root. A run with no such file keeps the key of before. The tree ID equals the tree of HEAD when the tree is clean, so a commit of the same tree keeps the key. The folder of the checkout is not in the key. An env value is never stored, only its hash. A folder that is not in a git repo gets no key: the run is not shared and not cached.

**Answers.** A request gets one of three answers.

| Answer | When |
|---|---|
| `ran` | No run has the key. The broker queues a new run. `--fresh` always gives this. |
| `shared` | A run with the key is in the queue or runs now. The request waits for it. No second run starts. |
| `cached` | The last run with the key passed. The request gets it at once, with no run. A failed, cancelled, timed out or errored run is never cached. A build that leaves a product is cached only when the earlier run used the same folder. A script that hides the exit code is never cached. |

Each request is a waiter. A waiter that leaves (the client gets SIGINT or SIGTERM) calls `DELETE /v1/verify/runs/{id}/waiters/{waiter}`. A run with no waiter goes on for 5 min, then it stops with the reason in the run. A new request in this time joins the run.

**Ledger.** `<data>/core.db` (the tables `verify_*`) keeps one row for each run, and the count of answers (`ran`, `shared`, `cached`). A run keeps the failed test names (at most 200) for `go`, `swift`, `xcodebuild`, `cargo` and `pytest`. Other tools give none. The log of a run is `<data>/verify/logs/<run>.log` (mode 0600, at most 20 MB, the end of the output is cut). The daemon deletes runs and logs after `verify.keepDays` (default 35). A run that the last daemon left open ends as `error` at the next start.

**Home ledger (OVERSIRE-635).** The home daemon of the group keeps the ledger of the group in `<data>/core.db`. A member asks home before it runs a key: `POST /v1/verify/ledger/claim` gives `cached` (a pass is in the ledger), `running` (a live run has the key; the member waits for it) or `claimed` (home made a queued run for the member). A run that is not over has a heartbeat each 30 s. Home sets a run with no heartbeat for 2 min to `error` with `No answer from <machine>.`, and the next claim of the key starts a new run. Home never lets a record go back: the later state wins, and a run that is over does not change. When home does not answer, the member uses its own ledger and marks the record as not synced. The outbox (`outbox.go`) sends such records when home is back: 50 at a time, a wait of 2 s that doubles up to 5 min after a failure, and a try each 30 s when all is well. A move of home copies the ledger and the placement of the old home (`TakeHome`). A build command and a command with no key stay in the local ledger.

**Pins.** A file of the repo, or the Verify settings of the repo, can pin a tool version. The key then holds the exact version and the `source`. A repo with no pin keeps its key.

- `mise.toml`, `.mise.toml` or `.tool-versions` (source `mise`): the daemon runs `mise ls --current --json` in the folder of the request. It uses only the tools whose config file is inside the repo. A global config or a config above the repo root is not a pin. A tool with an exact version (`22.19.0`) that is not installed is a pin: the machine that runs the command installs it (see Transfer). A tool with another request (`22`, `lts`) that is not installed is not a pin. Run `mise install` in the repo. A pinned tool gets its own entry, also when the daemon has no probe for it.
- `toolchain` line of `go.work` in the root, else `go.mod` in the folder, else `go.mod` in the root (source `go.work` or `go.mod`): the entry is `<toolchain> <GOOS> <GOARCH>`. `GOOS` and `GOARCH` come from the env of the request, else from the env of the daemon, else from the OS and architecture of the daemon (OVERSIRE-743). A run on another machine gets `GOOS` and `GOARCH` of the request too. When a system list applies and `GOOS` and `GOARCH` are not set, the entry is only `<toolchain>`. The run gets `GOTOOLCHAIN=<toolchain>`. An env that sets another `GOTOOLCHAIN` is not a pin. A repo with no toolchain line asks `go env` in the folder, with the env of the request, so the key shows the Go that `GOTOOLCHAIN=auto` selects.
- The Verify settings of the repo (source `settings`): `oversire verify repo --pin golangci-lint@2.14.0`. Use this for a repo with no mise file. The version must be exact (`x.y.z`). The machine that runs the command installs it with `mise install <tool>@<version>`, like an exact mise pin, and puts its `bin-paths` first in `PATH`. A member that cannot install it does not get the run. Use the tool name of mise, such as `golangci-lint` or `npm:@biomejs/biome`. `--pin` sets or replaces the pin of a tool, `--unpin TOOL` removes it, and `--pin none` clears the pins. A repo takes at most 32 pins. `daemon`, `packageManager` and `xcodebuild` cannot be pinned. A pin of the same tool in the mise config of the repo wins, and the daemon writes one warning for each repo and tool. The daemon reads the settings from home, with the cache of the extra links (30 s, the last answer when home does not answer).
- `.xcode-version` in the root (source `.xcode-version`): the daemon finds the `/Applications/Xcode*.app` with this version in `Contents/version.plist`. The run gets `DEVELOPER_DIR`. Verify never installs Xcode.

mise must be on the PATH of the daemon, or in `~/.local/bin`, `/opt/homebrew/bin` or `/usr/local/bin`. The daemon sets `MISE_TRUSTED_CONFIG_PATHS` to the repo root in its own `mise` calls. This variable replaces the `trusted_config_paths` setting of mise for these calls. Verify never runs `mise trust`. When mise is missing, a config is not trusted, or a version with no exact request is not installed, the PATH probe works as before, and the daemon writes one warning for each repo and cause. The run gets the `bin-paths` of each mise pin first in `PATH` (`mise bin-paths <tool>@<version>`, no `mise exec`). Before a run starts, the machine installs each pin that is not there, with a limit of 5 min (see Transfer). When a version is gone between the install and the run, the run ends `error` with `Cannot put the pinned tools on the PATH: <why>`. A target does the same check before it takes a run, and it never reads the mise config of a slot folder.

**Test scripts (OVERSIRE-1035).** The gate knows test programs such as `go test`, but not the scripts of a repo that run them. List such a script in the Verify settings: `oversire verify repo --wrap scripts/test.changed.sh`. The path is from the repo root. In a subfolder, give the path from that folder, and the command makes it relative to the root. `--unwrap PATH` removes a script, and `--wrap none` clears the list. A repo takes at most 32 scripts. The PreToolUse gate then refuses the script with `oversire verify -- <script and arguments>`. These forms match: `scripts/x.sh`, `./scripts/x.sh`, an absolute path, `../scripts/x.sh`, `bash|sh|zsh [flags] scripts/x.sh`, and `cd DIR && scripts/x.sh`. The gate follows `cd` with a plain path in the line. A `cd` with `$`, `~` or a backquote, a bare `cd`, `cd -` and `bash -c '...'` pass, like `OVERSIRE_VERIFY=off`. A linked worktree uses the list of its main repo. Each daemon keeps a local copy of the lists of its repos in `<data>/verify-wrappers.json` (mode 0600, key: the common git folder). The daemon writes it 1 min after the start, every 10 min, and at once after a change of the settings on the same machine. A change on another machine needs at most 10 min. A home that does not answer keeps the old entry. The hook reads the file only when a command can be a script. A change of the list writes `verify.wrappers` in the `project.settings_changed` row.

**Hidden exit codes (OVERSIRE-1219).** In `sh -c 'go test ./... | tail; echo $?'` a failure does not reach the exit code. Verify finds this for `sh`, `bash` and `zsh` with `-c`: a pipe without `pipefail`, `||`, `&`, or `;` without `set -e`. A script with its own `exit` or `false` is not in this group. Such a run is not cached and is not a full pass, and the CLI prints one warning. When it exits with 0 but its output names failed tests or Go packages, the state is `failed` and the CLI exits with 1. Keep the pipe outside: `oversire verify -- go test ./... | tail`.

**Systems (OVERSIRE-1211).** The Verify settings can hold `os`, a list of `mac`, `linux` and `windows`: `oversire verify repo --os mac,linux`. `any` gives all three, and `--os none` clears the list. A repo with no list needs the same OS and architecture, as before. When this machine is in the list, the key has the list in place of its OS and architecture, and the CPU type is not in the key. So a pass counts for all listed systems. A change of the list makes new keys for the repo. A change writes `verify.os` in the `project.settings_changed` row. When this machine is not in the list, Verify refuses a test run with a 409: `Verify runs the tests of <repo> only on <list>. This machine is <system>.` A build command still runs. Use the list only for a repo whose tests give the same result on each listed system.

**Placement.** Home keeps one placement for the group in the table `verify_placement` of `<data>/core.db`: `{order, place}`. A claimed answer carries it in `placement`. An old home sends none, and the member uses the default (`order` empty, `place` `heavy`). `place` tells which runs go to other machines: `heavy` (only a heavy run), `all` (each run) or `none` (no run). A build command always stays here. `order` lists machines. The first machine of the order that fits gets the run. This machine is a candidate at its own place in the order, when it is listed and has a free slot. Then the run stays here with no reason, and no load call goes out for the machines after it. A member that is not in the order ranks after the listed machines, in the sort below. An empty order gives the old rule, and this machine is never a candidate. A name in the order that is not in the group is ignored. When all machines are full, the run waits here. Then `reason` is `Ran here. No machine can take it.` and a note for each machine, including `<this machine>: no free slot`. When this machine is the pick after a machine that did not fit, `reason` is `Ran here.` and the notes of the machines before it. A run is heavy when the request has `--full`, or when the median of the last 10 passes of the same repo and command text is 60 s or more (OVERSIRE-739). A command with fewer than 3 passes uses the median of the same repo and tool. For such a command that runs a full suite (`go test|vet` with a `...` package, `swift test` with no `--filter` or `--skip`, or another known test command with no argument), 30 s of the tool median is enough. The requester asks `GET /v1/verify/load` of each member seen in the last 5 min, in parallel, with a limit of 1 s for each. A member can take the run when it runs the same oversire version as this machine, `takeRemote` is on, it has a free slot and it has the toolchains of the key. With a system list, a member fits when its system is in the list, with each CPU type. An unpinned Go or Rust still needs the same platform, so pin it (see Pins). The roster gives the version of each member. A member with another version is skipped before the load call, and a dev build counts as another version. The note is `<machine>: is updating (runs 0.3.52, needs 0.3.53)` for an older member, `<machine>: runs a newer oversire (0.3.54, this machine 0.3.53)` for a newer one, and `<machine>: runs an oversire before 0.2.2` when the roster has no version. The machine is back when the versions agree again. A pinned version needs the same installed version: `GET /v1/verify/load` lists each installed mise version with the source `mise`, and a version on the PATH does not cover a mise pin or a settings pin. A Go pin needs any working `go`, because `GOTOOLCHAIN` makes the go command download the pinned Go in the run. A member that does not have a mise pin or a settings pin can still take the run when its load lists `installs` with `mise`: it installs the version first. A member with `go` in `installs` takes a Go pin when it has no working `go`. `installs` lists `mise` when mise runs, and `go` when the go command is 1.21 or later. An Xcode pin is never installable. The sort order does not change. A toolchain that differs shows as `<name> <version> (<source>)`, for example `mise: node 22.19.0 (mise)`. The sort of the members that are not in the order is: a machine with a slot folder of the repo, then the most free slots, then the name. A repo can have extra linked repos in its Verify settings (`--link`). Each entry is `owner/name` or a path such as `../name`. An `owner/name` entry is the folder one or two levels above the repo whose `origin` is that name. The keyer adds each extra link to the key and to the linked repos of the run. An entry with no folder gives the reason `The link ../<name> does not exist.`, and the run stays here. The daemon keeps the settings of home for 30 s. When home does not answer, it uses the last answer. A run with linked repos goes to a member only when each link can go with it. The member puts each linked repo at the same relative path to the repo as on this machine. Each link must be in a git repo with an `origin` remote and a commit, and the checkout of the link must be at most two folders above the repo. Else the run stays here, and `reason` tells why: `The link <path> does not exist.`, `The link <path> is not in a git repo.`, `The link <path> goes through a symlink in its repo.`, `The link <path> has no origin remote.`, `The repo name <owner/name> of the link <path> is not valid on another machine.`, `The repo of the link <path> has no commit.`, `The link <path> is more than two folders up.`, `The link <path> holds the repo.`, `The links <path> and <path> overlap.` or `The run has more than 16 linked repos.`. `<path>` is relative to the repo, for example `../g`. A link that is a symlink to a checkout (for example `g -> ../../g`) can go too. When no member fits, the run stays here. Then `reason` tells why for each member, for example `Ran here. No machine can take it. mini: the toolchain differs: node 22.19.0 (mise)`. A group of one machine gives no reason.

**Transfer.** The requester pushes the commit with `git push --no-verify --force <member>/v1/verify/git/<owner>/<name>.git <head>:refs/oversire/verify/<key>`. The token goes in the env of git (`http.extraHeader`), never in argv. The target serves git with `git http-backend`. It makes the bare repo at the first push, with an `update` hook that refuses each ref outside `refs/oversire/verify/`. Git sends a push over 1 MiB with chunked encoding, which CGI does not accept. The target copies such a body to a temp file in `<data>/verify/target/uploads`, with a limit of 4 GB, and deletes the file after the call. A larger push gets 413. Then the requester sends `POST /v1/verify/remote` and, when the working tree is not clean or the key has ignored files, a tar of the changed and new files with the list of deleted paths. It does not hold an untracked `node_modules` symlink that points outside the repo: the target installs its own packages. The tar also holds the ignored files of the key (for example a `go.work` in `.git/info/exclude`), also when the working tree is clean. The target checks each path, and it does not follow a link in a folder path. Before it writes the tar, the target removes each file of these names in the repo folder and in the run folder that git does not track. Then the log has `oversire: the ignored files <list> came with the run.` after the first line. The requester also sends the tip of the default branch of each repo of the run. The default branch is the branch of `refs/remotes/origin/HEAD`, else `main`, else `master`. A local branch wins over the branch of origin. A repo with no default branch sends none. The tip goes in the same push, to `refs/oversire/verify/<key>-base` (link n: `<key>-<n>-base`). The body of `POST /v1/verify/remote` has `base` (the branch name) and `baseHead`, for the repo and for each link. The target checks the name with `git check-ref-format` and the tip on the base ref. Before the checkout, and under the lock of the mirror, it sets `refs/heads/<base>` and `refs/remotes/origin/<base>` of the mirror to `baseHead`. The slot folders are git worktrees of the mirror and share these refs. So `git merge-base HEAD main` and `origin/main` work in the slot. The slots of one mirror share the refs: the last run wins. A run that starts later can move the base under a run that is still active. The base refs go with the hourly prune of the hidden refs; the branch refs of the mirror stay. The run goes in a slot folder `<data>/verify/target/slots/<owner>/<name>/<n>`: `git checkout --detach --force <head>`, `git clean -fd` (ignored folders such as `.build` stay, so a build stays warm), then the tar. Before the git commands of a warm slot, the target removes `index.lock` and `HEAD.lock` of the checkout: only one run has the slot, so no live git holds them. Before it sets a base ref, it removes a `<ref>.lock` that is older than 10 min. A cancel sends SIGTERM to git, then kills it after 2 s, so git removes its own locks. A run with linked repos also pushes the commit of link n (from 1, sorted by path) to `refs/oversire/verify/<key>-<n>` of the mirror of that link, and sends one tar for each link that is not clean (`PUT .../files?link=<n>`). The body of `POST /v1/verify/remote` then has `path` (the folder of the repo in the slot) and `links` (`repo`, `path`, `head`, `files`). The run goes in a slot root `<data>/verify/target/slots/<owner>/<name>/w<n>`, with one checkout for the repo and one for each link. The file `.oversire-slot` in the slot root lists `<path> <owner>/<name>` for each checkout. When the list of a run is different, the target removes the slot root and makes it again. The command runs in the folder of the repo. The requester follows the run on the target and copies the result and the log. Before the target takes a run (before `Accept`), it installs each pinned mise tool and each settings pin that is not there (`mise install <tool>@<version>`), one at a time, with a limit of 5 min. A second run with the same pin waits for the first install. For a Go pin, the target runs the go command with `GOTOOLCHAIN=<pin>`, which downloads the toolchain. Each install writes one `verify.toolchain.installed` row. A run with an install or a Go pin gets a limit of 10 s plus 5 min for `POST /v1/verify/remote`. After the installs and before `Accept`, the target checks `argv[0]` with the PATH that the pins give. A name that is not in the PATH gives 409 with `The command <name> is not on <machine>.`, and the run goes on here with `Ran here. <machine> said: …`. An absolute `argv[0]` that cannot run on the target maps to the file of the same base name in the PATH. The first line of the log then tells it: `oversire: <path> is not on <machine>. The run uses <found>.` A relative path with a slash has no check at this step. The requester sends an absolute `argv[0]` that is inside the repo as a relative path (`./bin/lint`, `../bin/lint`) from the folder of the run. A failed install gives 409 with `Cannot install node 22.19.0 with mise: <last line>` or `Cannot download go1.26.5: <last line>`. A limit gives 409 with `The install of node 22.19.0 passed the limit of 5 min.` Then the target keeps no record and writes no row for the run, and the run goes on here with `Ran here. mini said: Cannot install node 22.19.0 with mise: …`. A run that stays here installs its own pins in the same way. When the target says 409, does not answer for 90 s, or loses the run, the run goes on here, with `Ran here. <why>` in `reason`. Only a run that the target refused with `No free slot.` can move again (see Queue). When the `POST` has no answer that is a refusal, the requester also sends the cancel, because the target can have the run. A target gives a run back when the environment is wrong, not the test. The causes are `prepare` (the folder cannot be set up, or the files did not arrive), `toolchain` (a pin cannot be installed or put on the PATH), `tool` (the command did not start), `exit` (the command exits with 126, 127 or 128) and `deps` (the install of the dependencies failed). The target sets the run to `queued` with `envFault` set to the cause and a `reason`. It writes no end state, no row and no event, and the home gets no done record. The requester sees `envFault`, copies the last 20 lines of the log of the target to the top of its own log (under `--- <machine> could not run it. Its log: ---`), and runs the command here. The `reason` is `Ran here. <machine> could not run it: <why>`, for example `The command exited with 127: vitest: command not found`. The requester then sends no run of that repo to that member for 10 min. `Why` of the placement tells it as `gave back a run of <repo> <n> min ago (<cause>)`. A run that starts on the requester keeps its exit code: exit 127 is a failure there. A cancel on the requester sends `POST /v1/verify/remote/{id}/cancel`. The target deletes the slot folders of a repo that did not run for 14 days, deletes hidden refs older than 24 h, runs `git worktree prune` and `git gc --auto` in each mirror (each hour). At the end of each run, and each hour for each slot that is not in use, the target removes each `*.app` folder in the slot, but not in `.git`, `.build` or `node_modules`. An old build of an app then cannot start through LaunchServices. `.build` and the other ignored folders stay.

**Temporary folder.** A run from another machine gets `TMPDIR`, `TMP` and `TEMP` = `<system temp folder>/ov-<8 hex of the slot path>` (mode 0700). Each run of a slot gets the same path, so go test can use its cached results. The target empties the folder before a run and removes it after the run. The prune removes the folder that a stop of the daemon left. A run of this machine keeps its `TMPDIR`.

**Project packages.** A slot is a git checkout, so `node_modules` is not in it. After the checkout and the files, the target installs the packages of each checkout of the run. It uses the pinned env plus `CI=1`, and it writes the output into the log of the run. The run stays `queued` during the install, so the pass time does not include it. The install runs in the folder of each linked repo (sorted by path), then in the main repo, and also in the folder of the command when that is not the repo root. Each folder gets at most one JS install and one install for each other manager:

| Lockfile | Command | Output |
| --- | --- | --- |
| `package-lock.json` | `npm ci` | `node_modules` |
| `pnpm-lock.yaml` | `pnpm install --frozen-lockfile` | `node_modules` |
| `yarn.lock` | `yarn install --frozen-lockfile`, or `--immutable` with a `.yarnrc.yml` | `node_modules` (none with `.yarnrc.yml`) |
| `bun.lock`, `bun.lockb` | `bun install --frozen-lockfile` | `node_modules` |
| `uv.lock` | `uv sync --locked` | `.venv` |
| `Gemfile.lock` | `bundle install` with `BUNDLE_FROZEN=true` | none |

The `packageManager` field of `package.json` picks the JS manager when its lockfile is there. Else the order is the table order. When `pnpm` or `yarn` is not in the `PATH` of the run, the command starts with `corepack`. A lockfile of Go, Cargo or CocoaPods gives no install. The target writes a marker for each folder and manager in `<data>/verify/target/deps/`, outside the checkout because `git clean` removes untracked files. The marker has the sha256 of the lockfile, the manager, the command, the pins and the platform. When the hash is the same and the output folder is there, the log has `oversire: <lockfile> in <repo>/<path> has not changed. No install.` Else the log has `oversire: <command> in <repo>/<path>`. The limit of one install is 10 min. A failed install gives the run back with the cause `deps` and a `reason` such as `npm ci in o/r exited with 1: <last line>`, `npm ci in o/r passed the limit of 10 min.` or `npm is not on this machine.` Each install writes one `verify.deps.installed` row. A prune of the target (each hour) removes the markers of folders that are gone. A run on this machine does no install.

The Verify settings of a repo can have a prepare command (`oversire verify repo --prepare CMD`). The requester sends it in `POST /v1/verify/remote` (`prepare`). The target runs it with `sh -c` in the main checkout after the installs, with the same env, limit and log. Its output must go to ignored files, because `git checkout --force` and `git clean` reset the rest. The command runs again only when its text or a lockfile hash changes, or with `--fresh` (`fresh` in the body). A failed command gives the run back with the cause `deps`. A run writes one `verify.deps.installed` row with the manager `prepare`. The row does not have the command line.

**Config.** The keys are in `config.json`:

| Key | Default | Meaning |
|---|---|---|
| `verify.slots` | 2 | Runs at the same time. |
| `verify.timeoutMin` | 60 | Limit of one run, in minutes. |
| `verify.background` | true | Run with a low priority (utility on macOS). |
| `verify.env` | none | Names of the env vars that the key covers. |
| `verify.keepDays` | 35 | Days that the ledger and the logs keep a run. |
| `verify.takeRemote` | false | Other machines can send runs here. |
| `hooks.verifyRedirect` | true | The hook refuses test and build commands. |

The daemon reads `verify.env`, `verify.timeoutMin`, `verify.background` and `verify.keepDays` at its start. `verify.slots` and `verify.takeRemote` change at once with `PUT /v1/verify/machine`.

**Routes.** `GET` and `POST` use the access shown.

| Route | Access | What it does |
|---|---|---|
| `POST /v1/verify/runs` | loopback | Body `VerifyRequest` `{argv, dir, env?, full?, fresh?, session?}`. Answers `{answer, run, waiter}`. The env is for the run only. It is never stored or logged. |
| `GET /v1/verify/runs` | member | List runs: `repo`, `state`, `after`, `limit` (at most 200). |
| `GET /v1/verify/runs/{id}` | member | One run. `wait=<duration>` (at most 60 s) blocks until the run starts, stalls or ends. |
| `GET /v1/verify/runs/{id}/log` | member | The log from the byte `after`, or the last `tail` bytes. `wait` (at most 30 s) blocks for new bytes. The answer is `{data, next, done, spans?}`. `spans` are the parts of the run (package, suite or file) with their state. |
| `DELETE /v1/verify/runs/{id}/waiters/{waiter}` | loopback | A waiter leaves. |
| `POST /v1/verify/runs/{id}/cancel` | member | Stop the run and wait up to 12 s for its end. The call goes to the machine that asked for the run. |
| `POST /v1/verify/runs/{id}/again` | member | Body `VerifyAgain` `{fresh?, full?}`. Run the command of a run that is over one more time. The call goes to the machine that asked for the run. |
| `GET /v1/verify/machines` | member | The load of this machine and of each member of the group (`VerifyMachines`). |
| `GET /v1/verify/load` | member | `{machine, slots, running, queued, takeRemote, refuses?, toolchains?, warm?, installs?}`. `refuses` tells why the machine takes no run of another machine now. `toolchains` and `installs` are set only when `takeRemote` is on. `installs` lists the managers that can install a pinned toolchain here: `mise`, `go`. `warm` lists the repos that have a slot folder. |
| `GET /v1/verify/stats?days=7\|30&org=` | member | The `VerifyStats` of the ledger of this machine: the requests, the hours, the waits, the repos and the slots. The `org` filter applies to the counts and the repos. Body in `contract/schema/verify-stats.json`. |
| `GET /v1/verify/placement` | member | `{order, place, updatedAt?, updatedBy?}`. A member daemon forwards the call to home. |
| `PUT /v1/verify/placement` | member | Body `{order, place}`, at most 16 KiB. A machine that is not in the group gives 400. A change writes a `settings.changed` row (`section` `verify`, keys `order` and `place`) and sends the frame `verifyPlacement`. Forwarded to home. |
| `GET /v1/verify/machine` | a paired device or loopback | `{slots, takeRemote}` of this machine. |
| `PUT /v1/verify/machine` | a paired device or loopback (a daemon gets 403) | Body `{slots, takeRemote}`. Slots go from 1 to 32. It writes `config.json` and applies at once. |
| `POST /v1/verify/ledger/claim` | member | Home only. Body `VerifyClaim`. Answers `{state, run}`: `cached`, `running` or `claimed`. |
| `PUT /v1/verify/ledger/runs/{id}` | daemon or loopback | Home only. The machine of the run, or the machine that claimed it, writes the record. 403 for other machines. |
| `GET /v1/verify/ledger/runs/{id}` | member | Home only. One run. `wait` (at most 60 s) blocks until the run ends. |
| `GET /v1/verify/ledger/runs` | member | Home only. The same query as `GET /v1/verify/runs`, plus `tree` and `key`. |
| `GET\|POST /v1/verify/git/{owner}/{name}.git/...` | daemon | Target. Git smart HTTP (`git http-backend`) for the mirror checkout. It takes only `refs/oversire/verify/*`. |
| `POST /v1/verify/remote` | daemon | Target. Body `VerifyRemote`. 202 takes the run. 409: `No free slot.`, `The disk of <machine> is almost full.`, `The toolchain differs: <list>.` (a pin that the target cannot install), `The env differs.`, `The command <name> is not on <machine>.` (the PATH of the pins does not have it), `The commit is not on this machine.`, `The commit of the link <path> is not on this machine.`, `Cannot install <tool> <version> with mise: <why>`, `Cannot download <go toolchain>: <why>` or `The install of <tool> <version> passed the limit of 5 min.`. 400: `The run is not valid.` or `The links are not valid.` (a bad slot path, repo or head of a link, more than 16 links, two paths that overlap, or `path` with no links). |
| `PUT /v1/verify/remote/{id}/files` | daemon | Target. A tar (`application/x-tar`, at most 200 MB) of the changed and new files, and the list `.oversire-deleted`. The query `link=<n>` sends the tar of link n; with no query, the tar is for the repo. 400 for a path that is absolute, has `..` or is in `.git`. 404 `The run does not wait for files.` |
| `POST /v1/verify/remote/{id}/cancel` | daemon | Target. Stops a placed run. |

The bodies are in `contract/schema/verify-run.json`. A change of a run changes the signal `verify` of the live stream.

**Events.** An ended run writes one `verify.run.ended` row, with the id `verify:<run>:ended`. The actor is the agent of the working session in the repo, else a human. The row has the tool, the state, the exit code, the time and the machine. `waitMs` is the time in the queue. `durationMs` is the run time. `path` is the folder from the repo root. A run at the repo root has no `path`. For a placed run, `waitMs` is the wait on the machine that ran it. The row does not have the command line, the output or the env. The key is cut to 12 characters. A cancelled run gives no row. The machine that ran the test writes the row, and the row has `machine` and `requester`. The requester of a placed run writes no row. A machine that installs a pinned tool for a run (`source` is `mise` or `settings`) writes one `verify.toolchain.installed` row with the id `verify:<run>:<tool>:installed`, the actor `system` and the item of the run. The payload has `run`, `repo`, `tool`, `version`, `source`, `machine`, `requester` and `durationMs`. It does not have the command line. A machine that installs the project packages of a checkout, or runs the prepare command, writes one `verify.deps.installed` row with the id `verify:<run>:<repo>:<path>:<manager>:deps` and the actor `system`. The payload has `run`, `repo`, `path`, `manager`, `lockfile`, `machine`, `requester` and `durationMs`. It does not have the command line.

**Privacy.** The command line leaves the machine for no member that is not loopback: a member gets the run with no `command`, except the machine of the run itself. The log leaves the machine only to a daemon of the group that placed the run there, and to a paired device of the group. The hub and the cloud get no command and no log. The key holds hashes of env values, not values. The log can hold what the command prints, so it stays in the data folder with mode 0600.

**CI attestation (OVERSIRE-637).** A full local pass can stand in for the test steps of a CI job. The feature is `verify-attest` in `GET /v1/whoami`. The Verify settings of a repo (`oversire verify repo`, or section Tests of the project settings) list the CI jobs that Verify covers. Each job has a list of commands `[<path>:]<command line>`: the path is the folder from the repo root. A job is covered when each of its commands has a passed full run on the tree. A job with no commands needs one full pass of any command on the tree. A job `*` with a workflow covers all the jobs of the workflow; its status name is the workflow name. A pass from any machine covers a job. With a system list, a Linux pass can thus cover a Mac job. Do not list a system when the tests have code for one system only.

When git pushes to a GitHub remote, the git watcher of the machine that pushed sees it in the reflog. The daemon gets the tree of the commit and asks home which jobs a full pass covers (`GET /v1/verify/covered`). For each covered job that has no record yet, it runs `gh api --method POST repos/<owner>/<name>/statuses/<sha> --input -` with the body on stdin. The status is `success`, the context is `oversire/verify/<job>`, and the text is `Local pass on <machine>, <time>, <end time UTC>`. The text has no command, no output and no URL. Then home keeps a record (`POST /v1/verify/statuses`), and the daemon writes one `verify.status.posted` row with the id `verify:<sha>:<job>:status`. A record stops a second post of the same job on the same commit. A `gh` error writes a warn line one time for each repo and error text, and no record, so a later push or pass tries again. When the pass ends after the push, the end of the run posts the status, for the pushes of the last hour.

**The guard.** The composite action `oversire/cli/actions/verify-guard` is the first step of a CI job. It accepts the status only from the logins in its `logins` input, and waits for it up to `timeout` seconds. An earlier successful run of the same workflow on the same tree also covers the job, when the guard did not skip that job. The guard never fails the job. Signing, notarization and deploy steps always run. See `actions/verify-guard/README.md`.

**Push check.** The daemon writes a pre-push hook into each repo that the git watcher knows, each 10 min and after a change of the settings. It writes `<git dir>/hooks/pre-push` only when the file does not exist and `core.hooksPath` is not set. The hook has the line `# oversire verify push-check v1`. The daemon changes or removes only a hook with that line. With the push check `off`, it removes its hook. For a repo with husky, lefthook or another hook, `oversire verify push-check status` gives the line to add: `oversire verify push-check "$@" || exit $?`. The hook runs `oversire verify push-check`, and exits 0 when `oversire` is not on the PATH. For each pushed ref, the check asks the local daemon (limit 3 s) if a full pass covers the tree.

| Mode | No full pass |
|---|---|
| `warn` (default) | A line on stderr with the jobs that have no pass and a command to run. The push goes on. |
| `block` | The same line, and `To push anyway: OVERSIRE_VERIFY=off git push, or git push --no-verify.` Exit 1. |
| `off` | No check. |

A deleted ref is not checked. With `OVERSIRE_VERIFY=off`, with no daemon, or with an offline home, the push goes on. Only `block` with no pass stops a push.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/verify/covered?repo=&tree=` | member | Home. `VerifyPushCheckAnswer` `{mode, covered, missing?, runs?}`. |
| `GET /v1/verify/statuses?repo=&sha=` | member | Home. The status records of a commit. |
| `POST /v1/verify/statuses` | daemon or loopback | Home. Body `VerifyStatus`. 201, or 409 when a daemon posted the status before. |
| `GET /v1/verify/push-check` | loopback | The pre-push hook of each repo, from the last check. |

The settings take at most 50 jobs. A job needs a name, a `*` job needs a workflow, and a command cannot be empty. Else `PUT /v1/verify/settings` gives 400. A pin must be `TOOL@VERSION` with an exact version: `Give the pin as TOOL@VERSION, not "x".`, `The pin "node@22" needs an exact version, such as golangci-lint@2.14.0.`, `Verify cannot pin daemon.`, `The tool node has two pins.` or `Give at most 32 pins.`. Home sorts the pins by tool. Home deletes the status records with the runs, after `verify.keepDays`.

### Verify findings

The code is in `internal/checks/finding/`.

The home daemon keeps 35 days of CI history in `<data>/telemetry.db` (the tables `ci_runs` and `ci_jobs`). The daemon writes it from the documents of the kind `checks.history` (one doc for each repo and UTC day, id `<owner>/<repo>/<yyyy-mm-dd>`; the features are `ci-history` and `verify-findings`). Each hour (the first run is 2 min after the start) the home daemon runs 12 detectors over the last 30 days and keeps the findings in `<data>/core.db` (the tables `finding_*`). A member daemon does not run them: its routes forward to home.

The detectors are `passedInputs`, `doubleTrigger`, `staleRuns`, `noTimeout`, `coldBuild`, `releaseTestsAgain`, `fanOut`, `flaky`, `reruns`, `pushBeforePass`, `machineSetup` and `mapError`. A repo with less than 7 days of history gets only `noTimeout`, `doubleTrigger`, `machineSetup` and `mapError`. `pushBeforePass` and `passedInputs` use the Verify ledger when the daemon has one, else they use the CI history alone. The finding id is `vf_` and 16 hex characters of the hash of `detector|repo|subject`. The states are `new`, `open`, `inProgress`, `fixed` and `ignored`. Only the detector sets `fixed`: a rate detector waits 3 days with runs and no evidence. A `fixed` finding opens again when the waste returns. An `ignored` finding opens again at its `until` time. `inProgress` needs an `item` or a `session`. An `inProgress` finding with a runbook `run` opens again when the evidence has a run that started more than 24 h after the end of that runbook run. When the end is not known (no `run`, the run did not end, or the run is on the daemon of another machine), the finding opens again 14 days after the change to `inProgress`. Both changes write `verify.finding.changed` with the detector as actor.

While the daemon owns the automatic work, it asks the AI engine on Monday after the digest hour, one time each ISO week. `oversire verify findings rank` (action `finding.rank`) asks now. The result is a rank, a reason (`why`), a fix type, a fix shape, a proposed diff and steps on each finding that it names, and the What changed note of the week. After a failed AI task, the daemon tries again in one hour. The AI never changes the state. The AI fix replaces the fix of the detector, and the hourly run of the detectors keeps the AI fields. A new rank list removes the rank of the other active findings.

| Route | What it does |
| --- | --- |
| `GET /v1/verify/findings?state=&repo=&org=&limit=&after=` | A `VerifyFindingsPage` `{findings, counts, next?, lastRun?}`. `state` takes a comma list. `counts` ignores the `state` filter. |
| `GET /v1/verify/findings/{id}` | One finding. 404 for an unknown id. |
| `POST /v1/verify/findings/{id}/state?by=human\|agent` | Body `VerifyFindingPatch` `{state, reason?, until?, item?, run?, session?, pr?}`. `ignored` needs a `reason`. `inProgress` needs an `item` or a `session` (400). A user cannot set `fixed` (400). |
| `POST /v1/verify/findings/run` | Run the detectors now. Answers the `Report`. |
| `POST /v1/verify/findings/ai` | Body `VerifyFindingsAI` `{week, at, model?, findings, note?}` (at most 1 MiB). Answers `{"updated": n}`, the number of named findings that exist. It skips an unknown id. A bad week, an empty id, a rank below 1, an unknown fix or fix shape, or a note with no text refuses the full body (400). Each changed finding sends the frame; there is no event row. |
| `GET /v1/verify/note` | The newest What changed note, `VerifyNote` `{week, text, at, model?, since?, until?}`. 404 when the home has no note. |

A new finding writes the event `verify.finding.opened`. A change of state writes `verify.finding.changed`. Both change the signal `findings` of the live stream.

`oversire verify findings [--state S]... [--repo R]... [--org O] [--limit N] [--json]` lists them. `findings show ID`, `findings ignore ID --reason R [--days N|--always]`, `findings state ID new|open|inProgress [--item KEY] [--session ID]`, `findings run` and `findings rank` do the rest. `findings show` also prints the AI fields (the diff is marked "proposed, not checked") and the links: item, run, session and PR. The list has the What changed note above it. `findings show ID --prompt` prints the text of "Copy prompt" (the field `prompt` of `GET /v1/verify/findings/{id}`).

### Test maps

A test map tells Verify which tests a change needs (OVERSIRE-636). It lives in `internal/checks/testmap/`. One map belongs to one repo (`owner/name` of origin). The bodies are in `contract/schema/test-map.json`.

**Map.** A map has suites. A suite has an ID (`<kind>:<root>`), a kind (`swiftpm`, `go`, `xcode`, `node`, `cargo` or `ai`), a root folder and rules. A rule is a glob from the repo root and a target: `none` (the change needs no test), `all` (each unit of the suite runs) or `units` (the named units run). The first Verify run of a known test command in a checkout makes the map, with the default rules (Markdown, `docs/**`, `LICENSE*`, `.github/**` and `.gitignore` give `none`). The state of a map is `active` or `off`. A map that is off selects nothing.

**Graphs.** An adapter reads the build graph of a suite: the units and the files that each unit reads. SwiftPM uses `swift package describe`, Go uses `go list -deps -test -json`, Xcode reads the shared schemes and test plans, Node reads the workspace `package.json` files, and Cargo uses `cargo metadata`. An `ai` suite has no graph: its units come from the map. A daemon keeps the last graphs in `<data>/testmaps/graphs/` (10 at most). It reads a graph again when a manifest changes, or when the adapter finds a new import in the changed files. A graph of the default branch, or from `refresh`, goes to home.

**Selection.** The broker asks the selector before it runs a command. The key of a unit is the sha256 of the global inputs of the Verify key (toolchains, locks, links, env), the suite, the unit, its args, the flags of the command, the hash of the files that the unit reads, and one hash of the files of the `all` rules plus the unmapped files. An unmapped file is a file under the suite root that no unit reads and no rule covers. The mode of a selection is:

| Mode | When | Run |
|---|---|---|
| `off` | No map, the map is off, or the command has no known form | The command as it is, with the Verify key. |
| `cached` | Each unit has a pass for its key | No run. The answer is `cached`. |
| `some` | Some units have a pass | The command for the other units only. |
| `all` | No unit has a pass | The command as it is, with a run key from the unit keys. |
| `full` | `--full` or `--fresh` | The command as it is, with the Verify key. |

A run that passes writes a unit pass for each unit. A run that fails writes a pass for each unit that the output shows as passed. A unit that fails in a `full` run while the ledger has a pass for its key is a suspect: the map has an error. Home keeps the suspects for 35 days.

**Unit passes.** Home keeps the unit passes of the group in the table `verify_unit_passes` of `<data>/core.db`. A member asks home. When home does not answer, it uses its own ledger. The passes go with the runs after `verify.keepDays`.

**Book.** Home keeps the maps in `<data>/core.db` (the tables `testmap_*`): the maps, the last 100 revisions of each map, the newest graph of each suite, the unmapped files of the newest checkout, the suspects, and the Verify settings of each repo. A write gives the base revision. A base that is not the current revision gets 409. A member keeps the maps that it read in `<data>/core.db`, and it selects from that cache when home does not answer. A move of home copies the book of the old home (`TakeHome`), or seeds the maps from the cache when the old home is offline.

**AI drafts.** An AI job can propose a map (`POST /v1/test-maps/proposal`). The proposal waits. It changes nothing until a human approves it. With no map, the proposal makes revision 1 in the state `off`.

**Verify settings.** The Verify settings of a repo (`VerifyRepoSettings`: the push check `warn`, `block` or `off`, and the CI jobs that Verify covers) are in the book, beside the map. `GET|PUT /v1/verify/settings?repo=` reads and writes them. A repo with no record gives the push check `warn` and no jobs. The settings can hold `pins` (see Pins). A change of the pins through the web UI writes `verify.pins` in the `project.settings_changed` row.

| Route | Access | What it does |
|---|---|---|
| `GET /v1/test-maps` | member | Home. `repo=` gives one map, `prefix=` the maps of an owner, none gives all. Each map has its graphs, unmapped files and suspects. |
| `PUT /v1/test-maps?repo=` | member | Home. Body `TestMapPut` `{base, state, suites, project?}`. 409 for a stale base, 400 for a map that is not valid. `actor=system` is for a daemon or loopback only. |
| `GET /v1/test-maps/history?repo=&limit=` | member | Home. The revisions, newest first. |
| `GET /v1/test-maps/revision?repo=&rev=` | member | Home. One revision. |
| `POST /v1/test-maps/restore?repo=` | member | Home. Body `{revision, base}`. Writes the old map as a new revision. |
| `POST /v1/test-maps/proposal?repo=` | member | Home. Body `TestMapProposal`, mode `draft` or `check`. |
| `POST /v1/test-maps/decide?repo=` | member | Home. Body `{base, approve, suites?}`. 409 when there is no proposal. |
| `PUT /v1/test-maps/graph?repo=` | member | Home. Body `TestGraph`. The newer graph wins. |
| `PUT /v1/test-maps/unmapped?repo=` | member | Home. Body `TestUnmapped`. |
| `POST /v1/test-maps/suspects?repo=` | member | Home. Body `TestSuspect`. |
| `GET /v1/test-maps/export` | daemon or loopback | Home. All maps, revisions and settings, for `TakeHome`. |
| `POST /v1/test-maps/refresh?repo=` | member | The machine with the checkout. Reads all graphs again. 404 with no checkout. |
| `GET /v1/test-maps/outline?repo=` | member | The machine with the checkout. The paths (at most 400), the folder counts, the manifests and the test lines of the CI workflows, for an AI draft. |
| `POST /v1/test-maps/explain` | loopback | Body `{dir, argv}`. The selection, with no run. |
| `GET /v1/verify/settings?repo=` | member | Home. The Verify settings of a repo. |
| `PUT /v1/verify/settings?repo=&project=` | member | Home. Body `VerifyRepoSettings`. |
| `POST /v1/verify/unit-passes/query` | member | Home. Body `{keys}` (at most 2000). Answers `{passes}`. |
| `POST /v1/verify/unit-passes` | daemon or loopback | Home. Body `{passes}`. The newer pass of a key wins. |

A member forwards each home route to home. A change of a map changes the signal `testmap` of the live stream.

**Events.** A change of a map writes one `verify.map.changed` row. The id is `testmap:<repo>:<rev>` for a new revision, else `testmap:<repo>:<action>:<ms>`. The actor is the human, the system (a new map or a new graph) or the AI engine (a proposal). A PUT of the settings with `project=` writes a `project.settings_changed` row with the fields that changed. The feature `test-maps` in `GET /v1/whoami` tells that the routes exist.

### Direct orders

A paired device of the group can give work orders to the daemon without the cloud hub. The bodies are `WorkOrder` and `WorkOrderResult` of `contract/schema/work-order.json`. The orders go through the same expiry and journal (`orders.json`) as the hub orders. They do not use the allow list: the group is the trust boundary. A daemon credential gets 403: daemons do not order each other.

| Route | What it does |
|---|---|
| `POST /v1/orders` | Takes a `WorkOrder` and answers 202 `{order}`. The order runs in the background. A known order id does not run again: the daemon answers 200 `{state, result?}`. |
| `GET /v1/orders/{id}` | Answers `{state, result?}`. `state` is `queued` or `acked` while the order runs, then `done`, `failed` or `expired`. An unknown id gets 404. |
| `POST /v1/runner-sessions/{id}/permission` | Body `{permission, allow}`. Answers the pending permission prompt of an `oversire` session with a `sessionSend` order, and answers 200 with that order. 404: no such session. 409: no such prompt is pending. 410: the prompt has expired. |
| `POST /v1/runner-sessions/{id}/answer` | Body: a `RunnerAnswer` `{id, items, note?}`. Answers the open question of an `oversire` session with a `sessionSend` order that expires in 60 min, and answers 200 with that order. 404: no such session. 409: no such question is open. |

Each change of an `oversire` session goes into the session book (`/v1/sessions`, source `wire`).

### Runtimes

The daemon owns the agent runtimes of this machine: `oversire`, and `orca` when the Orca CLI is on the machine. A client talks only to the daemon, never to a runtime. The bodies are in `contract/schema/daemon.json`. A new runtime needs no client change: see [docs/adding-a-runtime.md](docs/adding-a-runtime.md). Start, stop, read, send and history go through the direct orders.

| Route | What it does |
|---|---|
| `GET /v1/runtimes` | A `DaemonRuntimesPage`: for each runtime, `installed`, `reachable`, `version`, `error` and the `capabilities` (Capability values). A runtime that is not reachable has no capabilities. The serve role adds `runbooks` to each reachable runtime: the daemon runs runbook steps on it (see "Runbooks"). `stream` tells the state of the live session view: `live`, `pairing` or `textOnly` (with the `reason`). |
| `POST /v1/runtimes/{id}/retry` | Connects the live view of the runtime again, when the runtime can, and probes it. Answers the new `DaemonRuntime`. 404: no such runtime. `/ui/settings/machines` calls it. |
| `POST /v1/runtimes/{id}/pair` | Body `RuntimePair` `{link}`. The daemon checks the link with the runtime, then keeps it in the Keychain. Answers the new `DaemonRuntime`. 400: the link did not pair. 404: no such runtime. 501: the runtime takes no link. `stream.pairable` tells which runtimes take one. |
| `DELETE /v1/runtimes/{id}/pair` | Forgets the pairing link. Answers the new `DaemonRuntime`. |
| `GET /v1/runtimes/{id}/agents` | A `RuntimeAgentsPage`: the agent kinds that the runtime detects, with `id`, `name` and `default`. An empty list has a `reason`. The daemon keeps the list of Orca for 10 minutes. 404: no such runtime. 501: the runtime does not list agent kinds. |
| `GET /v1/runtimes/{id}/agents/{agent}/models?repo=` | An `AgentModels` with the source `orca`: the models of the agent kind, with their `efforts`. `repo` lists them for the main Orca workspace of that repo. The daemon keeps each list for 10 minutes. 404: no such runtime, or the runtime does not list the agent kind. 501: the runtime does not list agent kinds. |
| `GET /v1/repos` | A `DaemonReposPage`: the repos of each runtime with a catalog. A runtime that fails gives no repos. The daemon keeps the list for 30 s. |
| `GET /v1/workspaces` | A `DaemonWorkspacesPage`: the workspaces with their terminals. `errors` has the error of each runtime that fails. The daemon keeps the list for 2 s, and a start, a stop or a remove clears it. Parallel requests share one fetch. A failed fetch gives the last good list. |
| `DELETE /v1/workspaces/{id}` | Body `WorkspaceRemove` `{runtime, force, runHooks}`. Answers a `WorkspaceRemoval` `{warning?}`. Escape a `/` in the id as `%2F`. 404: no such runtime or workspace. 501: the runtime cannot remove. The main checkout of a repo cannot be removed. |
| `POST /v1/files` | Body `WorkspaceFiles` (1 to 20 files, 25 MB together, base64 data). Plain file names only: no `/`, no leading dot, no two files with the same name. The daemon writes the files into a new folder `<data>/files/<id>/` and answers `WorkspaceFilesResult` `{paths}`. It removes the folders older than 7 days. |
| `GET /v1/agents/{agent}/models` | An `AgentModels` `{agent, models, source, reason?}`: the models of one agent CLI on this machine, through agent-wire (`source` `wire`). The list stays in a cache for 10 minutes. A CLI that cannot list, or a probe that fails, gives an empty list, `source` `none` and the `reason`. 404: the daemon does not know the agent. The agent editor of the web UI reads it. |
| `POST /v1/reveal` | Loopback only. Body: a `SessionRef`. Shows the terminal in the runtime UI, and answers 204. 404: no such runtime or session. 501: the runtime cannot show it. |
| `POST /v1/sessions/{id}/resume` | Member access. Body `ResumeRequest` `{at?}`. Plans a resume of a limited session now or at a time, and answers the `DaemonSession`. 404: no such session. 409: the session is not limited. 400: the time is more than 7 days ahead. |
| `GET /v1/needs` | Member access. A member passes the call to the home. A `NeedsList` `{rows, working, waiting}`: what waits for the user, one row for each item, the most urgent first. `waiting` counts the rows where an agent waits. Each row has the calls of its buttons. |
| `POST /v1/needs/snooze` | Member access. Body `NeedsSnooze` `{id, hours?}`. Hides one row for `hours`, default 24. A new event of the row shows again. 400: not the id of a row. |
| `GET /v1/items/{key}/catch-up` | Member access. A member passes the call to the home. A `CatchUp`. 404: no item of the key. |
| `POST /v1/items/{key}/catch-up/recap` | Member access. The AI job `recap` reads the rows since the last look. Answers the `CatchUp`. A recap of the same rows stays. 409: nothing is new, or no AI engine. 503: the AI did not answer. |
| `POST /v1/items/{key}/catch-up/confirm` | Member access, people only. Body `CatchConfirm` `{id}`. Answers the `CatchUp`. 404: no such choice. |
| `POST /v1/items/{key}/seen` | Member access, people only. Sets the last look. Answers the `CatchUp`. |
| `GET /v1/item-images/{id}?key=` or `?project=&intake=` | member | The bytes of a picture of an item or of an intake item: PNG, JPEG, GIF or WebP by content, at most 20 MB. An id that is not a picture of the item gets 404. |
| `GET /v1/item-files/{id}?key=` | member | The bytes of a file of an item, as a download (`Content-Disposition: attachment`). A member sends the call to home. The command is `item attachment get`. |
| `PUT /v1/item-files/{sha256}` | member | Body: the file, `application/octet-stream`, at most 100 MB. The home keeps the bytes for a later `item.attach`. 201: new bytes. 204: the home has them. 400: not a SHA-256 hash. 413: too large. 422: the bytes have a different hash. |
| `GET /v1/ci/digest` | member | The last digest of the morning: `day`, `facts` and `summary`. An empty `day` means that there is none. |
| `POST /v1/sessions/{id}/handover` | Member access. Body `SessionHandover` `{view}`, with `chat` or `terminal`. Moves an `oversire` session between its chat (agent-wire) and the agent CLI in a terminal, and answers 202. A move to the terminal starts at the end of the turn. A move to chat waits until the user quits the agent CLI. The `view` of the session in `/v1/sessions` and in the `session` frames tells where it is. 400: a bad view. 404: no such session. 409: the session ended, starts, or moves now. 501: the agent CLI has no resume command (only claude and codex have one). The runtimes that can move a session have the capability `sessionHandover`. |

### Runbooks

A runbook is a fixed list of steps on one item (OVERSIRE-349). Each step is one agent session in the workspace of the item, and the step ends when its agent runs `oversire step done`. When the session of a step stays done for 45 s with no verdict, the step ends and the run pauses. The wait lets a background sub-agent of Claude work on after the end of the main turn. The bodies are in `contract/schema/runbook.json`. The daemon keeps each run in `<data>/core.db`, as a document of the kind `flow.runbooks` with the run id, so a run goes on after a restart. The first start copies the old files `<data>/runbooks/<run>.json` one time. The daemon does not read them again (see [Old data files](#old-data-files)). A client finds these routes by the capability `runbooks` in `GET /v1/runtimes`.

The runbooks are in the shared settings (`projects.runtime.runbooks`). The daemon checks and changes them (`runbook.*` actions). When it takes the automations lease, a list with the old names gets Plan and Ship, and Fix comes one time.

All routes need member access. A daemon credential only reads: a change gets 403. The home daemon can change runs. An agent cannot start or stop a run: it gets 403.

| Route | What it does |
|---|---|
| `POST /v1/runbook-runs` | Body `RunbookStart`. Starts the run and answers 201 with the `RunbookRun`. 400: the runbook is not valid. 403: the caller is an agent. 409: the item has an open run. |
| `GET /v1/runbook-runs?item=<KEY>&open=1` | The runs as a JSON array, newest first. `item` and `open` are optional. |
| `GET /v1/runbook-runs/{id}` | One `RunbookRun`. 404: no such run. |
| `POST /v1/runbook-runs/{id}/approve` | Starts the step that waits at a gate (`pauseBefore`). |
| `POST /v1/runbook-runs/{id}/pause` | Pauses the run. A live step goes on, and the run stops after it. |
| `POST /v1/runbook-runs/{id}/resume` | Goes on. A step that ended, failed or is blocked starts again as a new round. After the round limit of a review, the fix step and the review run one more round. |
| `POST /v1/runbook-runs/{id}/stop` | Ends the run and stops the session of the live step. The workspace stays. 403: the caller is an agent. |
| `POST /v1/runbook-runs/{id}/steps/{step}/done` | Body `StepDone` `{verdict, note?}`. A review takes `pass`, `gaps` or `blocked`. Other steps take `done`, `skipped` or `blocked`. 400: a wrong verdict. 409: the step is not the current step. |
| `POST /v1/runbook-runs/{id}/steps/{step}/retry` | Starts a new round of the step. 409: a step runs now. |
| `POST /v1/runbook-runs/{id}/steps/{step}/skip` | Skips the current step, or a later step before it starts. |
| `PATCH /v1/runbook-runs/{id}/steps/{step}` | Body `StepPatch` `{agent?, launch?, prompt?}`. Changes a step of this run before it starts. A `launch` adds the agent to the run. 400: an agent that the run does not have, with no launch. 409: a round of the step started. |

A change answers the new `RunbookRun`. A refused call answers `{"error":"<text>"}` with 400, 404 or 409. A runbook that is not valid adds the broken rules: `{"error":"The runbook is not valid.","problems":[{"step":"<step id or empty>","text":"<text>"}]}`.

Each change of a run changes the signal `runs` of the live stream.

How a run goes:

- The daemon picks the runtime of the start, else the first reachable runtime with workspaces. Each step is a keyed session start with the key `runbook:<run>.<step>.<round>`, the terminal title `<KEY> · <n> <Step name>` (plus ` · r<round>` after round 1), and the agent of the step. An agent can set its own title: `claude -n <KEY>` shows the item key. In Orca, all steps of an item use the workspace of the item key. The `oversire` runtime uses the worktree of the item key.
- With the place `tab`, each step is a pane of the tab `tab` of the main workspace of `repo`, and the agent starts in `workDir`. The pane title is `<runbook name> <n>/<m> · <KEY>` (plus ` · r<round>` from round 2). The daemon made the group `workDir` before the first step. The feature is `launch-tabs`. `tab` and `workDir` need the place `tab`, and the place `tab` needs a `tab`, else the start is not valid.
- The prompt fills `{key}`, `{url}`, `{title}`, `{item}`, `{workspace}`, `{project}`, `{round}`, `{notes}` (the notes of the start, then the note of each step), `{group}` (the worktree group `.wt/<key>`, with the key in lower case; `{worktree}` is an alias) and `{done}` (`oversire step done --run <id> --step <step>`).
- A review with `gaps` starts its fix step, and then the review again as the next round. After `review.rounds` rounds with gaps, the run pauses. A review with `pass` skips its fix step.
- The step follows its session: a question or a permission is `asks`. A session that ends with no verdict, or a launch that fails, pauses the run.
- The daemon stops an `oversire` step session 10 s after the verdict, because it holds a session slot. An Orca terminal of a workspace stays open. In the place `tab`, the daemon also closes the Orca pane of the step 10 s after the verdict, so a finished step leaves the tab.
- After a restart, a step that is still `starting` with no session after 2 min pauses the run. A step whose session the book does not know 60 s after the start pauses the run. A step on the `oversire` runtime does not wait: the runtime reports its sessions before the runbooks start.

The run controls of `oversire runbook` (`start`, `status`, `approve`, `pause`, `resume`, `stop`, `retry`, `skip`) take an item KEY. The home daemon runs them: it reads the runs of each machine of the group and calls the routes above on the machine of the run. When that machine is offline, the command gives an error. `runbook runs` and `runbook step` call the routes by run id. The other `runbook` commands are daemon actions too.

`oversire step done` calls the loopback API. It prints `Step <n> of <m> <Step name>: <verdict>. Next: <next step, or done, or the run state>.` The note is cut to 300 characters. On a refusal it writes the error of the daemon to stderr and exits with 1.

### Conductor runs

A conductor run is many leaf tickets of one epic or of one parent on one integration branch (OVERSIRE-1149). A conductor session drives the run with the `oversire conduct` commands. The home daemon keeps one record for each run in `<data>/core.db` (kind `flow.conduct`), so a run goes on after a restart. The record is `ConductRun` in `contract/schema/conduct.json`. The merge, finish and report routes come with OVERSIRE-1155 and OVERSIRE-1156.

All routes need member access and run on home: a member daemon forwards the call. A daemon credential only reads: a change gets 403. A daemon passes when it forwards the call of the CLI of its machine.

| Route | What it does |
|---|---|
| `GET /v1/runs?open=1&worker=<KEY>` | The runs as a JSON array, newest first. `open=1` keeps the runs that go on. `worker` keeps the runs with that ticket. |
| `GET /v1/runs/{id}` | One `ConductRun`. 404: no such run. |
| `POST /v1/runs` | The body is a `ConductStart`. 201: the new `ConductRun`. With `dryRun`: 200 and a `ConductPreview` (the plan, the allowed starts, the forecast and the problems); nothing is saved. With `launch`: the daemon of `machine` starts the conductor session `conduct:<run id>` and answers 202 with a `ConductLaunched`; it does not go to home. 409: an open run of the scope, or a ticket of another open run. |
| `POST /v1/runs/{id}/next` | The body is a `ConductNextRequest`. Claims the ready tickets while a slot is free and the pace allows a start, and answers a `ConductNext`: the starts, the held starts with the reason and the time, and the counts. 409: the run is finishing. |
| `PATCH /v1/runs/{id}/workers/{key}` | The body is a `ConductWorkerPatch`. It binds a session or a subagent, sets its machine and root (a session worker on another machine), and moves the state of a ticket: `starting` to `working`, `working` to `parked`, `parked` to `working`, or `starting` to `open` (a release after a failed group). Answers the `ConductRun`. 409: the move is not allowed, or the machine is not in `workerMachines` of the run. |
| `POST /v1/runs/{id}/workers/{key}/report` | The body is a `ConductReport`. A ticket that holds a slot (`starting`, `working` or `parked`) goes to `reported` or `blocked` with its report: its slot is free again. Answers the `ConductRun`. 400: a bad verdict. 409: the ticket is in another state. |
| `POST /v1/runs/{id}/workers/{key}/merge` | The body is a `ConductMerge`. `merged` moves the ticket to `merged` (line `conduct.merged`); a run that a failed gate 2 paused goes back to `running` (line `conduct.resumed`). `conflict` keeps the ticket `reported` with its merge. `gateFailed` keeps the merge commit and the ticket, and pauses the run until a merge of the same ticket passes (line `conduct.paused`). 404: no such ticket. 409: the ticket did not report. |
| `POST /v1/runs/{id}/finish` | The body is a `ConductFinish`. `begin` moves the run to `finishing` and saves no finish. A failed gate 3, a conflict of main (the `note`) or `stopped` moves the run to `waiting` (line `conduct.finished`). A `main` map moves it to `done` and sets `ended`. 409: a ticket is not merged or skipped, or the run is not open. |
| `POST /v1/runs/{id}/pause` | Pauses a running run: no new start, and the workers that run go on. 409: the run is not running. |
| `POST /v1/runs/{id}/resume` | Lets a paused run start again. 409: the run is not paused. |
| `POST /v1/runs/{id}/stop` | Ends the run for good. 409: the run ended already. |

A change answers the new `ConductRun` and adds a line to the log of the run. The kind of the line is `conduct.started`, `conduct.worker_started`, `conduct.paused`, `conduct.resumed` or `conduct.finished`. The actor of the line is the caller: the agent header names an agent. A refused call answers `{"error":"<text>"}` with 404, 409 or 400.

Each change of a run changes the signal `runs` of the live stream.

A `conduct` command takes a run id. Without it, the command takes the open run of the session that runs the command (the conductor), else the only open run. With no open run or many, it exits with 2. The log of a run keeps the newest 500 lines.

#### Workers on another machine

A session worker of a run can start on another machine of the group (OVERSIRE-1158). The run grants it: `conduct start --worker-machines M,...` writes the list into the run record (`workerMachines`), and no command changes the list after the start. Each name is a member of the group, and is not the machine of the run. The grant ends when the run closes. `machine start` stays human only.

The steps, for a ticket KEY on the machine M:

1. `oversire worker start KEY --run R --machine M [--root PATH]` on the machine of the run. The run must list M, else exit 1. The command renders the worker prompt again with the paths of M, removes the group of the ticket on this machine (its branch goes too: it holds no commit), then calls `POST /v1/conduct/remote-workers`. `--root` is the workspace root on M; the default is the root of the run. The run then learns the session, the machine and the root (`PATCH /v1/runs/{id}/workers/{key}`).
2. The daemon of M checks the grant: the caller is the daemon of the machine of the run, the run is open, M is in `workerMachines`, and the ticket is a session worker in the state `starting`. It fetches the run branch from the daemon of the conductor machine into `refs/oversire/conduct/<run>/base` of each repo, makes the mirror run worktree `<root>/.wt/<run branch>/` and the group `<root>/.wt/<key>/`, then starts the session as for a local worker. The root must have a git repo for each repo of the run.
3. The worker reports on M as today: `oversire worker done --report-file <file>`. The UI shots stay on M. `oversire worker wait --run R` on the conductor machine reads the run until the ticket leaves `working`, then prints its new state.
4. `oversire conduct merge KEY` on the machine of the run calls `POST /v1/conduct/fetch` first: the daemon copies the branch `<key>` from M into the local branch `<key>`, and checks each head against the report of the worker. The group on M stays; the user removes it with `oversire worktree rm KEY` on M.

The routes run in each daemon. The daemons talk as daemons of the group, with the group token. Nothing is pushed to a remote host.

| Route | What it does |
|---|---|
| `POST /v1/conduct/workers` | Only a daemon of the group. The body is `RemoteStart` (`run`, `key`, `root`, `harness`, `model`, `account`, `prompt`, `overseer`): the start of step 2. 201: `RemoteStarted` (the session, the group, the branch, the commit of the run branch in each repo). 409: a failed check of the grant. 404: no such ticket. |
| `GET /v1/conduct/git/{run}/{repo}.git/...` and `POST /v1/conduct/git/{run}/{repo}.git/...` | Only a daemon of the group. Git smart HTTP (read only: `git-receive-pack` gets 403) for the branches of the run that are on this machine. The project root is the root of the run on the machine of the run, else the root of a ticket whose worker is on this machine. Only the run branch and the branches of the tickets of this machine are visible (`transfer.hideRefs`). The run must be open. |
| `POST /v1/conduct/remote-workers` | Loopback only. The body is `RemoteStart` plus `machine`. The daemon sends it to the daemon of that machine. 404: the machine has no address. |
| `POST /v1/conduct/fetch` | Loopback only. The body is `FetchRequest` (`run`, `key`). 200: `Fetched` (`heads`, the commit of the branch of the ticket in each repo). 409: the ticket has no report from another machine, or a head differs from the report. |

`oversire conduct status` shows the column `MACHINE` when a ticket has a machine, and the line `workers on: <machine of the run>, <other machines>` when the run has other machines.

### Reviews

The review gate (OVERSIRE-365) shows the work of an agent before it merges. An agent commits to the branches of its worktree group `<root>/.wt/<key>`, does not merge (only the `ship` command of the skill merges, with `oversire review merge`), and hands off with `oversire review ready`. The user reads the diffs in the web UI, adds comments, and submits a round. The daemon sends the round to the session of the key as one prompt. When the user approves, the daemon merges the group locally. It never pushes. The bodies are in `contract/schema/review.json`. A read of the list asks each active machine.

A code review is a worktree group: `<root>/.wt/<name>`, and the key is the name in upper case. Each folder in the group whose `.git` is a file is a repo. A symlink is a link. The roots are the folder repos of the runtimes, plus each root that a hand-off names. The daemon keeps these roots. The base of a repo is the branch of the primary checkout `<root>/<repo>`. A group is in the list when a repo has commits that its base does not have, or changes that are not committed. A plan review is the plan of a Plan session, split at each `##` heading.

| Route | Access | What it does |
| --- | --- | --- |
| `GET /v1/reviews?merged=1` | member | Adds the merged reviews of this machine to the page. The rows come from the records and run no git. A merged local row has `mergedAt` and `landed` (one `LandedRepo` for each repo: path, base, `from`, `to`, `commits`, `source`, `pushed`). An answer with no `merged` query does not change. |
| `POST /v1/reviews/backfill` | loopback | Body `BackfillRequest` `{key?, dryRun}`. Answers `BackfillResult`. It finds the landed range of the merged reviews that have none: from the reflog of the base (exact), else from the commit count (an estimate), else none. A `git.merge` row of an item with no record makes a merged record, only when the row merges the branch of that item. 404: `key` has no merged review. |
| `GET /v1/reviews?kind=code\|plan&keys=<K1,K2>` | member | `ReviewsPage`: the reviews, newest first, and the bases that are not pushed. No `kind` gives both. `keys` keeps only the reviews of these items, in any letter case; it also applies with `all` and `merged`. The daemon keeps the git state of each group and base. A read computes live only the entries whose git files (HEAD, index, refs, logs) changed. The daemon computes a changed entry 1 min after its last change, and each entry each 10 min. It then changes the signal `reviews` of the live stream. It does this also when the session of a review starts or stops to work. |
| `GET /v1/reviews/{key}?kind=` | member | `ReviewDetail`: the summary, the changed files (from the merge base to the work tree, with untracked files), the comments, the rounds and the plan. A code summary has `approval` `{round, at, heads, stale, staleBy?}` after an approve. `stale` is true when the repo heads changed (`staleBy: heads`), or when the agent worked after `at` (`staleBy: worked`). The agent worked when the session is seen in the working phase after `at`, or a hand-off came after `at`. The state stays after the session ends. A later round ends the approval. A folded row has no `approval`: each part has its own. |
| `GET /v1/reviews?fold=1&nofold=<P1,P2>`, `GET /v1/reviews/{key}?fold=1` | member | Fold (OVERSIRE-590). A sub-item whose worktree binding on this machine names a parent shows in the row of the parent. The row gets `parts` (the sub-items in key order, then the parent), and each repo gets `item`. The detail of the parent has the files and the rounds of each part, with `item`. `nofold` lists the projects (key prefixes) that do not fold. Only one level folds. Without `fold`, the answer does not change. |
| `GET /v1/reviews?all=1` | member | The reviews and the bases that are not pushed of all machines of the group. It folds the sub-items, but not those of a project with `projects.settings[P].foldSubitems` off. `machines` names each machine, with `error` when it gave no list. Each `notPushed` entry has its `machine`. A member has 5 s. |
| `GET /v1/reviews/{key}/links?kind=&fold=1` | member | `ReviewLinks`: the Arbor addresses of the changes, of each file and of each landed range. A page adds `#L<line>` or `#O<line>` to a file address. A loopback caller that is not a daemon gets the loopback address of Arbor. Else the address is the tailnet one. `refusal` tells why there is no link. |
| `GET /v1/reviews/{key}/diff?repo=<repo>&path=<path>[&context=full]` | member | `FileDiff` of one file. A diff stops at 3000 lines with `truncated`. With `context=full` the daemon sends the whole file as one hunk with `full`. A file over 20000 lines gets the normal diff. Another `context` value gives 400. |
| `POST /v1/reviews/{key}/comments` | client | Body `CommentDraft`. Answers 201 with the pending `ReviewComment`. |
| `PATCH /v1/reviews/{key}/comments/{id}` | client | Body `CommentEdit`. 409: the comment is not pending. |
| `DELETE /v1/reviews/{key}/comments/{id}?kind=` | client | 204. 409: the comment is not pending. |
| `PUT /v1/reviews/{key}/viewed` | client | Body `ViewedMark`. 204. The mark keeps a hash of the file. When the file changes, the mark goes and the file gets `viewedStale`. |
| `POST /v1/reviews/{key}/submit` | client | Body `SubmitReview`. Answers the new `ReviewRound`. A code approve records the repo heads in `approval`. 409: the agent works on the review, or it has a merge conflict. Pending comments do not block an approve. A request-changes round or a fix ends the approval. |
| `DELETE /v1/reviews/{key}/approval` | client | Withdraws the approval of a code review. 204. The approve round stays. 404: no approval. 409: the review is merged. Writes `review.unapproved`. A sub-item is its own key. |
| `POST /v1/reviews/{key}/merge` | client | Body `MergeRequest`. Answers `MergeResult`. A conflict is 200 with `merged: false`. 409: a check failed. A loopback call can add `caller` (the agent session). The check then skips that session, and the rows have `actorType: agent`. `caller` from Tailscale is 403. |
| `POST /v1/reviews/{key}/fix?kind=code` | client | Sends the fixed prompt "rebase and fix the conflicts". Answers the `ReviewRound`. |
| `POST /v1/reviews/{key}/comments/{id}/reply` | loopback | Body `CommentReply`: the answer of the agent. |
| `POST /v1/reviews/{key}/ready` | loopback | Body `ReviewReady`: the hand-off. Answers `ReviewSummary`. |
| `PUT /v1/reviews/{key}/plan` | loopback | Body `PlanDoc`. Each new plan of a key has the next version. |
| `PUT /v1/reviews/{key}/prs` | member (a client, or the daemon of home) | Body `PRUpdate`: `{prs, cleanup?, caller?}`. It stores the pull requests of the review. A pull request with `mergedAt` makes the review merged and writes `item.shipped` (actor system). With `cleanup` the daemon then removes the group. It keeps a group that a session works in, that has changes that are not committed, or whose branch is not at the pull request head. Answers `PRUpdateResult` `{key, merged, removed, kept}`. |

"client" is a member route that refuses a daemon of the group (403), but not the daemon of home. "loopback" routes are not on Tailscale. The key in the path can be in lower case. A refused call answers `{"error":"<text>"}` with 400, 404 or 409.

The other machines of the group: the detail, `links`, diff, comments, viewed, submit, approval, merge and fix routes take `?machine=<member>`. The daemon sends the request to that member and gives back its status and body. A name that is not a member is 404. A write with the agent header is 403. A merge has 10 min, the other calls 30 s. An old member gives 409 `Update oversire on <machine>.`. After a write on a member, the daemon sends the `review` frame itself.

The tracker writes: `SubmitReview.writeTracker` posts the round as one comment (with `postToTracker`), and sets an approved plan and its sub-items to Todo. `MergeRequest.setDone` comments on each merged group and sets it to Done, the sub-items first. The parent gets Done only when all its groups are merged. The home does the writes, also for a review on a member. A failed write does not undo the submit or the merge: the answer has `trackerError`. Without these fields, the daemon writes nothing.

Each change changes the signal `reviews` of the live stream.

How a round goes:

- Submit makes round N from all pending comments. Approve sends nothing. Request changes builds one prompt: each comment with its id, anchor and excerpt, then the rules (do not merge, answer each comment, run the tests, hand off). The prompt also repeats each comment of an earlier round that went (or failed) and has no answer, for example when the session ended in the round.
- The session of a code review is a session in the group folder, a session with the start key `work:<KEY>`, or the last known session. The session of a plan has the start key `plan:<KEY>` or `refine:<KEY>`, or a `plan:` key of many items (`plan:<KEY>+<KEY>`) that holds `<KEY>`.
- An idle session gets the prompt now (`sent`). A session in a turn gets it at the end of the turn (`queued`). When the session ended, a new session starts in the same folder with the agent of the submit, else the agent of the last session (`newSession`). A second round waits behind the first. A failed delivery goes into `error` of the round. The call still works.
- Merge checks first: no session in a turn other than `caller`, clean worktrees, primary checkouts on a branch, and commits to merge. A primary checkout can have changes that are not committed, but not in a file that the branch changes. Then each repo in merge order rebases on its base when it is behind, and the base takes the branch with `merge --ff-only`. All or none: a rebase conflict aborts the rebase, puts each merged base back to its old head and sets the state `conflict`. `removeGroup` removes each worktree with git, deletes the merged branch and the links, then removes the empty group folder. A folder with other files stays. With `caller`, pending or submitted comments of the user are 409.
- `MergeRequest.items` merges the groups of the key and its sub-items from the parent review (OVERSIRE-592). Each item is the key or a sub-item of it. The checks of all groups run first. Then the groups merge in order: the sub-items in key order, then the key. A later group rebases on the base that an earlier group moved. All or none: a conflict puts each base back to its first old head and sets the state `conflict` on the review of that group. The error starts with its key. Each `RepoMerge` has its `item`. Each group gets `review.merged`, its `git.merge` rows and its `item.shipped` row. An item that is not a sub-item is 400. An item with no group is 404.
- The config `review.order` sets the merge order, for example `{"review":{"order":["cli","oversire","cloud"]}}`. Other repos come after, in alphabetic order.
- The daemon keeps each review and the roots in `<data>/core.db`, as documents of the kind `code.reviews` with the ids `<kind>-<KEY>` and `roots`. The first start copies the old files of `<data>/reviews/` one time. The daemon does not read them again (see [Old data files](#old-data-files)).

The agent commands call the loopback API:

- `oversire review ready [--key K] [--kind code|plan] [--note <text>] [--plan <file.md>]`. In a group folder, the group gives the key and the root. `--key` wins over the folder. For a plan, `--plan` reads the Markdown file (a path from the working folder), and the root of the plan is the working folder, or the workspace root when the folder is in a group. The `#` heading is the title, the text before the first `##` heading is the block "Summary", and each list line of a block "Sub-items" is a sub-item (`- KEY-1: Title` or `- Title`). The note is cut to 300 characters. The command prints the comments that have no answer.

#### Pull request mode

A project has the review mode `local` or `pr` (OVERSIRE-615). In PR mode the team reviews the work on GitHub. The action `project.review` tells the mode. The daemon stores the mode and the pull requests in the review record (`mode`, `prs` on `ReviewReady` and `ReviewSummary`).

- `oversire review ready` asks the daemon for the mode of the folder. In PR mode, for each repo in the group, it runs `git push -u origin <branch>`, then calls `review.openPR`. The title is the title of the item, or `--title`. The body is the note, the commit subjects and the line `Item: <KEY>`, or the file of `--body-file`. It prints `PR #N is open: <url>`. When the mode is unknown (the daemon does not answer), it prints a note on stderr and runs the local flow.
- `oversire review merge` uses the mode of the stored record, else the mode of the daemon. In PR mode it checks that each key has a pull request, sorts the pull requests with `review.order`, and waits for the CI of all of them. Then it calls `review.mergePR` for each one. `--ci-only` stops after the CI and merges nothing. `--timeout` is the total CI wait (default 30 m). If the daemon has no pull request yet ("OverSire has no PR #N"), the wait uses the head commit of the pull request. With `--remove-group` it then sends `PUT /v1/reviews/{key}/prs` with `cleanup`. When all pull requests are merged, it fetches each base and fast-forwards the local base: with `git fetch origin <base>:<base>` when no worktree has the base, else with `git merge --ff-only` in that worktree. It never stashes, resets, rebases or pulls. It prints one line for each base, and a skip does not change the exit code. `--json` has the result in `bases`. Exit 0: merged. 1: no pull request, a closed pull request, an untracked repo or a failed call. 2: bad usage. 3: no daemon, or the daemon cannot answer. 4: GitHub refused the merge. 5: the CI failed or was cancelled. 6: the CI is pending at the timeout.
- `POST /v1/reviews/{key}/merge` refuses a review with the mode `pr`: the merge is on GitHub.
- A local merge is the same as before.

- `oversire review reply [--key K] <comment id> "<text>"`. Without a key, the group of the working folder gives it, else the daemon finds the review that has the comment.
- `oversire review ls [--kind code|plan] [--all] [--json]` shows the reviews of this machine, or with `--all` of all machines.
- `--machine M` on `review show`, `diff`, `comment`, `submit`, `fix`, `unapprove` and `merge` names the machine of the group that has the review. An agent cannot write on a different machine. A write from a member to a different machine gets 403: run it on the home.
- `oversire review merge <KEY> [--sub-items] [--remove-group] [--session ID] [--json]` merges the group through the daemon, with the same engine as the web UI. It sends `caller` with the session of the agent: `--session` (default `$CLAUDE_CODE_SESSION_ID`, else `$CODEX_THREAD_ID`, else `$OPENCODE_SESSION_ID`), `$ORCA_PANE_KEY` and `$OVERSIRE_SESSION`. In OpenCode, OverSire does not use `$ORCA_PANE_KEY`. It sends `caller` when any of these is set, including `$ORCA_PANE_KEY` alone. A pane key that matches no daemon session is a human in an Orca terminal: the merge of the human. `--sub-items` merges the open parts of the review of the key, all or none. Exit 0: merged. Exit 4: not merged (a conflict or a stop of the engine). Exit 2: bad usage. Exit 1: the daemon refused (400, 403, 404, 409), or no daemon answers. It sets no Done: run `oversire item done <KEY>`, or add `--set-done`. With `--set-done` it comments on each merged item, sub-items first, and sets it to done. A parent gets done only when all its groups are merged. A tracker error does not undo the merge: the command prints it. With `--machine` of a different machine it sends no `caller`. It pushes nothing.

### Links

A web link opens a page of the web UI in the browser of the click (OVERSIRE-593, OVERSIRE-1323). Terminals such as Orca make links only of `http` and `https` text, so the daemon serves a web link for each route. The bodies are in `contract/schema/link.json`. The feature is `links` in `GET /v1/whoami`, and `listen.web` is the base of the web links: the tailnet DNS name of the daemon, else its host name, else `127.0.0.1`.

| Route | Access | What it does |
| --- | --- | --- |
| `GET /go/{route}[?focus=KEY]` | public | Answers 302 to `/ui/{route}`. A member redirects to the home. A browser on the home itself goes to `http://127.0.0.1:<port>/ui/...`, where it needs no pairing. The route must start with a route head of the contract. `HEAD` and a prefetch write no row, and the daemon writes at most 30 rows each minute. |
| `POST /v1/open` | loopback | Body `OpenRequest` `{path, focus?, on?, agent?}`. Sends the frame `openRoute` to one client that opens links: a shim before a page, then the latest input. `on` takes a client of that machine. Answers `OpenResult` `{id, machine, how, idle?, group?}`. An unknown `on` gives 404, a client on `on` that opens no links 409, no client 503. |

Each open writes the row `link.opened`. When no client takes the page and there is no `--on`, `oversire open` opens the browser of its own machine. `oversire open`, `oversire review ready` and `oversire item create` print the links: in a terminal, an OSC 8 link "Open in OverSire", else `App link: oversire://…`. Then `Web link: <listen.web>/go/<route>` when the daemon has the feature.

### Notices

The home daemon makes each notice from the rows of `needs` and from the events (OVERSIRE-1323). The bodies are in `contract/schema/notice.json`, `status-light.json` and `popover.json`. The shim on `/v1/connect` and a page on `/v1/stream` send `{"type":"client","notices":true,"links":true,"idle":<seconds>}` at the connect, on a change and each 30 s. The daemon sends each notice to one client: a shim before a page, then the latest input. A new client gets the notices that are younger than 10 minutes and that no client got. The frames are `notice` and `noticeRemoved`. Only the shim gets `statusLight`. Only the daemon makes the buttons: the text of an agent or a vendor gives no label, method or path. The settings are `oversire settings show|set notices`.

An agent gives a notice 60 to 90 s after the end of its turn, when it does not work again in that time (OVERSIRE-1510):

- "Finished": the turn took 5 minutes or more. The text is the first sentence of the last message.
- "Agent stopped": the turn ended with an error. A short turn counts too. The text is the error.
- The title has the ticket, else the folder. The second line has the name of the ticket, else the title of the terminal or the first line of the prompt.
- "Reply" sends a text to the session, also with no ticket. A session with the runtime `cli` has no "Reply".
- An item with another row in `needs` gives only the notice of that row. An interrupted turn, a closed session, a session with an overseer, a step of a runbook, Enhance and Groom give no such notice.

The notice of a failed CI run has the first error line when the daemon reads it in 5 s.

| Route | Access | What it does |
| --- | --- | --- |
| `GET /v1/notices` | member | The open notices, with the buttons for this caller. |
| `POST /v1/notices/{id}/press` | member | Body `{button, text?}`. Runs one button as a person. It refuses an agent (403). A closed notice gives 409. |
| `POST /v1/notices/test` | member | Makes a test notice. |
| `GET /v1/status-light` | member | The status light. |
| `GET /v1/popover` | member | The tabs and rows of the menu bar popover. |
| `POST /v1/handoff`, `GET /v1/handoff/{id}` | member | Internal. Holds a text for 10 minutes, for one read. No log and no event has the text. |

### Session stream

`GET /v1/sessions/{id}/stream` (member access) is the live view of one session: a WebSocket to the daemon of the machine of the session. The web UI uses it for the session page. The frames are in `contract/schema/session-stream.json`. A request with an `Origin` header gets 403, unless it comes from the web UI: a different web page must not reach a terminal.

The client sends `attach` first, with `view` `terminal` or `chat`. The daemon answers `attached` with `source`, `cols`, `rows`, `writable`, `resizable` and, for a text-only view, the `reason`. A session that the daemon does not know gets 404. A view that the session does not have gets an `error` frame with code `unsupported`.

| `source` | Sessions | What the client gets |
|---|---|---|
| `stream` | A runtime with a live terminal | The live bytes of the terminal. The client can take the size. |
| `stream` | Orca, paired | The live terminal over the Orca runtime socket. See "Orca pairing". |
| `poll` | Orca, not paired | The screen as text, read each 1 s with `orca terminal read --screen`. No color, not resizable. Keys go through `orca terminal send`. Five failed reads in a row end the view. |
| `wire` | `oversire` | The turns of the chat view. |
| `stream` | `oversire`, after a handover to the terminal | The live terminal of the agent CLI, through the visor. |

The terminal view:

- Binary frames are op (1 byte), seq (8 bytes, big endian) and data. Op 1 is a snapshot (a full repaint in ANSI), op 2 is output, op 3 is input from the client.
- The seq of a daemon frame is the byte count of all binary data on this socket. The client acks the last seq that it drew.
- The daemon stops at 512 KiB that are not acked. A viewer that is 5 s late gets a new snapshot. Each attach and each resize also give a snapshot.
- `control` `{cols, rows}` takes the size, and `release` gives it back to the runtime UI. One viewer holds the size. `lease` tells each viewer the holder: `you`, `other`, `desktop` or `none`. A holder with no input for 10 min loses the size.
- The daemon pings each 30 s. A write that takes more than 10 s closes the socket.
- The daemon keeps the order of the client frames: input, `send` and `interrupt` reach the terminal in the order that the client sent them.

The chat view:

- `attach` carries `after`, the last turn seq that the client has. The daemon sends the turns after it in `turns` frames of at most 64 KB of JSON, then the new turns live.
- A tool turn that changes state comes again with the same seq. The client keeps the last one.
- `send` `{text}` gives text to the agent, on the same path as a `sessionSend` order.
- `interrupt` stops the current turn of the agent. The session stays open. On a terminal view, `interrupt` writes Ctrl+C.

`ended` `{reason}` (`exited`, `removed` or `closed`) comes before the daemon closes the socket. A client does not connect again after it.

The `oversire` runtime makes the turns of each session from the events of the visor. A tool input is clipped to 200 characters, and a tool result to 2000. A session from before the visor reads `<data>/sessions/<id>.turns.jsonl`. An old session with no turn log gets its turns from the transcript of the harness.

### Session turns

`GET /v1/sessions/{id}/turns?after=<seq>&limit=<n>` (member access) gives the turns of a session as one page, with no WebSocket. `after` is 0 by default. `limit` is 200 by default and 1000 at most. The answer is a `SessionTurnsPage` `{turns, more}` with the first `limit` turns after `after`. `more` is true when the daemon cut the page. 400: a bad `after` or `limit`. 403: the request has an `Origin` header. 404: no such session. 409: the session has no chat view.

A user turn has the optional `origin`: `user`, `overseer` or `system`. A `sessionSend` order takes `origin` `user` or `overseer`, and no `origin` means `user`. The `oversire` runtime sends it to the visor as the kind of the input, so a replay after a restart gives the same origins. The restart text of the visor gives `system`.

### Workers

A worker is a session of the `oversire` runtime that an overseer reads. The routes are for loopback only. The daemon keeps one record for each worker in `<data>/core.db`, with the start key, the state, the time budget, the open escalation and the cursor of each reader.

| Route | What it does |
|---|---|
| `GET /v1/workers/{id}/read?reader=<name>&limit=<n>` | A `Read` `{header, turns, next}`: the turns after the cursor of the reader. `{id}` is a session id or an item key (`OVERSIRE-12` finds the session with the key `work:OVERSIRE-12`, also after the session stopped). 400: no reader, or a bad limit. 404: no such session. 409: the session is not on the `oversire` runtime, or has no chat view. |
| `PUT /v1/workers/{id}/cursors/{reader}` | Body `{seq}`. Sets the cursor of the reader and answers 204. |
| `GET /v1/workers/{id}/wait?max=25s` | A `Wake` `{reason, header}`. It holds the call until the worker needs an action, or until `max` (default and limit 25s, so the call ends before the 30 s client timeout). 400: `max` is not a duration, or is 0 or above 25s. |
| `POST /v1/workers` | Body `StartRequest` `{key, harness, model, dir, plan, overseer, budget}`. `dir` is an absolute path. `budget` is a duration in nanoseconds; 0 is 3 h. It gives `{record, reused}`. `reused` is true when the live session of the start key took the call. 400: a bad field. 409: the pace holds the start, with `{error, held}` (OVERSIRE-1145). |
| `GET /v1/workers/{id}` | The `Record` of the worker. |
| `POST /v1/workers/{id}/done` | Body `{verdict, note}`. The verdict is `done` (the state becomes `awaitingCheck`) or `blocked`. A wait on a worker in one of these states wakes with `done`. |
| `POST /v1/workers/{id}/send` | Body `{text}`. Answers 204. |
| `POST /v1/workers/{id}/answer` | Body `{permission, allow}` or `{question, text}`. Answers 204. 409: the worker has no such open question, or the question asks the user. |
| `POST /v1/workers/{id}/interrupt` | Stops the current turn through the chat source. Answers 204. |
| `POST /v1/workers/{id}/escalate` | Body `{question}`. Answers 204. 409: the worker has an open escalation, or an open question. |
| `POST /v1/workers/{id}/stop` | Ends the session and sets the state `stopped`. Answers 204. |
| `GET /v1/workers/{id}/brief` | A `Brief` `{header, plan, notes, last, failed}`, built from all the turns: `plan` is the first user turn, `notes` are the later user turns of the overseer and the user (clipped to 500 characters), `last` is the last agent text, `failed` are the last 5 failed tools. |

The reasons of a wake: `input` (waiting, turn end or interrupted), `permission`, `question`, `done`, `failed`, `stall`, and `none` (the call reached `max` with no change). A worker is stalled when its phase is `working` and the last turn is older than 10 min. While the last turn is a tool with the status `running`, the limit is 30 min. A worker with no turn counts from the start of its state. `oversire worker wait` calls the route again until its own timeout.

The header of a read shows `Open request: permission <id> <tool> <text>` or `Open request: question <id> <text>`. The id is the argument of `worker answer`. While the worker waits for a check (`awaitingCheck` or `blocked`), the header also shows `Worker report: <verdict>: <note>`.

`next` never passes the first tool turn with the status `running`, because a tool turn changes in place with the same seq. `oversire worker read` prints the fold first, and then sets the cursor to `next`. When the print fails, the cursor stays.

An overseen worker runs with the permission mode `auto`. The runtime hides its asks and its turn ends from "Needs you" until the overseer escalates, or the daemon does. The daemon keeps these limits (`worker.Engine.Run`, a check each 30 s):

- **Fallback.** An open ask that gets no action of the overseer (send, answer, interrupt) for 10 min goes to the user. The row `worker.escalated` has the reason `fallback`.
- **Time budget.** A worker has a time budget of 3 h from its start (`--budget-time`). At the limit, the daemon interrupts the worker and asks the user "Answer to give it 3 h more." Each answer adds 3 h. A worker that waits for a check (`awaitingCheck` or `blocked`) does not use this limit.
- **After a restart.** The runtime keeps an escalation only in memory. The daemon posts each open escalation again.

Each action writes a row in the events table: `worker.started`, `worker.answered`, `worker.nudged`, `worker.escalated` and `worker.done`. `oversire worker wait` waits at least 1 s between two calls that answer `none`.

### Orca pairing

Orca does not let a local process pair by itself. The user makes a pairing link one time: in Orca, open Settings, make a runtime pairing link, and pick "This computer only". Then paste it on `/ui/settings/machines` (**Pair**), or into `oversire orca pair`.

- The link holds the endpoint, the public key of Orca and a device token. The daemon keeps it in the Keychain (service `oversire.orca`), or in `<data>/orca.pairing` (mode 0600) when there is no Keychain. The daemon never logs it.
- The daemon speaks the Orca runtime protocol 3 (Orca accepts 2 or higher): an end-to-end sealed WebSocket (Curve25519 box). Each view opens its own socket for `terminal.subscribe`. Keys and the size go on a second socket: `terminal.send` and `terminal.resizeForClient`.
- Take control sets the Orca terminal to the size of the view (`mobile-fit`). Release gives it back (`restore`). When the Orca app takes the size back, the viewer gets a take-back.
- After 3 failed connects in a row, the views fall back to `poll` and `stream.reason` starts with "Pairing failed". Retry or a new link turns the live view on again.

### Keyed sessions

A `sessionStart` order can carry `key`, for example `enhance:OVERSIRE-317`. The daemon keeps at most one live session for each key. A start with the key of a live session gives that session and starts nothing. A `sessionStop` frees the key at once, so a start after it makes a new session. Each runtime has the capability `sessionKey`.

A user can start an agent by hand in an Orca terminal. The session book has this session, but it has no key. `oversire ticket new|plan|work <KEY>` gives it the key `work:<KEY>`, so a later Work start reuses it. The command calls `POST /v1/sessions/claim`:

- Access: loopback only. Over Tailscale the daemon does not serve the route, and a POST gets 405 (the `GET /v1/sessions/{id}` route is on that listener).
- Body: `{key, paneKey?, session?, harnessSession?, role?}`. `paneKey` is `ORCA_PANE_KEY`. `session` is `OVERSIRE_SESSION`. The daemon looks for the pane first, then for the session. `harnessSession` is only a check. `role` is `new`, `plan` or `work`, for the event row.
- Answer 200: `{session, previous?, freed?, changed}`. The key moves off each other live session of the same runtime. `changed` is false when the session held the key already.
- Answer 400: a bad key or role, or no `paneKey` and no `session`. Answer 404: no live session for the terminal. Answer 409: the harness session differs, or the session has the runtime `cli` (OverSire cannot type into it).

A claim writes one `session.claimed` row when the key changes. A claim never fails the ticket command: the command prints one line.

The daemon runs Enhance this way: one keyed session in place, in the main checkout, with the read-only Enhance prompt. The agent asks with `AskUserQuestion`, so the questions come as `form` questions. The result is a fenced block with the info string `oversire-result` in the last message. The daemon reads it with `sessionHistory`.

Before OVERSIRE-322 the daemon ran Enhance as Orca workers. At start, the daemon closes the open worker terminals of `<data>/workers.json`, then deletes the file. It also closes each live `oversire-coordinator` terminal. A failed close keeps the file, and the next start tries again.

### Artifacts

An artifact is a bundle folder that an agent makes: an HTML page, a doc, a canvas, a React page or a report. An artifact has its own id (a slug and four characters, for example `login-flow-7k2q`) and a name that is unique on the daemon; it links to zero or more tickets. The daemon of the machine where `artifact put` runs keeps each version in `<data>/artifacts/store/<id>/<n>/` and the key of the content links in `<data>/artifacts/link.key`. It keeps the records, the project targets, the share links, the comments, the batches and the page data in `<data>/core.db`. At the first start with `core.db`, the daemon copies them one time from the old files of `<data>/artifacts`. No code writes these old files (see [Old data files](#old-data-files)). The contract is `artifact.json`. The daemon has the feature `artifacts`.

The names `pending`, `move` and `pull` are reserved: they are fixed path parts of the `/v1/artifacts` routes. The list is sorted by the last change (`updatedAt`), newest first, then by id. On start, the daemon moves a v1 book (kept by ticket key and name) to the v2 book: each record gets an id, its name stays when it is free, else it becomes `<lower key>-<name>`, the store folders and the comments move, the link tokens stay, and the old book is kept as `records.v1.json`. A second run changes nothing. The daemon then copies the comments of `comments.json` into `core.db` one time: open and sent become open, and each comment gets a new id (`c<n>`).

An artifact can grow one file at a time in a draft. `oversire artifact new` makes the record (no version), the folder `<data>/artifacts/drafts/<id>/` (0700) and the link token. The stable link `GET /artifacts/<token>` follows the newest state: when the draft folder is a valid bundle, the page frames the draft with a change stream and it changes in place. A draft that waits for its first edit, or is not a bundle yet, gets the waiting page (`Waiting for the first edit`), which loads again on the first files event. The old `GET /artifacts/{token}/live` answers 303 to the stable link and keeps the query. `GET /artifacts/{token}/events` is the SSE stream of the draft: `event: files` with the changed paths, and `event: timeline` with the saved versions and the count of files that changed since the newest version. A stream that connects gets `event: tree` (each file of the draft with its size and time), then the timeline. A hidden page closes its stream, because a browser permits six connections to one host. When the page shows, it connects again and compares the tree with the last one. A change of a draft also sends an `artifact` frame with `draft: true`, at most once each 2 s for an artifact; a change inside the window gives one trailing frame, and the timeline follows it. The watcher runs only while a viewer listens, so a write with no viewer sends no frame. The live cap lasts 12 h. A page or a canvas made with a kind gets the default design system of the daemon: the three files in `ds/<name>/` of the draft, and the entry in `designSystems` of a canvas. `oversire artifact system install` puts one into a draft that exists.

A version is saved only on a put or a snapshot. `put <id|name>` with no `<dir>` stores the draft folder as a new version and writes `artifact.saved` with `from: draft`; a put of a folder copies the new version into the draft, so the stable page follows the last version. A put with no change makes no version: the answer has `unchanged: true` and no event is written. `oversire artifact snapshot <id|name>` and `POST /artifacts/{token}/snapshot` store the draft as a version with the label `snapshot` when it differs from the newest version; the copies stay on their versions. Comments work on saved versions only. Comment mode on the page (`C`) saves the newest state first when it is in progress, so the pins do not move. A comment on a draft is refused. On loopback, the guard lets a GET or a HEAD with `Origin: null` through on `/a/` and `/_t/` only, because a sandboxed page sends that origin for its module scripts and its fetches; each other web path, `/v1` and each other method still get 403.

The router picks the target of a put in this order: `--to`, the target of the existing copy, the project setting, or This Mac. Then the format check runs on the tier and the host capabilities of the bundle (`uses`: `trebi.use`, `claude.use`). A page that the target cannot serve is saved but refused, with the reason; the target of the record does not change. To a Claude account (`claude:<name>`, the id of a defined account; a bare `claude` takes the account of the project target, else the account of the session) the daemon holds no token, so the agent of a Claude session makes the publish (OVERSIRE-687). The put answers `publish_with_mcp`: the claude-artifacts MCP call (`publish_files` with each file as claude.ai gets it and its absolute path on this Mac, the slug and the base version of the page to update, or `<slug>` for a new page), and `then`, the `oversire artifact link` command that reports the page. The copy is `waiting` until `link` makes it `published`. The daemon checks the account of the session (the record of `oversire session account`, else the defined account of the launch): a session on another account answers `wrong_account` and the copy keeps waiting; a session with no known account answers `publish_with_mcp` with `unchecked: true`; a put with no Claude session (a Codex put, or "Publish again") answers `waiting`, and the next Claude session gets the offer from `GET /v1/artifacts/pending`. A Tier B bundle (a doc, a report, a canvas or a React page) gets a portable build under `<data>/artifacts/portable/<key>.<name>/v<n>/` first (`static: true`); a bundle that the portable build cannot take is refused. A new page is `private: true` until a person confirms the share in claude.ai and runs `oversire artifact shared`. A put to a bare `claude` with no account anywhere is refused with "Give --to claude:<name>."

This Mac serves the pages through the trebi-artifacts library. `/h/<cap>/` is the host page that a browser opens. `/a/<cap>/...` is the page of the version in an opaque origin: a CSP `sandbox` with `allow-scripts` and no `allow-same-origin`. `/_t/` is the runtime. `/bridge` and `/bridge/confirm` take the bridge calls of the host page, for example a comment. The `{cap}` is a signed link that expires. `GET /artifacts/<token>` is the stable link of an artifact: a 32-hex token in its record. It serves the host page of the newest state in place, with a cap of 12 h and the bridge, and `/artifacts/<token>/v/<n>` does the same for one version as a fixed view: the page takes the timeline events of the stream, and it does not patch its frame. The header of an owner page has the version picker: `Latest · in progress` when the draft changed since the newest version, `Latest · vN` else. A version page says `vN · old` with a button that goes to the latest. A record with no draft folder (an old record, a pull) follows its newest version with no stream. The cap never shows in the address bar, and a reload makes a new cap, so the link on the ticket stays good across versions. The daemon gives only stable links for This Mac: in the answer of a put, a publish or a move, and in each row, copy and version that it reads. A stored cap never goes out. The daemon writes one link on the ticket for each artifact and target (the action `item.link`, title `Artifact <name> · <target>`); a failed call tries again on the next put or publish. `/share/<token>` is a share link: the page of the artifact for a share reader, on the tailnet of this Mac. The owner makes and ends the links from the Share control of the header, or with `oversire artifact share`; the daemon keeps them in `core.db`. The owner page of a canvas, a page or a doc gets `comments` in its config, with the number of the open version (0 on the page that frames the draft). `/artifacts/{token}/comments` is the comments route of the tray: `GET` lists each comment of the artifact as `{comments: [Comment], batches?: [Batch]}`; `GET` with `all_versions=1` lists the threads of each version, newest first, and `in=<n>` names the version that the page shows, so each root has `match` there (with no `in`, the latest version); `POST` with `{version, anchor, text, parent_id?}` adds a comment or a reply of the person; `POST` on `.../comments/anchored` with `{version, reports}` keeps the reports of a page on the anchors of its pins (see "Anchors in a new version"); `POST` on `.../comments/{comment}/edit`, `/delete` and `/resolve` changes a pending comment, removes it, or ends its thread; `POST` on `.../comments/submit` with `{version, note}` sends all pending comments of the artifact as one batch with that version and answers the batch; `GET .../comments/stream` is the SSE stream of the tray, where each `event: comments` makes the page read the list again. `GET /artifacts/{token}/comments/{comment}/crop.png` answers the crop of a comment for the tray: 404 when the crop is not ready. `GET /artifact-snapshots/{key}` serves one copy of the DOM to the renderer, one time and from loopback only. The link token is the right to change the comments, as it is the right to see the page: a comment of another artifact answers 404. A share page, a React page and a design system get no comment layer.

An artifact links to one agent session at a time (OVERSIRE-1120). `new`, `put` and `pull` link the artifact to the session of the caller when the artifact has no link, or its link is broken. A live or queued link to another session stays. Only Claude Code and OpenCode sessions link. The record keeps the link (`session`) and the closed links before it (`links`, the last 20). The state of a link comes from the session book at each read, never from the record: `live` when the session is at rest and the daemon can type into it, `queued` when the session works or waits, or the daemon cannot type into it, and `broken` when the session ended or failed, or the book does not see it. Each row has the link in `session`. A task of the daemon reads the session book and sends an `artifact` frame when the state of a link changes. The owner page reads `GET /artifacts/{token}/session` for its session chip.

A submit makes a batch, and the daemon gives the batch to the agent of the artifact (OVERSIRE-1142). Each change of the delivery is one claim in `core.db`, so the daemon delivers each batch one time. A delivery has a state (`queued`, `reserved`, `sending` or `delivered`), a path (`wait`, `runtime`, `plugin`, `stop` or `prompt`), the session that got the batch, the time of the delivery, the error of the last try, and a label for the tray. At a submit, a session that runs `feedback wait` gets a reservation for the batch (30 s). Else a linked session that takes typed text gets the message as a user turn, also during a turn. Else the batch is queued: the OpenCode plugin prompts the session (`FeedbackPending`), the `Stop` and `UserPromptSubmit` hooks of Claude Code give it to a terminal session, a `feedback wait` takes it, or an agent reads it with `feedback show --open`. A task of the daemon reads the session book on each change and each 5 s. It sends the frame of a link whose state changed. It sends a queued batch again to its linked session when the session takes typed text, one try for each 30 s. The message is short: the batch, the note, each comment with the line of its place, and the commands to read more and to answer. A delivery writes `artifact.feedback.delivered` (the system) with the batch, the count of its comments and the path. The list of the comments (`GET /v1/artifacts/{id}/comments` and `/artifacts/{token}/comments`) also holds the batches that have open comments (`batches`) with their delivery, so the tray shows the state of each one. A `reserved` batch shows as `sending` there.

The daemon makes the crop of a comment at its add (OVERSIRE-1132). A crop is a small PNG of the place of the anchor, with the mark of the anchor on it. A pixel of a picture of the bundle is cut from the file. An element, a text, a region and a board are rendered by Chrome or Chromium, one crop at a time. A crop waits when an export holds the renderer. Thus a comment never fails because of a crop. A canvas position and a doc comment get no crop. Each comment has `crop` `{state, reason?, w?, h?}`. The state is `queued`, `ready` or `none`. With no Chrome or Chromium, the comment still goes. Then `reason` says why it has no crop. A crop writes no event. The `artifact.comment.added` of the add holds the kind of the anchor: `point`, `region`, `canvas` and `board` are new kinds. The files are in `<data>/artifacts/crops/<artifact>/`. The daemon keeps them while the artifact exists. The config of the owner page has `comments.crop`, the route of the thumbnail of each comment. When a page, or a board in Play, has scripts, the browser sends a copy of its DOM with the add. The copy is `snapshot` in the body, 2 MiB at most. The daemon keeps the copy until the render and deletes it then. The copies and the crops stay on the daemon. No event and no cloud call holds them.

After each new version, the daemon looks for each thread that is not resolved in the files of that version (OVERSIRE-1133). A put with a change, a snapshot, a pull, an add of a comment and a submit start the check. The check runs in the background, one run at a time for each artifact. At the start of the daemon, each artifact gets one run, so a row that a stop left out is filled. For each thread, the check reads each saved version after the version where the thread starts, one time for each version. It finds the anchor in that version with the `Relocator` of the library: by `data-oid`, then `id`, then the CSS path, then the text. When the anchor is not there, it tries the anchor of the newest earlier row that was found. The status always compares to the origin. The result is `same`, `changed` (with `text`, `image` or `board`), `missing`, or `pending` (a script builds the place, so a page must find it). The daemon keeps the result in the table `artifact_comment_anchors` of `core.db`: one row for each comment and version, and a row is never made again. A version that is not on this machine is skipped, and the log says which. Each root of the list has `match` `{version, status, anchor?, changes?, check}` for version `in`. `orphaned` is true when the status is `missing`. A page measures the boxes of its pins at its first view and posts the reports to `POST /artifacts/{token}/comments/anchored`. A row that is `pending`, or that the files found (`check: source`), takes its first report and becomes `check: layout`. A row of the layout does not change. The report writes no event: it is a measure, not a change of the work. After a run that wrote a row, and after a report that changed one, each open tray reads the list again. `oversire artifact comment ls --in vN` shows the results to an agent.

Each put writes `artifact.saved` (the agent) and `artifact.published`, `artifact.waiting` (a Claude offer) or `artifact.refused` (the system), and changes the signal `artifacts` of the live stream. A put with no change writes no event. A snapshot writes `artifact.saved` (the human or the agent) with `from: draft` and `label: snapshot`. `link` writes `artifact.published` and the link on the ticket; `shared` writes `artifact.shared` (the human). `share new` writes `artifact.share_created` and `share revoke` `artifact.share_revoked` (the human or the agent), with the scope and the share; a reused share and a second revoke write no event. A comment writes `artifact.comment.added` (the human or the agent) with the version, the comment, the kind of its anchor and its state (`pending` or `open`). A submit writes `artifact.feedback.submitted` (the human) with the batch, the count of its comments and a flag for the note. The answer of an agent writes `artifact.comment.replied` with the comment, the reply and the version that it names. A resolve writes `artifact.comment.resolved` (the human). No payload and no summary holds the text of a comment or of a note. Each of the four events sets `comments` on the row to the count of the threads that are not pending. The daemon no longer writes `artifact.commented`; old rows keep it. An edit and a delete of a pending comment write no event. A move writes `artifact.moved` for each artifact that changes target (the human or the agent), with the two targets and the version. `new` writes `artifact.created` with the kind of the starter (the human or the agent). `system install` writes `artifact.system_installed` (the human or the agent) with the system and the version; `system default` writes `artifact.default_system_set`. A link writes `artifact.session.linked` (the agent or the human) with the session, the harness, the cause and the version. A clear writes the same kind with the cause `clear` and the session that the link had (`previous`). The summary has no prompt text.

| Route | Access | What it does |
|---|---|---|
| `POST /v1/artifacts` | HostOnly | Body `ArtifactNew` `{name, title?, tickets?, project?, kind?, noSystem?, session?, harness?, agent?, caller?}`. `kind` makes the daemon write the starter of that kind (`page`, `canvas`, `doc` or `design-system`) into the draft; a page or a canvas then gets the default design system unless `noSystem`. Makes a record with no version, the draft folder `<data>/artifacts/drafts/<id>/` and the link token. Answers `ArtifactCreated` `{artifact, draft, live, sessionLink?}`. 409: the name is in use (the message names the holder). 400: a bad or reserved name, a bad ticket or an unknown kind. |
| `POST /v1/artifacts/put` | HostOnly | Body `ArtifactPut` `{id?, name?, title?, tickets?, project?, dir, to?, session?, harness?, agent?, caller?}`. `dir` is an absolute path on the machine of the daemon. The id names the artifact, else the name, else the daemon makes a new artifact. Answers `ArtifactAnswer` `{artifact, version, next, warnings?, unchanged?, sessionLink?}`. `warnings` holds the notes of the check of the bundle; they do not refuse the put. A put with no change makes no version: `unchanged` is true and `version` is the newest version. 400: a bad id, name, target, ticket, folder or size, or a folder that is not a bundle (nothing is stored). 404: no artifact of the id. |
| `GET /v1/artifacts[?ticket=KEY][&item=KEY][&project=P][&state=S][&kind=K][&limit=N]` | Member | Answers `ArtifactsPage`, newest first (then by id). `kind` is one of `html`, `doc`, `canvas`, `report`, `react`, `design-system` (400 else). `limit` is 1 to 500. |
| `GET /v1/artifacts/{id}` | Member | `{id}` is an id or a unique name. Answers `ArtifactDetail` with the versions and the copies. 404: no such artifact. |
| `POST /v1/artifacts/{id}/publish` | Member | Publishes the latest version again to the current target. Answers `ArtifactAnswer`. |
| `POST /v1/artifacts/{id}/snapshot` | Member | Saves the draft as a snapshot version: a new version with `label: "snapshot"`, by the agent of the header or `you`, when the draft differs from the newest version. It publishes nothing: the copies stay on their versions. Answers `ArtifactAnswer`. With no change, `unchanged` is true, `version` is the newest version, and no event is written. 404: no such artifact. 400: no draft, a draft that waits for its first edit, or a draft that is not a bundle. Writes `artifact.saved` with `from: draft` and `label: snapshot`. |
| `POST /v1/artifacts/{id}/export` | Member | Body `ArtifactExport` `{format, version?, draft?, board?, paper?}`: makes one file of the artifact (`version`, else the latest; or the draft with `draft`). Answers the bytes with the `Content-Type` of the format, `Content-Disposition: attachment; filename="<name>-v<n>.<format>"` and `Cache-Control: no-store`. PDF and PNG need Chrome or Chromium on the machine of the daemon, which renders one file at a time. 404: no such artifact, version or draft. 400: `version` with `draft`, a format that the kind does not have, a bad board or paper. 503: no browser, or an export is running (the call waits a minute first). Writes `artifact.exported`. |
| `POST /v1/artifacts/{id}/shares` | Member | Body `ArtifactShareNew` `{scope?, version?, label?, reuse?}`: makes a share link of the artifact (`version`, else the latest; `scope` is `tailnet`, the default). `reuse` gives the active share of the same scope and version. Answers `ArtifactShare` `{id, artifact, scope, url, version?, label?, by, createdAt, revokedAt?}`: 201 for a new share, 200 for a reused one. 404: no such artifact or version. 400: no saved version ("Save a version first"), or a scope that the daemon does not have. 503: the scope is off, with the reason: the tailnet when Tailscale is off on this Mac, the public link until OverSire Cloud. Writes `artifact.share_created` for a new share. |
| `GET /v1/artifacts/{id}/shares` | Member | Answers `ArtifactSharesPage` `{shares, scopes}`: the shares of the artifact, newest first, with the revoked ones, and each scope with `available` and `reason`. 404: no such artifact. |
| `POST /v1/artifacts/{id}/shares/{share}/revoke` | Member | Ends the share `{share}`; its link stops at the next load. Answers `ArtifactShare` with `revokedAt`. 404: no such artifact or share. Writes `artifact.share_revoked` once. |
| `POST /v1/artifacts/move` | Member | Body `ArtifactMove` `{to, project?, id?}`: moves each artifact of a project, or one artifact, to the target `to`. Answers `ArtifactMoveResult` `{moved, kept}`: the artifacts that now live on the new target, and the ones that stay on their old target with the reason. 400: both or neither of project and id, a bad target, or a bare `claude`. 404: no such artifact. |
| `POST /v1/artifacts/{id}/link` | LoopbackOnly | Body `ArtifactLink` `{claude, version, account?, bundle?, session?, harness?}`: the agent reports the publish that it made on claude.ai. Answers `ArtifactAnswer` (`done` with the link, or `wrong_account`). 404: no such artifact. 409: no offer waits. 400: an empty slug or a version that is not the one of the offer. |
| `GET /v1/artifacts/pending?session=<id>` | HostOnly | Answers `ArtifactPending`: the next step of each artifact whose Claude copy waits, the ones that the session can publish first. The paths in `files` are on this Mac, so a paired CLI gets 404. |
| `POST /v1/artifacts/pull` | HostOnly | Body `ArtifactPull` `{link, tickets?, id?, name?, dir?, session?, harness?, caller?}`: imports a claude.ai page. Without `dir` it answers `read_with_mcp` with `tool`, `slug`, `save_to` and `then`, and stores nothing. With `dir` (under `<data>/artifacts/inbox/`) it stores a tier A page as a new version, records the Claude page as the published copy, and writes the tracker links. Answers `ArtifactAnswer`. 400: a bad link, ticket, name or folder, another tier, or no Claude account. |
| `POST /v1/artifacts/{id}/shared` | Member | Marks the Claude copy as shared (`private: false`) and writes `artifact.shared`. Answers `ArtifactRow`. 403 to an agent: a person confirms the share in claude.ai. 409: the copy is not a published Claude page. |
| `POST /v1/artifacts/{id}/tickets` | Member | Body `ArtifactTickets` `{add?, remove?}`: links the artifact to tickets and removes links. Answers `ArtifactRow`. 400: a bad ticket key or an empty body. |
| `GET /v1/artifacts/{id}/session` | Member | Answers `ArtifactSessionPage` `{artifact, link, history, sessions}`: the link of the artifact to one agent session, with its state (`live`, `queued`, `broken` or `none`), its session and a reason when it is not live; the closed links before it (at most 20); and the running sessions that a person can pick (at most 30). 404: no such artifact. |
| `POST /v1/artifacts/{id}/session` | Member | Body `ArtifactSessionSet`: one of `session` (an id of the session book, or a harness session id), `here` (a `MergeCaller`, the session of the caller) or `clear`. Links the artifact to a session that is not broken, or removes the link. Answers `ArtifactSessionPage`. The same session again changes nothing. 400: none or two targets, or a harness that is not Claude Code or OpenCode. 404: no such artifact, or the daemon does not see the session. 409: the session is broken. Writes `artifact.session.linked` with the cause `here`, `set`, `app` (a paired device) or `clear`. |
| `GET /v1/artifacts/{id}/comments[?state=S][&version=N][&in=N]` | Member | Answers `{comments: [Comment], batches?: [Batch]}` of the trebi-artifacts library: each comment of the artifact, pending ones too. `state` is one of `pending`, `open`, `sent`, `addressed`, `resolved`. `version` keeps the threads that start at one saved version. Each root has `match`, its stored result in version `in`; with no `in`, it is the latest version. 400: a bad state or version. 404: no such artifact or version. |
| `POST /v1/artifacts/{id}/comments` | Member | Body `{version?, board?, oid, text}`: a comment on the element with the data-oid `oid`, or on the board `board` of a canvas. With no `version`, the comment goes on the newest saved version. An agent (the agent header) writes an open comment; a person writes a pending one. Answers 201 with the comment. 400: no place, an empty text, or a board that the canvas does not have. 404: no such artifact or version. Writes `artifact.comment.added`. |
| `POST /v1/artifact-comments/{comment}/reply` | Member | Body `{text, addressed?}`: the answer of an agent to the thread of the comment. `addressed` names a saved version of the artifact: the thread becomes `addressed`. Answers 201 with the reply. 400: an empty text. 404: no such comment or version. 409: the thread is pending or resolved. Writes `artifact.comment.replied` for an agent. |
| `POST /v1/artifact-comments/{comment}/resolve` | Member | Ends the thread of the comment. Answers the comment. 403 to an agent: only a person resolves a thread. 404: no such comment. 409: a reply, a pending comment or a resolved thread. Writes `artifact.comment.resolved`. |
| `POST /v1/artifacts/{id}/feedback/wait` | LoopbackOnly | Body `ArtifactFeedbackWait` `{session?, harness?, max?}`: `session` is an id of the session book, or a harness session id; `max` is a Go duration, `25s` at most. The call holds until a batch of the artifact comes, then the batch is delivered to the session with the path `wait`, and the link of the artifact moves to that session (cause `wait`). With no session, the wait takes the batch and the link stays. Answers `ArtifactFeedbackPage` `{batches}` with one batch, or none after `max`. A submit during a wait reserves the batch for the waiter. 400: a `max` above `25s` or a bad body. 404: no such artifact. |
| `GET /v1/artifact-feedback?open=1` | LoopbackOnly | Answers `ArtifactFeedbackPage` with each batch that has open comments, oldest first. Each `ArtifactFeedback` has `{batch, artifact, name, version, count, comments?, message, delivery}`. `comments` holds the ids of the comments that the message holds, in its order. `delivery` is `ArtifactDelivery` `{state, path?, session?, at?, error?, label}`. The message holds the text of the comments. 400: no `open=1`. |
| `GET /v1/artifact-feedback/{batch}` | LoopbackOnly | Answers `ArtifactFeedbackPage` with one batch. The query `crops=1` does nothing: an old CLI sends it. 404: no such batch. |
| `GET /v1/artifact-comments/{comment}/crop[?wait=<dur>]` | Member | Answers `image/png`: the crop of the comment. `wait` (60 s at most) holds the call while the crop is in the queue. 503: the crop is still in the queue. 400: a bad wait. 404: no such comment, or the comment has no crop (the error gives the reason). |
| `POST /v1/artifacts/{id}/systems` | HostOnly | Body `ArtifactInstall` `{system}`: installs the latest version of the design system `system` (an id) into the draft of the page or the canvas `{id}`. Answers `ArtifactRow` with `systems`. 400: a 9th system, a body with another field, or an install into a design system. 404: no such artifact or system. 409: the system has no saved version, or the artifact is not a page or a canvas. |
| `GET /v1/artifact-settings`, `PUT /v1/artifact-settings` | Member | The default design system of the daemon, `ArtifactSettings` `{designSystem?}`. The PUT answers the new setting and writes `artifact.default_system_set`. 404: no such system. 409: the system has no saved version, or it is not a design system. |
| `GET /v1/artifact-targets`, `PUT /v1/artifact-targets` | Member | The project targets. The home takes them from its settings and sends them to each member. A paired CLI, or a daemon that is not the home, gets 403 on the PUT. |
| `GET /artifacts/{token}`, `/artifacts/{token}/v/{n}`, `/artifacts/{token}/live`, `/artifacts/{token}/events`, `/artifacts/{token}/export`, `/artifacts/{token}/shares`, `/artifacts/{token}/shares/{share}/revoke`, `POST /artifacts/{token}/snapshot`, `GET /artifacts/{token}/session`, `GET /artifacts/{token}/session/sessions`, `POST /artifacts/{token}/session`, `GET /artifacts/{token}/comments`, `GET /artifacts/{token}/comments/stream`, `POST /artifacts/{token}/comments`, `POST /artifacts/{token}/comments/submit`, `POST /artifacts/{token}/comments/anchored`, `POST /artifacts/{token}/comments/{comment}/edit\|delete\|resolve`, `GET /artifacts/{token}/comments/{comment}/crop.png`, `/share/{token}`, `/share/{token}/export`, `/a/`, `/_t/`, `/h/`, `/artifact-snapshots/{key}`, `/bridge`, `/bridge/confirm` | Public | The pages of This Mac; the cap or the token guards each one. `/artifacts/{token}` serves the newest state in place, with a cap of 12 h and the bridge: it frames the draft folder and follows it, or the newest version when the artifact has no draft folder. `/artifacts/{token}/v/{n}` serves version `n` in place as a fixed view. The header of an owner page gets the state, the count of versions, the version picker with the timeline, and the Export control. `/artifacts/{token}/live` answers 303 to the stable link, with the query. `/artifacts/{token}/events` is the SSE stream of the draft: `event: tree` with the files, `event: files` with the changed paths and `event: timeline` with the versions. `POST /artifacts/{token}/snapshot` saves the draft as a snapshot version, as `POST /v1/artifacts/{id}/snapshot` does, with the person of the browser as the author; an error is `{error: {code, message}}`. `/artifacts/{token}/export?format=F[&v=N|&draft=1][&board=P][&paper=X]` answers the file of `POST /v1/artifacts/{id}/export`: a person who has the link can export, as the person can see the page; an error is `{error, message}`. `GET /artifacts/{token}/session` answers the link of the artifact (`state`, `session`, `reason`) for the session chip of the owner page. `GET /artifacts/{token}/session/sessions` answers the running sessions that a person can pick. `POST /artifacts/{token}/session` with `{session}` links that session, and an empty `session` clears the link; the person of the browser is the actor. `GET /artifacts/{token}/comments` lists each comment of the artifact; with `all_versions=1` it lists the threads of each version, newest first, with `in=<n>` the version of the `match` of each root (with no `in`, the latest version). `GET /artifacts/{token}/comments/stream` is the SSE stream of the tray (`event: comments`). `POST /artifacts/{token}/comments` with `{version, anchor, text, parent_id?}` adds a comment or a reply of the person; `POST /artifacts/{token}/comments/submit` with `{version, note}` sends all pending comments of the artifact as one batch with that version; `POST /artifacts/{token}/comments/anchored` with `{version, reports}` (64 KiB and 200 reports at most) keeps the first report of a page on each row and answers `{changed: N}`; `POST /artifacts/{token}/comments/{comment}/edit`, `/delete` and `/resolve` change a pending comment, remove it, or end its thread. `GET /artifacts/{token}/comments/{comment}/crop.png` answers the PNG of a crop that is ready, for the tray; a crop that is not ready and a comment of another artifact answer 404. `GET /artifact-snapshots/{key}` answers one copy of the DOM to the renderer, with no script: only loopback, one time, and for two minutes. Each other request gets 404. The link token is the right to change the comments: a comment of another artifact answers 404; an error is `{error: {code, message}}`. `GET` and `POST /artifacts/{token}/shares` and `POST /artifacts/{token}/shares/{share}/revoke` are the calls of the Share control of the owner page: the link token is the right to manage the shares, as it is the right to see the page; an error is `{error, message}`. `GET /share/{token}` opens the page of a share link for a share reader: the version of the share, or the latest when it follows it, with no Share control and no comments; a revoked share answers 410 and an unknown token 404, each with a small page. `GET /share/{token}/export` answers the file of the version of the share, as `/artifacts/{token}/export` does. On loopback the guard also lets a GET or a HEAD with `Origin: null` through on `/a/` and `/_t/`. On loopback the guard lets a same-origin request with an `Origin` through on these paths only, and refuses each browser fetch to the other paths (`Sec-Fetch-Site`). |

## Service

`daemon install` starts `oversire daemon run` at login. On macOS and Linux, the service starts the daemon again 30 s after each stop, also after a clean stop (for example a SIGTERM). `daemon uninstall` stops it for good. Run `daemon install` again to put this rule into an older service file.

| OS | Service |
|---|---|
| macOS | LaunchAgent `~/Library/LaunchAgents/com.oversire.daemon.plist`. The log is `~/Library/Logs/oversire-daemon.log`. At 16 MiB the daemon moves it to `.1` and keeps two old files. |
| Linux | systemd user unit `~/.config/systemd/user/oversire-daemon.service`. Read the log with `journalctl --user -u oversire-daemon`. To run without a login session, run `loginctl enable-linger $USER`. |
| Windows | Logon task `OverSireDaemon`. |

On macOS and Linux, the daemon reads the PATH of your login shell (`$SHELL`) at its start. Restart the daemon after you change the PATH.

On macOS, `daemon install --keep-awake` keeps the Mac awake while the daemon runs (`caffeinate -s`). `daemon install` without the flag removes this setting.

## Log

The daemon writes its log to stderr. The service puts it in the log of the table above. The daemon also keeps the lines in `<data>/logs/daemon.jsonl`. `oversire logs` and the page `/ui/settings/logs` show them.

- **Level.** The default level is `info`. Set `"log": {"level": "debug"}` in `config.json`, or set `OVERSIRE_LOG_LEVEL` (`debug`, `info`, `warn` or `error`). The variable wins over the file. A bad value gives a warning and the level `info`.
- **Units.** Each unit of work writes one line when it ends. The message is the kind of the unit. The line has `name`, `trace`, `ok` and the time in `ms`. A failure has the error text in `err`. It is at `warn`.

  | Kind | Unit | Level of a success |
  |---|---|---|
  | `request` | One request to the local API. | A write is at `info`. A read, a wait for feedback, an agent hook, an event ack and a lease renew are at `debug`. |
  | `op` | One action. | `info`. A read is at `debug`. |
  | `job` | One run of an automation, an AI job, a poll read or a runbook step. | An automation and a poll read are at `debug`. The other jobs are at `info`. |
  | `order` | One direct work order. | `info` |
  | `vendor` | One call to GitHub or to a tracker. | A write is at `info`. A read is at `debug`, and at `info` when it waited 1 s or more. |
  | `command` | One child process: Orca, Tailscale, git and others. | `debug` |
  | `consumer` | One read of the events by a reader. | `debug` |

- **Requests.** A `request` line has the method, the path, the status, the listener (`via`), the caller and the request id. A request with status 500 or more is at `error`. A request that takes 1 s or more has `slow`, except the live session view. The line has no headers, no body and no query. A WebSocket writes `websocket open` and `websocket close`.
- **Actions.** A call of an action over the API writes only the `op` line, with the facts of the request. It also has the actor, the `via` of the caller and the status of the action.
- **Request id.** A client can send `X-Request-Id` on a request. The daemon sends it back and writes it as `id`. Use the id to join the two sides.
- **Trace.** A trace is 32 hex characters. It joins the lines and the event rows of one piece of work. The daemon takes it from the `traceparent` header of a request, else it makes a new one. Each CLI command has one trace. A member sends the trace to home. A child process gets it in `OVERSIRE_TRACE`. A vendor and the cloud hub do not get it. `oversire logs --trace <start>` shows the lines of one trace. `--source` shows the lines of one source, for example `visor`.
- **Web reports.** A page of the browser sends its failures to the daemon: an error, a rejected promise, a part that does not load, a call with status 500 or more and a lost connection. The log line has the message `web` and `source=web`. It has the error text in `err`, the route pattern in `page` and the last steps in `before`. A step has no query and no text of the user. `oversire logs --source web` shows these lines, and the filter Source of the page `/ui/settings/logs` does too.
- **Why.** `oversire why <trace>` shows the events, the log lines and the web reports of one trace in the order of time. The log is of this machine. The events are of all machines when this is the home. A private event shows only its kind.
- **Orders.** A direct work order writes one `order` line with the order id, the caller and the request id. An order from the cloud hub writes `order started` and one end line: `order done`, `order failed`, `order refused` or `order expired`.
- **Commands.** A `command` line has the arguments (each cut to 80 characters). A failure has the exit code and the end of stderr. The same failure again is at `debug`. The line has no stdin and no stdout.
- **Runtimes.** A runtime error on `GET /v1/workspaces` is at `warn` when it changes, and a line comes when the runtime works again.

## Security model

- **Dial-out to the hub.** The daemon opens the hub connection. The hub needs no open port on the machine.
- **Typed orders.** An order is one of `sessionStart`, `sessionStop`, `sessionRead`, `sessionSend` and `sessionHistory`. There is no shell order. The `oversire` runtime asks the hub before an agent uses a tool, and denies it when no answer comes. An order with a field that the contract does not know fails.
- **Checked start command.** A `sessionStart` order can carry `command`, the start command that the user set in OverSire (`/ui/settings/agents`). The `orca` runtime types it into the terminal in place of its default. It accepts the command only if the first word is the agent of the order (or a path that ends in `/<agent>`), and the text has no shell operator (`;` `|` `&` `` ` `` `$(` `>` `<` or a newline). Else the order fails with the reason. An empty field gives the default command. The `oversire` runtime starts the agent over agent-wire, without a command line, and ignores the field.
- **Model and effort.** A `sessionStart` order can carry `model`, `effort` and `profile` (the OverSire agent name, for display). The `orca` runtime adds the flags of `agentwire.ModelArgs` to the end of the command, for example `--model claude-opus-5-5 --effort max`. A flag that the command has already (`--model`, `-m`, `--effort`, `--thinking`, `--reasoning-effort`, `model_reasoning_effort`) stays as it is: the command wins. A value with a shell character fails the order. The `oversire` runtime gives the model and the effort to agent-wire. The session book keeps the three fields on the session. A model on the agent `opencode` fails the order: its CLI has no model flag. Use its agent kind of Orca (`runtimeAgent`).
- **Agent kinds of a runtime.** A `sessionStart` order can carry `runtimeAgent`, an agent kind that the runtime lists (`GET /v1/runtimes/{id}/agents`), and `agent` holds the same id. The order carries no `command`, `env`, `envSecrets` or `definedAccount`, and an `effort` needs a `model`. Only a runtime with the capability `agentKinds` takes the order (OVERSIRE-1076). In Orca, the daemon runs the kind in a pane when it can give it the model: no model, a model flag (for example omp), or the `OPENCODE_CONFIG_CONTENT` of opencode. Else `orca agent launch` starts the kind in its own tab, and the result has a `note` that says why. The `oversire` runtime refuses the field.
- **Local allow list.** The machine owner decides which runtimes, repos and agents the hub can use. The hub cannot change the list.
- **Expiry.** Each order has an expiry time. The daemon never does an expired order.
- **At most once.** The daemon keeps the last 500 finished orders in `orders.json`. An order that the hub or a paired device sends again does not run again. The daemon only sends its result again. A read-only order (`sessionRead`, `sessionHistory`) does not go into the file: the daemon keeps the last 50 in memory. It can run again with no effect.
- **Orca calls.** At most 4 Orca CLI processes run at the same time (`terminal wait` does not count). A call waits for a free slot, and it stops when its request stops. Reads of the screen of one terminal within 1 s share one call.
- **Paired CLI.** A `cli` credential has the rights of loopback over Tailscale, except the host-only routes (the hook ingest and the group admin routes). Only a person on the machine of the daemon approves the pair. The device revokes itself with `POST /v1/group/leave`, or a person removes it with `DELETE /v1/group/devices/{id}`. See "Local API".
- **Secrets on stdin.** The token goes to `security` and `secret-tool` on stdin, never in argv.
- **Agent secrets.** Only home keeps the secret env of the agents. Only a daemon of the group gets a value, for its own machine, at a launch. It keeps the value in memory. See "Agent env and secrets".
- **Verify transfers.** A daemon of the group can push to the hidden refs `refs/oversire/verify/*` of the mirror checkouts of a target, and can send a tar of files. Both need the group credential of a daemon, and the target must have `verify.takeRemote` on (the default is off). The push token is in the env of git, never in argv. The `update` hook refuses other refs. The tar paths are checked: no absolute path, no `..`, no `.git`, no link in a folder path. A daemon cannot change `verify.slots` or `verify.takeRemote`; only a paired device or loopback can.
- **Commit statuses.** The daemon holds no GitHub token. It posts the status `oversire/verify/<job>` through the `gh` login of the user, with the body on stdin. The status text has no command, no output and no URL. Only the daemon of the machine that pushed posts. The guard counts a status only from the logins that the workflow allows.
- **Pre-push hook.** The daemon writes a hook only where the hook slot is free, and it changes or removes only its own hook.
- **Signed updates.** `daemon run` checks the latest GitHub release one minute after the start, then each 30 minutes on the home and each 6 hours on a member, on `POST /v1/update` and when the hub tells it about a new version. A member also checks when the roster shows that the home runs a newer version (one check for each home version). After the home starts with a new version, it sends `POST /v1/update?hint=1` to each member, and writes one `daemon.updated` row. It reads the release tag from the redirect of `github.com/oversire/cli/releases/latest`, so the limit of the GitHub API does not apply. It verifies the sha256 checksum. On macOS it also verifies the code signature and the Team ID `Q56WK6TB88`. A `dev` build never updates. When the folder of the binary is not writable, the daemon puts the new binary in `~/.local/bin/oversire` and keeps the old file. It points the agent hooks to the new path, writes the service file again, and starts the new binary. It writes one `daemon.moved` row. Only the link in `/usr/local/bin` needs admin rights. The service file has a fixed `PATH`: `~/.local/bin`, the mise shims, Homebrew, `/usr/local/bin`, `/usr/local/go/bin` and the system folders. The daemon also merges the `PATH` of the login shell at the start. A test daemon with `OVERSIRE_DAEMON_HOME` never moves. `oversire daemon install` keeps the saved keep-awake setting unless you pass `--keep-awake` or `--keep-awake=false`.

## Development

```bash
go vet ./...
go test ./...
OVERSIRE_LIVE=1 go test -run TestLive ./internal/adapter/visor   # a real harness (OVERSIRE_LIVE_AGENT, default claude)
scripts/contract-check.sh   # compare ../cloud/src/contract and the fixtures of the shim with contract/
(cd web && npm ci && npm run lint && npm test && npm run build)   # the web UI
```

`go.mod` has `toolchain go1.26.5`. Go 1.21 or later downloads this toolchain by itself.
`mise.toml` sets `GOTOOLCHAIN=go1.26.5` for shells that use mise.

Set `OVERSIRE_DAEMON_HOME` to use another config folder, for example for a test run.

`contract/` owns the wire contract. See [contract/README.md](contract/README.md).
The tests of each package (`contract_test.go`) decode and encode the fixtures of its types.
The `internal/session/digest` tests read each `session-digest/claude/<case>.jsonl` and compare the digest with `session-digest/<case>.json`.

The layout:

| Package | What it holds |
|---|---|
| `cmd/oversire` | The `oversire` program: `main`, and the wiring of the commands and the daemon. |
| `cmd/plane-move` | The one-time tool that moves the tickets of Plane into OverSire. |
| `contract` | The wire contract: the schema, the fixtures and the prompts. |
| `web` | The web UI. See [web/AGENTS.md](web/AGENTS.md). |
| `internal/core` | The base. `obs` (traces and the log of the daemon), `store` (the SQLite files), `event` (the events table), `app` (modules, refusals, JSON decode), `config`, `secret`, `proc` (child processes and git), `shellcmd` and `gitremote`. |
| `internal/backup` | The copies of `core.db` and of the ticket files, their check and the restore. |
| `internal/settings` | The settings book of the home, its typed view and the types of its sections. |
| `internal/fleet` | The machines of the user: the group and its access, the home store, the leases, the move of the home and the update loop. |
| `internal/vendors` | The vendor accounts and tokens, the vendor CLIs, the cloud sign-in, the webhooks, the poll schedule and the call budget. |
| `internal/agent` | The agent definitions. `agents` (the catalog), `agentsecret` (their secret env), `agentaccount` (the accounts and plan limits) and `accountimport` (the import of wrapper scripts). |
| `internal/session` | The sessions and the session book. `hooks` (install and ingest), `questions`, `approve`, `keepgoing`, `ask`, `runtime` (the `Runtime` interface and the live views), `digest`, `spankind` and `usagelimit`. |
| `internal/ai` | The AI engine: the short AI tasks on the agent CLI of the user or on an API key. |
| `internal/tracker` | The built-in ticket store. `builtin` (its adapter), `source` (the seam of a tracker), `work` (items, epics, intake and the plan), `groom`, `enhance` and `icon`. |
| `internal/code` | The seam of a code host (`CodeHost`). `catalog` (the projects and repos), `wtgroup`, `binding` (items to worktrees), `review` (the review gate), `gitwatch`, `openin` and `arbor`. |
| `internal/checks` | The types of CI, Verify, test maps and findings, the seam of a CI and the registry of the vendors. `ci`, `verify`, `testmap` and `finding`. |
| `internal/usage` | The token use, the time and the prices, on `telemetry.db`. `insights`, `prices` and `transcript`. |
| `internal/artifact` | The artifacts: their bundles, targets, comments and page data. |
| `internal/flow` | The work that runs on its own. `orders`, `launch`, `runbook`, `worker`, `pace`, `conduct`, `queue`, `automation`, `planner`, `aijobs`, `cleanup`, `views`, `snap` and `poll` (the reads of the vendors). |
| `internal/notify` | What the shim and the pages show. `notices`, `light` (the status light), `problems`, `needs`, `alerts` and `popover`. |
| `internal/adapter` | One folder for each outside system: `github` (with `actions`), `plane`, `bigtimer`, `orca`, `visor` (the runtime `oversire`), `hub` (the cloud), `peer` (a different daemon), `aiapi`, `zaiquota`, `releases`, `signedfile`, `webimage`, and the test suites `adaptertest`. |
| `internal/server` | The HTTP edge: the route, caller and action types, the JSON replies, the live stream, the web reports, the live view of a session (`term*.go`), the record rules of the home store (`shapes.go`), the outbox of the event rows to the home (`outbox.go`), and the routes and actions of each module (`routes_<area>.go`). |
| `internal/cli` | The commands. `hook` (`oversire hook <harness>`), `ticket` (the agent skill, the sweep and the transcript pack), `service` (LaunchAgent, systemd unit and logon task) and `selfupdate`. |

### The GitHub login

`internal/adapter/github` runs `gh` and holds no GitHub token. `gh` reads its login as the daemon user.

- launchd (macOS): `gh auth login` keeps the token in the Keychain. The service PATH has the Homebrew folders.
- systemd (Linux): run `gh auth login` as the user of the unit. A user unit cannot always reach the keyring. Then use `gh auth login --insecure-storage`, which keeps the token in `~/.config/gh/hosts.yml`.
- Docker: give `GH_TOKEN` to the container, or mount the `gh` config folder and set `GH_CONFIG_DIR`.

## Ticket skill

The `oversire` agent skill (OVERSIRE-434) makes, plans, works and closes tracker tickets in the agent session: `/oversire new|epic|plan|work|delegate|ship|run|done|autopilot`. Plain words ("create a ticket") also start it.

- `oversire ticket skill --install` writes `~/.claude/skills/oversire/SKILL.md` (`--harness codex` writes `~/.codex/skills/oversire/SKILL.md`). The file is thin: it loads the body with `` !`oversire ticket skill` ``.
- The body is in `internal/cli/ticket/skill/*.md`, embedded in the binary. Thus `oversire update` makes the skill fresh. Each run of `oversire ticket skill` also rewrites an old installed file that has the OverSire mark.
- `new` writes a brief, then a planner subagent writes the spec at the interface level (`oversire ticket skill spec`), and a checker subagent compares it with the code.
- `oversire ticket` takes the session and the harness from `--session` and `--harness`, else from the env: `$CLAUDE_CODE_SESSION_ID` (harness `claude`), else `$CODEX_THREAD_ID` (harness `codex`), else `$OPENCODE_SESSION_ID` (harness `opencode`). With none, the harness is `claude` and the session is unknown.
- The ledger `<config>/tickets/<KEY>.json` keeps the sessions of each ticket on this machine. `work` uses it to print the digest of the last session. When the transcript is on a different machine, it prints the `ssh` command that gets the digest.
- `plan` with no key or many keys plans a batch: one group brief, at most 5 planners at one time, and one round of questions.
- `work` and `ship` run at most 3 subagents at one time, on sub-items that are not blocked and share no file. The user can give a different number, or say "one at a time". Main reads each diff and runs the tests.
- `groom` does the Groom of the web UI in the chat: the same kinds and the same writes, through `oversire intake` and `oversire item`, after a yes. `oversire ticket groom` checks the key `groom:<PROJECT>` on the local daemon and lists the busy items. It sets no key: the key is that of a run of the daemon.
- When no daemon answers, `oversire ticket applied` keeps the rows in the events spool, and the daemon writes them at its next start.
- The skill prints a Review line in `This session`: the mode of the project (`local`, `pr` or unknown) and the base branch. In PR mode, `work`, `ship`, `delegate`, `done` and `sweep` use the pull request steps. In `sweep`, the table has a `PR` column.
- `sweep` reads the facts from the daemon, the ledger and git. Each session row has `self: true` when it is the session of the caller (the `SELF` column in the table). The agent adds the Plane state, sorts the items into buckets and asks one time for each bucket. It does not merge. `stop` ends only the sessions of the `orca` and `oversire` runtimes. It refuses the session of the caller (`--force` overrides only that check).
- `ship` plans (when the spec is thin), works, hands off, merges with `oversire review merge --sub-items --remove-group`, and runs `done`. It never pushes. It stops only for open design decisions, a failed test, a merge conflict, or a merge refusal outside its group.
- `autopilot` runs `oversire autopilot on --dry-run`, shows the plan, and runs `oversire autopilot on`. OverSire asks for a yes. After the yes the session can end. Pause and off run at once.
- `run` makes this session the conductor of a run (an epic or the sub-items of a parent, see "Conductor runs"): `oversire conduct start <scope> --dry-run`, then the start, then it follows `oversire conduct playbook`. The prompt of each worker is `internal/flow/conduct/text/worker.md`: the rules of a worker, the spec files in `$RUN/specs/`, the report in `$RUN/reports/` and the UI shots in `$RUN/shots/`.
- `delegate` starts a background Overseer (model sonnet) with a fixed prompt. The Overseer drives a worker through `oversire worker` (see "Workers"): `worker start`, then `worker wait --timeout 8m` in a loop, then one action for each wake. It gives back `READY: ...` or `BLOCKED: ...`. `done` runs `oversire worker stop`, and `oversire ticket done` packs the turns of the worker as `<KEY>-worker-turns` beside the transcript.
- The skill uses `oversire item`, `oversire project` and `oversire intake` for each tracker (OverSire, Plane and Big Timer). It uses `oversire vendor run` only for the delete of an attachment on Plane. The CLI makes no tracker calls.
- `TestSkillCommandsExist` fails when the body names an `oversire` command that is not in the usage.

## Release

Push a tag `v*` to make a release. The release needs Node: GoReleaser builds the web UI first. GoReleaser builds darwin, linux and windows for amd64 and arm64.
Each archive is `oversire_<version>_<os>_<arch>.tar.gz` (`.zip` on Windows) with the binary `oversire`, plus `checksums.txt` and Linux `.deb` and `.rpm` packages.
The macOS binaries get a Developer ID signature and notarization through the secrets `MACOS_SIGN_P12`, `MACOS_SIGN_PASSWORD`, `MACOS_NOTARY_ISSUER_ID`, `MACOS_NOTARY_KEY_ID` and `MACOS_NOTARY_KEY`.
Windows Authenticode signatures need a certificate. See the TODO in `.goreleaser.yaml`.

## License

MIT. See [LICENSE](LICENSE).
