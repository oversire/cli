package binding

import (
	"context"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/gitwatch"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Lister gives the linked git worktrees of the machine. *gitwatch.Watcher is the real one.
type Lister interface{ Worktrees() []gitwatch.Worktree }

// Git runs git in a folder. review.Git is the real one.
type Git interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

// Sessions gives the live sessions. *sessions.Book is the real one.
type Sessions interface{ All() []wire.DaemonSession }

const (
	scanTTL      = 30 * time.Second
	scanParallel = 8
	gitLimit     = 10 * time.Second
	refreshLimit = 60 * time.Second
)

var (
	textKey = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-\d+\b`)
	nameKey = regexp.MustCompile(`(?i)\b[a-z][a-z0-9_]*-\d+\b`)
)

// Scanner reads the state of each linked worktree for GET /v1/worktrees. It serves the last read, and reads again in the background after 30 s.
type Scanner struct {
	list     Lister
	git      Git
	sessions Sessions
	clock    func() time.Time

	mu         sync.Mutex
	page       wire.WorktreesPage
	refreshing chan struct{} // closed when the running refresh is done; nil when none runs
}

func NewScanner(list Lister, git Git, sessions Sessions, clock func() time.Time) *Scanner {
	return &Scanner{list: list, git: git, sessions: sessions, clock: clock}
}

// Worktrees gives the worktrees. changed drops the clean ones. dir keeps only the worktrees in that folder.
func (s *Scanner) Worktrees(ctx context.Context, changed bool, dir string) wire.WorktreesPage {
	page := s.read(ctx)
	out := wire.WorktreesPage{Worktrees: []wire.WorktreeInfo{}, At: page.At}
	dir = filepath.Clean(dir)
	for _, w := range page.Worktrees {
		if changed && w.Uncommitted == 0 && w.Ahead == 0 {
			continue
		}
		if dir != "." && w.Path != dir && !strings.HasPrefix(w.Path, dir+string(filepath.Separator)) {
			continue
		}
		out.Worktrees = append(out.Worktrees, w)
	}
	return out
}

// read gives the last page at once, old or not. An old page starts one refresh in the background.
// Only the first read, with no page, waits for the refresh.
func (s *Scanner) read(ctx context.Context) wire.WorktreesPage {
	s.mu.Lock()
	page := s.page
	have := !page.At.IsZero()
	if have && s.clock().Sub(page.At) < scanTTL {
		s.mu.Unlock()
		return page
	}
	done := s.refreshing
	if done == nil {
		done = make(chan struct{})
		s.refreshing = done
		go s.refresh(done)
	}
	s.mu.Unlock()
	if have {
		return page
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.page
}

// refresh reads each worktree and keeps the page. A worktree that fails keeps its last info.
func (s *Scanner) refresh(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), refreshLimit)
	defer cancel()
	start := s.clock()
	s.mu.Lock()
	prev := map[string]wire.WorktreeInfo{}
	for _, w := range s.page.Worktrees {
		prev[w.Path] = w
	}
	s.mu.Unlock()

	live := s.sessions.All()
	wts := s.list.Worktrees()
	infos := make([]*wire.WorktreeInfo, len(wts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, scanParallel)
	for i, wt := range wts {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			info, err := s.info(ctx, wt)
			if err != nil {
				old, ok := prev[wt.Path]
				if !ok {
					return
				}
				info = old
			}
			info.Session, info.Guess = guess(wt, live)
			infos[i] = &info
		}()
	}
	wg.Wait()

	page := wire.WorktreesPage{Worktrees: []wire.WorktreeInfo{}, At: start}
	for _, info := range infos {
		if info != nil {
			page.Worktrees = append(page.Worktrees, *info)
		}
	}
	s.mu.Lock()
	s.page = page
	s.refreshing = nil
	s.mu.Unlock()
	close(done)
}

// info runs git for one worktree. --no-optional-locks keeps the scan from writing the index of an agent.
func (s *Scanner) info(ctx context.Context, wt gitwatch.Worktree) (wire.WorktreeInfo, error) {
	info := wire.WorktreeInfo{Path: wt.Path, Repo: wt.Repo, Branch: wt.Branch, Base: wt.Base}
	git := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, gitLimit)
		defer cancel()
		return s.git.Run(ctx, wt.Path, args...)
	}
	status, err := git("--no-optional-locks", "status", "--porcelain")
	if err != nil {
		return info, err
	}
	if status != "" {
		info.Uncommitted = strings.Count(status, "\n") + 1
	}
	if wt.Base != "" {
		n, err := git("rev-list", "--count", wt.Base+"..HEAD")
		if err != nil {
			return info, err
		}
		info.Ahead, _ = strconv.Atoi(strings.TrimSpace(n))
	}
	return info, nil
}

// guess gives the session in the worktree and the likely item: the session key or prompt, then the path, then the branch.
func guess(wt gitwatch.Worktree, live []wire.DaemonSession) (string, *wire.WorktreeGuess) {
	session := ""
	for _, ss := range live {
		if ss.Cwd != wt.Path && !strings.HasPrefix(ss.Cwd, wt.Path+string(filepath.Separator)) {
			continue
		}
		if session == "" {
			session = ss.ID
		}
		if k := textKey.FindString(ss.Key); k != "" {
			return ss.ID, &wire.WorktreeGuess{Key: k, From: "prompt"}
		}
		if keys := slices.Compact(slices.Sorted(slices.Values(textKey.FindAllString(ss.Prompt, -1)))); len(keys) == 1 {
			return ss.ID, &wire.WorktreeGuess{Key: keys[0], From: "prompt"}
		}
	}
	// Only the last two parts of the path: a parent folder such as /tmp/claude-501 names no item.
	if k := nameKey.FindString(filepath.Base(filepath.Dir(wt.Path)) + "/" + filepath.Base(wt.Path)); k != "" {
		return session, &wire.WorktreeGuess{Key: strings.ToUpper(k), From: "cwd"}
	}
	if k := nameKey.FindString(wt.Branch); k != "" {
		return session, &wire.WorktreeGuess{Key: strings.ToUpper(k), From: "branch"}
	}
	return session, nil
}

// Routes gives GET /v1/worktrees.
func (s *Scanner) Routes() []server.Route {
	return []server.Route{{Pattern: "GET /v1/worktrees", Access: server.Member, Handle: s.serve}}
}

func (s *Scanner) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dir := q.Get("dir")
	if dir != "" && !filepath.IsAbs(dir) {
		server.WriteError(w, http.StatusBadRequest, "The dir must be an absolute path.")
		return
	}
	server.WriteJSON(w, http.StatusOK, s.Worktrees(r.Context(), q.Get("changed") == "1", dir))
}
