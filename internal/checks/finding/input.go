package finding

import (
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks/ci"
)

// BookInput reads the CI history of the book. The other parts of the input are optional.
type BookInput struct {
	Book      *ci.Book
	Ledger    LedgerView
	Workflows WorkflowFacts
	// Machines gives the facts of the machines. nil: none.
	Machines func(ctx context.Context) []MachineFacts
}

// Input gives the runs of the last 30 days with their jobs.
func (b BookInput) Input(ctx context.Context, now time.Time) (Input, error) {
	runs, err := b.Book.History(ci.HistoryQuery{Since: now.AddDate(0, 0, -WindowDays), WithJobs: true})
	if err != nil {
		return Input{}, err
	}
	in := Input{Now: now, Days: WindowDays, Runs: runs, Ledger: b.Ledger, Workflows: b.Workflows, Covered: map[string]time.Time{}}
	if in.Ledger == nil {
		in.Ledger = NoLedger{}
	}
	for _, r := range runs {
		if _, ok := in.Covered[r.Repo]; ok {
			continue
		}
		if since, ok := b.Book.Covered(r.Repo); ok {
			in.Covered[r.Repo] = since
		}
	}
	if b.Machines != nil {
		in.Machines = b.Machines(ctx)
	}
	return in, nil
}

// Git is the git runner (proc.Git).
type Git interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

// GitWorkflows reads a workflow file from the default branch of a local checkout.
type GitWorkflows struct {
	git   Git
	roots func(ctx context.Context) []string
	ctx   context.Context //nolint:containedctx // the reads of one run stop with it: WorkflowFacts.File has no context
	mu    sync.Mutex
	// dirs caches the checkout of each repo.
	dirs map[string]string
}

func NewGitWorkflows(git Git, roots func(ctx context.Context) []string) *GitWorkflows {
	return &GitWorkflows{git: git, roots: roots, ctx: context.Background(), dirs: map[string]string{}}
}

// Bind gives a copy of the facts that stops with ctx.
func (g *GitWorkflows) Bind(ctx context.Context) WorkflowFacts {
	return &GitWorkflows{git: g.git, roots: g.roots, ctx: ctx, dirs: map[string]string{}}
}

var remoteRepo = regexp.MustCompile(`[:/]([^/:]+/[^/]+?)(?:\.git)?/?$`)

func (g *GitWorkflows) dir(repo string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d, ok := g.dirs[repo]; ok {
		return d
	}
	var found string
	for _, root := range g.roots(g.ctx) {
		url, err := g.git.Run(g.ctx, root, "remote", "get-url", "origin")
		if m := remoteRepo.FindStringSubmatch(strings.TrimSpace(url)); err == nil && m != nil && strings.EqualFold(m[1], repo) {
			found = root
			break
		}
	}
	g.dirs[repo] = found
	return found
}

// File gives the file of origin/HEAD, else of origin/main or origin/master.
func (g *GitWorkflows) File(repo, path string) (string, bool) {
	dir := g.dir(repo)
	if dir == "" || path == "" || g.ctx.Err() != nil {
		return "", false
	}
	for _, ref := range []string{"origin/HEAD", "origin/main", "origin/master"} {
		if text, err := g.git.Run(g.ctx, dir, "show", ref+":"+path); err == nil {
			return text, true
		}
	}
	return "", false
}

// isBuildDir tells if a build writes the folder of this name.
func isBuildDir(name string) bool {
	switch name {
	case ".build", "node_modules", "target", "dist", "build", "DerivedData":
		return true
	}
	return false
}

// Exec runs one child process (proc.Local).
type Exec interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// LocalMachine reads the facts of this machine.
type LocalMachine struct {
	Machine string
	Home    string
	// Syncthing is the path of config.xml. Empty: the default of the OS.
	Syncthing string
	// Exec runs mdutil to ask Spotlight. nil: the machine has no Spotlight.
	Exec Exec
	// Roots are the folders with the checkouts.
	Roots func(ctx context.Context) []string
}

// Facts gives the facts of the machine.
func (m LocalMachine) Facts(ctx context.Context) []MachineFacts {
	f := MachineFacts{Machine: m.Machine, Synced: m.synced()}
	var roots []string
	if m.Roots != nil {
		roots = m.Roots(ctx)
	}
	for _, root := range roots {
		f.BuildDirs = append(f.BuildDirs, findBuildDirs(root, 2)...)
		if m.indexed(ctx, root) {
			f.Indexed = append(f.Indexed, root)
		}
	}
	if len(f.BuildDirs) == 0 {
		return nil
	}
	return []MachineFacts{f}
}

func (m LocalMachine) indexed(ctx context.Context, dir string) bool {
	if m.Exec == nil {
		return false
	}
	out, _, err := m.Exec.Run(ctx, "mdutil", []string{"-s", dir}, nil)
	return err == nil && strings.Contains(string(out), "Indexing enabled")
}

func (m LocalMachine) synced() []string {
	p := m.Syncthing
	if p == "" {
		for _, c := range []string{"Library/Application Support/Syncthing/config.xml", ".local/state/syncthing/config.xml", ".config/syncthing/config.xml"} {
			if _, err := os.Stat(filepath.Join(m.Home, c)); err == nil {
				p = filepath.Join(m.Home, c)
				break
			}
		}
	}
	b, err := os.ReadFile(p)
	if p == "" || err != nil {
		return nil
	}
	var cfg struct {
		Folders []struct {
			Path string `xml:"path,attr"`
		} `xml:"folder"`
	}
	if xml.Unmarshal(b, &cfg) != nil {
		return nil
	}
	var out []string
	for _, f := range cfg.Folders {
		if f.Path == "" {
			continue
		}
		if strings.HasPrefix(f.Path, "~") {
			f.Path = filepath.Join(m.Home, f.Path[1:])
		}
		out = append(out, filepath.Clean(f.Path))
	}
	return out
}

// findBuildDirs lists the build folders of a checkout. It does not enter a build folder.
func findBuildDirs(root string, depth int) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, e.Name())
		switch {
		case isBuildDir(e.Name()):
			out = append(out, p)
		case depth > 0 && !strings.HasPrefix(e.Name(), "."):
			out = append(out, findBuildDirs(p, depth-1)...)
		}
	}
	return out
}
