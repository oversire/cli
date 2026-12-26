// Package cleanup lists what a finished item left behind: terminals, Orca cards, worktrees, worktree groups, branches
// and pull requests. It removes a thing only after it reads its state again (OVERSIRE-1272).
package cleanup

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/gitremote"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

const (
	listWait = 10 * time.Second // the workspaces of one machine
	pullsTTL = 10 * time.Minute // the read of the pull requests of a branch, for the lines
)

// The methods and the status code of HTTP that the calls use. Only the edges import net/http.
const (
	methodGet    = "GET"
	methodDelete = "DELETE"

	statusNotFound = 404
)

// pullDocs reads the stored pull requests of the tracked repos (docs.Book).
type pullDocs interface {
	TrackedRepos(s settings.Settings) []string
	Changes(repo string) ([]code.ChangeRequest, bool)
}

// Options holds what a Cleaner reads and calls. Cmds runs git. ItemOf gives the item key of a pull request.
type Options struct {
	Board    *work.Board
	Docs     pullDocs
	Settings *settings.Book
	Scanner  *binding.Scanner
	Bindings *binding.Index
	Desk     *launch.Desk
	Runs     *runbook.Runs
	Group    *fleet.Roster
	Reviews  *review.Engine    // removes a worktree group
	Watch    *gitwatch.Watcher // gets the actor of each removal of a worktree
	Cmds     proc.Runner
	ItemOf   func(repo string, r code.ChangeRequest) string
	Log      *slog.Logger
}

// Cleaner makes the cleanup lines of an item and runs them.
type Cleaner struct {
	o   Options
	git proc.Git

	mu    sync.Mutex
	busy  map[string]bool       // the items with a cleanup that runs
	mains map[string]bool       // the main checkouts that were seen: a branch stays listed after its worktree goes
	reads map[string]remoteRead // by main checkout and branch
}

func NewCleaner(o Options) *Cleaner {
	return &Cleaner{o: o, git: proc.NewGit(o.Cmds), busy: map[string]bool{}, mains: map[string]bool{}, reads: map[string]remoteRead{}}
}

// machine is one machine of the group. An offline machine has no sessions and no workspaces.
type machine struct {
	name     string
	offline  bool
	sessions []session.DaemonSession
	spaces   []session.DaemonWorkspace
}

// mainCheckout is what git tells of a main checkout: its base branch, its GitHub repo and its branches.
type mainCheckout struct {
	dir, base, repo string
	local           []localBranch
	remote          []string // the branches of origin of the last fetch
}

type localBranch struct {
	name         string
	merged, used bool // in the base branch; a worktree uses it
}

// scene is one read of the group.
type scene struct {
	self     string
	machines []machine
	folders  []binding.WorktreeInfo // the linked worktrees of this machine
	mains    []mainCheckout
}

// Lines gives what the item key left behind. It is empty when the item is not finished.
func (c *Cleaner) Lines(ctx context.Context, key string) ([]CleanupLine, error) {
	it, err := c.o.Board.Item(key)
	if err != nil || !c.o.Board.Finished(it) {
		return []CleanupLine{}, err
	}
	return c.lines(ctx, c.look(ctx), strings.ToUpper(it.Item.Key)), nil
}

// Pending gives the lines of each finished item that left something behind.
func (c *Cleaner) Pending(ctx context.Context) (map[string][]CleanupLine, error) {
	s := c.look(ctx)
	out := map[string][]CleanupLine{}
	for _, key := range c.candidates(s) {
		if !c.finished(key) {
			continue
		}
		if lines := c.lines(ctx, s, key); len(lines) > 0 {
			out[key] = lines
		}
	}
	return out, nil
}

// Machine is this machine.
func (c *Cleaner) Machine() string { return c.o.Group.Self().Machine }

// finished tells that the item key is loaded and closed, with all its sub-items.
func (c *Cleaner) finished(key string) bool {
	it, err := c.o.Board.Item(key)
	return err == nil && c.o.Board.Finished(it)
}

func (c *Cleaner) look(ctx context.Context) scene {
	s := scene{self: c.o.Group.Self().Machine, machines: c.machines(ctx)}
	for _, w := range c.o.Scanner.Worktrees(ctx, false, "").Worktrees {
		if _, err := os.Stat(w.Path); err == nil {
			s.folders = append(s.folders, w)
		}
	}
	for _, dir := range c.seen(ctx, s.folders) {
		s.mains = append(s.mains, c.readMain(ctx, dir))
	}
	return s
}

// machines reads the sessions and the workspaces of each machine of the group.
func (c *Cleaner) machines(ctx context.Context) []machine {
	all := c.o.Desk.All(ctx)
	out := make([]machine, len(all))
	var wg sync.WaitGroup
	for i, m := range all {
		out[i] = machine{name: m.Machine, offline: m.Offline, sessions: m.Sessions}
		if m.Offline {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, listWait)
			defer cancel()
			var page session.DaemonWorkspacesPage
			if err := c.o.Group.Call(ctx, m.Machine, methodGet, "/v1/workspaces", nil, &page); err != nil {
				out[i].offline = true
				return
			}
			out[i].spaces = page.Workspaces
		})
	}
	wg.Wait()
	return out
}

// seen gives the main checkouts of the worktrees and of the project folders, and the ones of earlier reads.
func (c *Cleaner) seen(ctx context.Context, folders []binding.WorktreeInfo) []string {
	var dirs []string
	for _, f := range folders {
		dirs = append(dirs, f.Path)
	}
	set := c.o.Settings.Now()
	projects, err := c.o.Board.Projects()
	if err != nil {
		c.o.Log.Warn("cleanup: no projects", "err", err) //nolint:sloglint // the line stays as it was
	}
	for _, p := range projects {
		if root := settings.Expand(set.Root(p.Summary.Ref.SettingsProject(p.Summary.Identifier))); root != "" {
			if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
				dirs = append(dirs, root)
			}
		}
	}
	var found []string
	for _, dir := range dirs {
		common, err := c.git.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err == nil && filepath.Base(common) == ".git" {
			found = append(found, filepath.Dir(common))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, dir := range found {
		c.mains[dir] = true
	}
	maps.DeleteFunc(c.mains, func(dir string, _ bool) bool {
		_, err := os.Stat(dir)
		return err != nil
	})
	return slices.Sorted(maps.Keys(c.mains))
}

func (c *Cleaner) readMain(ctx context.Context, dir string) mainCheckout {
	m := mainCheckout{dir: dir, base: c.git.Base(ctx, dir)}
	if url, err := c.git.Run(ctx, dir, "config", "--get", "remote.origin.url"); err == nil {
		m.repo, _ = gitremote.ParseRemote(url)
	}
	if m.base == "" {
		return m // no base: no branch is merged
	}
	merged, err := c.git.Run(ctx, dir, "branch", "--merged", m.base, "--format=%(refname:short)")
	if err != nil {
		return m
	}
	in := strings.Split(merged, "\n")
	all, err := c.git.Run(ctx, dir, "branch", "--format=%(refname:short)%09%(worktreepath)")
	if err != nil {
		return m
	}
	for line := range strings.Lines(all) {
		name, path, _ := strings.Cut(strings.TrimRight(line, "\n"), "\t")
		m.local = append(m.local, localBranch{name: name, merged: slices.Contains(in, name), used: path != ""})
	}
	remote, err := c.git.Run(ctx, dir, "for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes/origin")
	if err == nil {
		m.remote = strings.Fields(remote)
		m.remote = slices.DeleteFunc(m.remote, func(n string) bool { return n == "HEAD" })
	}
	return m
}

// checkout is what git tells of a folder now.
type checkout struct {
	main bool   // a main checkout, or not known
	risk string // why its work can get lost, "" when it is clean and merged
}

// checkout reads a worktree. The lines and the run use it.
func (c *Cleaner) checkout(ctx context.Context, dir string) checkout {
	dirs, err := c.git.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	own, common, _ := strings.Cut(dirs, "\n")
	if err != nil {
		return checkout{main: true, risk: "OverSire cannot read its git state."}
	}
	out := checkout{main: own == common}
	status, err := c.git.Run(ctx, dir, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	switch n := len(strings.Split(status, "\n")); {
	case err != nil:
		out.risk = "OverSire cannot read its git state."
	case status != "" && n == 1:
		out.risk = "1 file with changes."
	case status != "":
		out.risk = fmt.Sprintf("%d files with changes.", n)
	}
	if out.risk != "" {
		return out
	}
	base := c.git.Base(ctx, dir)
	if base == "" {
		out.risk = "OverSire finds no base branch."
		return out
	}
	ahead, err := c.git.Run(ctx, dir, "rev-list", "--count", base+"..HEAD")
	switch {
	case err != nil:
		out.risk = "OverSire cannot read its commits."
	case ahead == "1":
		out.risk = "1 commit not in " + base + "."
	case ahead != "0":
		out.risk = ahead + " commits not in " + base + "."
	}
	return out
}

var branchPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*-\d+)($|[/_-])`)

// branchKey gives the item key at the start of a branch name, or "".
func branchKey(name string) string {
	m := branchPattern.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return strings.ToUpper(m[1])
}

func inside(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// on tells if the session is in the workspace.
func on(s session.DaemonSession, w session.DaemonWorkspace) bool {
	return s.Workspace == w.ID || inside(s.Cwd, w.Path)
}

// liveOn tells if a session is live in the workspace.
func (m machine) liveOn(w session.DaemonWorkspace) bool {
	return slices.ContainsFunc(m.sessions, func(s session.DaemonSession) bool { return session.Live(s) && on(s, w) })
}

// startKey gives the item of the start key of a session, or "".
func startKey(s session.DaemonSession) string {
	k, _ := session.ItemOf(session.DaemonSession{Key: s.Key})
	return k
}

// pane gives the item of a terminal of a main workspace, from the start key of its session, else from a part of its
// title ("CAR-146 · claude"). live: an agent works in it.
func (m machine) pane(t session.DaemonTerminal) (key string, live bool) {
	if i := slices.IndexFunc(m.sessions, func(s session.DaemonSession) bool { return s.ID == t.Session }); t.Session != "" && i >= 0 {
		key, live = startKey(m.sessions[i]), session.Live(m.sessions[i])
	}
	for part := range strings.SplitSeq(t.Title, " · ") {
		if k, err := session.NormalKey(part); key == "" && err == nil {
			key = k
		}
	}
	return key, live
}

// folderKey gives the item of a folder of a machine: of its binding or its group folder, or "".
func (c *Cleaner) folderKey(machine, dir string) string {
	return c.o.Desk.KeyOf(session.DaemonSession{Machine: machine, Cwd: dir})
}

// folderIs tells if the folder is of the item: by its binding or group folder, else by its branch or name.
func (c *Cleaner) folderIs(key, machine, dir, branch, name string) bool {
	if k := c.folderKey(machine, dir); k != "" {
		return k == key
	}
	return branchKey(branch) == key || strings.EqualFold(name, key)
}

func (c *Cleaner) cardIs(key string, m machine, w session.DaemonWorkspace) bool {
	started := slices.ContainsFunc(m.sessions, func(s session.DaemonSession) bool { return on(s, w) && startKey(s) == key })
	return started || c.folderIs(key, m.name, w.Path, w.Branch, w.Name)
}

// candidates gives the items that something in the scene can be of.
func (c *Cleaner) candidates(s scene) []string {
	keys := map[string]bool{}
	for _, m := range s.machines {
		for _, w := range m.spaces {
			if w.Kind == session.KindMain {
				for _, t := range w.Terminals {
					k, _ := m.pane(t)
					keys[k] = true
				}
				continue
			}
			for _, sess := range m.sessions {
				if on(sess, w) {
					keys[startKey(sess)] = true
				}
			}
			name, _ := session.NormalKey(w.Name)
			keys[c.folderKey(m.name, w.Path)], keys[branchKey(w.Branch)], keys[name] = true, true, true
		}
	}
	for _, f := range s.folders {
		keys[c.folderKey(s.self, f.Path)], keys[branchKey(f.Branch)] = true, true
	}
	for _, m := range s.mains {
		for _, b := range m.local {
			keys[branchKey(b.name)] = true
		}
		for _, name := range m.remote {
			keys[branchKey(name)] = true
		}
	}
	delete(keys, "")
	return slices.Sorted(maps.Keys(keys))
}

// openLink gives an item that is linked to the folder of this machine and is not finished, or "".
func (c *Cleaner) openLink(key, dir string) string {
	keys := []string{key, c.folderKey(c.o.Group.Self().Machine, dir)}
	for _, b := range c.o.Bindings.Mine() {
		if inside(dir, b.Dir()) || inside(b.Dir(), dir) {
			keys = append(keys, b.Key)
			for _, sub := range c.o.Bindings.Children(b.Key) {
				keys = append(keys, sub.Key)
			}
		}
	}
	i := slices.IndexFunc(keys, func(k string) bool { return k != "" && !c.finished(k) })
	if i < 0 {
		return ""
	}
	return keys[i]
}

// openRun tells why the runs of the item stop a removal, or "". A run that is not known counts as open.
func (c *Cleaner) openRun(ctx context.Context, key string) string {
	run, ok, err := c.o.Runs.Of(ctx, key)
	switch {
	case err != nil:
		return err.Error()
	case ok && run.State.Open():
		return fmt.Sprintf("%s has an open run of %s.", key, run.Runbook.Name)
	}
	return ""
}

// keep tells why a worktree of this machine stays with no force, or "". run is the answer of openRun.
func (c *Cleaner) keep(key, dir string, git checkout, run string) string {
	if git.risk != "" {
		return git.risk
	}
	if k := c.openLink(key, dir); k != "" {
		return k + " is not finished."
	}
	return run
}

// itemLive tells if an agent of the item is live on a machine: a session of the item, or one in a card of the item.
func (c *Cleaner) itemLive(machines []machine, key string) bool {
	return slices.ContainsFunc(machines, func(m machine) bool {
		return slices.ContainsFunc(m.sessions, func(s session.DaemonSession) bool { return session.Live(s) && c.o.Desk.KeyOf(s) == key }) ||
			slices.ContainsFunc(m.spaces, func(w session.DaemonWorkspace) bool {
				return w.Kind != session.KindMain && m.liveOn(w) && c.cardIs(key, m, w)
			})
	})
}

func (c *Cleaner) lines(ctx context.Context, s scene, key string) []CleanupLine {
	out := []CleanupLine{}
	run := c.openRun(ctx, key)
	for _, m := range s.machines {
		out = append(out, c.paneLines(m, key)...)
	}
	cards := map[string]bool{} // the folders of this machine with a card
	for _, m := range s.machines {
		for _, w := range m.spaces {
			if m.name == s.self {
				cards[w.Path] = true
			}
			if w.Kind != session.KindMain && c.cardIs(key, m, w) {
				out = append(out, c.cardLine(ctx, s.self, m, w, key, run))
			}
		}
	}
	out = append(out, c.groupLines(ctx, s, cards, key, run)...)
	return append(out, c.branchLines(ctx, s, key, run)...)
}

func (c *Cleaner) paneLines(m machine, key string) []CleanupLine {
	var out []CleanupLine
	for _, w := range m.spaces {
		if w.Kind != session.KindMain {
			continue
		}
		for _, t := range w.Terminals {
			k, live := m.pane(t)
			if t.Orphaned || k != key {
				continue
			}
			detail := "A pane of the item in the main workspace. OverSire closes the pane."
			if live {
				detail = "An agent of the item is live in this pane."
			}
			out = append(out, CleanupLine{ID: "pane|" + t.ID, Kind: CleanupPane, Title: fmt.Sprintf("Orca pane %q", t.Title),
				Detail: detail, Safe: !live, Removable: !live, Machine: m.name, Workspace: w.ID, Folder: w.Path})
		}
	}
	return out
}

func (c *Cleaner) cardLine(ctx context.Context, self string, m machine, w session.DaemonWorkspace, key, run string) CleanupLine {
	line := CleanupLine{Machine: m.name, Workspace: w.ID, Folder: w.Path}
	switch {
	case m.liveOn(w):
		line.ID, line.Kind = "session|"+w.ID, CleanupSession
		line.Title, line.Detail = "Agent session in "+w.Name+" is live", "OverSire does not remove a worktree with a live agent."
	case w.Kind == session.KindFolder:
		line.ID, line.Kind = "card|"+w.ID, CleanupCard
		line.Title = fmt.Sprintf("Orca card %q", w.Name)
		line.Detail = "Folder workspace on " + w.Repo + ". OverSire closes the card and keeps the folder."
		line.Safe, line.Removable = true, true
	default:
		line.ID, line.Kind, line.Title = "worktree|"+w.ID, CleanupWorktree, "Orca worktree "+w.Name
		if w.Runtime != agent.RuntimeOrca {
			line.Title = "Worktree " + w.Name
		}
		line.Detail = strings.Join(slices.DeleteFunc([]string{w.Repo, w.Branch}, func(x string) bool { return x == "" }), " · ") + ". "
		if m.name != self {
			line.Removable = true
			line.Detail += "On " + m.name + ". OverSire cannot read its changes from here."
			break
		}
		git := c.checkout(ctx, w.Path)
		why := c.keep(key, w.Path, git, run)
		line.Safe, line.Removable = why == "" && !git.main, !git.main
		if why == "" {
			why = "Merged · clean · no live agent"
		}
		line.Detail += why
	}
	return line
}

// groupLines gives one line for each worktree group .wt/<task>/ of this machine with worktrees that no card owns.
func (c *Cleaner) groupLines(ctx context.Context, s scene, cards map[string]bool, key, run string) []CleanupLine {
	groups := map[string][]string{}
	for _, f := range s.folders {
		parent := filepath.Dir(f.Path)
		if !cards[f.Path] && filepath.Base(filepath.Dir(parent)) == ".wt" && c.folderIs(key, s.self, f.Path, f.Branch, "") {
			groups[parent] = append(groups[parent], f.Path)
		}
	}
	var out []CleanupLine
	for _, dir := range slices.Sorted(maps.Keys(groups)) {
		paths := slices.Sorted(slices.Values(groups[dir]))
		var names, risks []string
		for _, p := range paths {
			names = append(names, filepath.Base(p))
			if why := c.keep(key, p, c.checkout(ctx, p), run); why != "" {
				risks = append(risks, filepath.Base(p)+": "+why)
			}
		}
		live := slices.ContainsFunc(s.machines, func(m machine) bool {
			return m.name == s.self && m.liveOn(session.DaemonWorkspace{ID: dir, Path: dir})
		})
		detail := fmt.Sprintf("%d repos (%s). ", len(names), strings.Join(names, ", "))
		if len(names) == 1 {
			detail = "1 repo (" + names[0] + "). "
		}
		switch {
		case live:
			detail += "An agent of the item is live."
		case len(risks) > 0:
			detail += strings.Join(risks, " ")
		default:
			detail += "Merged, no changes."
		}
		out = append(out, CleanupLine{ID: "group|" + dir, Kind: CleanupGroup, Title: "Worktree group .wt/" + filepath.Base(dir) + "/",
			Detail: detail, Safe: !live && len(risks) == 0, Removable: true, Machine: s.self, Folder: dir})
	}
	return out
}

// ours tells if the branch is a branch of the item that a cleanup can delete.
func (c *Cleaner) ours(key, name, base string) bool {
	if name == "" || name == base || name == "main" || name == "develop" {
		return false
	}
	b, ok := c.o.Bindings.Get(key)
	return branchKey(name) == key || ok && b.Branch == name
}

// branchList collects the branch lines of one item. An open pull request gets one line.
type branchList struct {
	self    string
	blocked string // why no branch of the item is safe now, or ""
	flagged map[string]bool
	lines   []CleanupLine
}

func (b *branchList) open(repo string, p code.ChangeRequest) {
	id := fmt.Sprintf("pr|%s#%d", repo, p.Number)
	if !b.flagged[id] {
		b.flagged[id] = true
		b.lines = append(b.lines, CleanupLine{ID: id, Kind: CleanupPR, Title: fmt.Sprintf("PR #%d is still open", p.Number),
			Detail: repo + " · OverSire does not close a PR.", URL: p.URL})
	}
}

// local adds the line of a merged local branch of m.
func (b *branchList) local(m mainCheckout, name string) {
	detail := filepath.Base(m.dir) + " · merged into " + m.base + "."
	if b.blocked != "" {
		detail += " " + b.blocked
	}
	b.lines = append(b.lines, CleanupLine{ID: "branch|" + m.dir + "|" + name, Kind: CleanupLocalBranch,
		Title: "Local branch " + name, Detail: detail, Safe: b.blocked == "", Removable: true, Machine: b.self, Folder: m.dir})
}

// remote adds the line of a branch of origin with a merged pull request. It can go only when its tip is the head that
// was merged.
func (b *branchList) remote(m mainCheckout, name string, read remoteRead) {
	line := CleanupLine{ID: "remote|" + m.repo + "|" + name, Kind: CleanupRemoteBranch, Title: "Remote branch " + name,
		Detail: fmt.Sprintf("%s · PR #%d is merged.", m.repo, read.merged.Number), Machine: b.self, Folder: m.dir}
	if read.tip != read.merged.HeadSHA {
		line.Detail = fmt.Sprintf("%s · it has a commit after the merge of PR #%d.", m.repo, read.merged.Number)
	} else {
		line.Safe, line.Removable = b.blocked == "", true
		if b.blocked != "" {
			line.Detail += " " + b.blocked
		}
	}
	b.lines = append(b.lines, line)
}

// branchLines gives the local branches, the branches on GitHub and the open pull requests of the item.
func (c *Cleaner) branchLines(ctx context.Context, s scene, key, run string) []CleanupLine {
	b := branchList{self: s.self, blocked: run, flagged: map[string]bool{}}
	if c.itemLive(s.machines, key) {
		b.blocked = "An agent of the item is live."
	}
	for _, m := range s.mains {
		for _, l := range m.local {
			if l.merged && !l.used && c.ours(key, l.name, m.base) {
				b.local(m, l.name)
			}
		}
		c.originLines(ctx, &b, m, key)
	}
	c.trackedPulls(&b, key)
	return b.lines
}

// originLines adds the lines of the branches of origin of m that are of the item.
func (c *Cleaner) originLines(ctx context.Context, b *branchList, m mainCheckout, key string) {
	if m.repo == "" {
		return
	}
	for _, name := range m.remote {
		if !c.ours(key, name, m.base) {
			continue
		}
		read := c.remoteBranch(ctx, m.dir, m.repo, name, false)
		switch {
		case read.err != nil:
			c.o.Log.Debug("cleanup: no read of a branch", "repo", m.repo, "branch", name, "err", read.err) //nolint:sloglint // the line stays as it was
		case read.open != nil:
			b.open(m.repo, *read.open)
		case read.merged != nil && read.tip != "":
			b.remote(m, name, read)
		}
	}
}

// trackedPulls adds the open pull requests of the item in the tracked repos.
func (c *Cleaner) trackedPulls(b *branchList, key string) {
	for _, repo := range c.o.Docs.TrackedRepos(c.o.Board.Options().Settings.Now()) {
		list, _ := c.o.Docs.Changes(repo)
		for _, p := range list {
			if p.State == "OPEN" && c.o.ItemOf(repo, p) == key {
				b.open(repo, p)
			}
		}
	}
}

// remoteRead is what the code host and origin tell of one branch.
type remoteRead struct {
	at           time.Time
	open, merged *code.ChangeRequest
	tip          string // the head commit of the branch on origin now, "" when the branch is gone
	err          error
}

// remoteBranch reads the pull requests and the tip of a branch. With fresh false a read of the last 10 minutes does.
func (c *Cleaner) remoteBranch(ctx context.Context, main, repo, name string, fresh bool) remoteRead {
	id := main + "|" + name
	c.mu.Lock()
	read, ok := c.reads[id]
	c.mu.Unlock()
	if ok && !fresh && time.Since(read.at) < pullsTTL {
		return read
	}
	read = remoteRead{at: time.Now()}
	host, branches, err := c.host(ctx, repo)
	if err != nil {
		return remoteRead{err: err}
	}
	list, err := branches.ChangesOfBranch(ctx, host.RepoRef(repo), name)
	if err != nil {
		return remoteRead{err: err}
	}
	for _, p := range list { // newest first
		switch {
		case p.State == "OPEN" && read.open == nil:
			read.open = &p
		case p.State == "MERGED" && read.merged == nil:
			read.merged = &p
		}
	}
	if read.merged != nil {
		ref, err := c.git.Run(ctx, main, "ls-remote", "--heads", "origin", "refs/heads/"+name)
		if err != nil {
			return remoteRead{err: err}
		}
		read.tip, _, _ = strings.Cut(ref, "\t")
	}
	c.mu.Lock()
	c.reads[id] = read
	c.mu.Unlock()
	return read
}

func (c *Cleaner) host(ctx context.Context, repo string) (code.CodeHost, code.BranchDeleter, error) {
	owner, _, _ := strings.Cut(repo, "/")
	host, err := work.Adapter[code.CodeHost](ctx, c.o.Board, vendors.AccountID{Provider: "github", ID: owner})
	if err != nil {
		return nil, nil, err
	}
	branches, ok := host.(code.BranchDeleter)
	if !ok {
		return nil, nil, fmt.Errorf("The code host of %s cannot delete branches.", repo) //nolint:staticcheck // a person reads the text
	}
	return host, branches, nil
}
