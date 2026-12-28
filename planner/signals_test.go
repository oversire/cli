package planner_test

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/planner"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

type noRows struct{}

func (noRows) Add(context.Context, wire.EventDraft) {}

func device() string { return "mbp" }

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
		"-c", "core.hooksPath=/dev/null"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
}

// workspace makes a folder with the repo app and the worktree group of FAKE-2 with its worktree of app.
func workspace(t *testing.T) (ws, app, tree string) {
	ws = t.TempDir()
	app, tree = filepath.Join(ws, "app"), filepath.Join(ws, ".wt", "fake-2", "app")
	write(t, filepath.Join(app, "a.ts"), "import './b'")
	write(t, filepath.Join(app, "b.ts"), "")
	git(t, app, "init", "-q", "-b", "main")
	git(t, app, "add", ".")
	git(t, app, "commit", "-q", "-m", "base")
	git(t, app, "worktree", "add", "-q", "-b", "fake-2", tree)
	return ws, app, tree
}

type rig struct {
	signals *planner.Signals
	paths   fleet.Collection[wire.ChangedPaths]
	areas   fleet.Collection[planner.Candidate]
	project string // the store key
}

// newRig has the loaded item FAKE-2, the project folder app, and one working session in cwd with the start key.
func newRig(t *testing.T, app, cwd, key string, canPlan, owns bool, bound *wire.WorktreeBinding) rig {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, quiet := t.TempDir(), slog.New(slog.DiscardHandler)
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	log := fleettest.Records(t, dir, webserver.RecordShapes(), time.Now)
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	must(err)
	p := wire.ProjectRef{Account: wire.AccountID{Provider: "plane", ID: "ws"}, ID: "p1", Key: "FAKE"}
	_, err = set.Edit(t.Context(), event.Actor{Type: wire.ActorHuman}, settings.Projects, func(v map[string]any) error {
		v["orca"] = map[string]any{"roots": map[string]any{p.StoreKey(): app}}
		return nil
	})
	must(err)
	feed := poll.NewBook(poll.BookConfig{DB: m, Now: time.Now, Log: quiet})
	must(feed.PutProject(t.Context(), source.TrackerRead{Summary: provider.Project{Ref: p, Identifier: "FAKE"},
		Items: []provider.Item{{ID: "i2", Key: "FAKE-2", URL: "https://plane.example/FAKE-2"}}, FetchedAt: time.Now()}, nil))
	book := session.NewBook("mbp", "", vendors.NewHints(10), nil)
	state := wire.PhaseWorking
	book.Apply(session.Patch{ID: "s1", Source: session.FromHook, Key: &key, Cwd: &cwd, State: &state})
	bindings := binding.NewIndex("mbp", quiet)
	if bound != nil {
		must(fleet.NewCollection[wire.WorktreeBinding](log, wire.CollectionWorktreeBindings, device).Put(bound.Key, *bound))
		must(bindings.Load(log))
	}
	r := rig{project: p.StoreKey(), paths: fleet.NewCollection[wire.ChangedPaths](log, "changed-paths", device),
		areas: fleet.NewCollection[planner.Candidate](log, "area-candidates", device)}
	r.signals = planner.NewSignals(planner.Options{Sessions: book, Settings: set, Bindings: bindings,
		Board: work.NewBoard(work.Options{Docs: feed, Settings: set, Log: quiet}), Git: proc.NewGit(proc.Local{}),
		Paths: r.paths, Areas: r.areas, CanPlan: func() bool { return canPlan }, Owns: func() bool { return owns },
		Now: time.Now, Log: quiet})
	return r
}

// run runs the signals until the end of the test. The caller is in a synctest bubble.
func (r rig) run(t *testing.T) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- r.signals.Run(ctx) }()
	synctest.Wait()
	return func() {
		cancel()
		<-done
	}
}

func next() {
	time.Sleep(2 * time.Minute)
	synctest.Wait()
}

func (r rig) records(t *testing.T) (map[string]wire.ChangedPaths, map[string]planner.Candidate) {
	t.Helper()
	paths, err := r.paths.All()
	if err != nil {
		t.Fatal(err)
	}
	areas, err := r.areas.All()
	if err != nil {
		t.Fatal(err)
	}
	return paths, areas
}

func TestSignals(t *testing.T) {
	// The session is in the main workspace: the binding gives the group of the item.
	t.Run("writes only a new list", func(t *testing.T) {
		ws, app, tree := workspace(t)
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, app, ws, "work:FAKE-2", true, true,
				&wire.WorktreeBinding{Key: "FAKE-2", Machine: "mbp", Root: ws, Group: ".wt/fake-2", Mode: wire.WorktreeOwn,
					Source: "session", UpdatedAt: time.Now().UTC().Truncate(time.Second)})
			write(t, filepath.Join(tree, "a.ts"), "x")
			defer r.run(t)()
			one := func(want ...string) time.Time {
				t.Helper()
				paths, _ := r.records(t)
				got := paths[r.project+"/i2"]
				if len(paths) != 1 || !slices.Equal(got.Paths, want) {
					t.Fatalf("got %+v, want %v", paths, want)
				}
				return got.At
			}
			first := one("a.ts")
			next()
			if at := one("a.ts"); at != first {
				t.Fatalf("the same files wrote again at %s", at)
			}
			write(t, filepath.Join(tree, "new.ts"), "x")
			next()
			one("a.ts", "new.ts")
			_, areas := r.records(t)
			got := areas[r.project]
			if len(got.Clusters) != 1 || !slices.Equal(got.Clusters[0].Globs, []string{"a.ts", "b.ts"}) || got.At.IsZero() {
				t.Fatalf("areas %+v", areas)
			}
		})
	})
	for _, tc := range []struct {
		name          string
		canPlan, owns bool
		key           string
		main          bool // the session is in the workspace folder, with no binding
	}{
		{name: "no cloud account", owns: true, key: "work:FAKE-2"},
		{name: "not the owner", canPlan: true, key: "work:FAKE-2"},
		{name: "a session with no item", canPlan: true, owns: true, main: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws, app, tree := workspace(t)
			synctest.Test(t, func(t *testing.T) {
				cwd := tree
				if tc.main {
					cwd = ws
				}
				r := newRig(t, app, cwd, tc.key, tc.canPlan, tc.owns, nil)
				write(t, filepath.Join(tree, "a.ts"), "x")
				defer r.run(t)()
				paths, areas := r.records(t)
				// The areas of a project do not need a session.
				if len(paths) != 0 || len(areas) != 0 != (tc.canPlan && tc.owns) {
					t.Fatalf("paths %+v areas %+v", paths, areas)
				}
			})
		})
	}
}

func TestAreaScanAction(t *testing.T) {
	_, app, tree := workspace(t)
	_, other, otherTree := workspace(t)
	// Git quotes such names without -z.
	write(t, filepath.Join(other, "é.ts"), "import './ü'")
	write(t, filepath.Join(other, "ü.ts"), "")
	git(t, other, "add", ".")
	for _, tc := range []struct {
		name, args, summary string
		canPlan             bool
		app, tree           string // "" is the workspace of the other rows
	}{
		{name: "one project", args: `{"project":"fake"}`, canPlan: true, summary: "Read the imports of fake. Area candidates: 1."},
		{name: "each project", args: `{}`, canPlan: true, summary: "Read the imports. Projects: 1. Area candidates: 1."},
		{name: "no cloud account", args: `{}`, summary: "The Planner needs a cloud account. Run oversire cloud login on the home machine."},
		{name: "names with letters outside ASCII", args: `{}`, canPlan: true, app: other, tree: otherTree,
			summary: "Read the imports. Projects: 1. Area candidates: 2."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, cmp.Or(tc.app, app), cmp.Or(tc.tree, tree), "work:FAKE-2", tc.canPlan, true, nil)
			a, err := r.signals.Actions()[0].Run(t.Context(), webserver.Call{Args: json.RawMessage(tc.args)})
			got := a.Summary
			if err != nil {
				got = err.Error()
			}
			_, areas := r.records(t)
			if got != tc.summary || (len(areas) == 1) != tc.canPlan {
				t.Errorf("%q %+v", got, areas)
			}
		})
	}
}
