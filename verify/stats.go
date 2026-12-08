package verify

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const statsDay = 24 * time.Hour

// StatsQuery picks the period of the stats. Days is 7 or 30. Loc gives the hours of byHour (nil: local time).
type StatsQuery struct {
	Days int
	Org  string
	Now  time.Time
	Loc  *time.Location
}

func (q StatsQuery) org(repo string) bool {
	return q.Org == "" || strings.HasPrefix(strings.ToLower(repo), strings.ToLower(q.Org)+"/")
}

// statsAnswer is one request: the answer and the run that gave it.
type statsAnswer struct {
	answer wire.VerifyAnswer
	at     time.Time
	run    wire.VerifyRun
}

// Stats computes the request counts of the last q.Days days and of the days before, the hours, the waits and the repos.
// The org filter applies to the counts and the repos. The hours and the waits are the machine totals.
func (l *Ledger) Stats(ctx context.Context, q StatsQuery) (wire.VerifyStats, error) {
	now := cmp.Or(q.Now, l.now())
	loc := q.Loc
	if loc == nil {
		loc = time.Local
	}
	span := time.Duration(q.Days) * statsDay
	until := now.UTC().Truncate(statsDay).Add(statsDay)
	since := until.Add(-span)
	answers, err := l.answers(ctx, since.Add(-span), until)
	if err != nil {
		return wire.VerifyStats{}, err
	}
	s := wire.VerifyStats{Days: q.Days, Org: q.Org, Since: since, Until: until, Slots: []wire.VerifySlots{}, ByHour: make([]int, 24),
		Repos: []wire.VerifyRepoStats{}}
	var cur []statsAnswer
	for _, a := range answers {
		if !a.at.Before(since) {
			s.ByHour[a.at.In(loc).Hour()]++
		}
		if !q.org(a.run.Repo) {
			continue
		}
		if a.at.Before(since) {
			add(&s.Previous, a)
		} else {
			add(&s.VerifyCounts, a)
			cur = append(cur, a)
		}
	}
	s.Repos = repoStats(cur)
	runs, err := l.queued(ctx, since, until)
	if err != nil {
		return wire.VerifyStats{}, err
	}
	s.Waits = waits(runs, now)
	return s, nil
}

func add(c *wire.VerifyCounts, a statsAnswer) {
	c.Requests++
	switch a.answer {
	case wire.VerifyRan:
		c.Ran++
	case wire.VerifyShared:
		c.Shared++
		c.SavedSeconds += float64(a.run.DurationMs) / 1000
	case wire.VerifyCached:
		c.Cached++
		c.SavedSeconds += float64(a.run.DurationMs) / 1000
	}
}

// answers gives the requests from since to until, oldest first.
func (l *Ledger) answers(ctx context.Context, since, until time.Time) ([]statsAnswer, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT a.answer, a.at, r.body FROM answers a JOIN runs r ON r.id = a.run
		WHERE a.at >= ? AND a.at < ? ORDER BY a.at`, since.UnixMilli(), until.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []statsAnswer
	for rows.Next() {
		var kind, body string
		var at int64
		if err := rows.Scan(&kind, &at, &body); err != nil {
			return nil, err
		}
		a := statsAnswer{answer: wire.VerifyAnswer(kind), at: time.UnixMilli(at)}
		if err := json.Unmarshal([]byte(body), &a.run); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// queued gives the runs that entered the queue from since to until.
func (l *Ledger) queued(ctx context.Context, since, until time.Time) ([]wire.VerifyRun, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT body FROM runs WHERE queued >= ? AND queued < ? ORDER BY queued`, since.UnixMilli(), until.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wire.VerifyRun
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var r wire.VerifyRun
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	if p == 0.5 && len(s)%2 == 0 {
		return (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return s[min(len(s)-1, int(math.Ceil(p*float64(len(s))))-1)]
}

func repoStats(cur []statsAnswer) []wire.VerifyRepoStats {
	type acc struct {
		requests, cached int
		secs             []float64
		seen             map[string]bool
	}
	by := map[string]*acc{}
	for _, a := range cur {
		r := by[a.run.Repo]
		if r == nil {
			r = &acc{seen: map[string]bool{}}
			by[a.run.Repo] = r
		}
		r.requests++
		if a.answer == wire.VerifyCached {
			r.cached++
		}
		if a.answer == wire.VerifyRan && a.run.DurationMs > 0 && !r.seen[a.run.ID] {
			r.seen[a.run.ID] = true
			r.secs = append(r.secs, float64(a.run.DurationMs)/1000)
		}
	}
	out := []wire.VerifyRepoStats{}
	for repo, r := range by {
		out = append(out, wire.VerifyRepoStats{Repo: repo, Requests: r.requests, CachedRate: float64(r.cached) / float64(r.requests),
			MedianSeconds: percentile(r.secs, 0.5)})
	}
	slices.SortFunc(out, func(a, b wire.VerifyRepoStats) int {
		return cmp.Or(b.Requests-a.Requests, strings.Compare(a.Repo, b.Repo))
	})
	return out
}

// waits reads the time from the queue to the start of each run, and the most runs in the queue at the same time.
func waits(runs []wire.VerifyRun, now time.Time) wire.VerifyWaits {
	type edge struct {
		at time.Time
		d  int
	}
	var w wire.VerifyWaits
	var secs []float64
	var edges []edge
	for _, r := range runs {
		end := now
		switch {
		case r.StartedAt != nil:
			end = *r.StartedAt
		case r.EndedAt != nil:
			end = *r.EndedAt
		}
		if end.Before(r.QueuedAt) {
			continue
		}
		if r.StartedAt != nil {
			s := end.Sub(r.QueuedAt).Seconds()
			secs = append(secs, s)
			if s > 300 {
				w.Over5Min++
			}
		}
		if end.After(r.QueuedAt) {
			edges = append(edges, edge{r.QueuedAt, 1}, edge{end, -1})
		}
	}
	slices.SortStableFunc(edges, func(a, b edge) int { return cmp.Or(a.at.Compare(b.at), a.d-b.d) })
	n := 0
	for _, e := range edges {
		n += e.d
		if n > w.PeakQueue {
			at := e.at.UTC()
			w.PeakQueue, w.PeakAt = n, &at
		}
	}
	w.MedianSeconds, w.P90Seconds = percentile(secs, 0.5), percentile(secs, 0.9)
	return w
}

// Stats gives the ledger stats and the slots of this machine.
func (b *Broker) Stats(ctx context.Context, days int, org string) (wire.VerifyStats, error) {
	s, err := b.ledger.Stats(ctx, StatsQuery{Days: days, Org: org, Now: b.clock()})
	if err != nil {
		return s, err
	}
	ld := b.Load()
	s.Slots = append(s.Slots, wire.VerifySlots{Machine: ld.Machine, Used: float64(ld.Running), Total: ld.Slots})
	if b.Turns != nil {
		rows, err := b.Turns.Between(ctx, []string{wire.KindTurnEnded}, s.Since, s.Until, maxBypassRows)
		if err != nil {
			b.log.Warn("verify: cannot read the turns for the bypass stats", "err", err)
		} else {
			by := Bypass(rows, org)
			s.Bypass = &by
		}
	}
	return s, nil
}

// stats serves GET /v1/verify/stats?days=7|30&org=.
func (b *Broker) stats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days := 7
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n != 7 && n != 30 {
			server.Fail(w, server.Refuse(server.Invalid, "Give days as 7 or 30."))
			return
		}
		days = n
	}
	s, err := b.Stats(r.Context(), days, strings.TrimSpace(q.Get("org")))
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, s)
}
