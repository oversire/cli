package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/flow/cleanup"
	"github.com/oversire/cli/internal/session"
)

// CleanupActions are the actions worktree.lines, worktree.remove and worktree.list.
type CleanupActions struct{ c *cleanup.Cleaner }

// NewCleanupActions makes the actions.
func NewCleanupActions(c *cleanup.Cleaner) *CleanupActions { return &CleanupActions{c} }

// Actions gives the entries of the table that list and remove.
func (a *CleanupActions) Actions() []Action {
	key := ActionArg{Name: "key", Type: ArgString, Help: "The item key, for example OVERSIRE-12."}
	need := key
	need.Required = true
	return []Action{
		{ID: "worktree.lines", Title: "Cleanup lines", Kind: ActionRead, Command: "worktree rm --dry-run", Args: []ActionArg{key}, Run: a.read,
			Help: "Lists what a finished item left behind: terminals, Orca cards, worktrees, worktree groups, branches and pull requests, " +
				"and for each line if it is safe to remove. With no `key`: each finished item that left something behind. Then the facts " +
				"of remote branches can be old, and they come a short time after the start of the daemon."},
		{ID: "worktree.remove", Title: "Remove worktree", Kind: ActionOutward, Command: "worktree rm", HumanOnly: true, Run: a.remove,
			Help: "Removes the finished worktrees of the item, its Orca cards and panes, and its merged branches. `force` also removes " +
				"worktrees with changes that are not in the base branch. `lines` limits the cleanup lines. A worktree group goes " +
				"only when `lines` names it, and `force` does not apply to it.",
			Args: []ActionArg{need, {Name: "force", Type: ArgBool, Help: "Remove also the lines that are not safe."},
				{Name: "lines", Type: ArgStrings, Help: "Cleanup line ids. Empty: all lines."}}},
		{ID: "worktree.list", Title: "Worktrees", Kind: ActionRead, Command: "worktree ls --all", Run: a.list,
			Help: "Gives the git worktrees of each machine of the group, and the worktree group of each item. " +
				"An offline machine and one with an old daemon give no worktrees."},
	}
}

func (a *CleanupActions) read(ctx context.Context, call Call) (Answer, error) {
	var in struct{ Key string }
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	items := map[string][]cleanup.CleanupLine{}
	var err error
	summary := ""
	if in.Key == "" {
		items, err = a.c.Pending(ctx)
		summary = fmt.Sprintf("%d finished items have something to clean up.", len(items))
		if len(items) == 1 {
			summary = "1 finished item has something to clean up."
		}
	} else {
		key, bad := session.NormalKey(in.Key)
		if bad != nil {
			return Answer{}, NotAllowed("%s", bad)
		}
		var lines []cleanup.CleanupLine
		lines, err = a.c.Lines(ctx, key)
		items[key] = lines
		switch len(lines) {
		case 0:
			summary = key + " has nothing to clean up."
		case 1:
			summary = "1 cleanup line of " + key + "."
		default:
			summary = fmt.Sprintf("%d cleanup lines of %s.", len(lines), key)
		}
	}
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: summary, Data: map[string]any{"items": items}}, nil
}

func (a *CleanupActions) remove(ctx context.Context, call Call) (Answer, error) {
	var in struct {
		Key   string
		Force bool
		Lines []string
	}
	if err := call.Decode(&in); err != nil {
		return Answer{}, err
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	if key == "" {
		return Answer{}, NotAllowed("Give the item key.")
	}
	all, err := a.c.Lines(ctx, key)
	if err != nil {
		return Answer{}, err
	}
	lines := slices.DeleteFunc(all, func(l cleanup.CleanupLine) bool {
		named := slices.Contains(in.Lines, l.ID)
		return !l.Removable || !l.Safe && !in.Force || len(in.Lines) > 0 && !named || l.Kind == cleanup.CleanupGroup && !named
	})
	if len(lines) == 0 {
		safe := " that is safe"
		if in.Force {
			safe = ""
		}
		return Answer{}, NotAllowed("%s has nothing to remove%s.", key, safe)
	}
	done, errs := a.c.Run(ctx, call.Who, key, lines, in.Force)
	if len(errs) > 0 {
		return Answer{}, errors.Join(errs...)
	}
	things := "things"
	if len(done) == 1 {
		things = "thing"
	}
	return Answer{Summary: fmt.Sprintf("Removed %d %s of %s.", len(done), things, key), Data: map[string]any{"done": done}}, nil
}

func (a *CleanupActions) list(ctx context.Context, _ Call) (Answer, error) {
	out := a.c.Worktrees(ctx)
	total := 0
	for _, m := range out.Machines {
		total += len(m.Worktrees)
	}
	return Answer{Summary: fmt.Sprintf("Worktrees: %d. Machines: %d.", total, len(out.Machines)), Data: out}, nil
}
