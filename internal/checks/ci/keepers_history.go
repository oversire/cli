package ci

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

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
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
	days     map[string][]checks.CIHistoryEntry // by yyyy-mm-dd, UTC
	fetched  map[string]int                     // run id: the attempt whose jobs are read
	failures map[string]int                     // run id
}

func dayStart(t time.Time) time.Time { return t.UTC().Truncate(day) }

func dayKey(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// loadHistory continues from the docs in the mirror: a new backfill costs thousands of calls.
func (c *Keepers) loadHistory(repo string) (*repoHistory, error) {
	h := &repoHistory{since: dayStart(c.c.Now().Add(-backfillDays * day)), days: map[string][]checks.CIHistoryEntry{},
		fetched: map[string]int{}, failures: map[string]int{}}
	var first, newest string
	err := each(c, kindHistory, repo+"/", func(_ string, d checks.CIHistoryDoc) {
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
func (c *Keepers) stepHistory(ctx context.Context) {
	c.mu.Lock()
	repos := slices.Sorted(maps.Keys(c.noted))
	c.mu.Unlock()
	for _, repo := range repos {
		adapter, ok := c.c.Source.CI(repo)
		if !ok || ctx.Err() != nil || c.degraded() {
			continue
		}
		h := c.history[repo]
		if h == nil {
			var err error
			if h, err = c.loadHistory(repo); err != nil {
				c.c.Log.WarnContext(ctx, "docs: history", "repo", repo, "err", err)
				continue
			}
			c.history[repo] = h
		}
		now := c.c.Now()
		if now.Sub(h.stepped) < historyEvery {
			continue
		}
		from := h.since
		if !h.cursor.IsZero() {
			from = dayStart(h.cursor.Add(-day))
		}
		runs, err := c.readRuns(ctx, adapter, repo, from, time.Time{})
		if err != nil {
			c.c.Log.DebugContext(ctx, "docs: history", "repo", repo, "err", err)
			continue
		}
		h.upsert(runs)
		h.cursor, h.stepped = now, now
		c.readHistoryJobs(ctx, adapter, repo, h)
		c.writeHistory(ctx, repo, h)
	}
}

// readRuns reads all pages of one window. GitHub gives at most 1000 runs for one window, so a full one splits in two.
func (c *Keepers) readRuns(ctx context.Context, adapter checks.CIProvider, repo string, from, to time.Time) ([]checks.CIRun, error) {
	var out []checks.CIRun
	for page := 1; page <= historyPages; page++ {
		runs, err := adapter.Runs(ctx, checks.RunQuery{Repo: adapter.RepoRef(repo), Since: from, Until: to, Page: page, Limit: checks.RunPageSize})
		if err != nil {
			return nil, err
		}
		out = append(out, runs...)
		if len(runs) < checks.RunPageSize {
			return out, nil
		}
	}
	last := to
	if last.IsZero() {
		last = dayStart(c.c.Now())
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

func (h *repoHistory) upsert(runs []checks.CIRun) {
	for _, r := range runs {
		at, err := time.Parse(time.RFC3339, r.CreatedAt)
		if err != nil {
			continue
		}
		key := dayKey(at)
		if i := slices.IndexFunc(h.days[key], func(e checks.CIHistoryEntry) bool { return e.Run.ID == r.ID }); i >= 0 {
			h.days[key][i].Run = r
		} else {
			h.days[key] = append(h.days[key], checks.CIHistoryEntry{Run: r, Jobs: []checks.CIJob{}})
		}
	}
}

// readHistoryJobs reads the jobs of the completed runs that lack them, the newest days first.
func (c *Keepers) readHistoryJobs(ctx context.Context, adapter checks.CIProvider, repo string, h *repoHistory) {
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
			case errors.Is(err, vendors.ErrRateLimited) || ctx.Err() != nil:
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
func (c *Keepers) writeHistory(ctx context.Context, repo string, h *repoHistory) {
	if ctx.Err() != nil {
		return
	}
	now := c.c.Now()
	limit := dayStart(now.Add(-historyDays * day))
	for key, entries := range h.days {
		if key < dayKey(limit) {
			for _, e := range entries {
				delete(h.fetched, e.Run.ID)
			}
			delete(h.days, key)
		}
	}
	var w []Doc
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
			w = append(w, Doc{kindHistory, id, doc})
		}
	}
	err := c.c.Docs.Each(kindHistory, repo+"/", func(id string, _ []byte) error {
		if !made[id] {
			w = append(w, Doc{Kind: kindHistory, ID: id})
		}
		return nil
	})
	if err != nil {
		c.c.Log.WarnContext(ctx, "docs: history", "repo", repo, "err", err)
		return
	}
	c.put(ctx, w)
}

// parts gives the docs of one day. A large day drops the steps of its passed jobs, then splits.
// past: the day ended more than 24 hours ago.
func parts(repo, key string, entries []checks.CIHistoryEntry, past bool) []checks.CIHistoryDoc {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b checks.CIHistoryEntry) int {
		return cmp.Or(strings.Compare(a.Run.CreatedAt, b.Run.CreatedAt), strings.Compare(a.Run.ID, b.Run.ID))
	})
	final := past && !slices.ContainsFunc(entries, func(e checks.CIHistoryEntry) bool { return e.Run.Status != statusComplete })
	doc := func(e []checks.CIHistoryEntry) checks.CIHistoryDoc {
		return checks.CIHistoryDoc{Repo: repo, Day: key, Final: final, Runs: list(e)}
	}
	size := func(v any) int {
		b, _ := json.Marshal(v)
		return len(b)
	}
	if size(doc(entries)) <= historyDocBytes {
		return []checks.CIHistoryDoc{doc(entries)}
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
	var out []checks.CIHistoryDoc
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
