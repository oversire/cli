package aijobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/server"
)

// The record is that of the app: one record, and its hash is the day.
const (
	digestKind    = "ci-digest"
	digestSubject = "today"
)

// Facts reads the work that the digest tells.
type Facts struct {
	Runs     func(since time.Time) []ci.HistoryRun
	Sessions func() []session.DaemonSession // of the machine that runs the sessions
	Queued   func() int
	Intake   func() int
}

// Digest writes the digest of the morning. The local time zone of the home gives the day.
type Digest struct {
	o     Options
	facts Facts
}

func NewDigest(o Options, facts Facts) *Digest { return &Digest{o: o, facts: facts} }

// DigestRoutes serves the last digest record. home sends a call to the machine that writes it.
func (o Options) DigestRoutes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{{Pattern: "GET /v1/ci/digest", Access: server.Member, Handle: home(func(w http.ResponseWriter, _ *http.Request) {
		rec := work.CIDigest{Facts: []string{}}
		o.Out.Body(digestKind, digestSubject, &rec)
		server.WriteJSON(w, http.StatusOK, rec)
	})}}
}

// saved gives the record of the day.
func (d *Digest) saved(day string) (work.CIDigest, bool) {
	var rec work.CIDigest
	_, ok := d.o.Out.Body(digestKind, digestSubject, &rec)
	return rec, ok && rec.Day == day
}

// Due is true after the set hour when the day has no record, or a record with no summary that the AI can write now.
func (d *Digest) Due(now time.Time) bool {
	s := d.o.Settings.Now().AIJobs
	if !s.Digest || now.Hour() < s.DigestHour {
		return false
	}
	rec, ok := d.saved(now.Format(time.DateOnly))
	return !ok || rec.Summary == "" && d.o.AI.Ready()
}

// Make writes the record with the facts, and then again with the summary of the AI. With no engine, the facts are
// the digest.
func (d *Digest) Make(ctx context.Context, now time.Time) error {
	day := now.Format(time.DateOnly)
	rec, ok := d.saved(day)
	if !ok {
		rec = work.CIDigest{Day: day, Facts: d.lines(now)}
		if err := d.put(ctx, rec); err != nil {
			return err
		}
	}
	if rec.Summary != "" || !d.o.AI.Ready() || !d.o.Owns() {
		return nil
	}
	res, err := d.o.AI.RunAuto(ctx, ai.AITask{Schema: 1, ID: "digest:" + day, Kind: "digest",
		Input: ai.AIInput{Text: strings.Join(rec.Facts, "\n")}})
	if err != nil {
		return err
	}
	if rec.Summary = strings.TrimSpace(res.Text); rec.Summary == "" {
		return errors.New("The AI reply had no summary.")
	}
	return d.put(ctx, rec)
}

// put writes nothing after the daemon lost the automatic work.
func (d *Digest) put(ctx context.Context, rec work.CIDigest) error {
	if ctx.Err() != nil || !d.o.Owns() {
		return ctx.Err()
	}
	return d.o.Out.Put(digestKind, digestSubject, rec.Day, rec, 1)
}

// lines gives the facts of the last 24 hours.
func (d *Digest) lines(now time.Time) []string {
	var runs, passed, failed int
	byRepo := map[string]int{}
	for _, r := range d.facts.Runs(now.Add(-24 * time.Hour)) {
		runs++
		switch {
		case r.Run.Conclusion == "success":
			passed++
		case r.Run.Status == "completed" && r.Run.Conclusion == "failure":
			failed++
			byRepo[path.Base(r.Repo)]++
		}
	}
	out := []string{fmt.Sprintf("%d runs in the last 24 h: %d passed, %d failed.", runs, passed, failed)}
	if failed > 0 {
		repos := slices.SortedFunc(maps.Keys(byRepo), func(a, b string) int { return cmp.Or(byRepo[b]-byRepo[a], strings.Compare(a, b)) })
		for i, r := range repos {
			repos[i] = fmt.Sprintf("%s %d", r, byRepo[r])
		}
		out = append(out, "Failures: "+strings.Join(repos, ", ")+".")
	}
	if items := itemSessions(d.facts.Sessions()); len(items) > 0 {
		states := map[session.SessionPhase]int{}
		for _, s := range items {
			states[s.State]++
		}
		out = append(out, fmt.Sprintf("Sessions: %d work, %d wait for you, %d are done.",
			states[session.PhaseWorking], states[session.PhaseWaiting], states[session.PhaseDone]))
	}
	if n := d.facts.Queued(); n > 0 {
		out = append(out, fmt.Sprintf("%d items wait in the queue.", n))
	}
	if n := d.facts.Intake(); n > 0 {
		out = append(out, fmt.Sprintf("%d intake items wait for triage.", n))
	}
	return out
}

// urgency ranks the states of the sessions of one item, the most urgent first.
var urgency = []session.SessionPhase{session.PhaseWaiting, session.PhaseLimited, session.PhaseWorking, session.PhaseStarting, session.PhaseDone, session.PhaseFailed}

// itemSessions gives the most urgent session of each item. A plan session of many items counts for each of them.
// The Enhance and Groom sessions are not of an item, as in the app.
func itemSessions(all []session.DaemonSession) map[string]session.DaemonSession {
	out := map[string]session.DaemonSession{}
	for _, s := range all {
		if strings.HasPrefix(s.Key, "enhance:") || strings.HasPrefix(s.Key, "groom:") {
			continue
		}
		keys := session.PlanItems(s)
		if key, ok := session.ItemOf(s); ok && len(keys) == 0 {
			keys = []string{key}
		}
		for _, k := range keys {
			if old, ok := out[k]; !ok || slices.Index(urgency, s.State) < slices.Index(urgency, old.State) {
				out[k] = s
			}
		}
	}
	return out
}
