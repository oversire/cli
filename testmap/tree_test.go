package testmap

import (
	"context"
	"testing"

	"github.com/oversire/cli/wire"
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
	reads := []wire.TestRead{{Path: "a"}}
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
