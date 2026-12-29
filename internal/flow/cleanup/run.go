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

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

const (
	closeWait  = 30 * time.Second // the stop of one pane
	removeWait = 2 * time.Minute  // the removal of one workspace, with the hooks
)

// Run removes the lines of one item. done has one text for each removal, errs one "TITLE: why" for each line that
// stays. Each safety rule is read again directly before each removal. force removes work that is not safe; a live
// agent and a main checkout stop a removal also then.
func (c *Cleaner) Run(ctx context.Context, who event.Actor, key string, lines []CleanupLine, force bool) (done []string, errs []error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	c.mu.Lock()
	busy := c.busy[key]
	c.busy[key] = true
	c.mu.Unlock()
	if busy {
		return nil, []error{fmt.Errorf("A cleanup of %s is running.", key)} //nolint:staticcheck // a person reads the text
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
		c.o.Board.Wrote(ctx, who, "worktree.remove", nil, vendors.VendorRefresh{Repos: repos})
	}
	c.o.Log.Info("cleanup", "item", key, "actor", who.Type, "name", who.Name, "via", who.Via, "done", len(done), "stayed", len(errs)) //nolint:sloglint // the line stays as it was
	return done, errs
}

// remove removes one line. repo is the GitHub repo of a removed remote branch.
func (c *Cleaner) remove(ctx context.Context, who event.Actor, key string, l CleanupLine, force bool) (text, repo string, err error) {
	if !l.Removable {
		return "", "", errors.New(l.Detail)
	}
	switch l.Kind {
	case CleanupGroup:
		text, err = c.removeGroup(ctx, who, key, l)
	case CleanupPane:
		text, err = c.closePane(ctx, key, l, force)
	case CleanupCard, CleanupWorktree:
		if l.Kind == CleanupWorktree && l.Machine == c.Machine() {
			defer c.expect(who, l.Folder)()
		}
		text, err = c.removeSpace(ctx, key, l, force)
	case CleanupLocalBranch:
		text, err = c.deleteLocal(ctx, key, l, force)
	case CleanupRemoteBranch:
		return c.deleteRemote(ctx, key, l, force)
	default:
		err = errors.New("It cannot go.") //nolint:staticcheck // a person reads the text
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
func (c *Cleaner) removeGroup(ctx context.Context, who event.Actor, key string, l CleanupLine) (string, error) {
	machines := c.machines(ctx)
	self := c.Machine()
	if slices.ContainsFunc(machines, func(m machine) bool {
		return m.name == self && m.liveOn(session.DaemonWorkspace{ID: l.Folder, Path: l.Folder})
	}) || c.itemLive(machines, key) {
		return "", errors.New("An agent is live in it.") //nolint:staticcheck // a person reads the text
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
		return "", fmt.Errorf("The group stays: %s.", kept) //nolint:staticcheck // a person reads the text
	}
	return "Removed worktree group .wt/" + filepath.Base(l.Folder) + "/", nil
}

// runStops is the check of the open runs. force switches it off.
func (c *Cleaner) runStops(ctx context.Context, key string, force bool) error {
	if force {
		return nil
	}
	if why := c.openRun(c.o.Runs.All(ctx), key); why != "" {
		return errors.New(why)
	}
	return nil
}

// space reads the machine of a line and its workspace now. It is the last read before a removal.
func (c *Cleaner) space(ctx context.Context, l CleanupLine) (machine, session.DaemonWorkspace, error) {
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
			return m, none, errors.New("It is gone.") //nolint:staticcheck // a person reads the text
		}
		return m, m.spaces[i], nil
	}
	return machine{}, none, fmt.Errorf("%s is offline.", l.Machine) //nolint:staticcheck // a person reads the text
}

func (c *Cleaner) closePane(ctx context.Context, key string, l CleanupLine, force bool) (string, error) {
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
		return "", errors.New("It is gone.") //nolint:staticcheck // a person reads the text
	}
	if _, live := m.pane(w.Terminals[i]); live {
		return "", errors.New("An agent is live in this pane.") //nolint:staticcheck // a person reads the text
	}
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: w.Runtime, ID: "local"}, ID: w.ID}, ID: id}
	// Orca closes the tab when its last pane closes.
	if _, err := c.o.Desk.Order(ctx, m.name, session.StopPayload{Session: ref}, closeWait); err != nil {
		return "", err
	}
	return "Closed " + strings.ReplaceAll(l.Title, `"`, ""), nil
}

// removeSpace removes a worktree or closes a card through the runtime of its machine.
func (c *Cleaner) removeSpace(ctx context.Context, key string, l CleanupLine, force bool) (string, error) {
	unsafe, err := c.treeRisk(ctx, key, l, force)
	if err != nil {
		return "", err
	}
	if err := c.runStops(ctx, key, force); err != nil {
		return "", err
	}
	m, w, err := c.freeSpace(ctx, l)
	if err != nil {
		return "", err
	}
	return c.deleteSpace(ctx, m.name, w, force && unsafe)
}

// treeRisk reads the work of the worktree of a line now. unsafe tells that a removal needs force.
func (c *Cleaner) treeRisk(ctx context.Context, key string, l CleanupLine, force bool) (unsafe bool, err error) {
	unsafe = !l.Safe
	if l.Kind != CleanupWorktree {
		return unsafe, nil
	}
	if l.Machine != c.Machine() {
		if !force {
			return false, fmt.Errorf("On %s. OverSire cannot read its changes from here.", l.Machine) //nolint:staticcheck // a person reads the text
		}
		return unsafe, nil
	}
	git := c.checkout(ctx, l.Folder)
	if git.main {
		return false, errors.New("It is a main checkout, or OverSire cannot read its git state.") //nolint:staticcheck // a person reads the text
	}
	why := c.keep(key, l.Folder, git, "") // runStops reads the runs
	if why != "" && !force {
		return false, errors.New(why)
	}
	return unsafe || why != "", nil
}

// freeSpace reads the workspace of a line now, and refuses a main checkout, a new folder and a live agent.
func (c *Cleaner) freeSpace(ctx context.Context, l CleanupLine) (machine, session.DaemonWorkspace, error) {
	m, w, err := c.space(ctx, l)
	switch {
	case err != nil:
	case w.Kind == session.KindMain:
		err = errors.New("It is a main checkout.") //nolint:staticcheck // a person reads the text
	case w.Path != l.Folder:
		err = errors.New("Its folder changed.") //nolint:staticcheck // a person reads the text
	case m.liveOn(w):
		err = errors.New("An agent is live in it.") //nolint:staticcheck // a person reads the text
	}
	return m, w, err
}

// deleteSpace sends the removal of the workspace w to the daemon of machine.
func (c *Cleaner) deleteSpace(ctx context.Context, machine string, w session.DaemonWorkspace, force bool) (string, error) {
	body := session.WorkspaceRemove{Runtime: w.Runtime, Force: force, RunHooks: c.o.Settings.Now().Agents.Cleanup.RunHooks}
	ctx, cancel := context.WithTimeout(ctx, removeWait)
	defer cancel()
	err := c.o.Group.Call(ctx, machine, methodDelete, "/v1/workspaces/"+url.PathEscape(w.ID), body, nil)
	if errors.Is(err, fleet.ErrDown) {
		return "", fmt.Errorf("%s is offline.", machine) //nolint:staticcheck // a person reads the text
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
		return fmt.Errorf("%s is not finished.", key) //nolint:staticcheck // a person reads the text
	}
	if err := c.runStops(ctx, key, force); err != nil {
		return err
	}
	if c.itemLive(c.machines(ctx), key) {
		return errors.New("An agent of the item is live.") //nolint:staticcheck // a person reads the text
	}
	return nil
}

func (c *Cleaner) deleteLocal(ctx context.Context, key string, l CleanupLine, force bool) (string, error) {
	name := strings.TrimPrefix(l.ID, "branch|"+l.Folder+"|")
	if !force {
		base := c.git.Base(ctx, l.Folder)
		if base == "" {
			return "", errors.New("OverSire finds no base branch.") //nolint:staticcheck // a person reads the text
		}
		if _, err := c.git.Run(ctx, l.Folder, "merge-base", "--is-ancestor", "refs/heads/"+name, "refs/heads/"+base); err != nil {
			return "", fmt.Errorf("The branch is not merged into %s.", base) //nolint:staticcheck // a person reads the text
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

func (c *Cleaner) deleteRemote(ctx context.Context, key string, l CleanupLine, force bool) (string, string, error) {
	repo, name, _ := strings.Cut(strings.TrimPrefix(l.ID, "remote|"), "|")
	if err := c.branchStops(ctx, key, force); err != nil {
		return "", "", err
	}
	read := c.remoteBranch(ctx, l.Folder, repo, name, true)
	switch {
	case read.err != nil:
		return "", "", read.err
	case read.open != nil:
		return "", "", fmt.Errorf("PR #%d is still open.", read.open.Number) //nolint:staticcheck // a person reads the text
	case read.merged == nil:
		return "", "", errors.New("No merged pull request has this branch.") //nolint:staticcheck // a person reads the text
	case read.tip == "":
		return "", "", errors.New("It is gone.") //nolint:staticcheck // a person reads the text
	case read.tip != read.merged.HeadSHA:
		return "", "", fmt.Errorf("It has a commit after the merge of PR #%d.", read.merged.Number) //nolint:staticcheck // a person reads the text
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
		c.o.Log.Debug("cleanup: origin branch stays", "repo", filepath.Base(l.Folder), "branch", name, "err", err) //nolint:sloglint // the line stays as it was
	}
	// This read tells that the branch is gone. It is new, so a refresh that runs does not restore the old one.
	now := c.o.Now()
	c.mu.Lock()
	c.reads[l.Folder+"|"+name] = remoteRead{at: now, checked: now}
	c.mu.Unlock()
	return "Deleted remote branch " + name + " of " + repo, repo, nil
}
