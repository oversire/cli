# AGENTS.md

Rules for coding agents in this repository. Also read the AGENTS.md of the workspace root (`../AGENTS.md`). It tells what the product is, how the repositories connect, and which parts move here from the Swift app.

## Build and test

- Run `go vet ./...` and only the impacted tests: the packages that you change and the packages that call a changed exported name. Do not run `go test ./...`. CI runs it.
- The web app is in `web/`. Read `web/AGENTS.md`. Run `oversire verify -- sh -c 'cd web && npm ci && npm run lint && npm test && npm run build'`. CI runs the job `web`. A contract change can make `web/src/api/wire` stale: `go test ./web/` tells it.
- `contract/` owns the wire contract. Edit it here first, then copy it to `oversire/Contract/` and `cloud/src/contract/`. Run `scripts/contract-check.sh`. See `contract/README.md`.
- A `GET` route of `/v1` changes nothing and gives no secret value. A web page calls it with the session of a browser.

## CLI parity

Each operation that a user or an agent does must have an `oversire` command. The rule is in the root `AGENTS.md`, section "CLI parity". Its text is here too:

- Each route of the daemon `/v1` API has a command, or it is internal. An internal route is a protocol between the app, the daemons and the hub: the group handshake, the mirror, the store, the ledger, the ingest of hooks and events.
- A new operation is one entry of the action table (`action`) and one command by hand. The entry has the title, the help, the kind, the args and the command words. HTTP, MCP and `oversire help <command>` come from it. `TestServeFeatures` fails when the command is not in the usage text. An operation that only a person may do has `HumanOnly`: each agent gets a refusal. A route with no entry in the table has its command too.
- Add the command, its usage line and its test in the same change as the route or the action.
- `TestRouteParity` (in `cmd/oversire/parity_test.go`) fails when a route has no command and no reason.

### Add a command

Each family of commands has its own file in `cmd/oversire/`. A new family changes no shared file.

1. Make `<family>.go`. Add a usage const and a `func init()` that calls `addFamily(family{name, order, usage, run})`. `run` is a method of `*cli`, for example `(*cli).session`. `main.go` finds it by `name`. Take a free `order` (see the comment of `family` in `main.go`). `usageText()` joins the usage of the families by `order`.
2. Make `<family>_test.go`. Its `init()` calls `coverRoute(pattern, cmd)` for each daemon route. A route that is a protocol goes in `internalRoute(pattern, reason)`.
3. Delete `parity_gaps_<family>_test.go` in the same change. It holds the `gap(...)` entries of the family.
4. Keep `testdata/usage.golden`. Each line of that file must stay in the usage text, in the same order. Change a line there only when you change that line of the usage.
5. `main()` runs `ticket`, `hook`, `visor` and `digest` before `dispatch`. Their families have no `run`.

Test a command with `testCLI`, `appDaemon` and `fakeApp`. See `epic_test.go` and `item_test.go`.
