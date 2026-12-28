# AGENTS.md

Rules for coding agents in this repository. Also read the AGENTS.md of the workspace root (`../AGENTS.md`). It tells what the product is and how the repositories connect.

## Build and test

- Run `go vet ./...` and only the impacted tests: the packages that you change and the packages that call a changed exported name. Do not run `go test ./...`. CI runs it.
- The web app is in `web/`. Read `web/AGENTS.md`. Run `oversire verify -- sh -c 'cd web && npm ci && npm run lint && npm test && npm run build'`. CI runs the job `web`. A contract change can make `web/src/api/wire` stale: `go test ./web/` tells it.
- `contract/` owns the wire contract. Edit it here first, then copy it to `cloud/src/contract/`. Run `scripts/contract-check.sh`. See `contract/README.md`.
- A `GET` route of `/v1` changes nothing and gives no secret value. A web page calls it with the session of a browser.

## CLI parity

Each operation that a user or an agent does must have an `oversire` command. The rule is in the root `AGENTS.md`, section "CLI parity". Its text is here too:

- Each route of the daemon `/v1` API has a command, or it is internal. An internal route is a protocol between the daemons, the hub and the shim: the group handshake, the store, the ledger, the ingest of hooks and events.
- A new operation is one entry of the action table (`server.ActionBook` in `internal/server`) and one command by hand. The entry has the title, the help, the kind, the args and the command words. HTTP, MCP and `oversire help <command>` come from it. `TestServeFeatures` fails when the command is not in the usage text. An operation that only a person may do has `HumanOnly`: each agent gets a refusal. A route with no entry in the table has its command too.
- Add the command, its usage line and its test in the same change as the route or the action.
- `TestRouteParity` (in `internal/cli/parity_test.go`) fails when a route has no command and no reason.

### Add a command

The commands are in `internal/cli`. `cmd/oversire` has `main` and the wiring of the daemon and the adapters: do not put a command there. No file has an `init()`.

Each family of commands has its own file in `internal/cli/`. A new family adds one row in each of two shared lists.

1. Make `<family>.go`. Add a usage const and a method of `*CLI`, for example `(*CLI).session`. Add one row to `families()` in `cli.go`. Take a free `order`. `UsageText()` joins the usage of the families by `order`. A new command of the family `agent` is one row in `agentCmds()` in `agent.go`.
2. Make `<family>_test.go`. Add each daemon route of the family to `routeCovers` in `parity_test.go`. A route that is a protocol goes in `internalRoutes` with its reason.
3. Keep `testdata/usage.golden`. Each line of that file must stay in the usage text, in the same order. Change a line there only when you change that line of the usage.
4. `main()` in `cmd/oversire` runs `hook`, `visor`, `arbor worker`, `ticket` and `digest` before `Dispatch`. The families `visor`, `ticket` and `digest` thus have no `run`. `hook` has no family.

Test a command with `testCLI`, `appDaemon` and `fakeApp`. See `epic_test.go` and `item_test.go`. A test that needs an adapter gets it from `TestAdapters` (see `export_test.go`). A test that starts the real daemon stays in `cmd/oversire`.

A command gets what it cannot import from `cli.Options`: `cmd/oversire` sets the adapters, the daemon and the restore there.



## Types, methods, functions

The sections from here to the end hold for `internal/`.

- If several functions share the same first argument of type `T` / `*T`, they belong on `T` as methods.
- If the shared first argument is an interface (e.g. `Connection`), do not force a method. Put shared behavior on the embedded base struct (e.g. `BaseConn`), or keep the function package-level.
- Put related state on a struct. Inject dependencies in `NewT(...)`.
- Unexported fields by default. Export a field only when it is part of the API and needs no invariant.
- Consistent receivers per type: all pointer or all value. Use a pointer if the method mutates, contains a mutex, or the struct is not tiny.
- Package-level functions are OK for:
  - `NewT` / `MustT` constructors
  - pure conversions that do not belong to one type
  - orchestration across two or more types
- Do not extract a one-off function unless it is reused or it names a real concept. Duplicate-then-extract only after the second use.

```go
// avoid
func ValidateUser(u *User) error { ... }
func SaveUser(db *sql.DB, u *User) error { ... }

// prefer
type UserStore struct{ db *sql.DB }

func NewUserStore(db *sql.DB) *UserStore {
    return &UserStore{db: db}
}

func (s *UserStore) Save(ctx context.Context, u User) error { ... }
func (u User) Validate() error { ... }
```

## Files

Prefer fewer, denser files. One file per type or per topic, not one file per function.

- A new function goes in the existing file for that type or topic.
- Do not create a new file unless you are introducing a new type, a new backend/connector, or a second named concern that does not belong in the current file.
- Forbidden: `helpers.go`, `utils.go`, `misc.go`, and files named after a single function (`get_user.go`, `validate.go`).
- HTTP: construction and `Listen` live in `server.go`; handlers are split by route area in `routes_<area>.go`, with each file's route table at its top (see Backend design patterns → API). Keep route registration next to the handlers.
- Tests: `foo_test.go` next to `foo.go`. Do not make a new test file per test function.
- Same type, same file. `T`, `NewT`, and methods on `T` stay together.
- A second implementation (`PostgresStore`, `MemoryStore`) gets its own file, not its own package, until it has real weight.

Line count is a weak signal. Use seams:

1. Same actor, same file (all `Server` HTTP methods together).
2. Split on a named concern: lifecycle vs protocol vs persistence; public API vs admin; one connector vs another.
3. Soft cap ~800–1200 lines is a prompt to look for a seam. If you cannot name one, leave the file alone.
4. Constrain function size (`funlen` / `gocyclo`), not file size. A large file of small methods is fine.

If a change would add a file under ~80 lines that is not a test, generated output, or a new type, fold it back into the existing topic file.

## Interfaces

- Accept interfaces, return concrete structs.
- Factories that select an implementation may return an interface (e.g. `NewConn` returns `Connection`).
- Keep interfaces small (often one method) and defined by the consumer, not the implementor.
- Do not define an interface “for mocking.” Introduce a seam only where a test or a second implementation already needs one.
- Verify implementations at compile time when useful:

```go
var _ Connection = (*SQLConn)(nil)
```

## Constructors, wiring, state

- `main` / `cmd/...` owns process wiring: config, clients, stores, servers. Domain packages do not open connections in `init()`.
- No package-level mutable state (`var db *sql.DB`, `var defaultClient`).
- Allowed package-level vars:
  - sentinel errors (`var ErrNotFound = errors.New("not found")`)
  - `regexp.MustCompile`
  - `//go:embed` contents
  - `version`
- Anything else that must stay package-level needs `//nolint:gochecknoglobals` and a reason on the same line.
- No `init()` unless a plugin/registry architecture truly requires it. Prefer an explicit `Register` called from `main` or the owning package.
- Config is a struct loaded once at startup and injected. Do not reread env vars deep in the call stack.
- `NewT` returns `*T` or `(T, error)`. `MustT` panics; use only from `main` or tests.

## Context, errors, concurrency

- `context.Context` is the first argument of any function that does I/O, waits, or calls something that does.
- Do not store request-scoped `Context` on a struct. The exception is a process-lifetime context cancelled on shutdown.
- Wrap errors with useful context:

```go
return fmt.Errorf("save user %s: %w", id, err)
```

- Sentinel errors at package level; compare with `errors.Is` / `errors.As`.
- Return `error` as the last result.
- Do not panic in library code except `Must*` constructors used at process init.
- Do not ignore errors with `_ =` unless the reason is on that line.
- No goroutine without a documented stop condition (cancel, `WaitGroup`, or `errgroup`). The starter owns lifetime.

## API and naming

- MixedCaps. No `GetUser` for a field read; use `User()` only when the field should stay unexported and the accessor is the API.
- Prefer `users, err := store.List(ctx)` over boolean or status out-params.
- Do not stutter: `user.User` is fine; `user.UserUser` is not. Package name plus type name should read well at the call site.
- Exported identifiers need a comment only when the name does not already say what it is. Do not write `// UserStore stores users`.

## Tests

- Table-driven tests next to the code they cover.
- Use `t.Parallel()` when the test has no shared mutable state.
- Prefer fakes injected via constructors over monkey-patching or package-level setters.
- Assert behavior, not log text, unless the log line is the API.
- External test package (`package foo_test`) only when testing the public API as a client.
- Test only the packages that you changed: `oversire verify -- go test ./<pkg>/`. Also test the packages that use a changed exported name or behavior. Add `-race -count=3` for a package that starts goroutines.
- Do not run `go test ./...` for one change. CI runs all packages.
- When `oversire` is on `PATH`, run each test and build command through its Verify broker, for example `oversire verify -- go build ./...`.
- A test waits for a condition with a limit of 30 s. It has no fixed sleep.
- A test with no file and no network uses `testing/synctest`.
- A test uses `t.TempDir()`. A test daemon gets its own `OVERSIRE_DAEMON_HOME`, `HOME` and `USERPROFILE`.
- A test never touches `~/.config/oversire`, `~/.local/share/oversire`, the real user home, or a real vendor program.

## Import order

`internal/imports_test.go` holds these rules:

- A file in `internal/` imports from this module only `internal/`. One exception: `internal/ai` also imports `contract`, which holds the prompts and the types of the cloud messages.
- In `core`, the order is `obs`, `store`, `event`, `app`. A package imports only the packages before it. `core` imports no module.
- `core/config`, `core/secret`, `core/proc`, `core/shellcmd` and `core/gitremote` import only `core/obs` and each other. `store`, `event` and `app` do not import them.
- The order of the modules is `backup`, `settings`, `fleet`, `vendors`, `agent`, `session`, `ai`, `tracker`, `code`, `checks`, `usage`, `artifact`, `flow`, `notify`. A module imports only `core` and the modules before it.
- `adapter`, `server` and `cli` import `core` and modules, and not each other. One exception: a test file of `internal/cli` can import `internal/server`.
- An external test package (`package foo_test`) of a module can also import `adapter` and `server`: it drives the module as a client.
- From outside `internal/`, only `cmd/oversire`, `cmd/plane-move` and test files import `internal/adapter/...`.
- A new folder needs its name in the list of the test.

## Lint

Run `oversire verify -- golangci-lint run ./internal/...`. The config is `.golangci.yaml`, and `mise.toml` pins the version. CI runs the job `lint`. Each `//nolint` names its linter and gives a reason.

## Backend design patterns

### API

`internal/server` is a thin layer: decode, check, call a service, write JSON. The business rules are in the service.

- One file for each route area: `routes_<area>.go`. The top of the file has the route table of the area: the method and pattern, the access level and the handler. `server.go` composes the tables. Add a route to the file of its area. Do not add a file for each handler.
- Use the patterns of `net/http` (`"POST /v1/questions/{id}/answer"`) and `r.PathValue("id")`. No router library.
- Use plural nouns. An action that is not create, read, change or delete is `POST /v1/{resource}/{id}/{verb}`. Nest a sub-resource one level only.
- A `GET` route changes nothing and gives no secret value.
- A handler reads a body with a size limit and refuses an unknown field.
- One helper writes each reply. Do not write a bare string body.
- The error answer is `{"error": "<text>"}`, because old clients read it. A stable `code` can come next to it.
- The error table of the server gives the status. A handler does not select a status for a service error.

| Error | Status |
|---|---|
| The thing does not exist | 404 |
| The state does not permit the call | 409 |
| The input is not valid | 400 |
| A part of the machine is missing, or the daemon is busy | 503 |
| Each other error | 500 |

- Keep a handler short. Put the parse of a request in a small function in the same file.
- A check for all routes is middleware around the mux: the guard against web pages, the access log, the reply headers.
- Each route states its access level: `Public`, `Member`, `LoopbackOnly` or `HostOnly`. A handler does not check a credential. A rule for one kind of caller is a wrapper of the handler, for example `HumanOnly`.
- A write that can lose the change of a different writer takes the revision that the caller read. An old revision is 409.
- A list route pages with `?after=&limit=`. A bad value is 400, not a read from the start.
- `cmd/oversire` makes each service one time and gives it to the server. A handler does not make a service for a request.
- Times are RFC 3339 in UTC. Keys are camelCase. A duration key ends with its unit, for example `waitedSec`. The server calculates derived values. A client does not calculate them again.
- Each route has a command, or it is internal (see "CLI parity").
