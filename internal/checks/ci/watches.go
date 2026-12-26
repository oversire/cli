package ci

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
)

const (
	defaultWatchTTL = 1800
	minWatchTTL     = 60
	maxWatchTTL     = 7200
	maxWatches      = 50
	watchSweep      = time.Minute
)

// ErrBadTTL is the refusal for a ttl outside the range.
var ErrBadTTL = app.Refuse(app.Invalid, "Give ttl as a number from %d to %d seconds.", minWatchTTL, maxWatchTTL)

// RollupIndex is the part of Index that the watches use.
type RollupIndex interface {
	Repo(repo string) (checks.CIRepoState, error)
	Resolve(repo string, r Ref) (Target, error)
	Rollup(repo string, t Target, workflows []string) (checks.CIRollup, error)
	Changed() <-chan struct{}
}

// Watches is the watch book of the home daemon. The daemon reader polls the commits in it.
// The book is in memory only.
type Watches struct {
	// Reader polls the commits while it is active. It can be nil.
	Reader Reader

	index   RollupIndex
	now     func() time.Time
	sweepAt time.Duration

	mu   sync.Mutex
	list map[string]checks.CIWatch
}

func NewWatches(index RollupIndex, clock func() time.Time) *Watches {
	if clock == nil {
		clock = time.Now
	}
	return &Watches{index: index, now: clock, sweepAt: watchSweep, list: map[string]checks.CIWatch{}}
}

// Add adds or extends the watch of a ref. A rollup that has ended gives done and no watch.
func (w *Watches) Add(req checks.CIWatchRequest, machine string) (checks.CIWatchAnswer, error) {
	ref, repo, ttl, err := watchTarget(req)
	if err != nil {
		return checks.CIWatchAnswer{}, err
	}
	st, err := w.index.Repo(repo)
	if err != nil {
		return checks.CIWatchAnswer{}, err
	}
	t, err := w.index.Resolve(st.Repo, ref)
	// A new run or PR can come later. Give no watch yet: the reader cannot poll a ref that names no commit.
	pending := app.NotFound.Of(err)
	if err != nil && !pending {
		return checks.CIWatchAnswer{}, err
	}
	roll, err := w.index.Rollup(st.Repo, t, nil)
	if err != nil {
		return checks.CIWatchAnswer{}, err
	}
	roll.Ref = req.Ref
	if pending {
		return checks.CIWatchAnswer{Rollup: &roll}, nil
	}
	if roll.Done {
		return checks.CIWatchAnswer{Rollup: &roll, Done: true}, nil
	}
	now := w.now().UTC()
	exp := now.Add(time.Duration(ttl) * time.Second)
	nw := checks.CIWatch{Repo: st.Repo, Ref: req.Ref, TTL: ttl, ExpiresAt: &exp, SHA: t.SHA, Branch: t.Branch, PR: t.PR, CreatedAt: &now, Machine: machine}
	if nw.SHA == "" && nw.Branch == "" {
		nw.Branch = req.Ref
	}
	nw.ID = watchID(nw)
	nw = w.keep(nw)
	return checks.CIWatchAnswer{Watch: &nw, Rollup: &roll}, nil
}

// watchTarget checks a request and gives its ref, its repo and its time to live in seconds.
func watchTarget(req checks.CIWatchRequest) (ref Ref, repo string, ttl int, err error) {
	ref, err = ParseRef(req.Ref)
	if err != nil {
		return ref, "", 0, invalid("Give the ref.")
	}
	ttl = req.TTL
	if ttl == 0 {
		ttl = defaultWatchTTL
	}
	if ttl < minWatchTTL || ttl > maxWatchTTL {
		return ref, "", 0, ErrBadTTL
	}
	repo = strings.TrimSpace(req.Repo)
	if parts := strings.Split(repo, "/"); len(parts) < 2 || slices.Contains(parts, "") {
		return ref, "", 0, invalid("Give the repo as owner/name.")
	}
	return ref, repo, ttl, nil
}

// keep stores the watch and sends the live list. A watch that is there keeps its data and takes the later end.
func (w *Watches) keep(nw checks.CIWatch) checks.CIWatch {
	w.mu.Lock()
	if old, ok := w.list[nw.ID]; ok {
		if old.ExpiresAt == nil || nw.ExpiresAt.After(*old.ExpiresAt) {
			old.ExpiresAt, old.TTL = nw.ExpiresAt, nw.TTL
		}
		nw = old
	} else if len(w.list) >= maxWatches {
		w.dropFirstToExpire()
	}
	w.list[nw.ID] = nw
	list := w.live()
	w.mu.Unlock()
	w.send(list)
	return nw
}

func watchID(x checks.CIWatch) string {
	if x.SHA != "" {
		return x.Repo + "@" + x.SHA
	}
	return x.Repo + "@" + x.Branch
}

// dropFirstToExpire removes the watch with the earliest end. The caller holds mu.
func (w *Watches) dropFirstToExpire() {
	var first string
	for id, x := range w.list {
		if first == "" || x.ExpiresAt.Before(*w.list[first].ExpiresAt) {
			first = id
		}
	}
	delete(w.list, first)
}

// List gives the live watches, sorted by id.
func (w *Watches) List() []checks.CIWatch {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.live()
}

// live gives the watches that did not expire. The caller holds mu.
func (w *Watches) live() []checks.CIWatch {
	now := w.now()
	out := make([]checks.CIWatch, 0, len(w.list))
	for _, x := range w.list {
		if x.ExpiresAt.After(now) {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// send gives the full list to the reader. The reader keeps it for its next start.
func (w *Watches) send(list []checks.CIWatch) {
	if w.Reader != nil {
		w.Reader.Watch(list)
	}
}

// sweep drops the expired watches. It sends the list when the list changed.
func (w *Watches) sweep() {
	w.mu.Lock()
	changed := false
	now := w.now()
	for id, x := range w.list {
		if !x.ExpiresAt.After(now) {
			delete(w.list, id)
			changed = true
		}
	}
	list := w.live()
	w.mu.Unlock()
	if changed {
		w.send(list)
	}
}

// dropEnded drops the watches whose rollup has ended. It sends the list when the list changed.
func (w *Watches) dropEnded() {
	w.mu.Lock()
	snapshot := make([]checks.CIWatch, 0, len(w.list))
	for _, x := range w.list {
		snapshot = append(snapshot, x)
	}
	w.mu.Unlock()
	var ended []string
	for _, x := range snapshot {
		if w.ended(x) {
			ended = append(ended, x.ID)
		}
	}
	if len(ended) == 0 {
		return
	}
	w.mu.Lock()
	for _, id := range ended {
		delete(w.list, id)
	}
	list := w.live()
	w.mu.Unlock()
	w.send(list)
}

// ended tells if the rollup of a watch has ended. An error keeps the watch.
func (w *Watches) ended(x checks.CIWatch) bool {
	name := x.SHA
	if name == "" {
		name = x.Branch
	}
	ref, err := ParseRef(name)
	if err != nil {
		return false
	}
	t, err := w.index.Resolve(x.Repo, ref)
	if err != nil {
		return false
	}
	roll, err := w.index.Rollup(x.Repo, t, nil)
	return err == nil && roll.Done
}

// Run drops ended and expired watches until ctx ends.
func (w *Watches) Run(ctx context.Context) error {
	tick := time.NewTicker(w.sweepAt)
	defer tick.Stop()
	for {
		// Take the channel before the check, so a change during the check wakes the next round.
		changed := w.index.Changed()
		w.dropEnded()
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		case <-tick.C:
			w.sweep()
		}
	}
}
