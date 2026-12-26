package verify

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/gitremote"
)

const wrapperEvery = 10 * time.Minute

// Wrappers is the local copy of the test scripts of the repos on this machine, by common git folder.
type Wrappers struct {
	Dirs map[string]WrapperRepo `json:"dirs"`
}

// WrapperRepo lists the test scripts of one repo as slash paths from the repo root.
type WrapperRepo struct {
	Repo  string   `json:"repo"`
	Paths []string `json:"paths"`
}

// WrappersPath gives the file of the local copy in the data folder.
func WrappersPath(data string) string { return filepath.Join(data, "verify-wrappers.json") }

// LoadWrappers reads the file. A missing or bad file gives an empty value.
func LoadWrappers(path string) Wrappers {
	var w Wrappers
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &w) != nil {
		return Wrappers{}
	}
	return w
}

// For gives the test scripts of the repo with this common git folder.
func (w Wrappers) For(commonDir string) []string { return w.Dirs[commonDir].Paths }

// gitRoot walks up from dir to the first .git. It gives the root and the common git folder of the repo.
// It reads files only and runs no git process.
func gitRoot(dir string) (root, common string, ok bool) {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		g := filepath.Join(d, ".git")
		if st, err := os.Stat(g); err == nil {
			if st.IsDir() {
				return d, g, true
			}
			b, err := os.ReadFile(g)
			if err != nil {
				return "", "", false
			}
			x, found := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
			if !found {
				return "", "", false
			}
			x = strings.TrimSpace(x)
			if !filepath.IsAbs(x) {
				x = filepath.Join(d, x)
			}
			if c, err := os.ReadFile(filepath.Join(x, "commondir")); err == nil {
				x = filepath.Join(x, strings.TrimSpace(string(c)))
			}
			return d, filepath.Clean(x), true
		}
		if d == filepath.Dir(d) {
			return "", "", false
		}
	}
}

// realDir makes dir absolute and resolves its symlinks.
func realDir(dir string) (string, bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	real, err := filepath.EvalSymlinks(abs)
	return real, err == nil
}

// WrapperSync keeps the local copy of the test scripts of the repos of this machine.
type WrapperSync struct {
	git  Git
	path string
	log  *slog.Logger
	poke chan struct{}
	cur  Wrappers
}

func NewWrapperSync(git Git, path string, log *slog.Logger) *WrapperSync {
	if log == nil {
		log = slog.Default()
	}
	return &WrapperSync{git: git, path: path, log: log, poke: make(chan struct{}, 1), cur: LoadWrappers(path)}
}

// Poke makes Run check all repos now, for example after a change of the settings.
func (s *WrapperSync) Poke() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

// Run reads the settings of each repo at the start, each 10 min and after Poke.
// gitDirs gives the common git folders. An error of home keeps the old entry of that folder.
func (s *WrapperSync) Run(ctx context.Context, gitDirs func() []string, settings func(ctx context.Context, repo string) (checks.VerifyRepoSettings, error)) error {
	t := time.NewTimer(time.Minute) // the git watcher scans first
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-s.poke:
		}
		s.check(ctx, gitDirs(), settings)
		t.Reset(wrapperEvery)
	}
}

func (s *WrapperSync) check(ctx context.Context, dirs []string, settings func(ctx context.Context, repo string) (checks.VerifyRepoSettings, error)) {
	next := Wrappers{Dirs: map[string]WrapperRepo{}}
	for _, d := range dirs {
		key, ok := realDir(d)
		if !ok {
			continue
		}
		remote, err := s.git.Run(ctx, d, nil, "remote", "get-url", "origin")
		if err != nil {
			continue
		}
		repo, ok := gitremote.ParseRemote(remote)
		if !ok {
			continue
		}
		set, err := settings(ctx, repo)
		if err != nil {
			if old, ok := s.cur.Dirs[key]; ok {
				next.Dirs[key] = old
			}
			continue
		}
		if len(set.Wrappers) > 0 {
			next.Dirs[key] = WrapperRepo{Repo: repo, Paths: slices.Clone(set.Wrappers)}
		}
	}
	if reflect.DeepEqual(next.Dirs, s.cur.Dirs) || len(next.Dirs) == 0 && len(s.cur.Dirs) == 0 {
		return
	}
	if err := config.WriteJSON(s.path, next); err != nil {
		s.log.WarnContext(ctx, "verify: cannot write the test scripts", "err", err)
		return
	}
	s.cur = next
}
