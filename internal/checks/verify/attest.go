package verify

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/gitremote"
)

// StatusRows writes the verify.status.posted row (Rows).
type StatusRows interface {
	OnStatus(ctx context.Context, s checks.VerifyStatus)
}

const (
	attestLimit   = 2 * time.Minute
	rememberPush  = time.Hour
	maxStatusText = 140
	statusPrefix  = "oversire/verify/"
)

// Attestor posts the commit status oversire/verify/<job> through gh for each CI job that a full pass of the pushed tree covers.
// Only the daemon of the machine that pushed posts, so the status comes from the gh login of the person who pushed.
// The status text has no command line, no log and no URL.
type Attestor struct {
	git     Git
	home    *HomeClient
	gh      GH
	rows    StatusRows
	machine string
	clock   func() time.Time
	log     *slog.Logger
	jobs    chan Push

	mu     sync.Mutex
	recent []pushed        // the GitHub pushes of the last hour
	warned map[string]bool // repo and gh error text, for one warn line each
}

// Push is a push that a reflog line shows (gitwatch.Push). Dir is the worktree of the branch, else the common git folder.
type Push struct {
	Dir, Remote, Branch, Ref, SHA, Old, Worktree, Email string
	At                                                  time.Time
	Agent                                               bool // an agent session pushed
}

type pushed struct {
	p          Push
	repo, tree string
	at         time.Time
}

func NewAttestor(git Git, home *HomeClient, gh GH, rows StatusRows, machine string, clock func() time.Time, log *slog.Logger) *Attestor {
	if clock == nil {
		clock = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Attestor{git: git, home: home, gh: gh, rows: rows, machine: machine, clock: clock, log: log,
		jobs: make(chan Push, 64), warned: map[string]bool{}}
}

// OnPush queues the push for Run. It does not wait (gitwatch.Watcher.OnPush).
func (a *Attestor) OnPush(ctx context.Context, p Push) {
	select {
	case a.jobs <- p:
	default:
		a.log.WarnContext(ctx, "verify: too many pushes to attest; one is dropped", "sha", p.SHA)
	}
}

// OnRunEnd queues again each push of the last hour on the tree of a passed full run. The agent can push while the run goes on.
func (a *Attestor) OnRunEnd(ctx context.Context, r checks.VerifyRun) {
	if r.State != checks.VerifyPassed || !r.Full || r.Tree == "" {
		return
	}
	a.mu.Lock()
	cut := a.clock().Add(-rememberPush)
	a.recent = slices.DeleteFunc(a.recent, func(p pushed) bool { return p.at.Before(cut) })
	var again []Push
	for _, p := range a.recent {
		if p.repo == r.Repo && p.tree == r.Tree {
			again = append(again, p.p)
		}
	}
	a.mu.Unlock()
	for _, p := range again {
		a.OnPush(ctx, p)
	}
}

// Run attests the queued pushes one at a time, each with a limit of 2 min.
func (a *Attestor) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case p := <-a.jobs:
			c, cancel := context.WithTimeout(ctx, attestLimit)
			a.attest(c, p)
			cancel()
		}
	}
}

func (a *Attestor) attest(ctx context.Context, p Push) {
	repo, tree, ok := a.pushedTree(ctx, p)
	if !ok {
		return
	}
	a.remember(p, repo, tree)
	jobs, passes := a.openJobs(ctx, repo, tree, p.SHA)
	if len(passes) == 0 {
		return
	}
	desc, run := a.describe(ctx, passes)
	for _, name := range jobs {
		if err := a.gh.PostStatus(ctx, repo, p.SHA, StatusPost{State: "success", Context: statusPrefix + name, Description: desc}); err != nil {
			a.warnOnce(repo, err)
			return
		}
		st := checks.VerifyStatus{Repo: repo, SHA: p.SHA, Tree: tree, Job: name, State: "success", Run: run, Machine: a.machine, At: a.clock().UTC()}
		added, err := a.home.AddStatus(ctx, st)
		if err != nil {
			a.log.WarnContext(ctx, "verify: home did not keep the status record", "repo", repo, "job", name, "err", err)
			continue
		}
		if added && a.rows != nil {
			a.rows.OnStatus(ctx, st)
		}
	}
}

// pushedTree gives the repo and the tree of a push to GitHub.
func (a *Attestor) pushedTree(ctx context.Context, p Push) (repo, tree string, ok bool) {
	remote, err := a.git.Run(ctx, p.Dir, nil, "remote", "get-url", p.Remote)
	if err != nil || gitremote.Host(remote) != "github.com" {
		return "", "", false
	}
	if repo, ok = gitremote.ParseRemote(remote); !ok {
		return "", "", false
	}
	if tree, err = a.git.Run(ctx, p.Dir, nil, "rev-parse", p.SHA+"^{tree}"); err != nil {
		a.log.DebugContext(ctx, "verify: no tree for the push", "sha", p.SHA, "err", err)
		return "", "", false
	}
	return repo, tree, true
}

// openJobs gives the jobs of the repo that the runs cover and that have no status on sha, and the ids of those runs.
func (a *Attestor) openJobs(ctx context.Context, repo, tree, sha string) (jobs, passes []string) {
	s, err := a.home.RepoSettings(ctx, repo)
	if err != nil || len(s.Jobs) == 0 {
		return nil, nil
	}
	ans, err := a.home.Covered(ctx, repo, tree)
	if err != nil || len(ans.Runs) == 0 {
		return nil, nil
	}
	posted, err := a.home.Statuses(ctx, repo, sha)
	if err != nil {
		return nil, nil
	}
	skip := map[string]bool{}
	for _, m := range ans.Missing {
		skip[m] = true
	}
	for _, st := range posted {
		skip[st.Job] = true
	}
	for _, j := range s.Jobs {
		if name := j.Name(); !skip[name] {
			skip[name] = true
			jobs = append(jobs, name)
		}
	}
	return jobs, ans.Runs
}

func (a *Attestor) remember(p Push, repo, tree string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.recent {
		if r.p.SHA == p.SHA && r.p.Ref == p.Ref {
			return
		}
	}
	a.recent = append(a.recent, pushed{p: p, repo: repo, tree: tree, at: a.clock()})
}

// describe gives "Local pass on <machine>, <duration>, <time UTC>" from the newest pass, and its run id.
func (a *Attestor) describe(ctx context.Context, ids []string) (string, string) {
	var newest checks.VerifyRun
	var total int64
	for _, id := range ids {
		r, err := a.home.Get(ctx, id, 0)
		if err != nil {
			continue
		}
		total += max(r.DurationMs, 0)
		if newest.ID == "" || r.EndedAt != nil && (newest.EndedAt == nil || r.EndedAt.After(*newest.EndedAt)) {
			newest = r
		}
	}
	if newest.ID == "" {
		return "Local pass", ids[0]
	}
	text := fmt.Sprintf("Local pass on %s, %s", newest.Machine, (time.Duration(total) * time.Millisecond).Round(time.Second))
	if newest.EndedAt != nil {
		text += ", " + newest.EndedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	if len(text) > maxStatusText {
		text = text[:maxStatusText]
	}
	return text, newest.ID
}

func (a *Attestor) warnOnce(repo string, err error) {
	key := repo + "\n" + err.Error()
	a.mu.Lock()
	seen := a.warned[key]
	a.warned[key] = true
	a.mu.Unlock()
	level := slog.LevelWarn
	if seen {
		level = slog.LevelDebug
	}
	a.log.Log(context.Background(), level, "verify: gh did not post the commit status", "repo", repo, "err", strings.TrimSpace(err.Error()))
}
