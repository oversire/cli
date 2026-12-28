package cleanup_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/cleanup"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/flow/runbook"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

// TestLines lists what each finished item left behind, from real git checkouts and the daemons of two machines.
func TestLines(t *testing.T) {
	const clean = "worktree|Orca worktree fake-1|safe|fake · fake-1/door. Merged · clean · no live agent"
	for _, tc := range []struct {
		name  string
		setup func(r *rig)
		key   string
		want  []string
	}{
		{name: "clean and merged", setup: func(r *rig) { r.worktree(r.mbp, "fake-1", "fake-1/door") }, want: []string{clean}},
		{name: "unsaved work", setup: func(r *rig) { r.write(r.worktree(r.mbp, "fake-1", "fake-1/door"), "new.txt") },
			want: []string{"worktree|Orca worktree fake-1|unsafe|fake · fake-1/door. 1 file with changes."}},
		{name: "unmerged commits", setup: func(r *rig) { r.commit(r.worktree(r.mbp, "fake-1", "fake-1/door"), "new.txt") },
			want: []string{"worktree|Orca worktree fake-1|unsafe|fake · fake-1/door. 1 commit not in main."}},
		{name: "a live agent", setup: func(r *rig) { r.session(r.mbp, "working", r.worktree(r.mbp, "fake-1", "fake-1/door")) },
			want: []string{"session|Agent session in fake-1 is live|stays|OverSire does not remove a worktree with a live agent."}},
		{name: "an item that is not finished", setup: func(r *rig) { r.worktree(r.mbp, "fake-2", "fake-2/door") }, key: "FAKE-2"},
		{name: "an open sub-item", setup: func(r *rig) { r.worktree(r.mbp, "fake-3", "fake-3/door") }, key: "FAKE-3"},
		{name: "merged branches and an open pull request", setup: func(r *rig) {
			r.branch("fake-1/old")
			r.branch("main-copy")
			r.pushed("fake-1/pushed", "MERGED")
			r.pushed("fake-1/open", "OPEN")
		}, want: []string{
			"localBranch|Local branch fake-1/old|safe|fake · merged into main.",
			"pr|PR #2 is still open|stays|fake/app · OverSire does not close a PR.",
			"remoteBranch|Remote branch fake-1/pushed|safe|fake/app · PR #1 is merged.",
		}},
		{name: "a worktree group", setup: func(r *rig) { r.add(filepath.Join(r.main, ".wt", "fake-1", "app"), "fake-1/door") },
			want: []string{"group|Worktree group .wt/fake-1/|safe|1 repo (app). Merged, no changes."}},
		{name: "a worktree on another machine", setup: func(r *rig) { r.worktree(r.mini, "fake-1", "fake-1/door") },
			want: []string{"worktree|Orca worktree fake-1|unsafe|fake · fake-1/door. On mini. OverSire cannot read its changes from here."}},
		{name: "a card and a pane", setup: func(r *rig) {
			r.mbp.spaces = []wire.DaemonWorkspace{
				{ID: "w-main", Runtime: "orca", Path: r.main, Kind: wire.KindMain, Terminals: []wire.DaemonTerminal{{ID: "p1", Title: "FAKE-1 · claude"}}},
				{ID: "w-card", Runtime: "orca", Repo: "notes", Path: r.main, Name: "fake-1", Kind: wire.KindFolder},
			}
		}, want: []string{
			`pane|Orca pane "FAKE-1 · claude"|safe|A pane of the item in the main workspace. OverSire closes the pane.`,
			`card|Orca card "fake-1"|safe|Folder workspace on notes. OverSire closes the card and keeps the folder.`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			tc.setup(r)
			key := tc.key
			if key == "" {
				key = "FAKE-1"
			}
			lines, err := r.cleaner.Lines(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range lines {
				got = append(got, text(l))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			all, err := r.cleaner.Pending(t.Context())
			if err != nil || len(all[key]) != len(tc.want) {
				t.Errorf("pending: %v %v", all, err)
			}
		})
	}
}

func text(l wire.CleanupLine) string {
	safe := "unsafe"
	switch {
	case l.Safe:
		safe = "safe"
	case !l.Removable:
		safe = "stays"
	}
	return fmt.Sprintf("%s|%s|%s|%s", l.Kind, l.Title, safe, l.Detail)
}

// TestCleanerRunSafety changes the state between the lines and the run: each removal reads it again.
func TestCleanerRunSafety(t *testing.T) {
	const (
		tree   = wire.CleanupWorktree
		local  = wire.CleanupLocalBranch
		remote = wire.CleanupRemoteBranch
		group  = wire.CleanupGroup
	)
	openRun := wire.RunbookRun{Item: wire.ItemRef{Key: "FAKE-1"}, State: wire.RunRunning, Runbook: wire.Runbook{Name: "Ship"}}
	live := func(r *rig) { r.session(r.mbp, "working", r.wt) }
	for _, tc := range []struct {
		name   string
		mini   bool // the worktree is on mini
		change func(r *rig)
		line   wire.CleanupKind
		force  bool
		want   string // a part of the error. Empty: the line goes
	}{
		{name: "nothing changed: worktree", line: tree},
		{name: "nothing changed: local branch", line: local},
		{name: "nothing changed: remote branch", line: remote},
		{name: "a new untracked file", change: func(r *rig) { r.write(r.wt, "new.txt") }, line: tree, want: "1 file with changes."},
		{name: "a changed file", change: func(r *rig) { r.write(r.wt, "README.md") }, line: tree, want: "1 file with changes."},
		{name: "a new commit", change: func(r *rig) { r.commit(r.wt, "new.txt") }, line: tree, want: "1 commit not in main."},
		{name: "a session starts", change: live, line: tree, want: "An agent is live in it."},
		{name: "a session starts: local branch", change: live, line: local, want: "An agent of the item is live."},
		{name: "a session starts: remote branch", change: live, line: remote, want: "An agent of the item is live."},
		{name: "a run opens on another machine", change: func(r *rig) { r.mini.runs = []wire.RunbookRun{openRun} }, line: tree,
			want: "FAKE-1 has an open run of Ship."},
		{name: "the sessions machine goes offline", change: func(r *rig) {
			r.edit(settings.Sessions, func(v map[string]any) { v["sessions"] = "mini" })
			r.mini.down = true
		}, line: tree, want: "mini is offline."},
		{name: "git cannot read the worktree", change: func(r *rig) { r.must(os.Remove(filepath.Join(r.wt, ".git"))) }, line: tree,
			want: "cannot read its git state"},
		{name: "no base branch", change: func(r *rig) { r.git(r.main, "branch", "-m", "main", "trunk") }, line: tree,
			want: "OverSire finds no base branch."},
		{name: "the main checkout on a branch with the commit", change: func(r *rig) {
			r.commit(r.wt, "new.txt")
			r.git(r.main, "checkout", "-q", "-b", "feature")
			r.git(r.main, "merge", "-q", "fake-1/door")
		}, line: tree, want: "1 commit not in main."},
		{name: "an open sub-item in the parent group", change: func(r *rig) {
			r.must(r.index.Put(context.Background(), []wire.WorktreeBinding{{Key: "FAKE-1", Machine: "mbp", Root: r.root, Group: r.wt, Branch: "b", Mode: wire.WorktreeOwn},
				{Key: "FAKE-4", Parent: "FAKE-1", Machine: "mbp", Root: r.root, Group: r.wt, Branch: "b", Mode: wire.WorktreeParent}}))
		}, line: tree, want: "FAKE-4 is not finished."},
		{name: "the workspace is now a main checkout", change: func(r *rig) { r.mbp.spaces[0].Kind = wire.KindMain }, line: tree,
			want: "It is a main checkout."},
		{name: "nothing changed: worktree group", line: group},
		{name: "an open sub-item of a worktree group", change: func(r *rig) {
			r.must(r.index.Put(context.Background(), []wire.WorktreeBinding{
				{Key: "FAKE-4", Parent: "FAKE-1", Machine: "mbp", Root: r.root, Group: r.group, Branch: "b", Mode: wire.WorktreeParent}}))
		}, line: group, want: "FAKE-4 is not finished."},
		{name: "force: a changed worktree group stays", change: func(r *rig) { r.write(filepath.Join(r.group, "fake"), "new.txt") }, line: group,
			force: true, want: "fake: 1 file with changes."},
		{name: "a commit after the merge", change: func(r *rig) { r.commitOrigin("fake-1/pushed") }, line: remote,
			want: "It has a commit after the merge of PR #1."},

		{name: "force: a changed worktree goes", change: func(r *rig) { r.write(r.wt, "new.txt") }, line: tree, force: true},
		{name: "force: a live agent stays", change: live, line: tree, force: true, want: "An agent is live in it."},
		{name: "force: a main checkout stays", change: func(r *rig) { r.mbp.spaces[0].Kind = wire.KindMain }, line: tree, force: true,
			want: "It is a main checkout."},
		{name: "force: a commit after the merge stays", change: func(r *rig) { r.commitOrigin("fake-1/pushed") }, line: remote, force: true,
			want: "It has a commit after the merge of PR #1."},
		{name: "another machine with no force", mini: true, line: tree, want: "OverSire cannot read its changes from here."},
		{name: "force: a worktree on another machine goes", mini: true, line: tree, force: true},
		{name: "force: a live agent on that machine", mini: true, change: func(r *rig) { r.session(r.mini, "working", r.wt) }, line: tree,
			force: true, want: "An agent is live in it."},
		{name: "force: that machine is offline", mini: true, change: func(r *rig) { r.mini.down = true }, line: tree, force: true,
			want: "mini is offline."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			d := r.mbp
			if tc.mini {
				d = r.mini
			}
			r.leftovers(d)
			if tc.line == group {
				r.group = filepath.Join(filepath.Dir(r.main), ".wt", "fake-1")
				r.add(filepath.Join(r.group, "fake"), "fake-1/group")
			}
			lines, err := r.cleaner.Lines(t.Context(), "FAKE-1")
			r.must(err)
			i := slices.IndexFunc(lines, func(l wire.CleanupLine) bool { return l.Kind == tc.line })
			if i < 0 {
				t.Fatalf("no %s line: %v", tc.line, lines)
			}
			if tc.change != nil {
				tc.change(r)
			}
			done, errs := r.cleaner.Run(t.Context(), person, "fake-1", lines[i:i+1], tc.force)
			if tc.want == "" {
				if len(errs) != 0 || len(done) != 1 {
					t.Fatalf("done %v, errs %v", done, errs)
				}
			} else if len(done) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Error(), tc.want) {
				t.Fatalf("done %v, errs %v, want %q", done, errs, tc.want)
			}
			gone := tc.want == ""
			switch tc.line {
			case group:
				if _, err := os.Stat(r.group); (err != nil) != gone {
					t.Errorf("group gone: %v, want %v", err != nil, gone)
				}
			case tree:
				_, err := os.Stat(r.wt)
				if (err != nil) != gone {
					t.Errorf("folder gone: %v, want %v", err != nil, gone)
				}
			case local:
				if has := strings.Contains(r.git(r.main, "branch"), "fake-1/old"); has == gone {
					t.Errorf("local branch stays: %v", has)
				}
			case remote:
				if has := strings.Contains(r.git(r.origin, "branch"), "fake-1/pushed"); has == gone {
					t.Errorf("remote branch stays: %v", has)
				}
				if gone != slices.Equal(r.refreshed, []string{"fake/app"}) {
					t.Errorf("read again: %v", r.refreshed)
				}
			}
		})
	}
}

// TestRemove lists and removes through the action table, as a CLI does.
// worktree.list reads each machine. An offline machine and an old daemon do not stop the list.
func TestWorktreeList(t *testing.T) {
	tree := wire.WorktreeInfo{Path: "/code/fake/.wt/fake-1", Repo: "/code/fake", Branch: "fake-1", Base: "main", Ahead: 1}
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	bound := func(group string, at time.Time) []wire.WorktreeBinding {
		return []wire.WorktreeBinding{{Key: "FAKE-1", Machine: "mbp", Root: "/code/fake", Group: group, Branch: "fake-1",
			Mode: wire.WorktreeOwn, Source: "link", UpdatedAt: at}}
	}
	none := []wire.WorktreeInfo{}
	for _, tc := range []struct {
		name  string
		mini  func(*daemon)
		want  wire.MachineWorktrees
		group string // the binding that wins
	}{
		{"two machines", func(d *daemon) { d.trees, d.bound = []wire.WorktreeInfo{tree}, bound(".wt/new", at.Add(time.Hour)) },
			wire.MachineWorktrees{Machine: "mini", Worktrees: []wire.WorktreeInfo{tree}}, ".wt/new"},
		{"one is offline", func(d *daemon) { d.down = true }, wire.MachineWorktrees{Machine: "mini", Offline: true, Worktrees: none}, ".wt/fake-1"},
		{"one is too old", func(d *daemon) { d.old = true }, wire.MachineWorktrees{Machine: "mini", TooOld: true, Worktrees: none}, ".wt/fake-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.mbp.trees, r.mbp.bound = []wire.WorktreeInfo{tree}, bound(".wt/fake-1", at)
			tc.mini(r.mini)
			book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
			book.Add(webserver.NewCleanupActions(r.cleaner).Actions()...)
			res, err := book.Command(t.Context(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, "worktree.list", wire.ActionRequest{Args: json.RawMessage(`{}`)})
			r.must(err)
			var got wire.GroupWorktrees
			r.must(json.Unmarshal(res.Data, &got))
			want := wire.GroupWorktrees{Machines: []wire.MachineWorktrees{{Machine: "mbp", Worktrees: []wire.WorktreeInfo{tree}}, tc.want},
				Bindings: bound(tc.group, got.Bindings[0].UpdatedAt)}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	r := newRig(t)
	r.leftovers(r.mbp)
	dirty := r.worktree(r.mbp, "dirty", "fake-1/dirty")
	r.write(dirty, "new.txt")
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	book.Add(webserver.NewCleanupActions(r.cleaner).Actions()...)
	call := func(id, args, agent string) wire.AppCallResult {
		t.Helper()
		res, err := book.Command(t.Context(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, wire.ActionRequest{Args: json.RawMessage(args), Agent: agent})
		r.must(err)
		return res
	}
	expect := func(res wire.AppCallResult, status wire.AppCallStatus, want string) {
		t.Helper()
		if res.Status != status || !strings.Contains(res.Summary+string(res.Data), want) {
			t.Fatalf("%s %s %s, want %s %q", res.Status, res.Summary, res.Data, status, want)
		}
	}
	ok, no := wire.AppCallOK, wire.AppCallNotAllowed
	expect(call("worktree.lines", `{"key":"fake-1"}`, "claude s1"), ok, "4 cleanup lines of FAKE-1.")
	expect(call("worktree.lines", `{}`, ""), ok, `"FAKE-1":[{"id":`)
	expect(call("worktree.lines", `{"key":"FAKE-2"}`, ""), ok, "FAKE-2 has nothing to clean up.")
	expect(call("worktree.remove", `{"key":"FAKE-1"}`, "claude s1"), no, "An agent cannot run worktree.remove.")
	expect(call("worktree.remove", `{}`, ""), no, "Give the item key.")
	expect(call("worktree.remove", `{"key":"FAKE-2"}`, ""), no, "FAKE-2 has nothing to remove that is safe.")

	// The lines that the caller chose.
	branch, err := json.Marshal("branch|" + r.main + "|fake-1/old")
	r.must(err)
	expect(call("worktree.remove", `{"key":"FAKE-1","lines":[`+string(branch)+`]}`, ""), ok, "Removed 1 thing of FAKE-1.")

	// A second run at the same time. The hooks setting reaches the runtime.
	r.mbp.hold = make(chan struct{})
	first := make(chan wire.AppCallResult)
	go func() {
		res, _ := book.Command(context.Background(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, "worktree.remove", wire.ActionRequest{Args: json.RawMessage(`{"key":"FAKE-1"}`)})
		first <- res
	}()
	<-r.mbp.hold
	expect(call("worktree.remove", `{"key":"FAKE-1"}`, ""), wire.AppCallFailed, "A cleanup of FAKE-1 is running.")
	<-r.mbp.hold
	expect(<-first, ok, "Removed 2 things of FAKE-1.")
	r.mbp.hold = nil
	if _, err := os.Stat(dirty); err != nil {
		t.Fatal("the safe removal took the changed worktree")
	}

	// An answer with one error.
	r.mbp.refuse = "The runtime refused."
	expect(call("worktree.remove", `{"key":"FAKE-1","force":true}`, ""), wire.AppCallFailed, "Orca worktree dirty: The runtime refused.")
	r.mbp.refuse = ""
	r.edit(settings.Agents, func(v map[string]any) { v["cleanup"] = map[string]any{"runHooks": true} })
	expect(call("worktree.remove", `{"key":"FAKE-1","force":true}`, ""), ok, "Removed worktree dirty")
	if want := []string{"w-fake-1 force=false hooks=false", "w-dirty force=true hooks=true"}; !slices.Equal(r.mbp.removed, want) {
		t.Errorf("removed %v, want %v", r.mbp.removed, want)
	}
}

// Git permits | in a branch name. The line id has the same character between its parts.
func TestRemoveBranchWithBar(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("git keeps a branch as a file, and Windows permits no | in a file name")
	}
	r := newRig(t)
	r.branch("fake-1/x|old")
	r.branch("old")
	lines, err := r.cleaner.Lines(t.Context(), "FAKE-1")
	r.must(err)
	done, errs := r.cleaner.Run(t.Context(), person, "FAKE-1", lines, false)
	if want := []string{"Deleted local branch fake-1/x|old"}; len(errs) != 0 || !slices.Equal(done, want) {
		t.Fatalf("done %v, errs %v, want %v", done, errs, want)
	}
	if got := strings.Fields(r.git(r.main, "for-each-ref", "--format=%(refname:short)", "refs/heads")); !slices.Equal(got, []string{"main", "old"}) {
		t.Errorf("branches %v", got)
	}
}

var person = event.Actor{Type: wire.ActorHuman, Via: "cli"}

// daemon is the /v1 API of one machine of the group.
type daemon struct {
	r        *rig
	url      string
	down     bool
	sessions []wire.DaemonSession
	spaces   []wire.DaemonWorkspace
	runs     []wire.RunbookRun
	removed  []string
	refuse   string        // the error of a removal
	hold     chan struct{} // a removal sends two times: when it starts and before it ends
	trees    []wire.WorktreeInfo
	bound    []wire.WorktreeBinding
	old      bool // it has no worktree routes
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if d.down {
		panic(http.ErrAbortHandler)
	}
	switch path := req.URL.Path; {
	case path == "/v1/worktrees" && !d.old:
		webserver.WriteJSON(w, http.StatusOK, wire.WorktreesPage{Worktrees: d.trees})
	case path == "/v1/worktree-bindings" && !d.old:
		webserver.WriteJSON(w, http.StatusOK, wire.WorktreeBindingsPage{Bindings: d.bound})
	case path == "/v1/sessions":
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonSessionsPage{Sessions: slices.Clone(d.sessions)})
	case path == "/v1/workspaces":
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonWorkspacesPage{Workspaces: d.spaces})
	case path == "/v1/runbook-runs":
		webserver.WriteJSON(w, http.StatusOK, append([]wire.RunbookRun{}, d.runs...))
	case req.Method == http.MethodDelete:
		d.remove(w, req, strings.TrimPrefix(path, "/v1/workspaces/"))
	default:
		http.NotFound(w, req)
	}
}

// remove removes a worktree with real git, as a runtime does.
func (d *daemon) remove(w http.ResponseWriter, req *http.Request, id string) {
	var body wire.WorkspaceRemove
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		webserver.Fail(w, err)
		return
	}
	if d.refuse != "" {
		webserver.Fail(w, app.Refuse(app.Invalid, "%s", d.refuse))
		return
	}
	if d.hold != nil && len(d.removed) == 0 {
		d.hold <- struct{}{}
		d.hold <- struct{}{}
	}
	i := slices.IndexFunc(d.spaces, func(s wire.DaemonWorkspace) bool { return s.ID == id })
	if i < 0 {
		http.NotFound(w, req)
		return
	}
	args := []string{"worktree", "remove", d.spaces[i].Path}
	if body.Force {
		args = append(args, "--force")
	}
	d.r.git(d.r.main, args...)
	d.spaces = slices.Delete(d.spaces, i, i+1)
	d.removed = append(d.removed, fmt.Sprintf("%s force=%v hooks=%v", id, body.Force, body.RunHooks))
	webserver.WriteJSON(w, http.StatusOK, wire.WorkspaceRemoval{})
}

// codeHost is the fake with the pull requests of the test, and a delete of the branch in origin.
type codeHost struct {
	*providertest.FakeCodeHost
	r       *rig
	changes []provider.ChangeRequest
}

func (h *codeHost) ChangesOfBranch(_ context.Context, _ wire.RepoRef, branch string) ([]provider.ChangeRequest, error) {
	var out []provider.ChangeRequest
	for _, c := range h.changes {
		if c.HeadRefName == branch {
			out = append(out, c)
		}
	}
	return out, nil
}

func (h *codeHost) DeleteBranch(_ context.Context, _ wire.RepoRef, name string) error {
	h.r.git(h.r.origin, "branch", "-D", name)
	return nil
}

type vendors struct{ p provider.Provider }

func (v vendors) Provider(context.Context, wire.AccountID) (provider.Provider, error) {
	return v.p, nil
}
func (vendors) Name(string) string          { return "Fake" }
func (vendors) Emitted(string, string) bool { return false }

type secrets struct{ m sync.Map }

func (s *secrets) Set(_ context.Context, account, value string) error {
	s.m.Store(account, value)
	return nil
}

func (s *secrets) Get(_ context.Context, account string) (string, error) {
	v, _ := s.m.Load(account)
	out, _ := v.(string)
	return out, nil
}

func (s *secrets) Delete(_ context.Context, account string) { s.m.Delete(account) }

// worktrees lists the linked worktrees of the main checkout, as the git watcher does.
type worktrees struct{ r *rig }

func (w worktrees) Worktrees() []gitwatch.Worktree {
	var out []gitwatch.Worktree
	path := ""
	for line := range strings.Lines(w.r.git(w.r.main, "worktree", "list", "--porcelain")) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree "); ok {
			path = p
		}
		if b, ok := strings.CutPrefix(strings.TrimSpace(line), "branch refs/heads/"); ok && path != w.r.main {
			out = append(out, gitwatch.Worktree{Path: path, Branch: b, Repo: w.r.main})
		}
	}
	return out
}

type noSessions struct{}

func (noSessions) All() []wire.DaemonSession             { return nil }
func (noSessions) Get(string) (wire.DaemonSession, bool) { return wire.DaemonSession{}, false }
func (noSessions) Watch() (<-chan string, func())        { return nil, func() {} }

// rig is the home mbp with a member mini. main is the checkout of the project FAKE with the origin fake/app. FAKE-1 and
// FAKE-5 are done, FAKE-2 is open, FAKE-3 is done with the open sub-item FAKE-4.
type rig struct {
	t                  *testing.T
	root, main, origin string
	wt                 string // the worktree of leftovers
	group              string // the folder of a worktree group
	mbp, mini          *daemon
	host               *codeHost
	set                *settings.Book
	index              *binding.Index
	cleaner            *cleanup.Cleaner
	refreshed          []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	r := &rig{t: t, root: root, main: filepath.Join(root, "code", "fake"), origin: filepath.Join(root, "origin.git")}
	r.must(os.MkdirAll(r.main, 0o755))
	r.git(root, "init", "-q", "--bare", "-b", "main", r.origin)
	r.git(r.main, "init", "-q", "-b", "main")
	r.commit(r.main, "README.md")
	const url = "https://github.com/fake/app.git"
	r.git(r.main, "remote", "add", "origin", url)
	r.git(r.main, "config", "url."+r.origin+".insteadOf", url)
	r.git(r.main, "push", "-q", "origin", "main")
	r.git(r.main, "remote", "set-head", "origin", "main")

	mbp, mini := &daemon{r: r}, &daemon{r: r}
	for _, d := range []*daemon{mbp, mini} {
		s := httptest.NewServer(d)
		t.Cleanup(s.Close)
		d.url = s.URL
	}
	r.mbp, r.mini = mbp, mini

	m, err := corestore.Open(context.Background(), filepath.Join(root, "state", "telemetry.db"))
	r.must(err)
	t.Cleanup(func() { m.Close() })
	d := poll.NewBook(poll.BookConfig{DB: m})
	project := provider.Project{Identifier: "FAKE", Title: "Fake project",
		Ref: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}}
	read := source.TrackerRead{Summary: project, FetchedAt: time.Now(), StatusOptions: []provider.StatusOption{
		{ID: "todo", Name: "Todo", Group: "unstarted"}, {ID: "done", Name: "Done", Group: "completed"}}}
	for n, status := range []string{"done", "todo", "done", "todo", "done"} {
		id := strconv.Itoa(n + 1)
		read.Items = append(read.Items, provider.Item{ID: "i" + id, Key: "FAKE-" + id, Title: "Door " + id, StatusOptionID: status})
	}
	read.Items[3].ParentID = "i3"
	r.must(d.PutProject(t.Context(), read, nil))

	oplog := fleettest.Records(t, filepath.Join(root, "state"), webserver.RecordShapes(), time.Now)
	r.set, err = settings.Open(settings.Options{Path: filepath.Join(root, "state", "settings.json"), Machine: "mbp", Rows: noRows{}})
	r.must(err)
	r.edit(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{project.Ref.StoreKey(): r.main}}
	})

	_, port, err := net.SplitHostPort(strings.TrimPrefix(mbp.url, "http://"))
	r.must(err)
	self := wire.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	self.Port, err = strconv.Atoi(port)
	r.must(err)
	machines := fleet.NewRoster(filepath.Join(root, "state", "group.json"), &secrets{}, peer.New(http.DefaultClient), nil)
	r.must(machines.EnsureCreated(self))
	r.must(machines.Adopt(wire.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: wire.Group{ID: "g1", Home: "mbp",
		Members: []wire.GroupMember{self, {Machine: "mini", Host: mini.url, Roles: []string{"serve"}}},
		Devices: []wire.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: wire.DeviceDaemon, Machine: "mbp"}}}}))

	r.host = &codeHost{FakeCodeHost: providertest.NewFakeCodeHost(), r: r}
	r.index = binding.NewIndex("mbp", nil)
	board := work.NewBoard(work.Options{Docs: d, Settings: r.set, Vendors: vendors{r.host}, Machine: func() string { return "mbp" },
		Refresh: func(_ context.Context, v wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
			r.refreshed = append(r.refreshed, v.Repos...)
			return wire.VendorRefreshAnswer{}, nil
		}})
	desk := launch.NewDesk(launch.Options{Board: board, Settings: r.set, Bindings: r.index, Group: machines,
		Links: fleet.NewCollection[wire.AgentLink](oplog, wire.CollectionAgentLinks, func() string { return "mbp" }), Now: time.Now})
	runs := runbook.NewRuns(machines, runbook.NewStarter(runbook.StartOptions{Desk: desk, Board: board}), nil)
	_, db := usagetest.OpenCore(t, nil)
	reviews := review.NewEngine(review.Deps{Store: review.NewStore(db), Git: review.NewGit(proc.Local{}),
		Sessions: noSessions{}, Machine: "mbp"})
	watch := gitwatch.NewWatcher(t.Context(), nil, nil, nil, nil, nil, db, nil)
	r.cleaner = cleanup.NewCleaner(cleanup.Options{Board: board, Docs: d, Settings: r.set, Bindings: r.index, Desk: desk, Runs: runs, Group: machines, Cmds: proc.Local{},
		Reviews: reviews, Watch: watch,
		Scanner: binding.NewScanner(worktrees{r}, review.NewGit(proc.Local{}), gitwatch.ReadMark, noSessions{}, time.Now),
		ItemOf:  func(string, provider.ChangeRequest) string { return "" },
		Log:     slog.New(slog.DiscardHandler)})
	return r
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) git(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Errorf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (r *rig) write(dir, name string) {
	r.t.Helper()
	r.must(os.WriteFile(filepath.Join(dir, name), []byte("change\n"+wire.RandomHex(4)), 0o644))
}

func (r *rig) commit(dir, name string) {
	r.t.Helper()
	r.write(dir, name)
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", name)
}

// add adds a worktree of main at path on the new branch.
func (r *rig) add(path, branch string) string {
	r.git(r.main, "worktree", "add", "-q", "-b", branch, path)
	return path
}

// worktree adds a worktree that the runtime of d lists.
func (r *rig) worktree(d *daemon, name, branch string) string {
	path := r.add(filepath.Join(r.root, "wt", name), branch)
	d.spaces = append(d.spaces, wire.DaemonWorkspace{ID: "w-" + name, Runtime: "orca", Repo: "fake", Path: path, Name: name,
		Kind: wire.KindWorktree, Branch: branch})
	return path
}

func (r *rig) session(d *daemon, state wire.SessionPhase, cwd string) {
	d.sessions = append(d.sessions, wire.DaemonSession{ID: "s1", Runtime: "orca", Cwd: cwd, State: state})
}

// branch makes a merged branch with no worktree.
func (r *rig) branch(name string) { r.git(r.main, "branch", name) }

// pushed makes a branch of origin with a pull request in state at its tip. The checkout knows it only as origin/name.
func (r *rig) pushed(name, state string) {
	r.git(r.main, "push", "-q", "origin", "main:refs/heads/"+name)
	n := len(r.host.changes) + 1
	r.host.changes = append(r.host.changes, provider.ChangeRequest{Number: n, State: state, HeadRefName: name,
		HeadSHA: strings.TrimSpace(r.git(r.main, "rev-parse", "main"))})
}

// commitOrigin adds a commit to a branch of origin.
func (r *rig) commitOrigin(name string) {
	sha := strings.TrimSpace(r.git(r.origin, "commit-tree", "-p", name, "-m", "more", name+"^{tree}"))
	r.git(r.origin, "update-ref", "refs/heads/"+name, sha)
}

// leftovers is what FAKE-1 left: a worktree on d, a merged local branch and a merged branch on GitHub.
func (r *rig) leftovers(d *daemon) {
	r.wt = r.worktree(d, "fake-1", "fake-1/door")
	r.branch("fake-1/old")
	r.pushed("fake-1/pushed", "MERGED")
}

func (r *rig) edit(s settings.Section, change func(map[string]any)) {
	r.t.Helper()
	_, err := r.set.Edit(r.t.Context(), person, s, func(v map[string]any) error {
		change(v)
		return nil
	})
	r.must(err)
}

type noRows struct{}

func (noRows) Add(context.Context, wire.EventDraft) {}
