// Package planner collects the news of the home for the Planner: the files that the agents changed, and the code
// areas of the repos (OVERSIRE-1289). It writes home store records. The state sync sends them to the cloud.
package planner

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

const (
	pathsEvery = 2 * time.Minute
	areasEvery = 24 * time.Hour
	gitWait    = 30 * time.Second
)

var moduleLine = regexp.MustCompile(`(?m)^module\s+(\S+)`)

// Options are the parts of Signals. All fields are necessary.
type Options struct {
	Sessions *session.Book
	Board    *work.Board
	Settings *settings.Book // the local folders of the projects
	Bindings *binding.Index // the worktree group of an item
	Git      proc.Git
	Paths    fleet.Collection[session.ChangedPaths]
	Areas    fleet.Collection[Candidate]
	CanPlan  func() bool // a cloud account with the Planner (vendors.Cloud.CanPlan)
	Owns     func() bool // this daemon owns the automatic work
	Now      func() time.Time
	Log      *slog.Logger
}

// Signals collects the two kinds of news.
type Signals struct {
	o Options

	mu      sync.Mutex
	scanned map[string]time.Time // the last scan by project store key
}

func NewSignals(o Options) *Signals { return &Signals{o: o, scanned: map[string]time.Time{}} }

// Run sends the changed paths each 2 minutes, and reads the areas of each project one time a day. It does nothing
// without a cloud account.
func (s *Signals) Run(ctx context.Context) error {
	t := time.NewTicker(pathsEvery)
	defer t.Stop()
	for {
		if s.o.Owns() && s.o.CanPlan() {
			s.sendPaths(ctx)
			s.scanDue(ctx)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Actions gives the entries of the table.
func (s *Signals) Actions() []app.Action {
	return []app.Action{{ID: "area.scan", Title: "Scan imports", Kind: app.ActionChange, Command: "area scan",
		Help: "Reads the imports of the repository of a project and proposes code areas to the Planner. With no project, " +
			"it reads each project with a local folder. Only paths leave the machine. It needs a cloud account.",
		Args: []app.ActionArg{{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE."}},
		Run:  s.runScan}}
}

func (s *Signals) runScan(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if !s.o.CanPlan() {
		return app.Answer{}, app.NotAllowed("The Planner needs a cloud account. Run oversire cloud login on the home machine.")
	}
	names := []string{in.Project}
	if in.Project == "" {
		names = slices.Sorted(maps.Keys(s.repos()))
	}
	if len(names) == 0 {
		return app.Answer{}, app.NotAllowed("No loaded project has a local git repository.")
	}
	total := 0
	for _, name := range names {
		n, err := s.Scan(ctx, name)
		if err != nil {
			return app.Answer{}, err
		}
		total += n
	}
	what := " of " + in.Project
	if in.Project == "" {
		what = fmt.Sprintf(". Projects: %d", len(names))
	}
	return app.Answer{Summary: fmt.Sprintf("Read the imports%s. Area candidates: %d.", what, total),
		Data: map[string]any{"candidates": total}}, nil
}

// Scan reads the imports of one project now and writes its area candidates. It gives the number of candidates.
func (s *Signals) Scan(ctx context.Context, project string) (int, error) {
	p, err := s.o.Board.Project(project)
	if err != nil {
		return 0, err
	}
	key, dir := p.Summary.Ref.StoreKey(), s.root(p)
	if !isRepo(dir) {
		return 0, app.NotAllowed("%s has no local git repository. Set the workspace root of the project.", p.Summary.Identifier)
	}
	s.mu.Lock()
	// The time is set before git reads, so that a failure that stays gives one warning each day, not one each 2 minutes.
	s.scanned[key] = s.now()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, gitWait)
	defer cancel()
	list, err := s.o.Git.Run(ctx, dir, "ls-files", "-z")
	if err != nil {
		return 0, err
	}
	files := map[string][]byte{}
	for _, name := range sources(strings.Split(list, "\x00")) {
		if b, err := head(filepath.Join(dir, filepath.FromSlash(name))); err == nil {
			files[name] = b
		}
	}
	module := ""
	if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
		if m := moduleLine.FindSubmatch(b); m != nil {
			module = string(m[1])
		}
	}
	c := Areas(files, module)
	c.Project, c.At = key, s.now()
	if !s.o.Owns() {
		return 0, app.NotAllowed("This daemon does not run the automatic work now.")
	}
	return len(c.Hubs) + len(c.Clusters), s.o.Areas.Put(key, c)
}

func head(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, headBytes))
}

// root gives the local folder of a project, or "".
func (s *Signals) root(p work.Snap) string {
	set := s.o.Settings.Now()
	return settings.Expand(cmp.Or(set.Projects.Orca.Roots[p.Summary.Ref.StoreKey()], set.Project(p.Summary.Identifier).OrcaRoot))
}

// repos gives the loaded projects whose local folder is a git checkout, by store key.
func (s *Signals) repos() map[string]work.Snap {
	set := s.o.Settings.Now()
	out := map[string]work.Snap{}
	// A folder is set by store key or by identifier.
	for _, name := range slices.AppendSeq(slices.Collect(maps.Keys(set.Projects.Orca.Roots)), maps.Keys(set.Projects.Settings)) {
		if p, err := s.o.Board.Project(name); err == nil && isRepo(s.root(p)) {
			out[p.Summary.Ref.StoreKey()] = p
		}
	}
	return out
}

// scanDue reads each project whose last scan is a day old.
func (s *Signals) scanDue(ctx context.Context) {
	for _, key := range slices.Sorted(maps.Keys(s.repos())) {
		s.mu.Lock()
		at, done := s.scanned[key]
		s.mu.Unlock()
		if done && s.now().Sub(at) < areasEvery {
			continue
		}
		if _, err := s.Scan(ctx, key); err != nil && ctx.Err() == nil {
			s.o.Log.Warn("planner: scan the imports", "project", key, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
}

// sendPaths writes the changed paths of each item that a session of this machine works on, when the list is new.
func (s *Signals) sendPaths(ctx context.Context) {
	bound := map[string]string{}
	for _, b := range s.o.Bindings.Mine() {
		bound[b.Key] = b.Dir()
	}
	dirs := map[string][]string{} // by item key
	for _, x := range s.o.Sessions.All() {
		switch x.State {
		case session.PhaseStarting, session.PhaseWorking, session.PhaseWaiting:
			if key, ok := session.ItemOf(x); ok {
				// An agent in the main workspace works in the group of its item.
				dirs[key] = append(dirs[key], checkouts(cmp.Or(bound[key], x.Cwd))...)
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(dirs)) {
		item, err := s.o.Board.Item(key)
		if err != nil || len(dirs[key]) == 0 {
			continue
		}
		slices.Sort(dirs[key])
		paths, err := s.changed(ctx, slices.Compact(dirs[key]))
		if err != nil {
			s.o.Log.Debug("planner: changed paths", "item", key, "err", err) //nolint:sloglint // the line stays as it was
			continue
		}
		p := session.NewItemPaths(item.Ref(), paths, s.now())
		if old, ok, err := s.o.Paths.Get(p.ID); ok && err == nil && slices.Equal(old.Paths, p.Paths) || !s.o.Owns() {
			continue
		}
		if err := s.o.Paths.Put(p.ID, p); err != nil {
			s.o.Log.Warn("planner: write the changed paths", "item", key, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
}

// changed gives the paths that the checkouts changed since each left the HEAD of its main checkout.
func (s *Signals) changed(ctx context.Context, dirs []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitWait)
	defer cancel()
	var out []string
	for _, dir := range dirs {
		list, err := s.o.Git.Run(ctx, dir, "worktree", "list", "--porcelain")
		if err != nil {
			return nil, err
		}
		// The first entry is the main checkout.
		main, _, _ := strings.Cut(strings.TrimPrefix(list, "worktree "), "\n")
		paths, err := s.o.Git.Changed(ctx, main, dir)
		if err != nil {
			return nil, err
		}
		out = append(out, paths...)
	}
	return out, nil
}

// checkouts gives the git checkouts of the folder of a session: the folder, or each repo of its worktree group.
func checkouts(folder string) []string {
	dirs := []string{folder}
	if root, name, ok := session.GroupOf(folder); ok {
		group := filepath.Join(root, ".wt", name)
		dirs = []string{group}
		entries, _ := os.ReadDir(group)
		for _, e := range entries {
			// A symlink points at a main checkout.
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(group, e.Name()))
			}
		}
	}
	return slices.DeleteFunc(dirs, func(d string) bool { return !isRepo(d) })
}

func isRepo(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// now has no fraction of a second: the app reads none.
func (s *Signals) now() time.Time { return s.o.Now().UTC().Truncate(time.Second) }
