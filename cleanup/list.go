package cleanup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/fleet"
)

const worktreesWait = 5 * time.Second // the worktrees of one machine

// list reads the worktrees and the worktree bindings of each machine of the group, in parallel.
func (c *Cleaner) list(ctx context.Context, _ action.Call) (action.Answer, error) {
	members := c.o.Group.Members()
	if len(members) == 0 {
		members = []fleet.GroupMember{c.o.Group.Self()}
	}
	out := binding.GroupWorktrees{Machines: make([]binding.MachineWorktrees, len(members))}
	bindings := make([][]binding.WorktreeBinding, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, worktreesWait)
			defer cancel()
			row := binding.MachineWorktrees{Machine: m.Machine}
			var page binding.WorktreesPage
			var bound binding.WorktreeBindingsPage
			err := c.o.Group.Call(ctx, m.Machine, methodGet, "/v1/worktrees", nil, &page)
			if err == nil {
				err = c.o.Group.Call(ctx, m.Machine, methodGet, "/v1/worktree-bindings", nil, &bound)
			}
			if remote, ok := errors.AsType[*fleet.RemoteError](err); ok && remote.Code == statusNotFound {
				row.TooOld = true
			} else if err != nil {
				row.Offline = true
			} else {
				row.Worktrees, bindings[i] = page.Worktrees, bound.Bindings
			}
			if row.Worktrees == nil {
				row.Worktrees = []binding.WorktreeInfo{}
			}
			out.Machines[i] = row
		})
	}
	wg.Wait()
	// Each machine has a copy of the bindings. The newest one of an item wins.
	byKey := map[string]binding.WorktreeBinding{}
	for _, b := range slices.Concat(bindings...) {
		if have, ok := byKey[b.Key]; !ok || b.UpdatedAt.After(have.UpdatedAt) {
			byKey[b.Key] = b
		}
	}
	out.Bindings = []binding.WorktreeBinding{}
	for _, key := range slices.Sorted(maps.Keys(byKey)) {
		out.Bindings = append(out.Bindings, byKey[key])
	}
	total := 0
	for _, m := range out.Machines {
		total += len(m.Worktrees)
	}
	return action.Answer{Summary: fmt.Sprintf("Worktrees: %d. Machines: %d.", total, len(members)), Data: out}, nil
}
