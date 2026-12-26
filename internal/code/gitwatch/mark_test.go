package gitwatch

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// linked makes a repo with one commit on main and a linked worktree on branch b.
func linked(t *testing.T) Worktree {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, wt := filepath.Join(root, "r"), filepath.Join(root, "wt")
	git(t, root, "init", "-q", "-b", "main", repo)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "one")
	git(t, repo, "worktree", "add", "-q", "-b", "b", wt)
	return Worktree{Path: wt, Branch: "b", Repo: repo, Base: "main"}
}

func TestReadMark(t *testing.T) {
	wt := linked(t)
	first, err := ReadMark(wt)
	if err != nil {
		t.Fatal(err)
	}
	if first.Head == (FileMark{}) || first.Log == (FileMark{}) || first.Base == (FileMark{}) {
		t.Fatalf("missing files in %+v", first)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, wt.Path, "add", "f")
	staged, err := ReadMark(wt)
	if err != nil {
		t.Fatal(err)
	}
	if staged.Index == first.Index {
		t.Fatal("git add did not move the index mark")
	}
	git(t, wt.Path, "commit", "-q", "-m", "two")
	done, err := ReadMark(wt)
	if err != nil {
		t.Fatal(err)
	}
	if done.Log == staged.Log {
		t.Fatal("a commit did not move the reflog mark")
	}
}

func TestReadMarkGone(t *testing.T) {
	wt := linked(t)
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMark(wt); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}
