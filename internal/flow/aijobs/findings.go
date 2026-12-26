package aijobs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/core/app"
)

// The limits of the input and of the note.
const (
	maxFindings = 40
	noteLines   = 4
	statDays    = 7
)

var errRuns = errors.New("The job runs now.") //nolint:staticcheck // a person reads the text

// FindingStore reads the findings and keeps the result of the AI (*finding.Store).
type FindingStore interface {
	List(q finding.Query) (checks.VerifyFindingsPage, error)
	PutAI(in checks.VerifyFindingsAI) (int, []checks.VerifyFinding, error)
	Note() (checks.VerifyNote, bool, error)
}

// Stats gives the CI totals of the last days and of the days before.
type Stats func(ctx context.Context, days int) (current, previous checks.CITotals, since, until time.Time, err error)

// Findings ranks the active findings and writes the What changed note, one time each ISO week.
type Findings struct {
	o       Options
	st      FindingStore
	stats   Stats
	changed func(checks.VerifyFinding)

	running sync.Mutex
	mu      sync.Mutex
	partial string // the week of a result with a failed task
}

// NewFindings makes the job. changed gets each finding that a result changed.
func NewFindings(o Options, st FindingStore, stats Stats, changed func(checks.VerifyFinding)) *Findings {
	return &Findings{o: o, st: st, stats: stats, changed: changed}
}

func isoWeek(t time.Time) string {
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

// Due is true on Monday after the digest hour when the week has no full result and the AI is ready.
func (f *Findings) Due(now time.Time) bool {
	if now.Weekday() != time.Monday || now.Hour() < f.o.Settings.Now().AIJobs.DigestHour || !f.o.AI.Ready() {
		return false
	}
	note, ok, err := f.st.Note()
	if err != nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return !ok || note.Week != isoWeek(now) || f.partial == note.Week
}

// Actions gives "Rank again" for the table of the daemon.
func (f *Findings) Actions() []app.Action {
	return []app.Action{{ID: "finding.rank", Title: "Rank findings again", Kind: app.ActionChange, Command: "verify findings rank",
		Help: "Asks the AI engine to rank the active findings again and to write the What changed note.",
		Run: func(ctx context.Context, _ app.Call) (app.Answer, error) {
			// The two AI calls can take longer than the wait of a call. The result still goes to the store.
			n, err := f.Rank(context.WithoutCancel(ctx))
			if errors.Is(err, errRuns) || errors.Is(err, ai.ErrNotConfigured) {
				return app.Answer{}, app.NotAllowed("%s", err)
			}
			if err != nil {
				return app.Answer{}, err
			}
			return app.Answer{Summary: fmt.Sprintf("Ranked %d findings.", n), Data: map[string]int{"updated": n}}, nil
		}}}
}

// Rank runs the rank task and the note task for a person, and writes one result.
func (f *Findings) Rank(ctx context.Context) (int, error) { return f.rank(ctx, false) }

// rank keeps the old result of the week for a task that failed. auto: the job asks.
func (f *Findings) rank(ctx context.Context, auto bool) (int, error) {
	if !f.running.TryLock() {
		return 0, errRuns
	}
	defer f.running.Unlock()
	now := f.o.Now()
	week := isoWeek(now)
	list, err := f.costliest()
	if err != nil {
		return 0, err
	}
	current, previous, since, until, statsErr := f.stats(ctx, statDays)
	var facts, before []string
	if statsErr == nil {
		facts, before = factLines(current), factLines(previous)
	}
	r := &rankRun{f: f, auto: auto, failure: statsErr,
		out: checks.VerifyFindingsAI{Week: week, At: now.UTC(), Findings: []checks.VerifyFindingAI{}}}
	r.rank(ctx, list, facts)
	r.note(ctx, list, facts, before, checks.VerifyNotePeriod{Since: since, Until: until})
	return f.write(ctx, r)
}

// costliest gives the active findings that the job reads.
func (f *Findings) costliest() ([]checks.VerifyFinding, error) {
	page, err := f.st.List(finding.Query{Limit: 200, States: []checks.VerifyFindingState{checks.FindingNew, checks.FindingOpen, checks.FindingInProgress}})
	if err != nil {
		return nil, err
	}
	list := page.Findings
	slices.SortFunc(list, func(a, b checks.VerifyFinding) int {
		return cmp.Or(cmp.Compare(b.Minutes30d, a.Minutes30d), strings.Compare(a.ID, b.ID))
	})
	return list[:min(len(list), maxFindings)], nil
}

// rankRun is the result of the two tasks of one run, and the first failure of them.
type rankRun struct {
	f       *Findings
	auto    bool
	out     checks.VerifyFindingsAI
	failure error
}

// reply runs one task. false: the daemon does not have the automatic work, or the task failed.
func (r *rankRun) reply(ctx context.Context, kind, id string, in ai.AIInput) (ai.AIResult, bool) {
	if !r.f.o.Owns() {
		return ai.AIResult{}, false
	}
	ask := r.f.o.AI.Run
	if r.auto {
		ask = r.f.o.AI.RunAuto
	}
	res, err := ask(ctx, ai.AITask{Schema: 1, ID: id + ":" + r.out.Week, Kind: kind, Input: in})
	r.failure = cmp.Or(r.failure, err)
	return res, err == nil
}

// rank runs the rank task.
func (r *rankRun) rank(ctx context.Context, list []checks.VerifyFinding, facts []string) {
	if len(list) == 0 {
		return
	}
	texts, ids := make([]string, len(list)), map[string]bool{}
	for i, x := range list {
		texts[i], ids[x.ID] = findingText(x), true
	}
	in := ai.AIInput{Text: strings.Join(texts, "\n\n"), Context: map[string]string{"facts": strings.Join(facts, "\n")}}
	res, ok := r.reply(ctx, "findingRank", "findings-rank", in)
	if !ok {
		return
	}
	ranked, ok := parseRank(res.Text, ids)
	if !ok {
		r.failure = cmp.Or(r.failure, errors.New("The AI reply had no rank.")) //nolint:staticcheck // a person reads the text
	}
	r.out.Findings, r.out.Model = append(r.out.Findings, ranked...), r.f.model(res.Engine)
}

// note runs the note task. It needs the CI facts.
func (r *rankRun) note(ctx context.Context, list []checks.VerifyFinding, facts, before []string, period checks.VerifyNotePeriod) {
	if len(facts) == 0 {
		return
	}
	var top []string
	for _, x := range list[:min(len(list), 5)] {
		top = append(top, x.Title+" ("+x.Repo+")")
	}
	in := ai.AIInput{Text: strings.Join(facts, "\n"), Context: map[string]string{"previous": strings.Join(before, "\n"), "findings": strings.Join(top, "\n")}}
	res, ok := r.reply(ctx, "ciNote", "ci-note", in)
	if !ok {
		return
	}
	text := parseNote(res.Text)
	if text == "" {
		r.failure = cmp.Or(r.failure, errors.New("The AI reply had no note.")) //nolint:staticcheck // a person reads the text
		return
	}
	r.out.Note = &checks.VerifyFindingsNote{Text: text, Period: period}
	r.out.Model = r.f.model(res.Engine)
}

// model names the model of an engine.
func (f *Findings) model(engine string) string {
	cfg := f.o.Settings.Now().Engine
	if engine != "local-cli" {
		return cfg.Model
	}
	return strings.Join(slices.DeleteFunc([]string{cfg.CLIHarness, cfg.CLIModel}, func(s string) bool { return s == "" }), " · ")
}

// write gives the result of a run to the store, and each changed finding to changed.
func (f *Findings) write(ctx context.Context, r *rankRun) (int, error) {
	f.mu.Lock()
	f.partial = ""
	if r.failure != nil {
		f.partial = r.out.Week
	}
	f.mu.Unlock()
	if ctx.Err() != nil || !f.o.Owns() {
		return 0, cmp.Or(ctx.Err(), errors.New("The daemon does not have the automatic work now.")) //nolint:staticcheck // a person reads the text
	}
	if len(r.out.Findings) == 0 && r.out.Note == nil {
		return 0, cmp.Or(r.failure, errors.New("No findings and no CI stats.")) //nolint:staticcheck // a person reads the text
	}
	n, changed, err := f.st.PutAI(r.out)
	for _, x := range changed {
		f.changed(x)
	}
	if err != nil {
		return 0, err
	}
	// A job tries a failed task again in an hour. A person has the result of the other task now.
	if r.auto {
		return n, r.failure
	}
	return n, nil
}

// findingText is the text of one finding for the rank task. Summaries only.
func findingText(f checks.VerifyFinding) string {
	cost := "cost unknown"
	if m := cmp.Or(f.Minutes30d, f.Evidence.Minutes); m != 0 {
		cost = grouped(m) + " min in 30 days"
	}
	s := fmt.Sprintf("%s · %s · %s · %s · %s\n%s", f.ID, f.Repo, f.Detector, f.Severity, cost, f.Title)
	if w := cmp.Or(f.Subject, f.Workflow); w != "" {
		s += "\nFile: " + w
	}
	if f.Rule != "" {
		s += "\nRule: " + f.Rule
	}
	e := f.Evidence
	first := strconv.Itoa(e.Count) + " cases"
	if e.Count == 1 {
		first = "1 case"
	}
	if e.Minutes != 0 {
		first += ", " + grouped(e.Minutes) + " min"
	}
	if e.Note != "" {
		first += " (" + e.Note + ")"
	}
	lines := []string{first}
	for _, r := range e.Runs[:min(len(e.Runs), 8)] {
		line := "Run"
		if r.Number != 0 {
			line += " #" + strconv.Itoa(r.Number)
		}
		if r.Minutes != 0 {
			line += ", " + grouped(r.Minutes) + " min"
		}
		lines = append(lines, line+": "+r.URL)
	}
	return s + "\nEvidence: " + strings.Join(lines, "; ")
}

func factLines(t checks.CITotals) []string {
	out := []string{"CI runs: " + strconv.Itoa(t.Runs), "CI minutes: " + grouped(t.Minutes),
		fmt.Sprintf("Pass rate: %d%%", int(math.Round(t.PassRate*100))),
		fmt.Sprintf("Median run: %.1f min, p90: %.1f min", t.MedianMinutes, t.P90Minutes), "Reruns: " + strconv.Itoa(t.Reruns)}
	if t.Hung > 0 {
		hung := "Hung runs: " + strconv.Itoa(t.Hung)
		if t.HungMinutes != 0 {
			hung += ", " + grouped(t.HungMinutes) + " min"
		}
		out = append(out, hung)
	}
	return out
}

// grouped gives 4699 as "4,699".
func grouped(x float64) string {
	s := strconv.FormatInt(int64(math.Round(x)), 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// parseRank gives the ranked findings of ids, with the ranks 1, 2, 3 in the order of the reply. false: no JSON.
func parseRank(reply string, ids map[string]bool) ([]checks.VerifyFindingAI, bool) {
	raw, ok := ai.Object(reply)
	var o struct{ Findings []map[string]any }
	if !ok || json.Unmarshal(raw, &o) != nil || o.Findings == nil {
		return nil, false
	}
	var out []checks.VerifyFindingAI
	seen := map[string]bool{}
	for i, x := range o.Findings {
		a, ok := rankedFinding(x, i+1, ids)
		if !ok || seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		out = append(out, a)
	}
	slices.SortStableFunc(out, func(a, b checks.VerifyFindingAI) int { return cmp.Compare(a.Rank, b.Rank) })
	for i := range out {
		out[i].Rank = i + 1
	}
	return out, true
}

// rankedFinding reads one entry of the reply. rank is its rank when the entry gives none.
// false: the entry has no known id, no why or no known fix.
func rankedFinding(x map[string]any, rank int, ids map[string]bool) (checks.VerifyFindingAI, bool) {
	id, _ := x["id"].(string)
	why, hasWhy := x["why"].(string)
	word, _ := x["fix"].(string)
	fix := checks.VerifyFixKind(word)
	if !ids[id] || !hasWhy || !fix.Valid() {
		return checks.VerifyFindingAI{}, false
	}
	a := checks.VerifyFindingAI{ID: id, Rank: rank, Why: twoSentences(why), Fix: fix}
	if n, ok := x["rank"].(float64); ok && n == math.Trunc(n) {
		a.Rank = int(n)
	}
	if word, _ := x["fixShape"].(string); fix == checks.FixWorkOrder && checks.VerifyFixShape(word).Valid() {
		a.FixShape = checks.VerifyFixShape(word)
	}
	if diff, _ := x["diff"].(string); strings.TrimSpace(diff) != "" {
		a.Diff = diff
	}
	steps, _ := x["steps"].([]any)
	for _, step := range steps {
		if s, _ := step.(string); strings.TrimSpace(s) != "" {
			a.Steps = append(a.Steps, strings.TrimSpace(s))
		}
	}
	return a, true
}

// twoSentences gives the first two sentences of s on one line.
func twoSentences(s string) string {
	t := strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	ends := 0
	for i := range len(t) {
		if strings.IndexByte(".!?", t[i]) >= 0 && (i+1 == len(t) || t[i+1] == ' ') {
			if ends++; ends == 2 {
				return t[:i+1]
			}
		}
	}
	return t
}

// parseNote gives the lines of the note with no empty lines and no list marks. "": the reply is empty.
func parseNote(reply string) string {
	var lines []string
	for l := range strings.SplitSeq(ai.Unfenced(reply), "\n") {
		if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*•# \t")); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines[:min(len(lines), noteLines)], "\n")
}
