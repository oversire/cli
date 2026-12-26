package aijobs_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/aijobs"
	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/verify/finding"
	"github.com/oversire/cli/wire"
)

// The texts that tell the tasks apart.
const (
	digestTask = "morning digest"
	rankTask   = "rank CI waste findings"
	noteTask   = "what changed in the CI"
)

type service func(*http.Request) (*http.Response, error)

func (s service) RoundTrip(r *http.Request) (*http.Response, error) { return s(r) }

// jobsHome is a daemon with real stores and a fake AI service. Make it in a synctest bubble: the clock starts
// at the time of the test row.
type jobsHome struct {
	aijobs.Options
	t     *testing.T
	owns  bool
	found *finding.Store

	mu    sync.Mutex
	tasks []string // the body of each call that is not a Test of the engine
	fails int      // the next tasks that the service refuses
	reply func(body string) string
	hold  chan struct{} // a task waits for its close
}

// newJobsHome makes a home with AI on and the digest after 8:00 UTC. used is the count of automatic tasks of the day.
func newJobsHome(t *testing.T, at time.Time, used int) *jobsHome {
	t.Helper()
	dir, began := t.TempDir(), time.Now()
	now := func() time.Time { return at.Add(time.Since(began)) }
	h := &jobsHome{t: t, owns: true, reply: func(string) string { return "Fine." }}
	book, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	if err != nil {
		t.Fatal(err)
	}
	h.Settings = book
	h.edit(settings.Engine, map[string]any{"enabled": true, "baseURL": "http://ai.test", "model": "m"})
	h.edit(settings.AIJobs, map[string]any{"ciExplain": true, "digest": true, "digestHour": json.Number("8")})
	state := filepath.Join(dir, "ai.json")
	if used > 0 {
		b, _ := json.Marshal(map[string]any{"date": at.Format(time.DateOnly), "today": map[string]any{"automatic": used}, "status": used})
		if err := os.WriteFile(state, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client := ai.New(ai.Options{Path: state, Settings: book,
		Vault: secret.NewKeychain(nil, "", "oversire.ai", filepath.Join(dir, "secrets"), nil), Key: ai.NewKeyEngine(&http.Client{Transport: service(h.serve)}),
		Usage: noUsage{}, Machine: func() string { return "mbp" }, Now: now, Log: slog.New(slog.DiscardHandler)})
	if err := client.SetKey(context.Background(), wire.AIKeySet{Key: "test-key-0001"}); err != nil {
		t.Fatal(err)
	}
	oplog, err := fleet.Open(filepath.Join(dir, "store.db"), store.Shapes(), now)
	if err != nil {
		t.Fatal(err)
	}
	h.found, err = finding.OpenStore(filepath.Join(dir, "findings.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { oplog.Close(); h.found.Close() })
	h.AI, h.Now, h.Log = client, now, slog.New(slog.DiscardHandler)
	h.Owns = func() bool { return h.owns }
	h.Out = ai.NewOutputs(fleet.NewCollection[wire.AIOutput](oplog, "ai-outputs", func() string { return "mbp" }), now)
	return h
}

func (h *jobsHome) edit(section settings.Section, values map[string]any) {
	h.t.Helper()
	if _, err := h.Settings.Edit(context.Background(), server.Who{Type: wire.ActorHuman}, section, func(m map[string]any) error {
		for k, v := range values {
			m[k] = v
		}
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *jobsHome) serve(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	body := string(b)
	answer := func(code int, v any) (*http.Response, error) {
		out, _ := json.Marshal(v)
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(out)))}, nil
	}
	text := "OK"
	if !strings.Contains(body, "Reply with OK.") {
		h.mu.Lock()
		h.tasks = append(h.tasks, body)
		refuse, hold := h.fails > 0, h.hold
		h.fails--
		h.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if refuse {
			return answer(http.StatusBadRequest, map[string]any{"error": map[string]any{"message": "no"}})
		}
		text = h.reply(body)
	}
	return answer(http.StatusOK, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": text}}}})
}

// count gives the tasks whose body holds part.
func (h *jobsHome) count(part string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, b := range h.tasks {
		if strings.Contains(b, part) {
			n++
		}
	}
	return n
}

func TestDigestRoute(t *testing.T) {
	h := newJobsHome(t, time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), 0)
	get := func() (rec wire.CIDigest) {
		w := httptest.NewRecorder()
		h.DigestRoutes(func(f http.HandlerFunc) http.HandlerFunc { return f })[0].Handle(w, httptest.NewRequest("GET", "/v1/ci/digest", nil))
		if err := wire.Decode(w.Body.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	if rec := get(); rec.Day != "" || rec.Facts == nil {
		t.Errorf("no record: %+v", rec)
	}
	saved := wire.CIDigest{Day: "2026-10-01", Facts: []string{"1 runs."}, Summary: "Fine."}
	if err := h.Out.Put("ci-digest", "today", saved.Day, saved, 1); err != nil {
		t.Fatal(err)
	}
	if rec := get(); !reflect.DeepEqual(rec, saved) {
		t.Errorf("record %+v", rec)
	}
}

type digestRecord struct {
	Day, Summary string
	Facts        []string
}

func (h *jobsHome) digest() (digestRecord, bool) {
	var d digestRecord
	_, ok := h.Out.Body("ci-digest", "today", &d)
	return d, ok
}

// runner makes a runner as at a start of the daemon.
func (h *jobsHome) runner(explain func(context.Context, string, wire.CIRun) error) *aijobs.Runner {
	facts := aijobs.Facts{Runs: func(time.Time) []ci.HistoryRun { return nil }, Sessions: func() []wire.DaemonSession { return nil },
		Queued: func() int { return 0 }, Intake: func() int { return 0 }}
	stats := func(context.Context, int) (cur, prev wire.CITotals, since, until time.Time, err error) {
		return cur, prev, h.Now().Add(-7 * 24 * time.Hour), h.Now(), nil
	}
	return aijobs.NewRunner(h.Options, explain, aijobs.NewDigest(h.Options, facts),
		aijobs.NewFindings(h.Options, h.found, stats, func(wire.VerifyFinding) {}))
}

// live runs one life of the daemon for d.
func (h *jobsHome) live(d time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r := h.runner(nil)
	go func() {
		defer close(done)
		if err := r.Run(ctx); err != nil {
			h.t.Error(err)
		}
	}()
	time.Sleep(d)
	cancel()
	<-done
}

func TestRunner(t *testing.T) {
	tuesday := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	monday := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		at      time.Time
		lives   []time.Duration // one life of the daemon each
		fails   int
		off     settings.Section // the section with the switch that is off
		key     string
		client  bool // the daemon does not have the automatic work
		saved   bool // the day has its summary
		digests int
		summary string
		ranks   int
	}{
		{name: "one time after the hour", at: tuesday, lives: []time.Duration{17 * time.Hour}, digests: 1, summary: "Fine."},
		{name: "not before the hour", at: tuesday, lives: []time.Duration{time.Hour}},
		{name: "not two times a day after a restart", at: tuesday, lives: []time.Duration{3 * time.Hour, time.Hour}, digests: 1, summary: "Fine."},
		{name: "a failed summary waits one hour", at: monday, fails: 3, lives: []time.Duration{59 * time.Minute}, digests: 1, ranks: 1},
		{name: "a failed summary gets one more try", at: tuesday.Add(3 * time.Hour), fails: 1, lives: []time.Duration{61 * time.Minute}, digests: 2, summary: "Fine."},
		{name: "a failed summary after a restart", at: tuesday.Add(3 * time.Hour), fails: 1, lives: []time.Duration{10 * time.Minute, time.Minute}, digests: 2, summary: "Fine."},
		{name: "a summary that is there", at: tuesday.Add(3 * time.Hour), saved: true, lives: []time.Duration{time.Hour}, summary: "Saved."},
		{name: "findings on Monday", at: monday, lives: []time.Duration{3 * time.Hour, time.Hour}, digests: 1, summary: "Fine.", ranks: 1},
		{name: "no ownership", at: monday, client: true, lives: []time.Duration{time.Hour}},
		{name: "digest off", at: tuesday.Add(3 * time.Hour), off: settings.AIJobs, key: "digest", lives: []time.Duration{time.Hour}},
		{name: "AI off", at: monday, off: settings.Engine, key: "enabled", lives: []time.Duration{time.Hour}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newJobsHome(t, tc.at, 0)
				f, _, err := h.found.Upsert(finding.Candidate{Detector: "noTimeout", Repo: "o/r", Subject: "ci.yml", Title: "No timeout",
					Severity: wire.SeverityHigh, Fix: wire.FixWorkOrder})
				if err != nil {
					t.Fatal(err)
				}
				h.reply = func(body string) string {
					switch {
					case strings.Contains(body, rankTask):
						return `{"findings":[{"id":"` + f.ID + `","why":"It hangs.","fix":"item"}]}`
					case strings.Contains(body, noteTask):
						return "Minutes went up."
					}
					return "Fine."
				}
				h.owns, h.fails = !tc.client, tc.fails
				if tc.off != "" {
					h.edit(tc.off, map[string]any{tc.key: false})
				}
				if tc.saved {
					if err := h.Out.Put("ci-digest", "today", tc.at.Format(time.DateOnly), digestRecord{Day: tc.at.Format(time.DateOnly), Summary: "Saved."}, 1); err != nil {
						t.Fatal(err)
					}
				}
				for _, d := range tc.lives {
					h.live(d)
				}
				rec, _ := h.digest()
				if got := h.count(digestTask); got != tc.digests || rec.Summary != tc.summary {
					t.Errorf("%d digest calls, summary %q", got, rec.Summary)
				}
				if ranks, notes := h.count(rankTask), h.count(noteTask); ranks != tc.ranks || notes != tc.ranks {
					t.Errorf("%d rank calls, %d note calls", ranks, notes)
				}
			})
		})
	}
}

func TestFailedRun(t *testing.T) {
	at := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	failure := func(updated time.Time) wire.CIRun {
		return wire.CIRun{ID: "9", WorkflowName: "test", Status: "completed", Conclusion: "failure", URL: runURL, UpdatedAt: updated.Format(time.RFC3339)}
	}
	for _, tc := range []struct {
		name    string
		run     func(*wire.CIRun)
		watched bool
		saved   bool
		used    int
		off     bool
		client  bool
		reads   int // of the poller
		request bool
		calls   int
		nextDay int // the calls after a second failed run on the next day
	}{
		{name: "a new failure", calls: 1},
		{name: "a watched run", watched: true},
		{name: "an old failure", run: func(r *wire.CIRun) { r.UpdatedAt = at.Add(-time.Minute).Format(time.RFC3339) }},
		{name: "a second attempt that passed", run: func(r *wire.CIRun) { r.Attempt, r.Conclusion = 2, "success" }},
		{name: "a run with a record", saved: true},
		{name: "the last call of the day", used: 299, calls: 1},
		{name: "the call limit of the day", used: 300, nextDay: 1},
		{name: "the switch is off", off: true},
		{name: "no ownership", client: true},
		{name: "two reads of the poller", reads: 2, calls: 1},
		{name: "a request at the same time", request: true, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newJobsHome(t, at, tc.used)
				h.owns = !tc.client
				h.reply = func(string) string { return `{"cause":"The store keeps 2 rows.","fix":"Keep 3."}` }
				if tc.off {
					h.edit(settings.AIJobs, map[string]any{"ciExplain": false})
				}
				if tc.saved {
					if err := h.Out.Put("ci-explanation", runURL+"#1", "h", map[string]string{"cause": "c"}, 100); err != nil {
						t.Fatal(err)
					}
				}
				oplog, err := fleet.Open(filepath.Join(t.TempDir(), "ci.db"), store.Shapes(), h.Now)
				if err != nil {
					t.Fatal(err)
				}
				defer oplog.Close()
				explainer := ci.NewExplainer(repo{}, oplog, nil, owned{aijobs.NewCause(h.AI, h.Out, repo{}, repo{}, repo{})},
					ci.NewLimiter(time.Minute, h.Now), nil)
				r := h.runner(explainer.Auto)
				run := failure(h.Now())
				if tc.run != nil {
					tc.run(&run)
				}
				if tc.request {
					h.hold = make(chan struct{})
				}
				read := func(run wire.CIRun) {
					r.Failed("o/r", []wire.CIRun{run}, func(wire.CIRun) bool { return tc.watched })
					synctest.Wait()
				}
				for range max(tc.reads, 1) {
					read(run)
				}
				if tc.request {
					go func() {
						if res, err := explainer.Explain(context.Background(), "9", wire.CIExplainRequest{Repo: "o/r"}); err != nil || res.Cause == "" {
							t.Error(res, err)
						}
					}()
					synctest.Wait()
					close(h.hold)
					synctest.Wait()
				}
				if got := h.count("Workflow: "); got != tc.calls {
					t.Fatalf("%d calls", got)
				}
				var rec struct{ Cause string }
				if _, ok := h.Out.Body("ci-explanation", runURL+"#1", &rec); ok != (tc.calls > 0 || tc.saved) {
					t.Errorf("record %v", ok)
				}
				if tc.nextDay > 0 {
					time.Sleep(24 * time.Hour)
					next := failure(h.Now())
					next.URL += "0"
					read(next)
					if got := h.count("Workflow: "); got != tc.nextDay {
						t.Errorf("%d calls on the next day", got)
					}
				}
			})
		})
	}
}

func TestDigestFacts(t *testing.T) {
	now := time.Date(2026, 10, 1, 20, 0, 0, 0, time.UTC)
	run := func(name, id, conclusion, sha, workflow string, at time.Time) ci.HistoryRun {
		return ci.HistoryRun{Repo: name, Run: wire.CIRun{ID: id, Status: "completed", Conclusion: conclusion, HeadSha: sha,
			WorkflowName: workflow, CreatedAt: at.Format(time.RFC3339)}}
	}
	day := func(hour, minute int) time.Time { return time.Date(2026, 10, 1, hour, minute, 0, 0, time.UTC) }
	history := []ci.HistoryRun{
		run("o/r", "1", "failure", "a", "ci", day(10, 0)), run("o/r", "2", "success", "a", "ci", day(10, 10)),
		run("o/r", "3", "success", "b", "ci", day(11, 0)), run("o/r", "4", "failure", "b", "ci", day(11, 10)),
		run("o/r", "5", "failure", "c", "ci", day(12, 0)), run("o/r", "6", "success", "c", "lint", day(12, 5)),
		run("o/old", "7", "failure", "d", "ci", time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)),
	}
	session := func(key string, state wire.SessionPhase) wire.DaemonSession {
		return wire.DaemonSession{Key: key, State: state}
	}
	for _, tc := range []struct {
		name           string
		sessions       []wire.DaemonSession
		queued, intake int
		want           []string
	}{
		{name: "runs and queue", queued: 2,
			want: []string{"6 runs in the last 24 h: 3 passed, 3 failed.", "Failures: r 3.", "2 items wait in the queue."}},
		{name: "sessions and intake", intake: 3, sessions: []wire.DaemonSession{
			session("work:A-1", wire.PhaseWorking), session("work:A-1", wire.PhaseWaiting), session("work:A-2", wire.PhaseDone),
			session("plan:A-3+A-4", wire.PhaseWorking), session("enhance:A-5", wire.PhaseWorking)},
			want: []string{"6 runs in the last 24 h: 3 passed, 3 failed.", "Failures: r 3.",
				"Sessions: 2 work, 1 wait for you, 1 are done.", "3 intake items wait for triage."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newJobsHome(t, now, 0)
				h.edit(settings.Engine, map[string]any{"enabled": false})
				facts := aijobs.Facts{
					Runs: func(since time.Time) []ci.HistoryRun {
						return slices.DeleteFunc(slices.Clone(history), func(r ci.HistoryRun) bool { return r.Created().Before(since) })
					},
					Sessions: func() []wire.DaemonSession { return tc.sessions },
					Queued:   func() int { return tc.queued }, Intake: func() int { return tc.intake },
				}
				if err := aijobs.NewDigest(h.Options, facts).Make(context.Background(), now); err != nil {
					t.Fatal(err)
				}
				if got, ok := h.digest(); !ok || got.Day != "2026-10-01" || !slices.Equal(got.Facts, tc.want) {
					t.Fatalf("%v %q", ok, got.Facts)
				}
			})
		})
	}
}
