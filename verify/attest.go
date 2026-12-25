package verify

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/gitwatch"
	"github.com/oversire/cli/internal/core/gitremote"
	"github.com/oversire/cli/wire"
)

// StatusRows writes the verify.status.posted row (capture.VerifyRows).
type StatusRows interface {
	OnStatus(ctx context.Context, s wire.VerifyStatus)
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
	jobs    chan gitwatch.Push

	mu     sync.Mutex
	recent []pushed        // the GitHub pushes of the last hour
	warned map[string]bool // repo and gh error text, for one warn line each
}

type pushed struct {
	p          gitwatch.Push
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
		jobs: make(chan gitwatch.Push, 64), warned: map[string]bool{}}
}

// OnPush queues the push for Run. It does not wait (gitwatch.Watcher.OnPush).
func (a *Attestor) OnPush(_ context.Context, p gitwatch.Push) {
	select {
	case a.jobs <- p:
	default:
		a.log.Warn("verify: too many pushes to attest; one is dropped", "sha", p.SHA)
	}
}

// OnRunEnd queues again each push of the last hour on the tree of a passed full run. The agent can push while the run goes on.
func (a *Attestor) OnRunEnd(ctx context.Context, r wire.VerifyRun) {
	if r.State != wire.VerifyPassed || !r.Full || r.Tree == "" {
		return
	}
	a.mu.Lock()
	cut := a.clock().Add(-rememberPush)
	a.recent = slices.DeleteFunc(a.recent, func(p pushed) bool { return p.at.Before(cut) })
	var again []gitwatch.Push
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

func (a *Attestor) attest(ctx context.Context, p gitwatch.Push) {
	remote, err := a.git.Run(ctx, p.Dir, nil, "remote", "get-url", p.Remote)
	if err != nil || gitremote.Host(remote) != "github.com" {
		return
	}
	repo, ok := gitremote.ParseRemote(remote)
	if !ok {
		return
	}
	tree, err := a.git.Run(ctx, p.Dir, nil, "rev-parse", p.SHA+"^{tree}")
	if err != nil {
		a.log.Debug("verify: no tree for the push", "sha", p.SHA, "err", err)
		return
	}
	a.remember(p, repo, tree)
	s, err := a.home.RepoSettings(ctx, repo)
	if err != nil || len(s.Jobs) == 0 {
		return
	}
	ans, err := a.home.Covered(ctx, repo, tree)
	if err != nil || len(ans.Runs) == 0 {
		return
	}
	posted, err := a.home.Statuses(ctx, repo, p.SHA)
	if err != nil {
		return
	}
	skip := map[string]bool{}
	for _, m := range ans.Missing {
		skip[m] = true
	}
	for _, st := range posted {
		skip[st.Job] = true
	}
	desc, run := a.describe(ctx, ans.Runs)
	for _, j := range s.Jobs {
		name := j.Name()
		if skip[name] {
			continue
		}
		skip[name] = true
		if err := a.gh.PostStatus(ctx, repo, p.SHA, StatusPost{State: "success", Context: statusPrefix + name, Description: desc}); err != nil {
			a.warnOnce(repo, err)
			return
		}
		st := wire.VerifyStatus{Repo: repo, SHA: p.SHA, Tree: tree, Job: name, State: "success", Run: run, Machine: a.machine, At: a.clock().UTC()}
		added, err := a.home.AddStatus(ctx, st)
		if err != nil {
			a.log.Warn("verify: home did not keep the status record", "repo", repo, "job", name, "err", err)
			continue
		}
		if added && a.rows != nil {
			a.rows.OnStatus(ctx, st)
		}
	}
}

func (a *Attestor) remember(p gitwatch.Push, repo, tree string) {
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
	var newest wire.VerifyRun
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
