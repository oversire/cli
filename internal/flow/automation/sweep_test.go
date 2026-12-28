package automation_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/cleanup"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/runbook"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/usage/usagetest"
)

// runtimeFake is the daemon of this machine with one Orca worktree of FAKE-2.
type runtimeFake struct {
	git      func(args ...string)
	worktree string
	refuse   bool
	removes  int
}

func (d *runtimeFake) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch {
	case req.URL.Path == "/v1/sessions":
		webserver.WriteJSON(w, http.StatusOK, session.DaemonSessionsPage{Sessions: []session.DaemonSession{}})
	case req.URL.Path == "/v1/workspaces":
		page := session.DaemonWorkspacesPage{}
		if _, err := os.Stat(d.worktree); err == nil {
			page.Workspaces = []session.DaemonWorkspace{{ID: "w-fake-2", Runtime: "orca", Repo: "fake", Path: d.worktree,
				Name: "fake-2", Kind: session.KindWorktree, Branch: "fake-2/door"}}
		}
		webserver.WriteJSON(w, http.StatusOK, page)
	case req.URL.Path == "/v1/runbook-runs":
		webserver.WriteJSON(w, http.StatusOK, []runbook.RunbookRun{})
	case req.Method == http.MethodDelete:
		d.removes++
		if d.refuse {
			webserver.Fail(w, app.Refuse(app.Invalid, "The runtime refused."))
			return
		}
		d.git("worktree", "remove", d.worktree)
		webserver.WriteJSON(w, http.StatusOK, session.WorkspaceRemoval{})
	default:
		http.NotFound(w, req)
	}
}

type gitRows struct{ got []event.Draft }

func (g *gitRows) AddSession(_ context.Context, _ string, d event.Draft) {
	g.got = append(g.got, d)
}

type secrets map[string]string

func (s secrets) Set(_ context.Context, account, value string) error { s[account] = value; return nil }
func (s secrets) Get(_ context.Context, account string) (string, error) {
	return s[account], nil
}
func (s secrets) Delete(_ context.Context, account string) { delete(s, account) }

type noSessions struct{}

func (noSessions) Get(string) (session.DaemonSession, bool) { return session.DaemonSession{}, false }
func (noSessions) All() []session.DaemonSession             { return nil }
func (noSessions) Watch() (<-chan string, func())           { return nil, func() {} }

// sweepRig is the automation rig with a finished FAKE-2, its checkout and its clean worktree.
type sweepRig struct {
	*rig
	daemon    *runtimeFake
	cleaner   *cleanup.Cleaner
	watch     *gitwatch.Watcher
	got       *gitRows
	workspace string // the workspace of the last session that OverSire started
}

func newSweepRig(t *testing.T) *sweepRig {
	t.Helper()
	r := &sweepRig{rig: newRig(t), got: &gitRows{}, workspace: "w-fake-2"}
	root, err := filepath.EvalSymlinks(t.TempDir())
	r.must(err)
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	main, worktree := filepath.Join(root, "fake"), filepath.Join(root, "wt", "fake-2")
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", main}, args...)...).CombinedOutput(); err != nil {
			t.Errorf("git %v: %v\n%s", args, err, out)
		}
	}
	r.must(os.MkdirAll(main, 0o755))
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "start")

	_, db := usagetest.OpenCore(t, nil)
	r.watch = gitwatch.NewWatcher(t.Context(), review.NewGit(proc.Local{}), nil, r.got, event.NewResolver(nil, nil),
		func(context.Context) []string { return []string{main} }, db, nil)
	r.watch.Refresh(t.Context())
	r.watch.Scan(t.Context())
	git("worktree", "add", "-q", "-b", "fake-2/door", worktree)
	r.watch.Scan(t.Context())

	r.daemon = &runtimeFake{git: git, worktree: worktree}
	s := httptest.NewServer(r.daemon)
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(s.URL, "http://"))
	r.must(err)
	self := fleet.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	self.Port, err = strconv.Atoi(port)
	r.must(err)
	group := fleet.NewRoster(filepath.Join(root, "group.json"), secrets{}, peer.New(http.DefaultClient), nil)
	r.must(group.EnsureCreated(self))

	r.set(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{r.p.StoreKey(): main}}
	})
	index := binding.NewIndex("mbp", nil)
	desk := launch.NewDesk(launch.Options{Board: r.board, Settings: r.settings, Bindings: index, Group: group,
		Links: fleet.NewCollection[launch.AgentLink](r.oplog, "agent-links", func() string { return "mbp" }), Now: time.Now})
	r.cleaner = cleanup.NewCleaner(cleanup.Options{Board: r.board, Docs: r.docs, Settings: r.settings, Bindings: index, Desk: desk,
		Runs:  runbook.NewRuns(group, runbook.NewStarter(runbook.StartOptions{Desk: desk, Board: r.board}), nil),
		Group: group, Cmds: proc.Local{}, Watch: r.watch,
		Scanner: binding.NewScanner(r.watch, review.NewGit(proc.Local{}), gitwatch.ReadMark, noSessions{}, time.Now),
		ItemOf:  func(string, code.ChangeRequest) string { return "" },
		Log:     slog.New(slog.DiscardHandler)})
	r.status("i2", "done")
	r.poll()
	return r
}

func (r *rig) set(section settings.Section, change func(map[string]any)) {
	r.t.Helper()
	_, err := r.settings.Edit(r.t.Context(), event.Actor{Type: event.ActorHuman}, section, func(v map[string]any) error {
		change(v)
		return nil
	})
	r.must(err)
}

// after sets the clock to d after the last change of FAKE-2.
func (r *sweepRig) after(d time.Duration) {
	r.t.Helper()
	it, err := r.board.Item("FAKE-2")
	r.must(err)
	r.now = it.Item.UpdatedAt.Add(d)
}

func TestSweep(t *testing.T) {
	cleanupSetting := func(r *sweepRig, key string, value any) {
		r.set(settings.Agents, func(v map[string]any) {
			c, _ := v["cleanup"].(map[string]any)
			m := map[string]any{key: value}
			for k, old := range c {
				if k != key {
					m[k] = old
				}
			}
			v["cleanup"] = m
		})
	}
	for _, tc := range []struct {
		name    string
		setup   func(r *sweepRig)
		age     time.Duration     // 0: 61 minutes
		list    func(r *sweepRig) // runs after the list and before the removal
		gone    bool
		removes int
		fails   string
	}{
		{name: "finished 61 minutes ago", gone: true, removes: 1},
		{name: "finished 59 minutes ago", age: 59 * time.Minute},
		{name: "the switch is off", setup: func(r *sweepRig) { cleanupSetting(r, "auto", false) }},
		{name: "no session of OverSire", setup: func(r *sweepRig) { r.workspace = "" }},
		{name: "a worktree that OverSire did not start", setup: func(r *sweepRig) { r.workspace = "w-other" }},
		{name: "all worktrees", setup: func(r *sweepRig) { r.workspace = ""; cleanupSetting(r, "onlyOurs", false) }, gone: true, removes: 1},
		{name: "no ownership", setup: func(r *sweepRig) { r.owns = false }},
		{name: "a new file after the list", fails: "1 file with changes.", list: func(r *sweepRig) {
			r.must(os.WriteFile(filepath.Join(r.daemon.worktree, "new.txt"), []byte("new"), 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSweepRig(t)
			cleanupSetting(r, "auto", true)
			if tc.setup != nil {
				tc.setup(r)
			}
			age := tc.age
			if age == 0 {
				age = 61 * time.Minute
			}
			r.after(age)
			d := r.deps()
			d.Owns = func() bool {
				if tc.list != nil {
					tc.list(r)
				}
				return r.owns
			}
			sweep := automation.NewSweep(d, r.cleaner, func(string) (string, bool) { return r.workspace, r.workspace != "" })
			r.got.got = nil
			err := sweep.Look(t.Context())
			if tc.fails == "" && err != nil || tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails)) {
				t.Errorf("error %v, want %q", err, tc.fails)
			}
			_, gone := os.Stat(r.daemon.worktree)
			if (gone != nil) != tc.gone || r.daemon.removes != tc.removes {
				t.Errorf("gone %v, removes %d", gone != nil, r.daemon.removes)
			}
			r.watch.Scan(t.Context())
			var rows []string
			for _, d := range r.got.got {
				if d.Kind == gitwatch.KindWorktreeRemoved {
					data, _ := json.Marshal([]any{d.ActorType, d.Actor})
					rows = append(rows, string(data))
				}
			}
			if want := map[bool]string{true: `["system","cleanup"]`}[tc.gone]; strings.Join(rows, " ") != want {
				t.Errorf("rows %v, want %q", rows, want)
			}
		})
	}

	t.Run("a second try after 10 minutes", func(t *testing.T) {
		r := newSweepRig(t)
		cleanupSetting(r, "auto", true)
		r.daemon.refuse = true
		r.after(61 * time.Minute)
		sweep := automation.NewSweep(r.deps(), r.cleaner, func(string) (string, bool) { return r.workspace, true })
		for _, step := range []struct {
			after   time.Duration
			removes int
		}{{0, 1}, {9 * time.Minute, 1}, {2 * time.Minute, 2}} {
			r.now = r.now.Add(step.after)
			_ = sweep.Look(t.Context())
			if r.daemon.removes != step.removes {
				t.Errorf("after %v: %d removes, want %d", step.after, r.daemon.removes, step.removes)
			}
		}
	})
}
