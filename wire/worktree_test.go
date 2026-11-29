package wire

import (
	"path/filepath"
	"testing"
)

func TestWorktreeBindingRoundTrip(t *testing.T) {
	roundTrip[WorktreeBinding](t, "worktree-binding")
	roundTrip[WorktreeBindingsPage](t, "worktree-bindings-page")
	roundTrip[WorktreesPage](t, "worktrees-page")
}

func TestWorktreeBindingDirJoinsARelativeGroup(t *testing.T) {
	root, quick := t.TempDir(), filepath.Join(t.TempDir(), "quick")
	if got := (WorktreeBinding{Root: root, Group: ".wt/x-1"}).Dir(); got != filepath.Join(root, ".wt", "x-1") {
		t.Fatal(got)
	}
	if got := (WorktreeBinding{Root: root, Group: quick}).Dir(); got != quick {
		t.Fatal(got)
	}
}
