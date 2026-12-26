package binding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/wire"
)

type fakeList []gitwatch.Worktree

func (f fakeList) Worktrees() []gitwatch.Worktree { return f }

// fakeGit answers status with status[dir] and rev-list with ahead[dir]. A dir in fail gives an error.
// A block channel holds each call until it is closed.
type fakeGit struct {
	status, ahead map[string]string
	fail          string
	block         chan struct{}

	mu    sync.Mutex
	calls int
	args  [][]string
}

func (g *fakeGit) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *fakeGit) Run(_ context.Context, dir string, args ...string) (string, error) {
	g.mu.Lock()
	g.calls++
	g.args = append(g.args, args)
	g.mu.Unlock()
	if g.block != nil {
		<-g.block
	}
	if dir == g.fail {
		return "", errors.New("not a git repository")
	}
	if slices.Contains(args, "status") {
		return g.status[dir], nil
	}
	if a, ok := g.ahead[dir]; ok {
		return a, nil
	}
	return "0", nil
}

// idle waits until no refresh runs.
func (s *Scanner) idle(t *testing.T) {
	t.Helper()
	for range 500 {
		s.mu.Lock()
		running := s.refreshing != nil
		s.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("refresh does not end")
}

type fakeSessions []wire.DaemonSession

func (f fakeSessions) All() []wire.DaemonSession { return f }

func wt(path, branch string) gitwatch.Worktree {
	return gitwatch.Worktree{Path: path, Branch: branch, Repo: "/r/app", Base: "main"}
}

func clockAt(t time.Time) func() time.Time { return func() time.Time { return t } }

// moving gives a new mark on each read, so that each refresh reads each worktree.
func moving() func(gitwatch.Worktree) (gitwatch.Mark, error) {
	var mu sync.Mutex
	n := int64(0)
	return func(gitwatch.Worktree) (gitwatch.Mark, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		return gitwatch.Mark{Index: gitwatch.FileMark{Mod: n}}, nil
	}
}

// fakeMarks gives the mark of each path. A path in gone is a missing folder.
type fakeMarks struct {
	mu   sync.Mutex
	m    map[string]gitwatch.Mark
	gone map[string]bool
}

func (f *fakeMarks) read(wt gitwatch.Worktree) (gitwatch.Mark, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone[wt.Path] {
		return gitwatch.Mark{}, fs.ErrNotExist
	}
	return f.m[wt.Path], nil
}

func (f *fakeMarks) set(path string, m gitwatch.Mark) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[path] = m
}

// commands gives the git commands of the calls after the first n.
func (g *fakeGit) commands(n int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, a := range g.args[n:] {
		if slices.Contains(a, "status") {
			out = append(out, "status")
		} else {
			out = append(out, a[0])
		}
	}
	return out
}

// again reads the page after the TTL and waits for the refresh.
func again(t *testing.T, s *Scanner, now *time.Time, d time.Duration) {
	t.Helper()
	*now = now.Add(d)
	s.Worktrees(context.Background(), false, "")
	s.idle(t)
}

func TestScannerSkipsAMissingWorktree(t *testing.T) {
	g := &fakeGit{}
	marks := &fakeMarks{m: map[string]gitwatch.Mark{}, gone: map[string]bool{"/w/gone": true}}
	s := NewScanner(fakeList{wt("/w/a", "a"), wt("/w/gone", "b")}, g, marks.read, fakeSessions{}, clockAt(time.Unix(100, 0)))
	got := s.Worktrees(context.Background(), false, "")
	if len(got.Worktrees) != 1 || got.Worktrees[0].Path != "/w/a" {
		t.Fatalf("%+v", got)
	}
	if got := g.commands(0); !slices.Equal(got, []string{"status", "rev-list"}) {
		t.Fatalf("git must run only on /w/a: %v", got)
	}
}

func TestScannerSkipsAnUnchangedWorktree(t *testing.T) {
	now := time.Unix(100, 0)
	g := &fakeGit{status: map[string]string{"/w/a": " M a.go"}, ahead: map[string]string{"/w/a": "3"}}
	marks := &fakeMarks{m: map[string]gitwatch.Mark{"/w/a": {Index: gitwatch.FileMark{Mod: 1}}}}
	s := NewScanner(fakeList{wt("/w/a", "a")}, g, marks.read, fakeSessions{}, func() time.Time { return now })
	s.Worktrees(context.Background(), false, "")
	calls := g.count()
	again(t, s, &now, time.Minute)
	if g.count() != calls {
		t.Fatalf("git ran on an unchanged worktree: %v", g.commands(calls))
	}
	got := s.Worktrees(context.Background(), false, "")
	if len(got.Worktrees) != 1 || got.Worktrees[0].Uncommitted != 1 || got.Worktrees[0].Ahead != 3 {
		t.Fatalf("the counts are lost: %+v", got)
	}
}

func TestScannerReadsAChangedMark(t *testing.T) {
	now := time.Unix(100, 0)
	g := &fakeGit{}
	marks := &fakeMarks{m: map[string]gitwatch.Mark{"/w/a": {}}}
	s := NewScanner(fakeList{wt("/w/a", "a")}, g, marks.read, fakeSessions{}, func() time.Time { return now })
	s.Worktrees(context.Background(), false, "")

	calls := g.count()
	marks.set("/w/a", gitwatch.Mark{Index: gitwatch.FileMark{Mod: 1}})
	again(t, s, &now, time.Minute)
	if got := g.commands(calls); !slices.Equal(got, []string{"status"}) {
		t.Fatalf("an index change ran %v", got)
	}

	calls = g.count()
	marks.set("/w/a", gitwatch.Mark{Index: gitwatch.FileMark{Mod: 1}, Log: gitwatch.FileMark{Mod: 2}})
	again(t, s, &now, time.Minute)
	if got := g.commands(calls); !slices.Equal(got, []string{"status", "rev-list"}) {
		t.Fatalf("a reflog change ran %v", got)
	}
}

func TestScannerReadsAfterASessionUpdate(t *testing.T) {
	now := time.Unix(100, 0)
	g := &fakeGit{}
	marks := &fakeMarks{m: map[string]gitwatch.Mark{}}
	live := fakeSessions{{ID: "s1", Cwd: filepath.FromSlash("/w/a/sub"), UpdatedAt: now.Add(-time.Second)}}
	s := NewScanner(fakeList{wt(filepath.FromSlash("/w/a"), "a")}, g, marks.read, live, func() time.Time { return now })
	s.Worktrees(context.Background(), false, "")

	calls := g.count()
	again(t, s, &now, time.Minute)
	if g.count() != calls {
		t.Fatal("an old session update made a read")
	}
	live[0].UpdatedAt = now.Add(time.Second)
	again(t, s, &now, time.Minute)
	if got := g.commands(calls); !slices.Equal(got, []string{"status"}) {
		t.Fatalf("a session update ran %v", got)
	}
}

func TestScannerReadsTheOldestByAge(t *testing.T) {
	now := time.Unix(1000, 0)
	g := &fakeGit{}
	marks := &fakeMarks{m: map[string]gitwatch.Mark{}}
	var list fakeList
	for i := range 20 {
		list = append(list, wt(fmt.Sprintf("/w/%02d", i), "b"))
	}
	s := NewScanner(list, g, marks.read, fakeSessions{}, func() time.Time { return now })
	s.Worktrees(context.Background(), false, "")

	calls := g.count()
	again(t, s, &now, 11*time.Minute)
	if got := g.commands(calls); len(got) != scanBudget || slices.ContainsFunc(got, func(c string) bool { return c != "status" }) {
		t.Fatalf("an age sweep ran %v", got)
	}
	calls = g.count()
	again(t, s, &now, time.Minute)
	if got := g.commands(calls); len(got) != 20-scanBudget {
		t.Fatalf("the next sweep must read the rest: %v", got)
	}
}

func TestScannerChangedOnly(t *testing.T) {
	g := &fakeGit{status: map[string]string{"/w/dirty": " M a.go"}, fail: "/w/broken"}
	s := NewScanner(fakeList{wt("/w/clean", "a"), wt("/w/dirty", "b"), wt("/w/broken", "c")}, g, moving(), fakeSessions{}, clockAt(time.Unix(100, 0)))
	got := s.Worktrees(context.Background(), true, "")
	if len(got.Worktrees) != 1 || got.Worktrees[0].Path != "/w/dirty" || got.Worktrees[0].Uncommitted != 1 {
		t.Fatalf("%+v", got)
	}
	if all := s.Worktrees(context.Background(), false, ""); len(all.Worktrees) != 2 {
		t.Fatalf("a git error must skip only that worktree: %+v", all)
	}
}

func TestScannerAheadAndCache(t *testing.T) {
	now := time.Unix(100, 0)
	g := &fakeGit{ahead: map[string]string{"/w/a": "2"}}
	s := NewScanner(fakeList{wt("/w/a", "a")}, g, moving(), fakeSessions{}, func() time.Time { return now })
	if got := s.Worktrees(context.Background(), true, ""); len(got.Worktrees) != 1 || got.Worktrees[0].Ahead != 2 {
		t.Fatalf("%+v", got)
	}
	calls := g.count()
	now = now.Add(10 * time.Second)
	s.Worktrees(context.Background(), false, "")
	s.idle(t)
	if g.count() != calls {
		t.Fatal("a read inside 30 s must use the cache")
	}
	now = now.Add(30 * time.Second)
	s.Worktrees(context.Background(), false, "")
	s.idle(t)
	if g.count() == calls {
		t.Fatal("a read after 30 s must read again")
	}
}

func TestScannerServesOldPageWhileRefresh(t *testing.T) {
	now := time.Unix(100, 0)
	g := &fakeGit{status: map[string]string{"/w/a": " M a.go"}}
	s := NewScanner(fakeList{wt("/w/a", "a")}, g, moving(), fakeSessions{}, func() time.Time { return now })
	s.Worktrees(context.Background(), false, "")
	first := g.count()

	g.mu.Lock()
	g.block = make(chan struct{})
	g.mu.Unlock()
	now = now.Add(31 * time.Second)
	got := make(chan wire.WorktreesPage)
	go func() {
		s.Worktrees(context.Background(), false, "")
		got <- s.Worktrees(context.Background(), false, "")
	}()
	select {
	case p := <-got:
		if len(p.Worktrees) != 1 || p.Worktrees[0].Uncommitted != 1 {
			t.Fatalf("%+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("an old page must not wait for git")
	}
	// A refresh runs, and the second read does not start another one.
	for range 200 {
		if g.count() > first {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := g.count() - first; n != 1 {
		t.Fatalf("%d git calls, want 1 (the status of one refresh)", n)
	}
	close(g.block)
	s.idle(t)
	if g.args[first][0] != "--no-optional-locks" {
		t.Fatalf("args %q", g.args[first])
	}
}

func TestScannerFailedWorktreeKeepsInfo(t *testing.T) {
	now := time.Unix(100, 0)
	g := &fakeGit{status: map[string]string{"/w/a": " M a.go"}}
	s := NewScanner(fakeList{wt("/w/a", "a")}, g, moving(), fakeSessions{}, func() time.Time { return now })
	s.Worktrees(context.Background(), false, "")
	g.mu.Lock()
	g.fail = "/w/a"
	g.mu.Unlock()
	now = now.Add(31 * time.Second)
	s.Worktrees(context.Background(), false, "")
	s.idle(t)
	if p := s.Worktrees(context.Background(), false, ""); len(p.Worktrees) != 1 || p.Worktrees[0].Uncommitted != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestScannerGuessOrder(t *testing.T) {
	cases := []struct {
		name     string
		wt       gitwatch.Worktree
		sessions fakeSessions
		want     *wire.WorktreeGuess
	}{
		{"prompt wins", wt("/w/x-9", "x-8"), fakeSessions{{ID: "s1", Cwd: "/w/x-9/sub", Prompt: "Fix X-2 now"}}, &wire.WorktreeGuess{Key: "X-2", From: "prompt"}},
		{"session key", wt("/w/quick", ""), fakeSessions{{ID: "s1", Cwd: "/w/quick", Key: "X-5"}}, &wire.WorktreeGuess{Key: "X-5", From: "prompt"}},
		{"two keys fall back to the path", wt("/w/x-9", "x-8"), fakeSessions{{ID: "s1", Cwd: "/w/x-9", Prompt: "X-2 and X-3"}}, &wire.WorktreeGuess{Key: "X-9", From: "cwd"}},
		{"two keys fall back to the branch", wt("/w/quick-fix", "x-8-menu"), fakeSessions{{ID: "s1", Cwd: "/w/quick-fix", Prompt: "X-2 and X-3"}}, &wire.WorktreeGuess{Key: "X-8", From: "branch"}},
		{"group folder", wt("/root/.wt/x-4/app", "feature"), nil, &wire.WorktreeGuess{Key: "X-4", From: "cwd"}},
		{"far parent is no guess", wt("/tmp/claude-501/a/quick", "quick"), nil, nil},
		{"session elsewhere", wt("/w/quick", ""), fakeSessions{{ID: "s1", Cwd: "/w/quick2", Key: "X-5"}}, nil},
	}
	for _, c := range cases {
		c.wt.Path = abs(c.wt.Path)
		for i := range c.sessions {
			c.sessions[i].Cwd = abs(c.sessions[i].Cwd)
		}
		_, got := guess(c.wt, c.sessions)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestScannerNoPromptText(t *testing.T) {
	s := NewScanner(fakeList{wt("/w/a", "a")}, &fakeGit{status: map[string]string{"/w/a": "?? n"}}, moving(),
		fakeSessions{{ID: "s1", Cwd: "/w/a", Prompt: "Secret plan for X-2"}}, clockAt(time.Unix(100, 0)))
	b, _ := json.Marshal(s.Worktrees(context.Background(), false, ""))
	if strings.Contains(string(b), "Secret") || strings.Contains(string(b), "prompt\":\"") {
		t.Fatalf("the answer has prompt text: %s", b)
	}
	if !strings.Contains(string(b), `"session":"s1"`) {
		t.Fatalf("no session: %s", b)
	}
}

func TestWorktreesRoute(t *testing.T) {
	s := NewScanner(fakeList{wt(abs("/w/a"), "a"), wt(abs("/v/b"), "b")}, &fakeGit{}, moving(), fakeSessions{}, clockAt(time.Unix(100, 0)))
	get := func(q string) (int, wire.WorktreesPage) {
		w := httptest.NewRecorder()
		s.serve(w, httptest.NewRequest(http.MethodGet, "/v1/worktrees?"+q, nil))
		var p wire.WorktreesPage
		json.Unmarshal(w.Body.Bytes(), &p)
		return w.Code, p
	}
	if code, p := get(""); code != 200 || len(p.Worktrees) != 2 {
		t.Fatalf("all: %d %+v", code, p)
	}
	if code, p := get("dir=" + url.QueryEscape(abs("/w"))); code != 200 || len(p.Worktrees) != 1 || p.Worktrees[0].Path != abs("/w/a") {
		t.Fatalf("dir: %d %+v", code, p)
	}
	if code, p := get("changed=1"); code != 200 || p.Worktrees == nil || len(p.Worktrees) != 0 {
		t.Fatalf("changed: %d %+v", code, p)
	}
	if code, _ := get("dir=rel"); code != 400 {
		t.Fatalf("a relative dir: %d", code)
	}
}
