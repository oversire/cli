package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

type fakeHub struct {
	mu      sync.Mutex
	reports []WaitReport
	answer  WaitReportAnswer
	err     error
	got     chan WaitReport
}

func (h *fakeHub) Report(_ context.Context, r WaitReport) (WaitReportAnswer, error) {
	h.mu.Lock()
	h.reports = append(h.reports, r)
	ans, err := h.answer, h.err
	h.mu.Unlock()
	if h.got != nil {
		h.got <- r
	}
	return ans, err
}

func (h *fakeHub) last(t *testing.T) WaitReport {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.reports) == 0 {
		t.Fatal("no report")
	}
	return h.reports[len(h.reports)-1]
}

func (h *fakeHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.reports)
}

var allRequests = []AlertRequest{AlertPermission, AlertQuestion, AlertPlan, AlertTurnQuestion, AlertVerifyQueue}

func onAnswer(includeText bool) WaitReportAnswer {
	return WaitReportAnswer{Settings: ReporterSettings{Enabled: true, Requests: allRequests, IncludeText: includeText}, EverySec: 60, Outcomes: []AlertOutcome{}}
}

type rig struct {
	r     *Reporter
	book  *Book
	rows  *fakeRows
	group *fakeGroup
	hub   *fakeHub
}

// openCore opens core.db in the folder dir.
func openCore(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// newRig makes a reporter on mbp, the home, with the local session s1.
func newRig(t *testing.T) *rig {
	t.Helper()
	st := &fakeRows{}
	g := &fakeGroup{self: "mbp", home: "mbp"}
	b := NewBook(clock)
	r := NewReporter(ReporterConfig{Machine: "mbp", Book: b, Checker: NewChecker(localBook{{ID: "s1"}}, g, nil, clock), Group: g, Rows: st,
		Web: func() string { return "http://mbp.tail.ts.net:7690" }, DB: openCore(t, t.TempDir()),
		Log: slog.New(slog.DiscardHandler), Now: clock})
	h := &fakeHub{answer: onAnswer(false)}
	r.SetHub(h, "DEV1")
	return &rig{r: r, book: b, rows: st, group: g, hub: h}
}

// enable gives the reporter the settings of an answer, with no report.
func (g *rig) enable(includeText bool) {
	g.r.mu.Lock()
	g.r.st.Settings = onAnswer(includeText).Settings
	g.r.st.EverySec = 60
	g.r.mu.Unlock()
}

func TestReporterSendsASnapshotOnAChange(t *testing.T) {
	g := newRig(t)
	g.r.Settle = 0
	g.hub.got = make(chan WaitReport, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.r.Run(ctx) }()
	next := func() WaitReport {
		t.Helper()
		select {
		case r := <-g.hub.got:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("no report")
		}
		return WaitReport{}
	}
	if first := next(); len(first.Waits) != 0 || len(first.Machines) != 1 {
		t.Fatalf("first report %+v", first)
	}
	// The alerts went on with the first answer: a full report follows at once.
	next()
	if g.book.Apply([]event.Record{startRow("hook:w1", "mbp", "s1", 0, `{"reason":"permission"}`)}) {
		g.r.Kick()
	}
	if r := next(); len(r.Waits) != 1 || r.Waits[0].ID != "hook:w1" {
		t.Fatalf("report after the change %+v", r)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReporterSendsAHeartbeatEachMinute(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	if wait := g.r.Tick(context.Background()); wait != time.Minute {
		t.Fatalf("wait %v", wait)
	}
	rep := g.hub.last(t)
	if rep.Machine != "mbp" || !rep.At.Equal(clock()) || len(rep.Waits) != 0 || len(rep.Machines) != 1 || !rep.Machines[0].Reachable {
		t.Fatalf("heartbeat %+v", rep)
	}
	g.hub.answer = WaitReportAnswer{Settings: ReporterSettings{Requests: allRequests}, EverySec: 600}
	g.book.Apply([]event.Record{startRow("hook:w1", "mbp", "s1", 0, `{"reason":"permission"}`)})
	if wait := g.r.Tick(context.Background()); wait != 10*time.Minute {
		t.Fatalf("wait %v", wait)
	}
	if st := g.r.Status(); st.State != AlertsOff || st.LastReportAt == nil {
		t.Fatalf("status %+v", st)
	}
	g.r.Tick(context.Background())
	if rep := g.hub.last(t); len(rep.Waits) != 0 {
		t.Fatalf("a report with the alerts off holds waits: %+v", rep.Waits)
	}
}

func TestReporterIdlesWhenNotHome(t *testing.T) {
	g := newRig(t)
	g.group.home = "mini"
	g.r.Tick(context.Background())
	if g.hub.count() != 0 {
		t.Fatal("a member reported")
	}
	if st := g.r.Status(); st.State != AlertsNotHome || st.Device != "DEV1" {
		t.Fatalf("status %+v", st)
	}
}

func TestReporterLeavesTheTextOutByDefault(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	g.book.Apply([]event.Record{startRow("hook:w1", "mbp", "s1", 0, `{"reason":"question","question":"Keep version 1?"}`)})
	g.r.Tick(context.Background())
	w := g.hub.last(t).Waits
	if len(w) != 1 || w[0].Text != "" || w[0].Link != "http://mbp.tail.ts.net:7690/go/item/OVERSIRE-835" || w[0].Project != "oversire" {
		t.Fatalf("waits %+v", w)
	}
}

func TestReporterSendsTheTextWhenAsked(t *testing.T) {
	g := newRig(t)
	g.enable(true)
	long := strings.Repeat("é", 400)
	g.book.Apply([]event.Record{
		startRow("hook:w1", "mbp", "s1", 0, `{"reason":"question","question":"`+long+`"}`),
		startRow("hook:w2", "mbp", "s1", 1, `{"reason":"permission","question":"go test"}`),
	})
	g.r.Tick(context.Background())
	w := g.hub.last(t).Waits
	if len(w) != 2 || utf8.RuneCountInString(w[0].Text) != maxText || w[1].Text != "go test" {
		t.Fatalf("waits %+v", w)
	}
}

func TestReporterSendsAStuckQueue(t *testing.T) {
	g := newRig(t)
	oldest := clock().Add(-18 * time.Minute)
	runs, runsErr := []checks.VerifyRun{queued("mbp", "mbp", oldest)}, error(nil)
	cfg := g.r.cfg
	cfg.Runs = func(context.Context) ([]checks.VerifyRun, error) { return runs, runsErr }
	restart := func() {
		cfg.Book = NewBook(clock)
		g.r = NewReporter(cfg)
		g.r.SetHub(g.hub, "DEV1")
		g.enable(false)
	}
	restart()
	g.r.Tick(context.Background())
	rep := g.hub.last(t)
	id := fmt.Sprintf("verify-queue:mbp:%d", oldest.UnixMilli())
	if len(rep.Waits) != 1 || rep.Waits[0].ID != id || rep.Waits[0].Text != "1 run waits. The oldest waits 18 min. No run is active." ||
		len(rep.Machines) != 1 || rep.Machines[0].Machine != "mbp" || len(rep.Ended) != 0 {
		t.Fatalf("report %+v", rep)
	}
	check := func(step string) {
		t.Helper()
		g.r.Tick(context.Background())
		if rep := g.hub.last(t); len(rep.Waits) != 1 || rep.Waits[0].ID != id || len(rep.Ended) != 0 {
			t.Fatalf("%s: %+v", step, rep)
		}
	}
	runsErr = errors.New("no ledger")
	check("an error of Runs")
	runs, runsErr = []checks.VerifyRun{queued("mbp", "mbp", clock().Add(-6*time.Minute))}, nil
	restart()
	check("a restart at 6 min")
}

func TestReporterWritesOneRowForEachOutcome(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	at := t0.Add(10 * time.Minute)
	g.hub.answer.Outcomes = []AlertOutcome{
		{Seq: 1, At: at, Kind: OutcomeSent, Wait: "hook:w1", Request: AlertQuestion, Machine: "mini", Session: "work:OVERSIRE-835",
			Repo: "oversire/oversire", Item: "OVERSIRE-835", WaitedSec: 602, DelayMin: 10, Channels: 1},
		{Seq: 2, At: at, Kind: OutcomeSkipped, Wait: "hook:w2", Request: AlertPlan, Machine: "mini", Reason: "answered", WaitedSec: 240},
		{Seq: 3, At: at, Kind: OutcomeChannelPaused, Channel: "ch_1", ChannelKind: "discord", ChannelName: "Old server", Status: 404},
		{Seq: 4, At: at, Kind: OutcomeSkipped, Wait: "verify-queue:mbp:1", Request: AlertVerifyQueue, Machine: "mbp",
			Session: "verify-queue:mbp", Reason: "sessionGone", WaitedSec: 960},
	}
	g.hub.answer.Cursor = 4
	g.r.Tick(context.Background())
	g.r.Tick(context.Background())
	if ack := g.hub.last(t).Ack; ack != 4 {
		t.Fatalf("ack %d", ack)
	}
	got, err := g.rows.Between(context.Background(), []string{KindAlertSent, KindAlertSkipped, KindAlertChannelPaused}, t0, t0.Add(time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("rows %d", len(got))
	}
	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		KindAlertSent:          "Alert sent: question, after 10 min, to 1 channel",
		KindAlertSkipped:       "No alert: plan answered after 4 min",
		KindAlertChannelPaused: "Alert channel Old server paused: Discord gave 404",
	}
	for _, e := range got {
		if p := cat.Problems(e.EventDraft); len(p) > 0 {
			t.Errorf("%s: %v", e.ID, p)
		}
		summary := want[e.Kind]
		if e.Corr == "verify-queue:mbp:1" {
			summary = "No alert: verifyQueue ended: the queue is clear after 16 min"
			if e.Session != "" {
				t.Errorf("a queue row has the session %s", e.Session)
			}
		}
		if e.Summary != summary || e.Actor != "cloud-alerts" || e.Via != "cloud" {
			t.Errorf("%s: %+v", e.ID, e.EventDraft)
		}
		if strings.Contains(string(e.Payload), "http") {
			t.Errorf("%s holds a URL", e.ID)
		}
	}
	if e := got[0]; e.ID != "cloud-alert:hook:w1:sent" || e.Corr != "hook:w1" || e.Item != "OVERSIRE-835" || e.Machine != "mini" {
		t.Errorf("sent row %+v", e.EventDraft)
	}
	if e := got[2]; e.Machine != "mbp" || !strings.HasPrefix(e.ID, "cloud-alert:channel:ch_1:paused:") {
		t.Errorf("paused row %+v", e.EventDraft)
	}
}

// The copy of <data>/alerts.json. Each case also has a second start on a changed file.
func TestMoveState(t *testing.T) {
	old := "{\n  \"settings\": {\"enabled\": true, \"requests\": [\"verifyQueue\"], \"includeText\": false},\n  \"everySec\": 60,\n  \"cursor\": 4,\n" +
		"  \"lastReportAt\": \"2026-12-10T14:00:00Z\",\n  \"queues\": [{\"id\": \"verify-queue:mbp:1\", \"session\": \"verify-queue:mbp\", \"machine\": \"mbp\", " +
		"\"request\": \"verifyQueue\", \"startedAt\": \"2026-12-10T13:00:00Z\"}]\n}\n"
	for _, c := range []struct {
		name  string
		file  string // "": no file; "/": a folder, so the file does not read
		cur   int64  // the cursor of the first report
		waits int
	}{
		{name: "no file"},
		{name: "a good file", file: old, cur: 4, waits: 1},
		{name: "a bad file", file: "{"},
		{name: "a file that does not read", file: "/"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := t.TempDir()
			db, path := openCore(t, data), filepath.Join(data, "alerts.json")
			// The second start finds a changed file, as after a downgrade.
			for _, content := range []string{c.file, strings.Replace(c.file, `"cursor": 4`, `"cursor": 9`, 1)} {
				var err error
				switch content {
				case "":
				case "/":
					err = os.MkdirAll(path, 0o700)
				default:
					err = os.WriteFile(path, []byte(content), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := MoveState(t.Context(), data, db); err != nil {
					t.Fatal(err)
				}
			}
			book := NewBook(clock)
			g := &fakeGroup{self: "mbp", home: "mbp"}
			r := NewReporter(ReporterConfig{Machine: "mbp", Book: book, Checker: NewChecker(localBook{}, g, nil, clock), Group: g, Rows: &fakeRows{},
				Runs: func(context.Context) ([]checks.VerifyRun, error) { return nil, errors.New("no ledger") },
				DB:   db, Log: slog.New(slog.DiscardHandler), Now: clock})
			h := &fakeHub{answer: onAnswer(false)}
			r.SetHub(h, "DEV1")
			if last := r.Status().LastReportAt; (last != nil) != (c.cur > 0) {
				t.Errorf("last report %v", last)
			}
			r.Tick(t.Context())
			if rep := h.last(t); rep.Ack != c.cur || len(rep.Waits) != c.waits {
				t.Errorf("report %+v", rep)
			}
		})
	}
}

func TestReporterStopsOnUnauthorized(t *testing.T) {
	g := newRig(t)
	g.hub.err = ErrUnauthorized
	g.r.Tick(context.Background())
	if st := g.r.Status(); st.State != AlertsRefused || st.Error == "" {
		t.Fatalf("status %+v", st)
	}
	g.r.Tick(context.Background())
	if g.hub.count() != 1 {
		t.Fatal("a refused reporter reports again")
	}
	h := &fakeHub{answer: onAnswer(false)}
	g.r.SetHub(h, "DEV2")
	g.r.Tick(context.Background())
	if h.count() != 1 || g.r.Status().State != AlertsReporting {
		t.Fatalf("status after a new credential %+v", g.r.Status())
	}
}

func TestReporterPausesAfterEachFailure(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	g.hub.err = errors.New("offline")
	last := 30 * time.Second
	for i := range 70 {
		wait := g.r.Tick(context.Background())
		if wait < last || wait > 5*time.Minute {
			t.Fatalf("wait %d is %v, the one before is %v", i+1, wait, last)
		}
		last = wait
	}
}

func TestReporterKeepsEndsAfterAFailedPost(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	g.book.Apply([]event.Record{
		startRow("hook:w1", "mbp", "s1", 0, `{"reason":"permission"}`),
		endRow("hook:w1", "mbp", "s1", 1, `{"reason":"permission","waitedSec":60,"cause":"answer"}`),
	})
	g.hub.err = errors.New("offline")
	if wait := g.r.Tick(context.Background()); wait != 30*time.Second {
		t.Fatalf("first retry %v", wait)
	}
	if wait := g.r.Tick(context.Background()); wait != time.Minute {
		t.Fatalf("second retry %v", wait)
	}
	if st := g.r.Status(); st.State != AlertsSilent || st.Error != "offline" {
		t.Fatalf("status %+v", st)
	}
	g.hub.err = nil
	g.r.Tick(context.Background())
	if ended := g.hub.last(t).Ended; len(ended) != 1 || ended[0].ID != "hook:w1" || ended[0].End != session.EndAnswer {
		t.Fatalf("ended %+v", ended)
	}
	g.r.Tick(context.Background())
	if ended := g.hub.last(t).Ended; len(ended) != 0 {
		t.Fatalf("ended again %+v", ended)
	}
}
