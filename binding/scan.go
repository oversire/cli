package binding

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Lister gives the linked git worktrees of the machine. *gitwatch.Watcher is the real one.
type Lister interface{ Worktrees() []gitwatch.Worktree }

// Git runs git in a folder. proc.Git is the real one.
type Git interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

// Sessions gives the live sessions. *session.Book is the real one.
type Sessions interface{ All() []wire.DaemonSession }

const (
	scanTTL      = 30 * time.Second
	scanParallel = 8
	// A worktree with no change of its git files and no session is read again after scanMaxAge, at most scanBudget each refresh.
	scanMaxAge   = 10 * time.Minute
	scanBudget   = 16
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
	marks    func(gitwatch.Worktree) (gitwatch.Mark, error)
	sessions Sessions
	clock    func() time.Time

	mu         sync.Mutex
	page       wire.WorktreesPage
	seen       map[string]scanned // the last read of each worktree, by path
	refreshing chan struct{}      // closed when the running refresh is done; nil when none runs
}

// scanned is the last read of one worktree: its info, the mark of its git files then, and the time of its last status.
type scanned struct {
	info wire.WorktreeInfo
	mark gitwatch.Mark
	at   time.Time
}

// NewScanner makes a scanner. marks reads the state of the git files of a worktree; gitwatch.ReadMark is the real one.
func NewScanner(list Lister, git Git, marks func(gitwatch.Worktree) (gitwatch.Mark, error), sessions Sessions, clock func() time.Time) *Scanner {
	return &Scanner{list: list, git: git, marks: marks, sessions: sessions, clock: clock, seen: map[string]scanned{}}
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

// job is the plan of one worktree in a refresh: which git commands run.
type job struct {
	wt            gitwatch.Worktree
	prev          scanned
	have          bool
	mark          gitwatch.Mark
	status, ahead bool
}

// refresh reads the worktrees and keeps the page. git runs only on a worktree that is new, whose git files
// changed, whose session changed, or whose last read is old. A missing folder is left out. A worktree that fails keeps its last info.
func (s *Scanner) refresh(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), refreshLimit)
	defer cancel()
	start := s.clock()
	s.mu.Lock()
	seen := s.seen
	s.mu.Unlock()

	live := s.sessions.All()
	jobs := s.plan(s.list.Worktrees(), seen, live, start)
	infos := make([]*wire.WorktreeInfo, len(jobs))
	next := make([]*scanned, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, scanParallel)
	for i, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			cur := j.prev
			if j.status || j.ahead {
				info, err := s.info(ctx, j.wt, j.prev.info, j.status, j.ahead)
				if err != nil && !j.have {
					return
				}
				if err == nil {
					cur.info, cur.mark = info, j.mark
					if j.status {
						cur.at = start
					}
				}
			}
			info := cur.info
			info.Session, info.Guess = guess(j.wt, live)
			infos[i], next[i] = &info, &cur
		}()
	}
	wg.Wait()

	page := wire.WorktreesPage{Worktrees: []wire.WorktreeInfo{}, At: start}
	kept := map[string]scanned{}
	for i, info := range infos {
		if info != nil {
			page.Worktrees = append(page.Worktrees, *info)
			kept[info.Path] = *next[i]
		}
	}
	s.mu.Lock()
	s.page = page
	s.seen = kept
	s.refreshing = nil
	s.mu.Unlock()
	close(done)
}

// plan reads the mark of each worktree and picks its git commands. It runs no git.
func (s *Scanner) plan(wts []gitwatch.Worktree, seen map[string]scanned, live []wire.DaemonSession, now time.Time) []job {
	jobs := make([]job, 0, len(wts))
	var old []int
	for _, wt := range wts {
		mark, err := s.marks(wt)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		prev, have := seen[wt.Path]
		j := job{wt: wt, prev: prev, have: have, mark: mark}
		if !have || err != nil {
			j.status, j.ahead = true, true
		} else {
			m := prev.mark
			j.ahead = m.Head != mark.Head || m.Log != mark.Log || m.Base != mark.Base || m.Packed != mark.Packed
			j.status = j.ahead || m.Index != mark.Index || touched(wt, live, prev.at)
		}
		if !j.status && now.Sub(prev.at) >= scanMaxAge {
			old = append(old, len(jobs))
		}
		jobs = append(jobs, j)
	}
	slices.SortFunc(old, func(a, b int) int { return jobs[a].prev.at.Compare(jobs[b].prev.at) })
	for _, i := range old[:min(len(old), scanBudget)] {
		jobs[i].status = true
	}
	return jobs
}

// touched tells if a session in the worktree changed after since.
func touched(wt gitwatch.Worktree, live []wire.DaemonSession, since time.Time) bool {
	for _, ss := range live {
		if (ss.Cwd == wt.Path || strings.HasPrefix(ss.Cwd, wt.Path+string(filepath.Separator))) && ss.UpdatedAt.After(since) {
			return true
		}
	}
	return false
}

// info runs the asked git commands for one worktree and keeps the other counts of prev.
// --no-optional-locks keeps the scan from writing the index of an agent.
func (s *Scanner) info(ctx context.Context, wt gitwatch.Worktree, prev wire.WorktreeInfo, status, ahead bool) (wire.WorktreeInfo, error) {
	info := wire.WorktreeInfo{Path: wt.Path, Repo: wt.Repo, Branch: wt.Branch, Base: wt.Base, Uncommitted: prev.Uncommitted, Ahead: prev.Ahead}
	git := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, gitLimit)
		defer cancel()
		return s.git.Run(ctx, wt.Path, args...)
	}
	if status {
		out, err := git("--no-optional-locks", "status", "--porcelain")
		if err != nil {
			return info, err
		}
		info.Uncommitted = 0
		if out != "" {
			info.Uncommitted = strings.Count(out, "\n") + 1
		}
	}
	if ahead {
		info.Ahead = 0
		if wt.Base != "" {
			n, err := git("rev-list", "--count", wt.Base+"..HEAD")
			if err != nil {
				return info, err
			}
			info.Ahead, _ = strconv.Atoi(strings.TrimSpace(n))
		}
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
