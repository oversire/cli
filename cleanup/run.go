package cleanup

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

const (
	closeWait  = 30 * time.Second // the stop of one pane
	removeWait = 2 * time.Minute  // the removal of one workspace, with the hooks
)

// Run removes the lines of one item. done has one text for each removal, errs one "TITLE: why" for each line that
// stays. Each safety rule is read again directly before each removal. force removes work that is not safe; a live
// agent and a main checkout stop a removal also then.
func (c *Cleaner) Run(ctx context.Context, who event.Actor, key string, lines []wire.CleanupLine, force bool) (done []string, errs []error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	c.mu.Lock()
	busy := c.busy[key]
	c.busy[key] = true
	c.mu.Unlock()
	if busy {
		return nil, []error{fmt.Errorf("A cleanup of %s is running.", key)}
	}
	defer func() {
		c.mu.Lock()
		delete(c.busy, key)
		c.mu.Unlock()
	}()
	var repos []string
	for _, l := range lines {
		text, repo, err := c.remove(ctx, who, key, l, force)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", l.Title, err))
			continue
		}
		done = append(done, text)
		if repo != "" && !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	if len(repos) > 0 {
		c.o.Board.Wrote(ctx, who, "worktree.remove", nil, wire.VendorRefresh{Repos: repos})
	}
	c.o.Log.Info("cleanup", "item", key, "actor", who.Type, "name", who.Name, "via", who.Via, "done", len(done), "stayed", len(errs))
	return done, errs
}

// remove removes one line. repo is the GitHub repo of a removed remote branch.
func (c *Cleaner) remove(ctx context.Context, who event.Actor, key string, l wire.CleanupLine, force bool) (text, repo string, err error) {
	if !l.Removable {
		return "", "", errors.New(l.Detail)
	}
	switch l.Kind {
	case wire.CleanupGroup:
		text, err = c.removeGroup(ctx, who, key, l)
	case wire.CleanupPane:
		text, err = c.closePane(ctx, key, l, force)
	case wire.CleanupCard, wire.CleanupWorktree:
		if l.Kind == wire.CleanupWorktree && l.Machine == c.Machine() {
			defer c.expect(who, l.Folder)()
		}
		text, err = c.removeSpace(ctx, key, l, force)
	case wire.CleanupLocalBranch:
		text, err = c.deleteLocal(ctx, key, l, force)
	case wire.CleanupRemoteBranch:
		return c.deleteRemote(ctx, key, l, force)
	default:
		err = errors.New("It cannot go.")
	}
	return text, "", err
}

// expect tells the git watcher that who removes the folder dir. Call done after the removal: when the folder stays,
// it takes that back.
func (c *Cleaner) expect(who event.Actor, dir string) (done func()) {
	cancel := c.o.Watch.Expect(dir, who.Type, who.Name)
	return func() {
		if _, err := os.Stat(dir); err == nil {
			cancel()
		}
	}
}

// removeGroup removes a worktree group, after the safety rules for each of its worktrees. force does not apply.
func (c *Cleaner) removeGroup(ctx context.Context, who event.Actor, key string, l wire.CleanupLine) (string, error) {
	machines := c.machines(ctx)
	self := c.Machine()
	if slices.ContainsFunc(machines, func(m machine) bool {
		return m.name == self && m.liveOn(session.DaemonWorkspace{ID: l.Folder, Path: l.Folder})
	}) || c.itemLive(machines, key) {
		return "", errors.New("An agent is live in it.")
	}
	if err := c.runStops(ctx, key, false); err != nil {
		return "", err
	}
	gits, err := filepath.Glob(filepath.Join(l.Folder, "*", ".git"))
	if err != nil {
		return "", err
	}
	var trees []string
	for _, git := range gits {
		dir := filepath.Dir(git)
		if why := c.keep(key, dir, c.checkout(ctx, dir), ""); why != "" {
			return "", fmt.Errorf("%s: %s", filepath.Base(dir), why)
		}
		trees = append(trees, dir)
	}
	for _, dir := range trees {
		defer c.expect(who, dir)()
	}
	kept, err := c.o.Reviews.RemoveGroup(ctx, l.Folder)
	switch {
	case err != nil:
		return "", err
	case kept != "":
		return "", fmt.Errorf("The group stays: %s.", kept)
	}
	return "Removed worktree group .wt/" + filepath.Base(l.Folder) + "/", nil
}

// runStops is the check of the open runs. force switches it off.
func (c *Cleaner) runStops(ctx context.Context, key string, force bool) error {
	if force {
		return nil
	}
	if why := c.openRun(ctx, key); why != "" {
		return errors.New(why)
	}
	return nil
}

// space reads the machine of a line and its workspace now. It is the last read before a removal.
func (c *Cleaner) space(ctx context.Context, l wire.CleanupLine) (machine, session.DaemonWorkspace, error) {
	var none session.DaemonWorkspace
	for _, m := range c.machines(ctx) {
		if m.name != l.Machine {
			continue
		}
		if m.offline {
			break
		}
		i := slices.IndexFunc(m.spaces, func(w session.DaemonWorkspace) bool { return w.ID == l.Workspace })
		if i < 0 {
			return m, none, errors.New("It is gone.")
		}
		return m, m.spaces[i], nil
	}
	return machine{}, none, fmt.Errorf("%s is offline.", l.Machine)
}

func (c *Cleaner) closePane(ctx context.Context, key string, l wire.CleanupLine, force bool) (string, error) {
	if err := c.runStops(ctx, key, force); err != nil {
		return "", err
	}
	m, w, err := c.space(ctx, l)
	if err != nil {
		return "", err
	}
	id := strings.TrimPrefix(l.ID, "pane|")
	i := slices.IndexFunc(w.Terminals, func(t session.DaemonTerminal) bool { return t.ID == id })
	if i < 0 {
		return "", errors.New("It is gone.")
	}
	if _, live := m.pane(w.Terminals[i]); live {
		return "", errors.New("An agent is live in this pane.")
	}
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: wire.AccountID{Provider: w.Runtime, ID: "local"}, ID: w.ID}, ID: id}
	// Orca closes the tab when its last pane closes.
	if _, err := c.o.Desk.Order(ctx, m.name, session.StopPayload{Session: ref}, closeWait); err != nil {
		return "", err
	}
	return "Closed " + strings.ReplaceAll(l.Title, `"`, ""), nil
}

// removeSpace removes a worktree or closes a card through the runtime of its machine.
func (c *Cleaner) removeSpace(ctx context.Context, key string, l wire.CleanupLine, force bool) (string, error) {
	self := c.o.Group.Self().Machine
	unsafe := !l.Safe
	if l.Kind == wire.CleanupWorktree {
		if l.Machine != self {
			if !force {
				return "", fmt.Errorf("On %s. OverSire cannot read its changes from here.", l.Machine)
			}
		} else {
			git := c.checkout(ctx, l.Folder)
			if git.main {
				return "", errors.New("It is a main checkout, or OverSire cannot read its git state.")
			}
			why := c.keep(key, l.Folder, git, "") // runStops reads the runs
			if why != "" && !force {
				return "", errors.New(why)
			}
			unsafe = unsafe || why != ""
		}
	}
	if err := c.runStops(ctx, key, force); err != nil {
		return "", err
	}
	m, w, err := c.space(ctx, l)
	switch {
	case err != nil:
		return "", err
	case w.Kind == session.KindMain:
		return "", errors.New("It is a main checkout.")
	case w.Path != l.Folder:
		return "", errors.New("Its folder changed.")
	case m.liveOn(w):
		return "", errors.New("An agent is live in it.")
	}
	body := session.WorkspaceRemove{Runtime: w.Runtime, Force: force && unsafe, RunHooks: c.o.Settings.Now().Agents.Cleanup.RunHooks}
	ctx, cancel := context.WithTimeout(ctx, removeWait)
	defer cancel()
	err = c.o.Group.Call(ctx, m.name, methodDelete, "/v1/workspaces/"+url.PathEscape(w.ID), body, nil)
	if errors.Is(err, fleet.ErrDown) {
		return "", fmt.Errorf("%s is offline.", m.name)
	}
	if err != nil {
		return "", err
	}
	if w.Kind == session.KindFolder {
		return "Closed Orca card " + w.Name, nil
	}
	return "Removed worktree " + w.Name, nil
}

// branchStops holds the checks of a branch: a live agent of the item, an open run and an item that is not finished.
func (c *Cleaner) branchStops(ctx context.Context, key string, force bool) error {
	if !force && !c.finished(key) {
		return fmt.Errorf("%s is not finished.", key)
	}
	if err := c.runStops(ctx, key, force); err != nil {
		return err
	}
	if c.itemLive(c.machines(ctx), key) {
		return errors.New("An agent of the item is live.")
	}
	return nil
}

func (c *Cleaner) deleteLocal(ctx context.Context, key string, l wire.CleanupLine, force bool) (string, error) {
	name := l.ID[strings.LastIndex(l.ID, "|")+1:]
	if !force {
		base := c.git.Base(ctx, l.Folder)
		if base == "" {
			return "", errors.New("OverSire finds no base branch.")
		}
		if _, err := c.git.Run(ctx, l.Folder, "merge-base", "--is-ancestor", "refs/heads/"+name, "refs/heads/"+base); err != nil {
			return "", fmt.Errorf("The branch is not merged into %s.", base)
		}
	}
	if err := c.branchStops(ctx, key, force); err != nil {
		return "", err
	}
	// git refuses a branch that is not merged or that a worktree uses. Then the branch stays.
	if _, err := c.git.Run(ctx, l.Folder, "branch", "-d", name); err != nil {
		return "", err
	}
	return "Deleted local branch " + name, nil
}

func (c *Cleaner) deleteRemote(ctx context.Context, key string, l wire.CleanupLine, force bool) (string, string, error) {
	repo, name, _ := strings.Cut(strings.TrimPrefix(l.ID, "remote|"), "|")
	if err := c.branchStops(ctx, key, force); err != nil {
		return "", "", err
	}
	read := c.remoteBranch(ctx, l.Folder, repo, name, true)
	switch {
	case read.err != nil:
		return "", "", read.err
	case read.open != nil:
		return "", "", fmt.Errorf("PR #%d is still open.", read.open.Number)
	case read.merged == nil:
		return "", "", errors.New("No merged pull request has this branch.")
	case read.tip == "":
		return "", "", errors.New("It is gone.")
	case read.tip != read.merged.HeadSHA:
		return "", "", fmt.Errorf("It has a commit after the merge of PR #%d.", read.merged.Number)
	}
	host, branches, err := c.host(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if err := branches.DeleteBranch(ctx, host.RepoRef(repo), name); err != nil {
		return "", "", err
	}
	// The main checkout forgets origin/<name>.
	if _, err := c.git.Run(ctx, l.Folder, "branch", "-dr", "origin/"+name); err != nil {
		c.o.Log.Debug("cleanup: origin branch stays", "repo", filepath.Base(l.Folder), "branch", name, "err", err)
	}
	c.mu.Lock()
	delete(c.reads, l.Folder+"|"+name)
	c.mu.Unlock()
	return "Deleted remote branch " + name + " of " + repo, repo, nil
}

// Actions gives the entries of the table that list and remove.
func (c *Cleaner) Actions() []action.Spec {
	key := action.Arg{Name: "key", Type: action.String, Help: "The item key, for example OVERSIRE-12."}
	need := key
	need.Required = true
	return []action.Spec{
		{ID: "worktree.lines", Title: "Cleanup lines", Kind: action.Read, Command: "worktree rm --dry-run", Args: []action.Arg{key}, Run: c.read,
			Help: "Lists what a finished item left behind: terminals, Orca cards, worktrees, worktree groups, branches and pull requests, " +
				"and for each line if it is safe to remove. With no `key`: each finished item that left something behind."},
		{ID: "worktree.remove", Title: "Remove worktree", Kind: action.Outward, Command: "worktree rm", HumanOnly: true, Run: c.removeAction,
			Help: "Removes the finished worktrees of the item, its Orca cards and panes, and its merged branches. `force` also removes " +
				"worktrees with changes that are not in the base branch. `lines` limits the cleanup lines. A worktree group goes " +
				"only when `lines` names it, and `force` does not apply to it.",
			Args: []action.Arg{need, {Name: "force", Type: action.Bool, Help: "Remove also the lines that are not safe."},
				{Name: "lines", Type: action.Strings, Help: "Cleanup line ids. Empty: all lines."}}},
		{ID: "worktree.list", Title: "Worktrees", Kind: action.Read, Command: "worktree ls --all", Run: c.list,
			Help: "Gives the git worktrees of each machine of the group, and the worktree group of each item. " +
				"An offline machine and one with an old daemon give no worktrees."},
	}
}

func (c *Cleaner) read(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct{ Key string }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	items := map[string][]wire.CleanupLine{}
	var err error
	summary := ""
	if in.Key == "" {
		items, err = c.Pending(ctx)
		summary = fmt.Sprintf("%d finished items have something to clean up.", len(items))
		if len(items) == 1 {
			summary = "1 finished item has something to clean up."
		}
	} else {
		key, bad := session.NormalKey(in.Key)
		if bad != nil {
			return action.Answer{}, action.NotAllowed("%s", bad)
		}
		var lines []wire.CleanupLine
		lines, err = c.Lines(ctx, key)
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
		return action.Answer{}, err
	}
	return action.Answer{Summary: summary, Data: map[string]any{"items": items}}, nil
}

func (c *Cleaner) removeAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var in struct {
		Key   string
		Force bool
		Lines []string
	}
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	if key == "" {
		return action.Answer{}, action.NotAllowed("Give the item key.")
	}
	all, err := c.Lines(ctx, key)
	if err != nil {
		return action.Answer{}, err
	}
	lines := slices.DeleteFunc(all, func(l wire.CleanupLine) bool {
		named := slices.Contains(in.Lines, l.ID)
		return !l.Removable || !l.Safe && !in.Force || len(in.Lines) > 0 && !named || l.Kind == wire.CleanupGroup && !named
	})
	if len(lines) == 0 {
		safe := " that is safe"
		if in.Force {
			safe = ""
		}
		return action.Answer{}, action.NotAllowed("%s has nothing to remove%s.", key, safe)
	}
	done, errs := c.Run(ctx, call.Who, key, lines, in.Force)
	if len(errs) > 0 {
		return action.Answer{}, errors.Join(errs...)
	}
	things := "things"
	if len(done) == 1 {
		things = "thing"
	}
	return action.Answer{Summary: fmt.Sprintf("Removed %d %s of %s.", len(done), things, key), Data: map[string]any{"done": done}}, nil
}
