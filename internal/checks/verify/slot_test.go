package verify

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// goodLink is a linked repo at p with an origin and a commit. Top and Root are p.
func goodLink(p string) LinkedRepo {
	p = filepath.FromSlash(p)
	return LinkedRepo{Path: p, Top: p, Root: p, Repo: "o/" + filepath.Base(p), Named: true, Head: "h1", Tree: "t1", Clean: true, State: LinkRepo}
}

func TestSlotLayout(t *testing.T) {
	symG := goodLink("/w/g")
	symG.Root = filepath.FromSlash("/real/g")
	sub := goodLink("/a/b/mono/go/pkg")
	sub.Top = filepath.FromSlash("/a/b/mono")
	sub2 := sub
	sub2.Path = filepath.FromSlash("/a/b/mono/go/cmd")
	cases := []struct {
		name  string
		root  string
		links []LinkedRepo
		main  string
		paths []string
	}{
		{"no links", "/w/app", nil, ".", nil},
		{"siblings", "/w/app", []LinkedRepo{goodLink("/w/lib"), goodLink("/w/g")}, "app", []string{"g", "lib"}},
		{"two levels up", "/a/b/app", []LinkedRepo{goodLink("/a/tools/x"), goodLink("/a/b/lib")}, "b/app", []string{"b/lib", "tools/x"}},
		{"symlinked link", "/w/app", []LinkedRepo{symG}, "app", []string{"g"}},
		{"mutual", "/w/sling-cli", []LinkedRepo{goodLink("/w/sling")}, "sling-cli", []string{"sling"}},
		{"sub folder, one top", "/a/b/app", []LinkedRepo{sub, sub2}, "app", []string{"mono"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lay, err := slotLayout(filepath.FromSlash(c.root), c.links)
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, l := range lay.Links {
				paths = append(paths, l.Path)
			}
			if lay.Main != c.main || !slices.Equal(paths, c.paths) {
				t.Fatalf("main %q paths %v", lay.Main, paths)
			}
		})
	}
}

func TestSlotLayoutRefusals(t *testing.T) {
	with := func(p string, f func(*LinkedRepo)) []LinkedRepo {
		l := goodLink(p)
		f(&l)
		return []LinkedRepo{l}
	}
	var many []LinkedRepo
	for i := range maxLinks + 1 {
		many = append(many, goodLink(fmt.Sprintf("/a/b/l%02d", i)))
	}
	cases := []struct {
		links []LinkedRepo
		want  string
	}{
		{with("/a/b/x", func(l *LinkedRepo) { *l = LinkedRepo{Path: l.Path, State: LinkMissing} }), "The link ../x does not exist."},
		{with("/a/b/x", func(l *LinkedRepo) { *l = LinkedRepo{Path: l.Path, State: LinkNotRepo} }), "The link ../x is not in a git repo."},
		{with("/a/b/x", func(l *LinkedRepo) { l.Top = "" }), "The link ../x goes through a symlink in its repo."},
		{with("/a/b/x", func(l *LinkedRepo) { l.Named, l.Repo = false, "x" }), "The link ../x has no origin remote."},
		{with("/a/b/x", func(l *LinkedRepo) { l.Repo = "o/.github" }), "The repo name o/.github of the link ../x is not valid on another machine."},
		{with("/a/b/x", func(l *LinkedRepo) { l.Head = "" }), "The repo of the link ../x has no commit."},
		{[]LinkedRepo{goodLink("/y")}, "The link ../../../y is more than two folders up."},
		{[]LinkedRepo{goodLink("/a/b")}, "The link .. holds the repo."},
		{[]LinkedRepo{goodLink("/a/b/a"), goodLink("/a/b/a/b")}, "The links ../a and ../a/b overlap."},
		{many, "The run has more than 16 linked repos."},
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			_, err := slotLayout(filepath.FromSlash("/a/b/app"), c.links)
			if err == nil || err.Error() != c.want {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestOverlapping(t *testing.T) {
	for _, c := range []struct {
		paths []string
		found bool
	}{
		{[]string{"app", "lib", "g"}, false},
		{[]string{"app", "app/sub"}, true},
		{[]string{"lib", "Lib"}, true},
		{[]string{"app", "apple"}, false},
		{[]string{".", "x"}, true},
	} {
		if _, _, found := overlapping(c.paths); found != c.found {
			t.Fatalf("%v: %v", c.paths, found)
		}
	}
}
