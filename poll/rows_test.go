package poll_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

func same[T comparable](t *testing.T, name string, got []T, want ...T) {
	t.Helper()
	if !slices.Equal(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Errorf("%s: %v, want %v", name, got, want)
	}
}

func TestCursors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "poll-cursors.json")
	c := poll.OpenCursors(path)
	for _, k := range []string{"github/a/b", "bigtimer/x"} {
		if err := c.Set(k, "7"); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if got := poll.OpenCursors(path).Get("github/a/b"); got != "7" {
		t.Error("after a reopen", got)
	}
	if err := c.Keep([]string{"bigtimer/x"}); err != nil {
		t.Fatal(err)
	}
	if again := poll.OpenCursors(path); again.Get("github/a/b") != "" || again.Get("bigtimer/x") != "7" {
		t.Error("Keep")
	}
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := poll.OpenCursors(path).Get("bigtimer/x"); got != "" {
		t.Error("a bad file", got)
	}
}

func TestLinks(t *testing.T) {
	all := poll.LinkRules{}
	if err := json.Unmarshal([]byte(`{}`), &all); err != nil {
		t.Fatal(err)
	}
	run := wire.CIRun{HeadSha: "abc", HeadBranch: "oversire-3-x", DisplayTitle: "OVERSIRE-6 title"}
	worktrees := []poll.Worktree{{Head: "abc", Item: "oversire-1"}, {Branch: "oversire-3-x", Item: "OVERSIRE-2"}}
	open := map[string][]provider.ChangeRequest{"o/r": {{HeadRefName: "oversire-3-x", Title: "no key", Body: "for OVERSIRE-4"}}}
	links := func(off func(*poll.LinkRules)) poll.Links {
		rules := all
		off(&rules)
		return poll.Links{Rules: rules, Worktrees: worktrees, Changes: open, Projects: []string{"OVERSIRE"}}
	}
	var got []string
	for _, off := range []func(*poll.LinkRules){
		func(*poll.LinkRules) {},
		func(r *poll.LinkRules) { r.Head = false },
		func(r *poll.LinkRules) { r.Head, r.Branch = false, false },
		func(r *poll.LinkRules) { r.Head, r.Branch, r.Prefix = false, false, false },
		func(r *poll.LinkRules) { r.Head, r.Branch, r.Prefix, r.PR = false, false, false, false },
		func(r *poll.LinkRules) { *r = poll.LinkRules{} },
	} {
		got = append(got, links(off).OfRun("o/r", run.Linked()))
	}
	same(t, "run", got, "OVERSIRE-1", "OVERSIRE-2", "OVERSIRE-3", "OVERSIRE-4", "OVERSIRE-6", "")
	l := links(func(*poll.LinkRules) {})
	same(t, "change", []string{
		l.OfChange("o/r", provider.ChangeRequest{HeadRefName: "oversire-3-x"}),
		l.OfChange("o/r", provider.ChangeRequest{HeadRefName: "oversire-7/y", Title: "OVERSIRE-8"}),
		l.OfChange("o/r", provider.ChangeRequest{HeadRefName: "x", Title: "UTF-8", Body: "OVERSIRE-9"}),
	}, "OVERSIRE-2", "OVERSIRE-7", "OVERSIRE-9")
}
