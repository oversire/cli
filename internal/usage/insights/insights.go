// Package insights counts the numbers of the work for Home and Insights.
package insights

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/vendors"
)

// Events gives the event rows and the agent spans.
type Events interface {
	Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]event.Record, error)
	Usage() *usage.Store
}

// Docs gives what the daemon holds of the repos and of the activity of the projects.
type Docs interface {
	TrackedRepos(s settings.Settings) []string
	CodeUser() string // the login of the user on the code host
	Runs(repo string) ([]checks.CIRun, bool)
	Changes(repo string) ([]code.ChangeRequest, bool)
	Activity(prefix string, since time.Time) ([]source.ActivityEntry, error)
}

// Hosts gives the code host of a repo.
type Hosts interface {
	Host(repo string) (code.CodeHost, bool)
}

const (
	mergedKept = 30 * time.Minute // how long one search for merged pull requests holds
	mergeRows  = 1000             // the most merge events of one week
)

// Insights counts the numbers of Home and Insights.
type Insights struct {
	b        *twork.Board
	docs     Docs
	hosts    Hosts
	events   Events
	sessions *session.Book
	first    time.Weekday // the first day of a week, from the locale

	mu     sync.Mutex
	merged map[string]mergedList // by owner
}

type mergedList struct {
	since, at time.Time
	list      []code.ChangeRequest
}

func New(b *twork.Board, d Docs, hosts Hosts, ev Events, sessions *session.Book) *Insights {
	return &Insights{b: b, docs: d, hosts: hosts, events: ev, sessions: sessions, first: firstWeekday(locale()), merged: map[string]mergedList{}}
}

// locale gives the locale of the machine, for example en_US. "" means that the machine gives none.
func locale() string {
	if l := cmp.Or(os.Getenv("LC_ALL"), os.Getenv("LC_TIME")); l != "" {
		return l
	}
	// A service on macOS has no locale in its environment.
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if out, err := proc.Output(ctx, "", nil, "defaults", "read", "-g", "AppleLocale"); err == nil {
			return out
		}
	}
	return os.Getenv("LANG")
}

// firstWeekday follows the CLDR data for the region of a locale. No region gives Monday.
func firstWeekday(locale string) time.Weekday {
	_, rest, ok := strings.Cut(strings.ReplaceAll(locale, "-", "_"), "_")
	if !ok || len(rest) < 2 {
		return time.Monday
	}
	in := func(regions string) bool { return slices.Contains(strings.Fields(regions), rest[:2]) }
	switch {
	case in("AG AS BD BR BS BT BW BZ CA CO DM DO ET GT GU HK HN ID IL IN JM JP KE KH KR LA MH MM MO MT MX MZ NI NP PA PE PH PK PR PT PY SA SG SV TH TT TW UM US VE VI WS YE ZA ZW"):
		return time.Sunday
	case in("AF BH DJ DZ EG IQ IR JO KW LY OM QA SD SY"):
		return time.Saturday
	}
	return time.Monday
}

// Actions gives the entries of the table.
func (in *Insights) Actions() []app.Action {
	return []app.Action{{ID: "insights.summary", Title: "Insights", Kind: app.ActionRead, Command: "insights", Run: in.summary,
		Help: "Reads the counters of Home and Insights: failing and running runs, the CI pass rate of 7 days, open PRs and reviews, " +
			"your items, items closed and PRs merged this week, session hours this week."}}
}

// week is the calendar week of now in the local time of the home.
type week [8]time.Time // the start of each day, then the end of the week

func (w week) day(t time.Time) int {
	for d := range 7 {
		if !t.Before(w[d]) && t.Before(w[d+1]) {
			return d
		}
	}
	return -1
}

func midnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func (in *Insights) summary(ctx context.Context, _ app.Call) (app.Answer, error) {
	now := in.b.Options().Now().Local()
	var w week
	start := midnight(now).AddDate(0, 0, -(int(now.Weekday())-int(in.first)+7)%7)
	for d := range w {
		w[d] = start.AddDate(0, 0, d)
	}
	projects, err := in.b.Projects()
	if err != nil {
		return app.Answer{}, err
	}
	repos := in.docs.TrackedRepos(in.b.Options().Settings.Now())
	runs, failing, err := in.runs(repos, now)
	if err != nil {
		return app.Answer{}, err
	}
	prs, reviews := in.pulls(repos)
	items, progress, err := in.items(projects, w)
	if err != nil {
		return app.Answer{}, err
	}
	sessions, err := in.work(ctx, w)
	if err != nil {
		return app.Answer{}, err
	}
	merged := map[string]any{"thisWeek": nil, "perDay": nil}
	if days, ok := in.mergedPerDay(ctx, repos, w); ok {
		merged = map[string]any{"thisWeek": sum(days[:]), "perDay": days}
	}
	// The words of the app summary.
	runWord, reviewWord := "runs", "reviews"
	if failing == 1 {
		runWord = "run"
	}
	if reviews == 1 {
		reviewWord = "review"
	}
	return app.Answer{
		Summary: fmt.Sprintf("%d failing %s · %d %s wait · %d items in progress.", failing, runWord, reviews, reviewWord, progress),
		Data: map[string]any{"runs": runs, "prs": prs, "items": items, "merged": merged, "sessions": sessions,
			// The first day of the week that the counts of each day are of.
			"weekStart": w[0].Format(time.DateOnly)},
	}, nil
}

func sum(days []int) (n int) {
	for _, d := range days {
		n += d
	}
	return n
}

// runs counts the failing and the running runs, and the pass rate of 7 rolling days. It also gives the failing count.
func (in *Insights) runs(repos []string, now time.Time) (map[string]any, int, error) {
	ignored, err := in.b.Options().Store.Records("ignored-failures")
	if err != nil {
		return nil, 0, err
	}
	t := runTally{now: now, from: midnight(now).AddDate(0, 0, -6), ignored: ignored}
	for _, repo := range repos {
		list, _ := in.docs.Runs(repo)
		t.add(list)
	}
	daily := []*float64{}
	for _, d := range t.days {
		daily = append(daily, d.rate())
	}
	return map[string]any{"failing": t.failing, "running": t.running, "passRate7d": t.all.rate(), "passRateDaily": daily}, t.failing, nil
}

// runTally counts the CI runs of the tracked repos.
type runTally struct {
	from, now        time.Time
	ignored          map[string]json.RawMessage // the ignored failures
	failing, running int
	all              passRate
	days             [7]passRate
}

// add counts the runs of one repo. The newest run comes first.
func (t *runTally) add(list []checks.CIRun) {
	stuck := checks.StuckRuns(list, t.now)
	latest := map[string]bool{}
	for _, r := range list {
		completed := r.Status == "completed"
		if name := cmp.Or(r.WorkflowName, r.Name); !latest[name] {
			latest[name] = true
			// The id of an ignored failure is its run and attempt.
			if _, ok := t.ignored[fmt.Sprintf("%s#%d", r.URL, max(1, r.Attempt))]; completed && r.Conclusion == "failure" && !ok {
				t.failing++
			}
		}
		if !completed && !slices.ContainsFunc(stuck, func(s checks.StuckRun) bool { return s.Run.ID == r.ID && s.Run.Attempt == r.Attempt }) {
			t.running++
		}
		if completed {
			t.ended(r)
		}
	}
}

// ended counts a completed run that passed or failed in the 7 days.
func (t *runTally) ended(r checks.CIRun) {
	at, err := time.Parse(time.RFC3339, r.UpdatedAt)
	if r.Conclusion != "success" && r.Conclusion != "failure" || err != nil || at.After(t.now) || at.Before(t.from) {
		return
	}
	d := 0
	for d < 6 && !at.Before(t.from.AddDate(0, 0, d+1)) {
		d++
	}
	t.all.add(r.Conclusion == "success")
	t.days[d].add(r.Conclusion == "success")
}

// passRate counts the runs that passed or failed.
type passRate struct{ good, done int }

func (p *passRate) add(good bool) {
	p.done++
	if good {
		p.good++
	}
}

// rate gives nil with no run.
func (p passRate) rate() *float64 {
	if p.done == 0 {
		return nil
	}
	r := float64(p.good) / float64(p.done)
	return &r
}

// pulls counts the open pull requests and the reviews that wait for the user. It also gives the review count.
func (in *Insights) pulls(repos []string) (map[string]any, int) {
	user := in.docs.CodeUser()
	var open, reviews int
	var oldest time.Time
	for _, repo := range repos {
		list, _ := in.docs.Changes(repo)
		open += len(list)
		for _, p := range list {
			if p.IsDraft || strings.EqualFold(p.Author.Login, user) {
				continue
			}
			reviews++
			if at, err := time.Parse(time.RFC3339, p.CreatedAt); err == nil && (oldest.IsZero() || at.Before(oldest)) {
				oldest = at
			}
		}
	}
	var first any
	if !oldest.IsZero() {
		first = twork.Stamp(oldest)
	}
	return map[string]any{"open": open, "reviewsWaiting": reviews, "oldestReview": first}, reviews
}

// items counts the open items of the user and those that closed on each day of the week. It also gives the count in progress.
func (in *Insights) items(projects []twork.Snap, w week) (map[string]any, int, error) {
	var progress, todo int
	mine := map[string]bool{} // "store key|item id" of each item of the user
	for _, p := range projects {
		below, loaded := p.OpenBelow(), map[string]bool{}
		for _, i := range p.Items {
			loaded[i.ID] = true
		}
		for _, i := range p.Items {
			if !i.Mine(p.Me) {
				continue
			}
			mine[p.Summary.Ref.StoreKey()+"|"+i.ID] = true
			switch {
			case loaded[i.ParentID] || p.Finished(i, below):
			case p.Group(i.StatusOptionID) == source.StatusTodo:
				todo++
			default:
				progress++
			}
		}
	}
	activity, err := in.docs.Activity("", w[0])
	if err != nil {
		return nil, 0, err
	}
	// An item that closes, opens and closes again counts once on each day.
	var days [7]int
	seen := map[string]bool{}
	for _, e := range activity {
		key, d := e.ProjectKey+"|"+e.ItemID, w.day(e.At)
		if e.Change.Kind != "closed" || d < 0 || !mine[key] || seen[fmt.Sprintf("%s|%d", key, d)] {
			continue
		}
		seen[fmt.Sprintf("%s|%d", key, d)] = true
		days[d]++
	}
	return map[string]any{"mineInProgress": progress, "mineNotStarted": todo, "closedThisWeek": sum(days[:]), "closedPerDay": days}, progress, nil
}

// work counts the sessions and the hours that the agents worked on each day of the week.
func (in *Insights) work(ctx context.Context, w week) (map[string]any, error) {
	all := in.sessions.All()
	working := 0
	for _, s := range all {
		if s.State == session.PhaseWorking {
			working++
		}
	}
	spans, _, _, err := in.events.Usage().Spans(ctx, usage.SpanFilter{Since: w[0], Until: w[7]})
	if err != nil {
		return nil, err
	}
	lanes := map[[2]string][]usage.AgentSpan{}
	for _, s := range spans {
		k := [2]string{s.Session, s.Subagent}
		lanes[k] = append(lanes[k], s)
	}
	// The subagents of a session that work at the same time count once.
	var parts [7]map[string][]usage.Segment
	for d := range parts {
		parts[d] = map[string][]usage.Segment{}
	}
	for k, lane := range lanes {
		for _, g := range usage.Flatten(lane) {
			if g.Kind == usage.SpanYou {
				continue
			}
			for d := range parts {
				cut := g
				if cut.Start.Before(w[d]) {
					cut.Start = w[d]
				}
				if cut.End.After(w[d+1]) {
					cut.End = w[d+1]
				}
				if cut.End.After(cut.Start) {
					parts[d][k[0]] = append(parts[d][k[0]], cut)
				}
			}
		}
	}
	var days [7]float64
	var total int64
	tenth := func(ms int64) float64 { return math.Round(float64(ms)/360_000) / 10 }
	for d, bySession := range parts {
		var ms int64
		for _, segs := range bySession {
			ms += usage.Union(segs)
		}
		days[d], total = tenth(ms), total+ms
	}
	return map[string]any{"open": len(all), "working": working, "hoursThisWeek": tenth(total), "hoursPerDay": days}, nil
}

// mergedPerDay counts the merged pull requests of the user in the tracked repos. False: a search failed.
func (in *Insights) mergedPerDay(ctx context.Context, repos []string, w week) ([7]int, bool) {
	var days [7]int
	tracked, owners := map[string]bool{}, map[string]string{} // owner → one of its repos
	for _, r := range repos {
		tracked[strings.ToLower(r)] = true
		owner, _, _ := strings.Cut(r, "/")
		owners[strings.ToLower(owner)] = r
	}
	// The search row has no merge time. The event of the merge gives the day when the daemon saw it.
	merged, err := in.events.Between(ctx, []string{"pr.merged"}, w[0], w[7], mergeRows)
	if err != nil {
		in.b.Options().Log.Warn("insights: no merge events", "err", err) //nolint:sloglint // the line stays as it was
	}
	seen := map[string]time.Time{}
	for _, e := range merged {
		var p struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(e.Payload, &p) == nil {
			seen[p.URL] = e.At
		}
	}
	for owner, repo := range owners {
		list, ok := in.search(ctx, owner, repo, w[0])
		if !ok {
			return days, false
		}
		for _, p := range list {
			// https://<host>/<owner>/<repo>/pull/<n>
			parts := strings.Split(p.URL, "/")
			if len(parts) < 7 || !tracked[strings.ToLower(parts[3]+"/"+parts[4])] {
				continue
			}
			at, ok := seen[p.URL]
			if !ok {
				at, _ = time.Parse(time.RFC3339, p.UpdatedAt)
			}
			if d := w.day(at); d >= 0 {
				days[d]++
			}
		}
	}
	return days, true
}

// search gives the merged pull requests of one owner since the start of the week. It keeps them for 30 minutes.
func (in *Insights) search(ctx context.Context, owner, repo string, since time.Time) ([]code.ChangeRequest, bool) {
	now := in.b.Options().Now()
	in.mu.Lock()
	kept, ok := in.merged[owner]
	in.mu.Unlock()
	ok = ok && kept.since.Equal(since)
	if ok && now.Sub(kept.at) < mergedKept {
		return kept.list, true
	}
	h, found := in.hosts.Host(repo)
	searcher, can := h.(code.ChangeSearcher)
	if !found || !can {
		return nil, true
	}
	list, err := searcher.SearchChanges(vendors.WithUser(ctx), "author:@me is:merged merged:>="+since.Format(time.DateOnly), 100)
	if err != nil {
		in.b.Options().Log.Warn("insights: no merged pull requests", "owner", owner, "err", err) //nolint:sloglint // the line stays as it was
		return kept.list, ok                                                                     // an old list of this week is better than none
	}
	in.mu.Lock()
	in.merged[owner] = mergedList{since: since, at: now, list: list}
	in.mu.Unlock()
	return list, true
}
