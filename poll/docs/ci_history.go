package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	backfillDays    = 30
	historyDays     = 35
	historyEvery    = time.Hour
	historyPages    = 10
	jobReadsPerStep = 40
	maxJobFailures  = 3
	// historyDocBytes is below the limit of the mirror, with a margin.
	historyDocBytes = 900_000
	day             = 24 * time.Hour
)

type repoHistory struct {
	since    time.Time // the first day
	cursor   time.Time // the newest read of the runs; zero: none
	stepped  time.Time
	days     map[string][]wire.CIHistoryEntry // by yyyy-mm-dd, UTC
	fetched  map[string]int                   // run id: the attempt whose jobs are read
	failures map[string]int                   // run id
}

func dayStart(t time.Time) time.Time { return t.UTC().Truncate(day) }

func dayKey(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// loadHistory continues from the docs in the mirror: a new backfill costs thousands of calls.
func (c *CI) loadHistory(repo string) (*repoHistory, error) {
	h := &repoHistory{since: dayStart(c.b.c.Now().Add(-backfillDays * day)), days: map[string][]wire.CIHistoryEntry{},
		fetched: map[string]int{}, failures: map[string]int{}}
	var first, newest string
	err := each(c.b, wire.MirrorCIHistory, repo+"/", func(_ string, d wire.CIHistoryDoc) {
		first, newest = min(cmp.Or(first, d.Day), d.Day), max(newest, d.Day)
		h.days[d.Day] = append(h.days[d.Day], d.Runs...)
		for _, e := range d.Runs {
			switch {
			case len(e.Jobs) > 0:
				attempt := 0
				for _, j := range e.Jobs {
					attempt = max(attempt, j.Attempt)
				}
				h.fetched[e.Run.ID] = cmp.Or(attempt, max(e.Run.Attempt, 1))
			case d.Final:
				h.fetched[e.Run.ID] = max(e.Run.Attempt, 1)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if t, err := time.Parse(time.DateOnly, first); err == nil {
		h.since = t
	}
	h.cursor, _ = time.Parse(time.DateOnly, newest) // zero: no doc
	return h, nil
}

// stepHistory makes one step for each repo whose last step is an hour old.
func (c *CI) stepHistory(ctx context.Context) {
	c.mu.Lock()
	repos := slices.Sorted(maps.Keys(c.noted))
	c.mu.Unlock()
	for _, repo := range repos {
		adapter, ok := c.src.CI(repo)
		if !ok || ctx.Err() != nil || c.degraded() {
			continue
		}
		h := c.history[repo]
		if h == nil {
			var err error
			if h, err = c.loadHistory(repo); err != nil {
				c.b.c.Log.Warn("docs: history", "repo", repo, "err", err)
				continue
			}
			c.history[repo] = h
		}
		now := c.b.c.Now()
		if now.Sub(h.stepped) < historyEvery {
			continue
		}
		from := h.since
		if !h.cursor.IsZero() {
			from = dayStart(h.cursor.Add(-day))
		}
		runs, err := c.readRuns(ctx, adapter, repo, from, time.Time{})
		if err != nil {
			c.b.c.Log.Debug("docs: history", "repo", repo, "err", err)
			continue
		}
		h.upsert(runs)
		h.cursor, h.stepped = now, now
		c.readHistoryJobs(ctx, adapter, repo, h)
		c.writeHistory(ctx, repo, h)
	}
}

// readRuns reads all pages of one window. GitHub gives at most 1000 runs for one window, so a full one splits in two.
func (c *CI) readRuns(ctx context.Context, adapter provider.CIProvider, repo string, from, to time.Time) ([]wire.CIRun, error) {
	var out []wire.CIRun
	for page := 1; page <= historyPages; page++ {
		runs, err := adapter.Runs(ctx, provider.RunQuery{Repo: adapter.RepoRef(repo), Since: from, Until: to, Page: page, Limit: provider.RunPageSize})
		if err != nil {
			return nil, err
		}
		out = append(out, runs...)
		if len(runs) < provider.RunPageSize {
			return out, nil
		}
	}
	last := to
	if last.IsZero() {
		last = dayStart(c.b.c.Now())
	}
	days := int(last.Sub(from) / day)
	if days < 1 {
		return out, nil
	}
	mid := from.Add(time.Duration((days+1)/2) * day)
	a, err := c.readRuns(ctx, adapter, repo, from, mid.Add(-day))
	if err != nil {
		return nil, err
	}
	b, err := c.readRuns(ctx, adapter, repo, mid, to)
	return append(a, b...), err
}

func (h *repoHistory) upsert(runs []wire.CIRun) {
	for _, r := range runs {
		at, err := time.Parse(time.RFC3339, r.CreatedAt)
		if err != nil {
			continue
		}
		key := dayKey(at)
		if i := slices.IndexFunc(h.days[key], func(e wire.CIHistoryEntry) bool { return e.Run.ID == r.ID }); i >= 0 {
			h.days[key][i].Run = r
		} else {
			h.days[key] = append(h.days[key], wire.CIHistoryEntry{Run: r, Jobs: []wire.CIJob{}})
		}
	}
}

// readHistoryJobs reads the jobs of the completed runs that lack them, the newest days first.
func (c *CI) readHistoryJobs(ctx context.Context, adapter provider.CIProvider, repo string, h *repoHistory) {
	reads := 0
	days := slices.Sorted(maps.Keys(h.days))
	slices.Reverse(days)
	for _, key := range days {
		for i := range h.days[key] {
			e := &h.days[key][i]
			attempt := max(e.Run.Attempt, 1)
			if e.Run.Status != statusComplete || h.fetched[e.Run.ID] == attempt {
				continue
			}
			if reads == jobReadsPerStep || ctx.Err() != nil || c.degraded() {
				return
			}
			reads++
			jobs, err := adapter.AllJobs(ctx, runRef(adapter, repo, e.Run.ID, attempt))
			switch {
			case errors.Is(err, provider.ErrRateLimited) || ctx.Err() != nil:
				return
			case err != nil:
				// A run that never answers stays without jobs.
				if h.failures[e.Run.ID]++; h.failures[e.Run.ID] >= maxJobFailures {
					h.fetched[e.Run.ID] = attempt
				}
			default:
				e.Jobs, h.fetched[e.Run.ID] = list(jobs), attempt
			}
		}
	}
}

// writeHistory drops the old days and writes one doc for each day of the window, also for a day with no run.
func (c *CI) writeHistory(ctx context.Context, repo string, h *repoHistory) {
	if ctx.Err() != nil {
		return
	}
	now := c.b.c.Now()
	limit := dayStart(now.Add(-historyDays * day))
	for key, entries := range h.days {
		if key < dayKey(limit) {
			for _, e := range entries {
				delete(h.fetched, e.Run.ID)
			}
			delete(h.days, key)
		}
	}
	var w batch
	made := map[string]bool{}
	from := h.since
	if from.Before(limit) {
		from = limit
	}
	for d := from; !d.After(now); d = d.Add(day) {
		for part, doc := range parts(repo, dayKey(d), h.days[dayKey(d)], now.Sub(d.Add(day)) > day) {
			id := repo + "/" + doc.Day
			if part > 0 {
				id += "/" + strconv.Itoa(part)
			}
			made[id] = true
			w.add(wire.MirrorCIHistory, id, doc)
		}
	}
	old, err := c.b.c.Store.Docs(wire.MirrorCIHistory, repo+"/")
	if err != nil {
		c.b.c.Log.Warn("docs: history", "repo", repo, "err", err)
		return
	}
	for _, d := range old {
		if !made[d.ID] {
			w.drop(wire.MirrorCIHistory, d.ID)
		}
	}
	c.put(ctx, w)
}

// parts gives the docs of one day. A large day drops the steps of its passed jobs, then splits.
// past: the day ended more than 24 hours ago.
func parts(repo, key string, entries []wire.CIHistoryEntry, past bool) []wire.CIHistoryDoc {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b wire.CIHistoryEntry) int {
		return cmp.Or(strings.Compare(a.Run.CreatedAt, b.Run.CreatedAt), strings.Compare(a.Run.ID, b.Run.ID))
	})
	final := past && !slices.ContainsFunc(entries, func(e wire.CIHistoryEntry) bool { return e.Run.Status != statusComplete })
	doc := func(e []wire.CIHistoryEntry) wire.CIHistoryDoc {
		return wire.CIHistoryDoc{Repo: repo, Day: key, Final: final, Runs: list(e)}
	}
	size := func(v any) int {
		b, _ := json.Marshal(v)
		return len(b)
	}
	if size(doc(entries)) <= historyDocBytes {
		return []wire.CIHistoryDoc{doc(entries)}
	}
	for i := range entries {
		jobs := slices.Clone(entries[i].Jobs)
		for n := range jobs {
			if jobs[n].Conclusion == "success" {
				jobs[n].Steps = nil
			}
		}
		entries[i].Jobs = jobs
	}
	var out []wire.CIHistoryDoc
	from, bytes := 0, 0
	for i, e := range entries {
		n := size(e)
		if i > from && bytes+n > historyDocBytes {
			out, from, bytes = append(out, doc(entries[from:i])), i, 0
		}
		bytes += n
	}
	return append(out, doc(entries[from:]))
}
