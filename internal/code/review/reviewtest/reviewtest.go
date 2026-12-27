// Package reviewtest holds the git workspace and the fakes for the tests of the reviews. It does not import the
// review package, so that the tests in that package can use it.
package reviewtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// Main runs the tests of a package with a fixed git env. Parallel tests cannot use t.Setenv.
func Main(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "t",
		"GIT_AUTHOR_EMAIL":    "t@t",
		"GIT_COMMITTER_NAME":  "t",
		"GIT_COMMITTER_EMAIL": "t@t",
	} {
		if err := os.Setenv(k, v); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

// WS is a workspace root with primary checkouts and worktree groups in .wt, made with the real git.
type WS struct {
	t    *testing.T
	Root string
}

func NewWS(t *testing.T) *WS {
	t.Helper()
	if _, _, err := (proc.Local{}).Run(context.Background(), "git", []string{"--version"}, nil); err != nil {
		t.Skip("no git")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &WS{t: t, Root: root}
}

func (w *WS) Git(dir string, args ...string) string {
	w.t.Helper()
	out, errOut, err := (proc.Local{}).Run(context.Background(), "git", append([]string{"-C", dir}, args...), nil)
	if err != nil {
		w.t.Fatalf("git %v: %s%s", args, out, errOut)
	}
	return strings.TrimSpace(string(out) + string(errOut))
}

func (w *WS) Write(path, text string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// Repo makes the primary checkout name on main with one commit.
func (w *WS) Repo(name string) string {
	w.t.Helper()
	dir := filepath.Join(w.Root, name)
	w.Git(w.Root, "init", "-q", "-b", "main", dir)
	w.Commit(dir, "init", map[string]string{"README.md": "# " + name + "\n", "lib.go": "package lib\n\nfunc A() {}\n"})
	return dir
}

// Origin makes a bare origin of the primary checkout repo, pushes main and sets the upstream. It gives the bare folder.
func (w *WS) Origin(repo string) string {
	w.t.Helper()
	bare := filepath.Join(w.t.TempDir(), repo+".git")
	w.Git(w.Root, "init", "-q", "--bare", "-b", "main", bare)
	dir := filepath.Join(w.Root, repo)
	w.Git(dir, "remote", "add", "origin", bare)
	w.Git(dir, "push", "-q", "-u", "origin", "main")
	return bare
}

// OriginCommit adds a commit to main of the bare origin through a second clone. It does not fetch in the primary.
func (w *WS) OriginCommit(bare, msg string, files map[string]string) {
	w.t.Helper()
	clone := filepath.Join(w.t.TempDir(), "clone")
	w.Git(w.Root, "clone", "-q", bare, clone)
	w.Commit(clone, msg, files)
	w.Git(clone, "push", "-q", "origin", "main")
}

// Group makes .wt/<name> with a worktree on the branch name for each repo.
func (w *WS) Group(name string, repos ...string) string {
	w.t.Helper()
	dir := filepath.Join(w.Root, ".wt", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	for _, r := range repos {
		w.Git(filepath.Join(w.Root, r), "worktree", "add", "-q", "-b", name, filepath.Join(dir, r), "main")
	}
	return dir
}

// Commit writes the files in dir and commits them.
func (w *WS) Commit(dir, msg string, files map[string]string) string {
	w.t.Helper()
	for p, text := range files {
		w.Write(filepath.Join(dir, p), text)
	}
	w.Git(dir, "add", "-A")
	w.Git(dir, "commit", "-q", "-m", msg)
	return w.Git(dir, "rev-parse", "HEAD")
}

// CodeWS is a workspace with the group app-1: one commit that adds n.go. It gives the workspace and the group folder.
func CodeWS(t *testing.T) (*WS, string) {
	t.Helper()
	w := NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n\nfunc N() {}\n\nfunc M() {}\n", "lib.go": "package lib\n\nfunc A() { N() }\n"})
	return w, g
}

// TwoCommitWS is a workspace with the repo app and the group app-1 with two commits. The origin is optional.
// old is main before the work, head is the tip of the branch, and wt is the worktree of the group.
func TwoCommitWS(t *testing.T, origin bool) (w *WS, app, wt, old, head string) {
	t.Helper()
	w = NewWS(t)
	app = w.Repo("app")
	if origin {
		w.Origin("app")
	}
	old = w.Git(app, "rev-parse", "main")
	wt = filepath.Join(w.Group("app-1", "app"), "app")
	w.Commit(wt, "One", map[string]string{"n.go": "package app\n"})
	head = w.Commit(wt, "Two", map[string]string{"m.go": "package app\n\nfunc M() {}\n"})
	return w, app, wt, old, head
}

// FoldWS gives a root with the repo app and the groups of the keys, each with one commit on its own file.
func FoldWS(t *testing.T, keys ...string) *WS {
	t.Helper()
	w := NewWS(t)
	w.Repo("app")
	for _, k := range keys {
		g := w.Group(k, "app")
		w.Commit(filepath.Join(g, "app"), "Work on "+k, map[string]string{k + ".go": "package lib\n"})
	}
	return w
}

// PartsWS is FoldWS for key and its parts, with the bindings that make each part a child of key.
func PartsWS(t *testing.T, key string, parts ...string) (*WS, Bindings) {
	t.Helper()
	groups := []string{strings.ToLower(key)}
	for _, p := range parts {
		groups = append(groups, strings.ToLower(p))
	}
	w := FoldWS(t, groups...)
	b := Bindings{key: Bound(key, w.Root, ".wt/"+groups[0])}
	for i, p := range parts {
		b[p] = Child(p, key, w.Root, ".wt/"+groups[i+1])
	}
	return w, b
}

// Bound is the binding of key to group on mbp.
func Bound(key, root, group string) binding.WorktreeBinding {
	return binding.WorktreeBinding{Key: key, Machine: "mbp", Root: root, Group: group, Branch: strings.ToLower(key), Mode: binding.WorktreeOwn, Source: "create"}
}

// Child is Bound for a part of parent.
func Child(key, parent, root, group string) binding.WorktreeBinding {
	b := Bound(key, root, group)
	b.Parent = parent
	return b
}

// Family binds OVERSIRE-401 and OVERSIRE-402 to the parent OVERSIRE-400.
func Family(root string) Bindings {
	return Bindings{
		"OVERSIRE-400": Bound("OVERSIRE-400", root, ".wt/oversire-400"),
		"OVERSIRE-401": Child("OVERSIRE-401", "OVERSIRE-400", root, ".wt/oversire-401"),
		"OVERSIRE-402": Child("OVERSIRE-402", "OVERSIRE-400", root, ".wt/oversire-402"),
	}
}

// Session is a session of an agent in cwd, at the end of a turn.
func Session(id string, state session.SessionPhase, since time.Time, cwd string) session.DaemonSession {
	return session.DaemonSession{ID: id, Runtime: agent.RuntimeOrca, Harness: "claude", Terminal: "t-" + id, Cwd: cwd, State: state,
		Reason: session.ReasonTurnEnd, StateSince: since, Model: "opus", Profile: "work"}
}

// Repos gives each root as the folder repo of a runtime.
type Repos struct{ Roots []string }

func (f Repos) Repos(context.Context) session.DaemonReposPage {
	var page session.DaemonReposPage
	for _, r := range f.Roots {
		page.Repos = append(page.Repos, session.DaemonRepo{ID: r, Runtime: agent.RuntimeOrca, Name: filepath.Base(r), Path: r, Folder: true})
	}
	return page
}

// Book is a session book that the test fills.
type Book struct {
	mu       sync.Mutex
	sessions []session.DaemonSession
	ch       chan string
}

func (b *Book) All() []session.DaemonSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]session.DaemonSession(nil), b.sessions...)
}

func (b *Book) Get(id string) (session.DaemonSession, bool) {
	for _, s := range b.All() {
		if s.ID == id {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

func (b *Book) Watch() (<-chan string, func()) { return b.ch, func() {} }

// Put adds or replaces the session s, newest first.
func (b *Book) Put(s session.DaemonSession) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.sessions {
		if b.sessions[i].ID == s.ID {
			b.sessions = append(b.sessions[:i], b.sessions[i+1:]...)
			break
		}
	}
	b.sessions = append([]session.DaemonSession{s}, b.sessions...)
}

// Clear removes all sessions.
func (b *Book) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessions = nil
}

// Sender keeps the prompts that it types. With Err, it types none. With No, it can send to no session.
type Sender struct {
	mu   sync.Mutex
	No   bool
	Err  error
	sent []string // "<session>: <text>"
}

func (f *Sender) CanSend(session.DaemonSession) bool { return !f.No }

func (f *Sender) Deliver(_ context.Context, s session.DaemonSession, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}
	f.sent = append(f.sent, s.ID+": "+text)
	return nil
}

func (f *Sender) All() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

// Launcher keeps the launches that it gets.
type Launcher struct {
	mu   sync.Mutex
	Rts  []string
	Reqs []session.LaunchRequest
}

func (f *Launcher) Launch(_ context.Context, rt string, _ runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Rts, f.Reqs = append(f.Rts, rt), append(f.Reqs, r)
	id := fmt.Sprintf("new%d", len(f.Reqs))
	return runtime.Started{Session: session.SessionRef{ID: id}, PaneKey: id, TurnStarted: true}, nil
}

// Picker picks the oversire runtime when the caller names none.
type Picker struct{}

func (Picker) Pick(_ context.Context, id string) (string, error) {
	if id == "" {
		return agent.RuntimeOversire, nil
	}
	return id, nil
}

// Clock is a test clock that moves only when the test moves it.
type Clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *Clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// Bindings are the worktree bindings by key, as the machine mbp sees them.
type Bindings map[string]binding.WorktreeBinding

func (f Bindings) Get(key string) (binding.WorktreeBinding, bool) { b, ok := f[key]; return b, ok }

func (f Bindings) Mine() []binding.WorktreeBinding {
	var out []binding.WorktreeBinding
	for _, b := range f {
		if b.Machine == "mbp" {
			out = append(out, b)
		}
	}
	return out
}

func (f Bindings) Children(parent string) []binding.WorktreeBinding {
	var out []binding.WorktreeBinding
	for _, b := range f {
		if b.Parent == parent {
			out = append(out, b)
		}
	}
	return out
}

// Fakes are the parts around an engine. Each test package makes its engine from them.
type Fakes struct {
	Book   *Book
	Sender *Sender
	Launch *Launcher
	Clock  *Clock
	DB     *store.DB // the database of the store
	Self   string    // the name of the machine
	Runner proc.Runner
	// Bindings are the worktree bindings. Set them before the test makes the engine.
	Bindings Bindings

	mu   sync.Mutex
	rows []event.Draft
	from map[string]string // row id to the session that AddSession got
}

// NewFakes gives the fakes of the machine mbp with an empty store.
func NewFakes(t *testing.T) *Fakes {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &Fakes{Book: &Book{ch: make(chan string, 16)}, Sender: &Sender{}, Launch: &Launcher{},
		Clock: &Clock{at: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}, DB: db, Self: "mbp", Runner: proc.Local{}}
}

// AddSession takes the event rows of the engine.
func (f *Fakes) AddSession(_ context.Context, session string, d event.Draft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.from == nil {
		f.from = map[string]string{}
	}
	f.from[d.ID] = session
	f.rows = append(f.rows, d)
}

// Rows gives the event rows, in the order of their arrival.
func (f *Fakes) Rows() []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]event.Draft(nil), f.rows...)
}

// Row gives the first event row of the kind.
func (f *Fakes) Row(kind string) (event.Draft, bool) {
	for _, d := range f.Rows() {
		if d.Kind == kind {
			return d, true
		}
	}
	return event.Draft{}, false
}

// From gives the session of the row id.
func (f *Fakes) From(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.from[id]
}
