package testmap

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

func TestTreeOverlay(t *testing.T) {
	ctx := context.Background()
	dir := repo(t, map[string]string{".gitignore": "out/\n", "a/a.go": "package a\n", "b/b.go": "package b\n"})
	read := func() *Tree {
		tr, err := ReadTree(ctx, execGit{}, dir)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	reads := []checks.TestRead{{Path: "a"}}
	base := read().Hash(reads, nil)
	writeFiles(t, dir, map[string]string{"out/x.txt": "x\n", "b/b.go": "package b // 2\n"})
	if got := read(); got.Hash(reads, nil) != base || got.Has("out/x.txt") {
		t.Fatal("an ignored file or another folder changed the hash")
	}
	writeFiles(t, dir, map[string]string{"a/new.go": "package a\n"})
	if read().Hash(reads, nil) == base {
		t.Fatal("an untracked file did not change the hash")
	}
	writeFiles(t, dir, map[string]string{"a/a.go": "package a // 2\n"})
	tr := read()
	if tr.Hash(reads, nil) == base {
		t.Fatal("an edit did not change the hash")
	}
	head, _ := execGit{}.Run(ctx, dir, "rev-parse", "HEAD")
	changed, err := tr.Changed(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 3 {
		t.Fatalf("changed %v", changed)
	}
}

func TestTreeSymlinks(t *testing.T) {
	ctx := context.Background()
	dir := repo(t, map[string]string{"a/a.go": "package a\n"})
	links := map[string]string{"folder": "a", "file": "a/a.go", "nothing": "gone"}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skip(err) // Windows without the right to make links
		}
	}
	read := func() *Tree {
		tr, err := ReadTree(ctx, execGit{}, dir)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	before := read()
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "two"}} {
		if _, err := (execGit{}).Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	after := read()
	for name := range links {
		if !before.Has(name) || before.Hash(nil, []string{name}) != after.Hash(nil, []string{name}) {
			t.Errorf("%s: the hash changed with the commit", name)
		}
	}
}
