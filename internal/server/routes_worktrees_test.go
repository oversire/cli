package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

type bindingRecords map[string]json.RawMessage

func (r bindingRecords) Records(string) (map[string]json.RawMessage, error) { return r, nil }

// absPath makes a Unix test path absolute on this OS.
func absPath(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}

func worktreeBinding(key, group, parent string) binding.WorktreeBinding {
	return binding.WorktreeBinding{Key: key, Machine: "mbp", Root: absPath("/w"), Group: group, Branch: "b", Parent: parent,
		Mode: binding.WorktreeOwn, Source: "create", UpdatedAt: time.Unix(0, 0).UTC()}
}

func bindingIndex(t *testing.T, bs ...binding.WorktreeBinding) *binding.Index {
	t.Helper()
	recs := bindingRecords{}
	for _, b := range bs {
		recs[b.Key], _ = json.Marshal(b)
	}
	x := binding.NewIndex("mbp", nil)
	if err := x.Load(recs); err != nil {
		t.Fatal(err)
	}
	return x
}

// getPage calls a GET route and decodes its answer into page.
func getPage(routes []server.Route, path string, page any) int {
	w := callRoutes(routes, loopback, http.MethodGet, path, "")
	_ = json.Unmarshal(w.Body.Bytes(), page)
	return w.Code
}

func TestBindingsRoute(t *testing.T) {
	routes := server.NewBindingRoutes(bindingIndex(t, worktreeBinding("P-1", ".wt/p-1", "P"), worktreeBinding("P-2", ".wt/p-2", "P"))).Routes()
	get := func(q string) (int, binding.WorktreeBindingsPage) {
		var p binding.WorktreeBindingsPage
		return getPage(routes, "/v1/worktree-bindings?"+q, &p), p
	}
	if code, p := get("parent=P"); code != 200 || len(p.Bindings) != 2 {
		t.Fatalf("parent: %d %+v", code, p)
	}
	if code, p := get("dir=" + url.QueryEscape(absPath("/nowhere"))); code != 200 || p.Bindings == nil || len(p.Bindings) != 0 {
		t.Fatalf("dir: %d %+v", code, p)
	}
	if code, p := get("key=p-2"); code != 200 || len(p.Bindings) != 1 {
		t.Fatalf("key: %d %+v", code, p)
	}
	if code, _ := get("dir=rel"); code != 400 {
		t.Fatalf("a relative dir: %d", code)
	}
	if code, p := get(""); code != 200 || len(p.Bindings) != 2 {
		t.Fatalf("all: %d %+v", code, p)
	}
}

func TestPushedBindingsAreKeptAndTheHomeWins(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	x := bindingIndex(t, worktreeBinding("A-1", ".wt/a-1", ""))
	x.Keep(t.Context(), db)
	page, _ := json.Marshal(binding.WorktreeBindingsPage{Bindings: []binding.WorktreeBinding{
		worktreeBinding("A-1", ".wt/other", ""),
		worktreeBinding("A-2", ".wt/a-2", "A-1"),
		worktreeBinding("A-3", "../x", "A-1"),
	}})
	w := callRoutes(server.NewBindingRoutes(x).Routes(), loopback, http.MethodPut, "/v1/worktree-bindings", string(page))
	if w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body)
	}
	if b, _ := x.Get("A-1"); b.Group != ".wt/a-1" {
		t.Fatal("the home binding must win:", b.Group)
	}
	var keys []string
	for _, b := range x.Children("A-1") {
		keys = append(keys, b.Key)
	}
	if !slices.Equal(keys, []string{"A-2"}) {
		t.Fatal(keys)
	}
	again := binding.NewIndex("mbp", nil)
	again.Keep(t.Context(), db)
	if _, ok := again.Get("A-2"); !ok {
		t.Fatal("a restart lost the pushed bindings")
	}
	if _, ok := again.Get("A-3"); ok {
		t.Fatal("a bad group must not be kept")
	}
}

// cleanTrees is two worktrees with no change and no session.
type cleanTrees struct{}

func (cleanTrees) Worktrees() []gitwatch.Worktree {
	return []gitwatch.Worktree{{Path: absPath("/w/a"), Branch: "a", Repo: "/r/app", Base: "main"},
		{Path: absPath("/v/b"), Branch: "b", Repo: "/r/app", Base: "main"}}
}

func (cleanTrees) Run(context.Context, string, ...string) (string, error) { return "", nil }

func (cleanTrees) All() []session.DaemonSession { return nil }

func TestWorktreesRoute(t *testing.T) {
	marks := func(gitwatch.Worktree) (gitwatch.Mark, error) { return gitwatch.Mark{}, nil }
	now := func() time.Time { return time.Unix(100, 0) }
	routes := server.NewWorktreeRoutes(binding.NewScanner(cleanTrees{}, cleanTrees{}, marks, cleanTrees{}, now)).Routes()
	get := func(q string) (int, binding.WorktreesPage) {
		var p binding.WorktreesPage
		return getPage(routes, "/v1/worktrees?"+q, &p), p
	}
	if code, p := get(""); code != 200 || len(p.Worktrees) != 2 {
		t.Fatalf("all: %d %+v", code, p)
	}
	if code, p := get("dir=" + url.QueryEscape(absPath("/w"))); code != 200 || len(p.Worktrees) != 1 || p.Worktrees[0].Path != absPath("/w/a") {
		t.Fatalf("dir: %d %+v", code, p)
	}
	if code, p := get("changed=1"); code != 200 || p.Worktrees == nil || len(p.Worktrees) != 0 {
		t.Fatalf("changed: %d %+v", code, p)
	}
	if code, _ := get("dir=rel"); code != 400 {
		t.Fatalf("a relative dir: %d", code)
	}
}
