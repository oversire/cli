# AGENTS.md

Rules for coding agents in this repository. Also read the AGENTS.md of the workspace root (`../AGENTS.md`). It tells what the product is, how the repositories connect, and which parts move here from the Swift app.

## Build and test

- Run `go vet ./...` and only the impacted tests: the packages that you change and the packages that call a changed exported name. Do not run `go test ./...`. CI runs it.
- The web app is in `web/`. Read `web/AGENTS.md`. Run `oversire verify -- sh -c 'cd web && npm ci && npm run lint && npm test && npm run build'`. CI runs the job `web`. A contract change can make `web/src/api/wire` stale: `go test ./web/` tells it.
- `contract/` owns the wire contract. Edit it here first, then copy it to `oversire/Contract/` and `cloud/src/contract/`. Run `scripts/contract-check.sh`. See `contract/README.md`.
- A `GET` route of `/v1` changes nothing and gives no secret value. A web page calls it with the session of a browser.

## CLI parity

Each operation that a user or an agent does must have an `oversire` command. The rule is in the root `AGENTS.md`, section "CLI parity". Its text is here too:

- Each route of the daemon `/v1` API has a command, or it is internal. An internal route is a protocol between the app, the daemons and the hub: the group handshake, the mirror, the store, the ledger, the ingest of hooks and events, the results of calls.
- A new operation is one entry of the action table (`action`) and one command by hand. The entry has the title, the help, the kind, the args and the command words. HTTP, MCP and `oversire help <command>` come from it. `TestServeFeatures` fails when the command is not in the usage text. An operation that only a person may do has `HumanOnly`: each agent gets a refusal. A route with no entry in the table has its command too. The app catalog (`ActionSpec`) is frozen: it gets no new action. Epic d1397b moves each action to a route and deletes its `ActionSpec` in the same change. The rules below about `ActionSpec` and `AppCalls` hold for the actions that stay, until OVERSIRE-1185 removes the catalog calls.
- Each action of the app catalog (`ActionSpec`) is in `AppCalls.allowed` or `AppCalls.humanOnly` and has a command. Else it is in `AppCalls.excluded` with a reason: UI only, member only, a copy of a command, or not safe without a confirm.
- An `.outward` action is in `allowed` only when an agent right guards it (as `CIOps` does for `ci.approve`). Else it is in `humanOnly`: it runs from the CLI only when no agent calls.
- `oversire app run` does not count as a command.
- Add the command, its usage line and its test in the same change as the route or the action.
- `TestRouteParity` and `TestAppActionParity` (in `cmd/oversire/parity_test.go`) and `AppActionsParityTests` (in `oversire`) fail when a route or an action has no command and no reason.

### Add a command

Each family of commands has its own file in `cmd/oversire/`. A new family changes no shared file.

1. Make `<family>.go`. Add a usage const and a `func init()` that calls `addFamily(family{name, order, usage, run})`. `run` is a method of `*cli`, for example `(*cli).session`. `main.go` finds it by `name`. Take a free `order` (see the comment of `family` in `main.go`). `usageText()` joins the usage of the families by `order`.
2. Make `<family>_test.go`. Its `init()` calls `coverRoute(pattern, cmd)` for each daemon route and `coverAction(id, cmd)` for each app action that the command runs. A name that the CLI builds from parts goes in `builtIDs` in `parity_test.go`. A route that is a protocol goes in `internalRoute(pattern, reason)`.
3. Delete `parity_gaps_<family>_test.go` in the same change. It holds the `gap(...)` entries of the family.
4. Only for an action that the app catalog has already (the exception until OVERSIRE-1185). Move the ids of the family in `AppCalls` (`oversire/Sources/OverSireApp/app_calls.swift`) from `excluded` to `allowed` or `humanOnly`. Edit only the block of the family. Then run `OVERSIRE_WRITE_CONTRACT=1 swift test --filter AppActionsParityTests` in `oversire/`, and copy `Contract/schema/cli-access.json` to `contract/schema/` here and to `cloud/src/contract/schema/`.
5. Keep `testdata/usage.golden`. Each line of that file must stay in the usage text, in the same order. Change a line there only when you change that line of the usage.
6. `main()` runs `ticket`, `hook`, `visor` and `digest` before `dispatch`. Their families have no `run`.

Test a command with `testCLI`, `appDaemon` and `fakeApp`. See `epic_test.go` and `item_test.go`.
