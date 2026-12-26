package ci

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
)

const (
	// DefaultLines and MaxLogLines limit the lines of one read of a log.
	DefaultLines = 200
	MaxLogLines  = 2000
	// openLogKeep is how long the log of a job that runs is good.
	openLogKeep = 20 * time.Second
)

// flight is one fetch of a log. The callers of the same job wait for it.
type flight struct {
	done chan struct{}
	err  error
}

// Logs is the log cache in front of the daemon reader and the app.
type Logs struct {
	appCalls
	book *Book
	x    *Index
	read Reader
	lim  *Limiter

	mu      sync.Mutex
	flights map[string]*flight
}

func NewLogs(book *Book, x *Index, calls Calls, read Reader, lim *Limiter, self func() fleet.GroupMember) *Logs {
	return &Logs{appCalls: appCalls{calls: calls, self: self}, book: book, x: x, read: read, lim: lim, flights: map[string]*flight{}}
}

// Get gives the last lines of the log of a job. A miss, an open log older than 20 s and fresh send one ci.log call.
// Callers of the same job share the call.
func (l *Logs) Get(ctx context.Context, repo, jobID string, lines int, fresh bool) (checks.CILogView, error) {
	st, err := l.x.Repo(repo)
	if err != nil {
		return checks.CILogView{}, err
	}
	if !st.Has("logs") {
		return checks.CILogView{}, capabilityError{ci: st.CI, capability: "logs"}
	}
	repo = st.Repo
	cached, ok, err := l.book.Log(repo, jobID)
	if err != nil {
		return checks.CILogView{}, err
	}
	hit := ok && !fresh && (cached.Complete || l.x.now().Sub(cached.Fetched) < openLogKeep)
	if !hit {
		if cached, err = l.fetch(ctx, repo, jobID, fresh); err != nil {
			return checks.CILogView{}, err
		}
	}
	return l.view(cached, lines, hit), nil
}

func (l *Logs) view(c CachedLog, lines int, cached bool) checks.CILogView {
	all := c.Lines
	truncated := len(all) > lines
	if truncated {
		all = all[len(all)-lines:]
	}
	if all == nil {
		all = []string{}
	}
	return checks.CILogView{Repo: c.Repo, JobID: c.Job, Run: c.Run, Lines: all, Complete: c.Complete, Truncated: truncated, Cached: cached,
		CIFreshness: l.x.Freshness(c.Repo)}
}

// fetch reads the log. One call serves all callers of the job at the same time.
func (l *Logs) fetch(ctx context.Context, repo, jobID string, fresh bool) (CachedLog, error) {
	key := repo + "/" + jobID
	l.mu.Lock()
	f, running := l.flights[key]
	if !running {
		f = &flight{done: make(chan struct{})}
		l.flights[key] = f
	}
	l.mu.Unlock()
	if !running {
		// The call goes on if this caller leaves, for the callers that wait.
		go l.run(context.WithoutCancel(ctx), key, f, repo, jobID, fresh)
	}
	select {
	case <-f.done:
	case <-ctx.Done():
		return CachedLog{}, ctx.Err()
	}
	if f.err != nil {
		return CachedLog{}, f.err
	}
	c, _, err := l.book.Log(repo, jobID)
	return c, err
}

func (l *Logs) run(ctx context.Context, key string, f *flight, repo, jobID string, fresh bool) {
	defer func() {
		l.mu.Lock()
		delete(l.flights, key)
		l.mu.Unlock()
		close(f.done)
	}()
	lim := "log:" + key
	if fresh {
		if retry, ok := l.lim.Allow(lim); !ok {
			f.err = &TooSoonError{retry: retry, window: l.lim.Window(), what: "log"}
			return
		}
	}
	v, err := l.vendorLog(ctx, repo, jobID)
	if err != nil {
		l.lim.Forget(lim)
		f.err = err
		return
	}
	info, _ := l.x.Job(repo, jobID)
	run := v.Run
	if run == "" {
		run = info.Run
	}
	f.err = l.book.PutLog(CachedLog{Repo: repo, Job: jobID, Run: run, Lines: v.Lines, Complete: v.Complete || info.Completed, Fetched: l.x.now()})
}

// vendorLog gives the clean log of a job, from the daemon reader or from the app.
func (l *Logs) vendorLog(ctx context.Context, repo, jobID string) (v checks.CILogView, err error) {
	if active(l.read) {
		raw, err := l.read.Log(ctx, repo, jobID)
		if err != nil {
			return v, err
		}
		v.Lines = CleanLog(raw, MaxLogLines)
		return v, nil
	}
	data, err := l.call(ctx, "ci.log", map[string]any{"repo": repo, "jobId": jobID, "lines": MaxLogLines})
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, &RefusedCall{Summary: "OverSire sent no log for job " + jobID + "."}
	}
	return v, nil
}
