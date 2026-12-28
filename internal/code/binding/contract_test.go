package binding_test

import (
	"testing"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[binding.GroupWorktrees](t, "group-worktrees")
}

func TestWorktreeBindingRoundTrip(t *testing.T) {
	contracttest.RoundTrip[binding.WorktreeBinding](t, "worktree-binding")
	contracttest.RoundTrip[binding.WorktreeBindingsPage](t, "worktree-bindings-page")
	contracttest.RoundTrip[binding.WorktreesPage](t, "worktrees-page")
}
