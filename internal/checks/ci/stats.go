package ci

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const oneDay = 24 * time.Hour

const (
	hungRatio   = 3.0   // run time over the median of the workflow
	hungFloor   = 30.0  // minutes: a shorter run is not hung
	hungMinRuns = 3     // runs for a median
	hungLimit   = 360.0 // minutes: 6 h is the job limit of GitHub Actions
	statsTop    = 20
	longestTop  = 10
	statsWeeks  = 4
)

var releaseName = regexp.MustCompile(`(?i)release|deploy|publish`)

// StatsQuery picks the runs of the stats. Days is 7 or 30. Findings gives the open findings of a repo.
type StatsQuery struct {
	Days     int
	Org      string
	Repos    []string
	Now      time.Time
	Findings func(repo string) int
}

// Org gives the owner of an owner/name repo.
func Org(repo string) string {
	org, _, _ := strings.Cut(repo, "/")
	return org
}

// Stats computes the CI stats of the last q.Days days and of the days before. The days are UTC days, and today counts.
func (b *Book) Stats(q StatsQuery) (checks.CIStats, error) {
	now := q.Now
	if now.IsZero() {
		now = b.now()
	}
	span := time.Duration(q.Days) * oneDay
	until := now.UTC().Truncate(oneDay).Add(oneDay)
	since := until.Add(-span)
	from := since.Add(-span)
	if weeks := until.Add(-statsWeeks * 7 * oneDay); weeks.Before(from) {
		from = weeks
	}
	hist, err := b.History(HistoryQuery{Repos: q.Repos, Since: from, Until: until, WithJobs: true})
	if err != nil {
		return checks.CIStats{}, err
	}
	hist = slices.DeleteFunc(hist, func(h HistoryRun) bool { return q.Org != "" && !strings.EqualFold(Org(h.Repo), q.Org) })

	var cur, prev []HistoryRun
	for _, h := range hist {
		switch at := h.Created(); {
		case !at.Before(since):
			cur = append(cur, h)
		case !at.Before(since.Add(-span)):
			prev = append(prev, h)
		}
	}
	hung := hungRuns(hist)
	s := checks.CIStats{
		Days: q.Days, Org: q.Org, Since: since, Until: until,
		Current: totals(cur, hung), Previous: totals(prev, hung),
		PreviousDays: previousDays(now, since, span),
		Daily:        daily(cur, prev, since, q.Days),
		ByTrigger:    byTrigger(cur),
		Weekly:       weekly(hist, until),
		Repos:        repoStats(cur, prev, q.Findings),
		Workflows:    workflowStats(cur),
		Longest:      longest(cur),
		FailThenPass: failThenPass(cur),
		RunnerWait:   runnerWait(cur),
		RerunTop:     rerunTop(cur),
		ReleaseShare: releaseShare(cur),
	}
	return s, nil
}

// previousDays gives the days of the period before since that the Book holds.
func previousDays(now, since time.Time, span time.Duration) int {
	oldest := now.Add(-runsKeep).UTC().Truncate(oneDay)
	start := since.Add(-span)
	if !oldest.After(start) {
		return int(span / oneDay)
	}
	return max(0, int(since.Sub(oldest)/oneDay))
}

func isRelease(h HistoryRun) bool {
	if h.Run.Event == "workflow_dispatch" || h.Run.Event == "repository_dispatch" {
		return true
	}
	return releaseName.MatchString(workflowOf(h.Run)) || releaseName.MatchString(h.Run.WorkflowPath)
}

func attempts(h HistoryRun) int { return max(h.Run.Attempt, len(h.Attempts), 1) }

// percentile gives the p-th percentile (0 to 1) of xs by the nearest rank. An empty list gives 0.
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

// hungRuns gives the keys of the hung runs. The median of a workflow comes from all runs of the query.
func hungRuns(hist []HistoryRun) map[string]bool {
	walls := map[string][]float64{}
	for _, h := range hist {
		if m := h.Minutes(); m > 0 {
			k := h.Repo + "\x00" + workflowOf(h.Run)
			walls[k] = append(walls[k], m)
		}
	}
	out := map[string]bool{}
	for _, h := range hist {
		m := h.Minutes()
		ms := walls[h.Repo+"\x00"+workflowOf(h.Run)]
		if m > hungLimit || len(ms) >= hungMinRuns && m > hungFloor && m > hungRatio*percentile(ms, 0.5) {
			out[h.Repo+"\x00"+h.Run.ID] = true
		}
	}
	return out
}

func totals(runs []HistoryRun, hung map[string]bool) checks.CITotals {
	var t checks.CITotals
	var walls []float64
	var passed, bad int
	for _, h := range runs {
		t.Runs++
		t.Minutes += h.Cost()
		if m := h.Minutes(); m > 0 {
			walls = append(walls, m)
		}
		switch c := h.Run.Conclusion; {
		case c == "success":
			passed++
		case failed(c):
			bad++
		}
		if attempts(h) > 1 {
			t.Reruns++
		}
		if hung[h.Repo+"\x00"+h.Run.ID] {
			t.Hung++
			t.HungMinutes += h.Cost()
		}
	}
	if n := passed + bad; n > 0 {
		t.PassRate, t.FailedRate = float64(passed)/float64(n), float64(bad)/float64(n)
	}
	t.MedianMinutes, t.P90Minutes = percentile(walls, 0.5), percentile(walls, 0.9)
	return t
}

func dayIndex(t, since time.Time) int { return int(t.Sub(since) / oneDay) }

func daily(cur, prev []HistoryRun, since time.Time, days int) []checks.CIStatsDay {
	out := make([]checks.CIStatsDay, days)
	for i := range out {
		out[i].Day = since.Add(time.Duration(i) * oneDay).Format(time.DateOnly)
	}
	for _, h := range cur {
		if i := dayIndex(h.Created(), since); i >= 0 && i < days {
			out[i].Minutes += h.Cost()
		}
	}
	start := since.Add(-time.Duration(days) * oneDay)
	for _, h := range prev {
		if i := dayIndex(h.Created(), start); i >= 0 && i < days {
			out[i].PreviousMinutes += h.Cost()
		}
	}
	return out
}

func byTrigger(runs []HistoryRun) []checks.CITriggerStats {
	at := map[string]int{}
	var out []checks.CITriggerStats
	for _, h := range runs {
		ev := cmp.Or(h.Run.Event, "other")
		i, ok := at[ev]
		if !ok {
			i = len(out)
			at[ev] = i
			out = append(out, checks.CITriggerStats{Event: ev})
		}
		out[i].Runs++
		out[i].Minutes += h.Cost()
	}
	sortBy(out, func(t checks.CITriggerStats) (float64, string) { return t.Minutes, t.Event })
	return nonNil(out)
}

// weekly gives the runs of each 7 days that end at until, oldest first.
func weekly(hist []HistoryRun, until time.Time) []checks.CIWeekStats {
	start := until.Add(-statsWeeks * 7 * oneDay)
	out := make([]checks.CIWeekStats, statsWeeks)
	for i := range out {
		out[i].WeekStart = start.Add(time.Duration(i*7) * oneDay).Format(time.DateOnly)
	}
	for _, h := range hist {
		t := h.Created()
		if t.Before(start) || !t.Before(until) {
			continue
		}
		i := dayIndex(t, start) / 7
		out[i].Runs++
		out[i].Minutes += h.Cost()
	}
	return out
}

func repoStats(cur, prev []HistoryRun, findings func(string) int) []checks.CIRepoStats {
	group := map[string][]HistoryRun{}
	for _, h := range cur {
		group[h.Repo] = append(group[h.Repo], h)
	}
	before := map[string]float64{}
	for _, h := range prev {
		before[h.Repo] += h.Cost()
		if _, ok := group[h.Repo]; !ok {
			group[h.Repo] = nil
		}
	}
	var out []checks.CIRepoStats
	for repo, runs := range group {
		t := totals(runs, nil)
		r := checks.CIRepoStats{Repo: repo, Org: Org(repo), Runs: t.Runs, Minutes: t.Minutes, PreviousMinutes: before[repo],
			PassRate: t.PassRate, MedianMinutes: t.MedianMinutes, P90Minutes: t.P90Minutes}
		if findings != nil {
			r.Findings = findings(repo)
		}
		out = append(out, r)
	}
	sortBy(out, func(r checks.CIRepoStats) (float64, string) { return r.Minutes, r.Repo })
	return nonNil(out)
}

func workflowStats(runs []HistoryRun) []checks.CIWorkflowStats {
	type acc struct {
		s      checks.CIWorkflowStats
		events map[string]float64
	}
	at := map[string]*acc{}
	var keys []string
	for _, h := range runs {
		k := h.Repo + "\x00" + workflowOf(h.Run)
		a, ok := at[k]
		if !ok {
			a = &acc{s: checks.CIWorkflowStats{Repo: h.Repo, Workflow: workflowOf(h.Run)}, events: map[string]float64{}}
			at[k] = a
			keys = append(keys, k)
		}
		a.s.Path = cmp.Or(a.s.Path, h.Run.WorkflowPath)
		a.s.Runs++
		a.s.Minutes += h.Cost()
		a.events[cmp.Or(h.Run.Event, "other")] += h.Cost()
		if failed(h.Run.Conclusion) {
			a.s.Failed++
		}
	}
	var out []checks.CIWorkflowStats
	for _, k := range keys {
		a := at[k]
		evs := make([]string, 0, len(a.events))
		for e := range a.events {
			evs = append(evs, e)
		}
		sort.Slice(evs, func(i, j int) bool {
			if a.events[evs[i]] != a.events[evs[j]] {
				return a.events[evs[i]] > a.events[evs[j]]
			}
			return evs[i] < evs[j]
		})
		a.s.Trigger = strings.Join(evs, ", ")
		a.s.AvgMinutes = a.s.Minutes / float64(a.s.Runs)
		out = append(out, a.s)
	}
	sortBy(out, func(w checks.CIWorkflowStats) (float64, string) { return w.Minutes, w.Repo + "\x00" + w.Workflow })
	return nonNil(out[:min(len(out), statsTop)])
}

func longest(runs []HistoryRun) []checks.CILongRun {
	var out []checks.CILongRun
	for _, h := range runs {
		m := h.Minutes()
		if m <= 0 {
			continue
		}
		r := checks.CILongRun{Repo: h.Repo, Workflow: workflowOf(h.Run), Run: h.Run.ID, Number: h.Run.Number, URL: h.Run.URL, Minutes: m,
			Conclusion: h.Run.Conclusion, Event: h.Run.Event}
		if at := h.Created(); !at.IsZero() {
			at = at.UTC()
			r.At = &at
		}
		out = append(out, r)
	}
	sortBy(out, func(r checks.CILongRun) (float64, string) { return r.Minutes, r.Repo + "\x00" + r.Run })
	return nonNil(out[:min(len(out), longestTop)])
}

// failThenPass finds a failed attempt or run, then a pass of the same workflow on the same commit.
func failThenPass(runs []HistoryRun) []checks.CIFailThenPass {
	var out []checks.CIFailThenPass
	open := map[string]checks.CIFailThenPass{}
	for _, h := range runs {
		if h.Run.HeadSha == "" {
			continue
		}
		k := h.Repo + "\x00" + workflowOf(h.Run) + "\x00" + h.Run.HeadSha
		var lost float64
		for _, a := range h.Attempts {
			if failed(a.Conclusion) {
				lost += a.Minutes
			}
		}
		pending, ok := open[k]
		switch {
		case h.Run.Conclusion == "success" && ok:
			pending.PassedRun = h.Run.ID
			pending.Minutes += lost
			out = append(out, pending)
			delete(open, k)
		case h.Run.Conclusion == "success" && lost > 0:
			out = append(out, checks.CIFailThenPass{Repo: h.Repo, Workflow: workflowOf(h.Run), Event: h.Run.Event, SHA: h.Run.HeadSha,
				FailedRun: h.Run.ID, PassedRun: h.Run.ID, Minutes: lost})
		case failed(h.Run.Conclusion) && !ok:
			open[k] = checks.CIFailThenPass{Repo: h.Repo, Workflow: workflowOf(h.Run), Event: h.Run.Event, SHA: h.Run.HeadSha,
				FailedRun: h.Run.ID, Minutes: h.Cost()}
		case failed(h.Run.Conclusion):
			pending.Minutes += h.Cost()
			open[k] = pending
		}
	}
	return nonNil(out[:min(len(out), statsTop)])
}

// runnerWait reads the wait of each job from its queue time to its start. A run without jobs gives its own wait.
func runnerWait(runs []HistoryRun) checks.CIRunnerWait {
	var all []float64
	repos := map[string][]float64{}
	add := func(repo string, from, to time.Time) {
		if from.IsZero() || to.IsZero() || to.Before(from) {
			return
		}
		s := to.Sub(from).Seconds()
		all = append(all, s)
		repos[repo] = append(repos[repo], s)
	}
	for _, h := range runs {
		if len(h.Jobs) == 0 {
			add(h.Repo, parseTime(h.Run.CreatedAt), parseTime(h.Run.StartedAt))
			continue
		}
		for _, j := range h.Jobs {
			add(h.Repo, parseTime(j.CreatedAt), parseTime(j.StartedAt))
		}
	}
	w := checks.CIRunnerWait{MedianSeconds: percentile(all, 0.5), P90Seconds: percentile(all, 0.9)}
	for repo, xs := range repos {
		if m := percentile(xs, 0.5); m > w.TopRepoSeconds || m == w.TopRepoSeconds && m > 0 && repo < w.TopRepo {
			w.TopRepo, w.TopRepoSeconds = repo, m
		}
	}
	return w
}

func rerunTop(runs []HistoryRun) *checks.CIRerunTop {
	n := map[string]int{}
	for _, h := range runs {
		if attempts(h) > 1 {
			n[h.Repo]++
		}
	}
	var top *checks.CIRerunTop
	for repo, c := range n {
		if top == nil || c > top.Reruns || c == top.Reruns && repo < top.Repo {
			top = &checks.CIRerunTop{Repo: repo, Reruns: c}
		}
	}
	return top
}

func releaseShare(runs []HistoryRun) float64 {
	var all, rel float64
	for _, h := range runs {
		all += h.Cost()
		if isRelease(h) {
			rel += h.Cost()
		}
	}
	if all == 0 {
		return 0
	}
	return rel / all
}

// sortBy sorts by the value, large first, then by the name.
func sortBy[T any](xs []T, key func(T) (float64, string)) {
	slices.SortStableFunc(xs, func(a, b T) int {
		va, na := key(a)
		vb, nb := key(b)
		if c := cmp.Compare(vb, va); c != 0 {
			return c
		}
		return cmp.Compare(na, nb)
	})
}

func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}
