package builtin_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/bigtimer"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/adapter/github/actions"
	"github.com/oversire/cli/internal/adapter/plane"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/tracker/builtin"
	"github.com/oversire/cli/internal/vendors"
)

const planeToken = "plane_api_0123456789abcdef"

// fakeRunner is the child process seam. A fake binary is a file that holds its version.
type fakeRunner struct {
	mu            sync.Mutex
	cmds          []proc.Cmd // not the version probes
	exit          proc.Exit
	err           error
	started, hold chan struct{} // not nil: each command tells its start and waits
}

func (f *fakeRunner) Exec(_ context.Context, c proc.Cmd) (proc.Exit, error) {
	if slices.Equal(c.Args, []string{"--version"}) {
		v, err := os.ReadFile(c.Exe)
		return proc.Exit{Stdout: []byte(filepath.Base(c.Exe) + " version " + string(v) + "\n")}, err
	}
	f.mu.Lock()
	f.cmds = append(f.cmds, c)
	exit, err := f.exit, f.err
	f.mu.Unlock()
	if f.started != nil {
		f.started <- struct{}{}
		<-f.hold
	}
	return exit, err
}

func (f *fakeRunner) ran() []proc.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cmds)
}

type fakeRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *fakeRows) Add(_ context.Context, d event.Draft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

func (f *fakeRows) all() []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.rows)
}

// world is a home daemon with a copy of the accounts and with fake vendor binaries.
type world struct {
	*env
	run     *fakeRunner
	rows    *fakeRows
	book    *webserver.ActionBook // of the home daemon "mba", with the vendor actions
	paths   string                // the folder of the PATH copies
	root    string                // the folder of the OverSire copies
	environ map[string]string
}

func link(identifier, name string) vendors.VendorProjectLink {
	p, id, _ := strings.Cut(name, ":")
	return vendors.VendorProjectLink{Identifier: identifier, Account: vendors.AccountID{Provider: p, ID: id}}
}

func defaultRows() []tokenRow {
	return []tokenRow{
		secretRow("plane:ocral", planeToken, map[string]string{"workspace": "ocral"}),
		secretRow("github:oversire", "", nil),
		secretRow("github-actions:oversire", "", nil),
	}
}

func defaultLinks() *[]vendors.VendorProjectLink {
	return &[]vendors.VendorProjectLink{link("SLING", "plane:ocral"), link("OVERSIRE", "plane:ocral")}
}

func writeBinary(t *testing.T, path, version string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(version), 0o755); err != nil {
		t.Fatal(err)
	}
}

// newWorld has plane-cli and gh in the PATH folder. It saves the tracker accounts. The plan has the links and the
// owners of the GitHub rows.
func newWorld(t *testing.T, accounts []tokenRow, links *[]vendors.VendorProjectLink) *world {
	t.Helper()
	w := &world{env: newEnv(t), run: &fakeRunner{exit: proc.Exit{Stdout: []byte("[]\n"), Took: 840 * time.Millisecond}},
		rows: &fakeRows{}, paths: t.TempDir(), root: t.TempDir(),
		environ: map[string]string{"HOME": "/home/me", "TMPDIR": "/tmp/me", "GH_CONFIG_DIR": "/cfg", "AWS_SECRET": "no"}}
	w.plan.Owners = map[string][]string{}
	for _, a := range accounts {
		if a.account.Provider == "github" {
			w.plan.Owners[a.account.ID] = nil
		}
	}
	if links != nil {
		w.plan.Links = *links
	}
	w.seed(accounts...)
	writeBinary(t, filepath.Join(w.paths, "plane-cli"), "0.2.2")
	writeBinary(t, filepath.Join(w.paths, "gh"), "2.102.0")
	w.newCalls(nil)
	return w
}

func (w *world) newCalls(install *vendors.Installer) {
	if install == nil {
		install = vendors.NewInstaller(vendors.InstallerOptions{Run: w.run, Root: w.root, GOOS: "linux", GOARCH: "amd64"})
	}
	calls := vendors.NewCalls(vendors.CallsOptions{
		Accounts: w.a,
		Providers: vendors.NewRegistry(plane.Descriptor(plane.Env{}), bigtimer.Descriptor(bigtimer.Env{}), github.Descriptor(github.Env{}),
			actions.Descriptor(github.Env{}), builtin.Descriptor(nil, nil)),
		Run: w.run, Install: install, Rows: w.rows, Machine: "mba",
		Environ: func(k string) string { return w.environ[k] },
		Paths:   []string{w.paths}, Now: time.Now,
	})
	w.book = webserver.NewActionBook(webserver.ActionOptions{Machine: "mba", Log: slog.New(slog.NewTextHandler(&w.log, nil))})
	w.book.Add(webserver.VendorCLIActions(calls)...)
}

func vendorCall(action string, args any) vcall {
	b, _ := json.Marshal(args)
	return vcall{from: "mba", action: action, args: b, agent: "claude s1"}
}

func runCall(project, account string, args ...string) vcall {
	return vendorCall("vendor.run", vendors.VendorRunArgs{Project: project, Account: account, Args: args})
}

// take wants an answer of the daemon.
func (w *world) take(c vcall) coreapp.AppCallResult {
	w.t.Helper()
	res, err := c.send(context.Background(), w.book)
	if err != nil {
		w.t.Fatal(err, res)
	}
	return res
}

func data[T any](t *testing.T, res coreapp.AppCallResult) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(res.Data, &v); err != nil {
		t.Fatal(err, res)
	}
	return v
}

func TestTakeDecides(t *testing.T) {
	ghRun := runCall("", "github:oversire", "pr", "list")
	planeRun := runCall("OVERSIRE", "", "wi", "list")
	list := vendorCall("vendor.list", map[string]any{})
	skill := vendorCall("vendor.skill", vendors.VendorSkillArgs{Vendor: "plane"})
	install := vendorCall("vendor.install", vendors.VendorActionArgs{Vendor: "github"})
	remove := vendorCall("vendor.remove", vendors.VendorActionArgs{Vendor: "plane"})
	remote := func(c vcall) vcall {
		c.from = "mbp"
		return c
	}
	noToken := []tokenRow{secretRow("plane:ocral", "", map[string]string{"workspace": "ocral"}), secretRow("github:oversire", "", nil)}
	ownCopy := func(version string) func(*world) {
		return func(w *world) { writeBinary(w.t, filepath.Join(w.root, "plane", version, "plane-cli"), version) }
	}
	for _, tc := range []struct {
		name    string
		call    vcall
		setup   func(*world)
		noLinks bool
		rows    []tokenRow
		status  coreapp.AppCallStatus // "": ok
		summary string
		data    string // a part of the data of the answer
		exe     string // the folder of the copy that runs: "path" or "own"
	}{
		{name: "install of gh", call: install, status: coreapp.AppCallNotAllowed, summary: "OverSire does not install gh."},
		{name: "remove with no copy", call: remove, summary: "OverSire has no copy of plane-cli."},
		{name: "install from an other machine", call: remote(install), status: coreapp.AppCallNotAllowed,
			summary: "vendor.install runs only from a CLI on mba."},
		{name: "remove from an other machine", call: remote(remove), status: coreapp.AppCallNotAllowed,
			summary: "vendor.remove runs only from a CLI on mba."},
		{name: "project with no links", call: planeRun, noLinks: true, status: coreapp.AppCallNotAllowed,
			summary: "OverSire has no loaded project OVERSIRE."},
		{name: "list with no links", call: list, noLinks: true, summary: "vendor CLIs.", data: `"projects":[]`},
		{name: "skill with no links", call: skill, noLinks: true, summary: "plane-cli", data: "Projects: none."},
		{name: "account with no links", call: runCall("", "ocral", "wi"), noLinks: true, summary: "plane-cli exit 0.", exe: "path"},
		{name: "no token", call: planeRun, rows: noToken, status: coreapp.AppCallNotAllowed,
			summary: "The home machine has no token for plane:ocral. Run oversire vendor account add plane --replace."},
		{name: "gh needs no token", call: ghRun, rows: noToken, summary: "gh exit 0.", exe: "path"},
		{name: "a paired CLI", call: remote(planeRun), summary: "plane-cli exit 0.", exe: "path"},
		{name: "the OverSire copy first", call: planeRun, setup: ownCopy("0.2.2"), summary: "plane-cli exit 0.", exe: "own"},
		{name: "an old OverSire copy", call: planeRun, setup: ownCopy("0.2.1"), summary: "plane-cli exit 0.", exe: "path"},
		{name: "old", call: planeRun, setup: func(w *world) { writeBinary(w.t, filepath.Join(w.paths, "plane-cli"), "0.2.1") },
			status: coreapp.AppCallNotAllowed, summary: "plane-cli 0.2.1 is older than 0.2.2. Run `oversire vendor install plane`."},
		{name: "no version", call: planeRun, setup: func(w *world) { writeBinary(w.t, filepath.Join(w.paths, "plane-cli"), "x") },
			status: coreapp.AppCallNotAllowed, summary: "gives no version. OverSire needs 0.2.2 or newer."},
		{name: "missing", call: planeRun, setup: func(w *world) { os.Remove(filepath.Join(w.paths, "plane-cli")) },
			status: coreapp.AppCallNotAllowed, summary: "plane-cli is not installed. Run `oversire vendor install plane`."},
		{name: "gh has no floor", call: ghRun, setup: func(w *world) { writeBinary(w.t, filepath.Join(w.paths, "gh"), "x") },
			summary: "gh exit 0.", exe: "path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, links := tc.rows, defaultLinks()
			if rows == nil {
				rows = defaultRows()
			}
			if tc.noLinks {
				links = nil
			}
			w := newWorld(t, rows, links)
			if tc.setup != nil {
				tc.setup(w)
			}
			res := w.take(tc.call)
			status := cmp.Or(tc.status, coreapp.AppCallOK)
			if res.Status != status || !strings.Contains(res.Summary, tc.summary) || !strings.Contains(string(res.Data), tc.data) {
				t.Fatalf("%s %q %s", res.Status, res.Summary, res.Data)
			}
			var ran []string
			for _, c := range w.run.ran() {
				if slices.Equal(c.Args, []string{"skill"}) {
					continue
				}
				dir := "own"
				if filepath.Dir(c.Exe) == w.paths {
					dir = "path"
				}
				ran = append(ran, dir)
			}
			if tc.exe == "" && ran != nil || tc.exe != "" && !slices.Equal(ran, []string{tc.exe}) {
				t.Fatal("ran", ran)
			}
		})
	}
}

func TestRun(t *testing.T) {
	cwd := t.TempDir()
	accounts := append(defaultRows(),
		secretRow("bigtimer:bt.example.com:8080", "btk_0123456789", map[string]string{"server": " https://bt.example.com:8080 "}),
		secretRow("github:ocral", "", nil))
	links := defaultLinks()
	*links = append(*links, link("GONE", "plane:gone"))
	base := []string{"LANG=en_US.UTF-8", "NO_COLOR=1", "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin", "TERM=dumb", "TMPDIR=/tmp/me", "HOME=/home/me"}
	with := func(extra ...string) []string {
		out := append(slices.Clone(base), extra...)
		slices.Sort(out)
		return out
	}
	planeEnv := []string{"PLANE_API_KEY=" + planeToken, "PLANE_HOST=https://api.plane.so", "PLANE_MANAGED_BY=OverSire", "PLANE_WORKSPACE=ocral"}
	w := newWorld(t, accounts, links)
	writeBinary(t, filepath.Join(w.paths, "big-timer-cli"), "1.0.12")

	for _, tc := range []struct {
		name             string
		project, account string
		args             []string
		env              []string
		row              string // the summary of the event row
	}{
		{name: "plane by project", project: "oversire", args: []string{"wi", "attachment", "list", "OVERSIRE-12"},
			env: with(append(planeEnv, "PLANE_PROJECT=OVERSIRE")...), row: "plane-cli wi attachment list, exit 0"},
		{name: "plane by account, with -p", account: "PLANE:Ocral", args: []string{"wi", "list", "-p", "SLING"},
			env: with(planeEnv...), row: "plane-cli wi list, exit 0"},
		{name: "help first", account: "ocral:none", args: []string{"--help"}},
		{name: "big timer", account: "bt.example.com:8080", args: []string{"epic", "show", "E-1"},
			env: with("BIGTIMER_MANAGED_BY=OverSire", "BIGTIMER_SERVER=https://bt.example.com:8080", "BIGTIMER_TOKEN=btk_0123456789"),
			row: "big-timer-cli epic show, exit 0"},
		{name: "gh", account: "oversire", args: []string{"--help"}, env: with("GH_CONFIG_DIR=/cfg"), row: "gh help, exit 0"},
	} {
		if tc.env == nil {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			before, rowsBefore := len(w.run.ran()), len(w.rows.all())
			call := vendorCall("vendor.run", vendors.VendorRunArgs{Project: tc.project, Account: tc.account, Args: tc.args, Cwd: cwd})
			res := w.take(call)
			out := data[vendors.VendorRunOutput](t, res)
			if res.Status != coreapp.AppCallOK || out.Exit != 0 || out.Stdout != "[]\n" || out.Ms != 840 {
				t.Fatalf("%+v", res)
			}
			c := w.run.ran()[before]
			if !slices.Equal(c.Args, tc.args) || !slices.Equal(c.Env, tc.env) || c.Dir != cwd || c.MaxStdout != 1<<20 || c.MaxStderr != 64<<10 {
				t.Fatalf("args %q\nenv %q\ndir %q", c.Args, c.Env, c.Dir)
			}
			e := w.rows.all()[rowsBefore]
			if e.Summary != tc.row || !strings.HasPrefix(e.ID, "vendor:mba:") || e.Kind != vendors.KindVendorCall || e.Via != "cli" ||
				e.ActorType != event.ActorAgent || e.Actor != "claude s1" || strings.Contains(string(e.Payload), "E-1") {
				t.Fatalf("%+v %s", e, e.Payload)
			}
			catalog, err := event.LoadCatalog()
			if err != nil {
				t.Fatal(err)
			}
			if problems := catalog.Problems(e); len(problems) > 0 {
				t.Fatal(problems)
			}
		})
	}

	t.Run("a paired CLI gives no folder, and a human", func(t *testing.T) {
		before, rowsBefore := len(w.run.ran()), len(w.rows.all())
		call := vendorCall("vendor.run", vendors.VendorRunArgs{Project: "OVERSIRE", Args: []string{"wi"}, Cwd: "/other"})
		call.agent, call.from = "", "mbp"
		w.take(call)
		e := w.rows.all()[rowsBefore]
		if w.run.ran()[before].Dir != "" || e.Via != "cli@mbp" || e.ActorType != event.ActorHuman || e.Project != "oversire" {
			t.Fatalf("%+v", e)
		}
	})

	before, rowsBefore := len(w.run.ran()), len(w.rows.all())
	for _, tc := range []struct {
		project, account, cwd string
		args                  []string
		want                  string
	}{
		{args: []string{"wi"}, want: "Give --project or --account. Run oversire vendor ls."},
		{project: "OVERSIRE", account: "ocral", args: []string{"wi"}, want: "Give --project or --account, not both."},
		{project: "NOPE", args: []string{"wi"}, want: "OverSire has no loaded project NOPE."},
		{project: "gone", args: []string{"wi"}, want: "OverSire has no account plane:gone."},
		{account: "zzz", args: []string{"wi"}, want: "OverSire has no account zzz."},
		{account: "ocral", args: []string{"wi"}, want: "ocral is github:ocral or plane:ocral. Give --account <provider>:<id>."},
		{account: "github-actions:oversire", args: []string{"x"}, want: "GitHub Actions has no vendor CLI in OverSire."},
		{project: "OVERSIRE", args: []string{}, want: "Give the vendor command after --."},
		{project: "OVERSIRE", args: []string{"-w", "x", "wi"}, want: "Put the command first, then its flags."},
		{project: "OVERSIRE", args: []string{"wi", "list", "--host", "evil"}, want: "OverSire sets --host. Do not give it."},
		{project: "OVERSIRE", args: []string{"wi", "list", "-k=x"}, want: "OverSire sets -k. Do not give it."},
		{project: "OVERSIRE", args: []string{"wi", "list", "-p", "SLING"}, want: "OverSire sets -p from --project. Do not give it."},
		{project: "OVERSIRE", args: []string{"auth", "Login"}, want: "OverSire does not run the command auth login."},
		{project: "OVERSIRE", args: []string{"listen"}, want: "OverSire does not run the command listen."},
		{project: "OVERSIRE", cwd: "/nonexistent-folder", args: []string{"wi"}, want: "The working folder /nonexistent-folder does not exist."},
		{project: "OVERSIRE", cwd: "relative", args: []string{"wi"}, want: "The working folder relative does not exist."},
	} {
		res := w.take(vendorCall("vendor.run", vendors.VendorRunArgs{Project: tc.project, Account: tc.account, Args: tc.args, Cwd: tc.cwd}))
		if res.Status != coreapp.AppCallNotAllowed || res.Summary != tc.want {
			t.Errorf("%+v: %s %q", tc, res.Status, res.Summary)
		}
	}
	bad := w.take(vendorCall("vendor.run", map[string]any{"project": "OVERSIRE"}))
	if bad.Summary != "Give --project or --account, and the command after --." {
		t.Error(bad.Summary)
	}
	if len(w.run.ran()) != before || len(w.rows.all()) != rowsBefore {
		t.Error("a refusal runs nothing and writes no row")
	}

	for _, tc := range []struct {
		exit    proc.Exit
		err     error
		status  coreapp.AppCallStatus
		summary string
		rows    int
	}{
		{exit: proc.Exit{Code: 2}, status: coreapp.AppCallOK, summary: "plane-cli exit 2.", rows: 1},
		{exit: proc.Exit{Code: 15, TimedOut: true, Truncated: true}, status: coreapp.AppCallFailed,
			summary: "plane-cli did not end in 45 s. OverSire stopped it. A change can be made already.", rows: 1},
		{err: errors.New("no such file"), status: coreapp.AppCallFailed, summary: "OverSire could not start plane-cli: no such file"},
	} {
		w.run.exit, w.run.err = tc.exit, tc.err
		rowsBefore := len(w.rows.all())
		res := w.take(runCall("OVERSIRE", "", "wi", "list"))
		added := w.rows.all()[rowsBefore:]
		if res.Status != tc.status || res.Summary != tc.summary || len(added) != tc.rows {
			t.Errorf("%+v: %+v %d", tc, res, len(added))
		}
		if tc.exit.TimedOut {
			out := data[vendors.VendorRunOutput](t, res)
			if !out.TimedOut || !out.Truncated || !strings.Contains(string(added[0].Payload), `"timedOut":true`) ||
				!strings.Contains(string(added[0].Payload), `"truncated":true`) {
				t.Error(out, string(added[0].Payload))
			}
		}
	}
}

func TestRunHidesTheToken(t *testing.T) {
	w := newWorld(t, defaultRows(), defaultLinks())
	for name, exit := range map[string]proc.Exit{
		"in the output": {Code: 1, Stdout: []byte("key " + planeToken + " ok"), Stderr: []byte("bad " + planeToken)},
		"cut":           {Stdout: []byte("key " + planeToken[:20]), Stderr: []byte("bad " + planeToken[:20]), Truncated: true},
		"an other one":  {Stdout: []byte("key ghp_abcdefghijklmnopqrstuvwx")},
	} {
		w.run.exit = exit
		res := w.take(runCall("OVERSIRE", "", "wi", "list", planeToken))
		for _, secret := range []string{planeToken[:8], "ghp_"} {
			if strings.Contains(string(res.Data), secret) {
				t.Errorf("%s: %s", name, res.Data)
			}
		}
	}
	w.run.err = errors.New("exec " + planeToken)
	res := w.take(runCall("OVERSIRE", "", "wi"))
	rows, _ := json.Marshal(w.rows.all())
	if all := res.Summary + string(rows) + w.log.String(); strings.Contains(all, planeToken) {
		t.Fatal(all)
	}
	for _, c := range w.run.ran() {
		if c.Args[len(c.Args)-1] != planeToken && slices.Contains(c.Args, planeToken) {
			t.Fatal("the daemon puts no token in the args")
		}
	}
}

func TestRunOneAtATime(t *testing.T) {
	w := newWorld(t, defaultRows(), defaultLinks())
	w.run.started, w.run.hold = make(chan struct{}, 8), make(chan struct{})
	type end struct{ err error }
	take := func(ctx context.Context, c vcall) chan end {
		done := make(chan end, 1)
		go func() {
			_, err := c.send(ctx, w.book)
			done <- end{err}
		}()
		return done
	}
	started := func() {
		t.Helper()
		select {
		case <-w.run.started:
		case <-time.After(5 * time.Second):
			t.Fatal("no command")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := take(ctx, runCall("OVERSIRE", "", "wi", "list"))
	started()
	waiting, leave := context.WithCancel(context.Background())
	left := take(waiting, runCall("", "plane:ocral", "wi", "create"))
	second := take(context.Background(), runCall("OVERSIRE", "", "wi", "get"))
	other := take(context.Background(), runCall("", "github:oversire", "pr", "list"))
	started() // the other account does not wait
	select {
	case <-w.run.started:
		t.Fatal("two commands for one account")
	case <-time.After(50 * time.Millisecond):
	}
	leave()
	if e := <-left; !errors.Is(e.err, context.Canceled) {
		t.Fatal("a call that waits", e)
	}
	cancel()
	if e := <-first; !errors.Is(e.err, context.Canceled) {
		t.Fatal("a call that runs returns before the command ends", e)
	}
	if n := len(w.rows.all()); n != 0 {
		t.Fatal("rows before the end", n)
	}
	close(w.run.hold)
	for _, done := range []chan end{second, other} {
		if e := <-done; e.err != nil {
			t.Fatal(e.err)
		}
	}
	var ran []string
	for _, c := range w.run.ran() {
		ran = append(ran, strings.Join(c.Args, " "))
	}
	slices.Sort(ran)
	if !slices.Equal(ran, []string{"pr list", "wi get", "wi list"}) || len(w.rows.all()) != 3 {
		t.Fatal(ran, len(w.rows.all()))
	}
}

func TestList(t *testing.T) {
	w := newWorld(t, defaultRows(), defaultLinks())
	os.Remove(filepath.Join(w.paths, "gh"))
	writeBinary(t, filepath.Join(w.root, "plane", "0.2.1", "plane-cli"), "0.2.1")
	res := w.take(vendorCall("vendor.list", map[string]any{}))
	want := []vendors.VendorCLIRow{
		{Provider: "github", Vendor: "GitHub", Binary: "gh", State: "missing", Accounts: []string{"github:oversire"}, Projects: []string{}},
		{Provider: "plane", Vendor: "Plane", Binary: "plane-cli", Path: filepath.Join(w.paths, "plane-cli"), Version: "0.2.2",
			MinVersion: "0.2.2", Source: "path", State: "ok", OwnVersion: "0.2.1", Accounts: []string{"plane:ocral"},
			Projects: []string{"OVERSIRE", "SLING"}},
	}
	wantJSON, _ := json.Marshal(want)
	if res.Status != coreapp.AppCallOK || res.Summary != "2 vendor CLIs." || string(res.Data) != string(wantJSON) {
		t.Fatalf("%s %s", res.Summary, res.Data)
	}
}

func TestVendorRunBuiltin(t *testing.T) {
	w := newWorld(t, defaultRows(), &[]vendors.VendorProjectLink{link("ENG", "oversire:home")})
	w.builtin = []vendors.AccountID{{Provider: "oversire", ID: "home"}}
	w.open()
	w.newCalls(nil)
	const want = "OverSire keeps these items itself and has no vendor CLI. Use the oversire item commands."
	for _, args := range []vendors.VendorRunArgs{{Project: "ENG"}, {Account: "oversire:home"}} {
		args.Args = []string{"wi", "list"}
		if res := w.take(vendorCall("vendor.run", args)); res.Status != coreapp.AppCallNotAllowed || res.Summary != want {
			t.Errorf("%+v: %s %q", args, res.Status, res.Summary)
		}
	}
	rows := data[[]vendors.VendorCLIRow](t, w.take(vendorCall("vendor.list", nil)))
	if slices.ContainsFunc(rows, func(r vendors.VendorCLIRow) bool { return r.Vendor == "OverSire" }) {
		t.Errorf("%+v", rows)
	}
}

func TestSkill(t *testing.T) {
	w := newWorld(t, defaultRows(), defaultLinks())
	skill := func(vendor string) coreapp.AppCallResult {
		return w.take(vendorCall("vendor.skill", vendors.VendorSkillArgs{Vendor: vendor}))
	}
	exe := filepath.Join(w.paths, "plane-cli")
	planeHeader := `# Plane (plane): plane-cli through OverSire

OverSire runs plane-cli for you. Do not run plane-cli directly: it has no token outside OverSire.

- Run: ` + "`oversire vendor run --project <PROJECT> -- <command> [flags]`, or `oversire vendor run --account <ACCOUNT> -- <command> [flags]`." + `
- Put the command first, then its flags. Help: ` + "`oversire vendor run --project <PROJECT> -- help <command>`, or `-- <command> --help`." + `
- OverSire sets: PLANE_API_KEY (the token of the account), PLANE_HOST (the host), PLANE_WORKSPACE (the workspace), PLANE_PROJECT (the project of --project), PLANE_MANAGED_BY=OverSire.
- OverSire refuses these flags: --api-key, -k, --host, --workspace, -w. With --project, also: --project, -p.
- OverSire refuses these commands: auth login, auth logout, auth workspace add, auth workspace remove, config set, listen, serve.
- Accounts: plane:ocral. Projects: OVERSIRE, SLING.
- plane-cli 0.2.2: PATH copy at ` + exe + `.
- OverSire sends no stdin and gives no TTY. The output has at most 1 MB. The command has 45 s.
`
	w.run.exit = proc.Exit{Stdout: []byte("# plane-cli\nUse wi list.\n")}
	res := skill("PLANE")
	out := data[vendors.VendorSkillOutput](t, res)
	if res.Summary != "The skill of plane-cli." || out.Reference != "skill" || out.Path != exe ||
		out.Markdown != planeHeader+"\n## plane-cli reference\n\n# plane-cli\nUse wi list.\n" {
		t.Fatalf("%q %+v", res.Summary, out)
	}
	c := w.run.ran()[0]
	if !slices.Equal(c.Args, []string{"skill"}) || c.Dir != "" || !slices.Contains(c.Env, "PLANE_MANAGED_BY=OverSire") ||
		slices.ContainsFunc(c.Env, func(e string) bool { return strings.HasPrefix(e, "PLANE_API_KEY=") }) {
		t.Fatalf("%+v", c)
	}

	for _, exit := range []proc.Exit{
		{Code: 3, Stdout: []byte("No help topic")}, {Stdout: []byte("part"), TimedOut: true},
		{Stdout: []byte("part"), Truncated: true}, {Stdout: []byte(" \n")},
	} {
		w.run.exit = exit
		res := skill("plane")
		out := data[vendors.VendorSkillOutput](t, res)
		if res.Summary != "plane-cli gave no skill text. Read its help." || out.Reference != "help" ||
			!strings.Contains(out.Markdown, "plane-cli gave no skill text. It can be an old version. Read the help: ") {
			t.Errorf("%+v: %q %s", exit, res.Summary, out.Markdown)
		}
	}

	res = skill("github")
	want := `# GitHub (github): gh through OverSire

OverSire runs gh for you.

- Run: ` + "`oversire vendor run --account <ACCOUNT> -- <command> [flags]`." + `
- Put the command first, then its flags. Help: ` + "`oversire vendor run --account <ACCOUNT> -- help <command>`, or `-- <command> --help`." + `
- gh keeps its own login. OverSire has no token for it.
- OverSire refuses these flags: --watch.
- OverSire refuses these commands: auth, config set, extension, alias set, run watch, codespace ssh, skill.
- Accounts: github:oversire. Projects: none.
- gh 2.102.0: PATH copy at ` + filepath.Join(w.paths, "gh") + `.
- OverSire sends no stdin and gives no TTY. The output has at most 1 MB. The command has 45 s.

## gh reference

gh has no skill text for OverSire. Read the help: ` + "`oversire vendor run --account <ACCOUNT> -- help <command>`, or `-- <command> --help`." + `
`
	if out := data[vendors.VendorSkillOutput](t, res); res.Summary != "gh has no skill text. Read its help." || out.Markdown != want {
		t.Fatalf("%q\n%s", res.Summary, out.Markdown)
	}

	res = skill("bigtimer")
	out = data[vendors.VendorSkillOutput](t, res)
	if res.Summary != "big-timer-cli is not installed." || out.Reference != "notInstalled" || out.Path != "" ||
		!strings.Contains(out.Markdown, "- Accounts: none. Add one with `oversire vendor account add`. Projects: none.\n- big-timer-cli: not installed.\n") ||
		!strings.HasSuffix(out.Markdown, "big-timer-cli is not installed. Run `oversire vendor install bigtimer`.\n") {
		t.Fatalf("%q %s", res.Summary, out.Markdown)
	}

	for _, name := range []string{"plane-cli", "github-actions", ""} {
		res := skill(name)
		if res.Status != coreapp.AppCallNotAllowed || res.Summary != "OverSire has no vendor "+name+". Give bigtimer, github or plane." {
			t.Error(res)
		}
	}
	if len(w.rows.all()) != 0 {
		t.Fatal("a read writes no row")
	}
}
