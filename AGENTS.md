# AGENTS.md

Rules for coding agents in this repository. Also read the AGENTS.md of the workspace root (`../AGENTS.md`). It tells what the product is and how the repositories connect.

## Build and test

- Run `go vet ./...` and only the impacted tests: the packages that you change and the packages that call a changed exported name. Do not run `go test ./...`. CI runs it.
- The web app is in `web/`. Read `web/AGENTS.md`. Run `oversire verify -- sh -c 'cd web && npm ci && npm run lint && npm test && npm run build'`. CI runs the job `web`. A contract change can make `web/src/api/wire` stale: `go test ./web/` tells it.
- `contract/` owns the wire contract. Edit it here first, then copy it to `cloud/src/contract/`. Run `scripts/contract-check.sh`. See `contract/README.md`.
- A `GET` route of `/v1` changes nothing and gives no secret value. A web page calls it with the session of a browser.

## CLI parity

Each operation that a user or an agent does must have an `oversire` command. The rule is in the root `AGENTS.md`, section "CLI parity". Its text is here too:

- Each route of the daemon `/v1` API has a command, or it is internal. An internal route is a protocol between the daemons, the hub and the shim: the group handshake, the mirror, the store, the ledger, the ingest of hooks and events.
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



## Types, methods, functions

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
- Test only the packages that you changed: `scripts/test.changed.sh`. Add `--deps` when you change an exported name or the behavior of a package that other packages use. Add `-- -race -count=3` when you change a test that waits or a package that starts goroutines.
- Do not run `go test ./...` for one change. CI runs all packages.
- Race-detect the packages that you changed and that start goroutines: `scripts/test.changed.sh -- -race`.
- When `oversire` is on `PATH`, run each test and build command through its Verify broker: `oversire verify -- scripts/test.changed.sh`, `oversire verify -- go build ./...`.
- A test waits with `waittest.Until` or `waittest.UntilWake` (`internal/waittest`). A timeout or a wall-time bound uses `waittest.D`. A test never sets a fixed deadline of its own. The base deadline is 30 s. A race build doubles it, and `TREBI_TEST_SCALE` scales it.
- A test never touches the real `~/.trebi`, the real user home, or a real vendor program. Each package whose tests reach `internal/home` has `func TestMain(m *testing.M) { hometest.Main(m) }`. It sets a temporary `HOME` and `TREBI_HOME`, puts failing stubs of the vendor programs first on `PATH`, and fails the run when `home.Base()` is the real Trebi home. The `live` and `live_tui` tags turn this off.

