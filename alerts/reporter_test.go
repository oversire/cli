package alerts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

type fakeHub struct {
	mu      sync.Mutex
	reports []wire.WaitReport
	answer  wire.WaitReportAnswer
	err     error
	got     chan wire.WaitReport
}

func (h *fakeHub) Report(_ context.Context, r wire.WaitReport) (wire.WaitReportAnswer, error) {
	h.mu.Lock()
	h.reports = append(h.reports, r)
	ans, err := h.answer, h.err
	h.mu.Unlock()
	if h.got != nil {
		h.got <- r
	}
	return ans, err
}

func (h *fakeHub) last(t *testing.T) wire.WaitReport {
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

var allRequests = []wire.AlertRequest{wire.AlertPermission, wire.AlertQuestion, wire.AlertPlan, wire.AlertTurnQuestion, wire.AlertVerifyQueue}

func onAnswer(includeText bool) wire.WaitReportAnswer {
	return wire.WaitReportAnswer{Settings: wire.ReporterSettings{Enabled: true, Requests: allRequests, IncludeText: includeText}, EverySec: 60, Outcomes: []wire.AlertOutcome{}}
}

type rig struct {
	r     *Reporter
	book  *Book
	rows  *events.Store
	group *fakeGroup
	hub   *fakeHub
}

// newRig makes a reporter on mbp, the home, with the local session s1.
func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := events.Open(filepath.Join(dir, "events.db"), clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := &fakeGroup{self: "mbp", home: "mbp"}
	b := NewBook(clock)
	r := NewReporter(ReporterConfig{Machine: "mbp", Book: b, Checker: NewChecker(localBook{{ID: "s1"}}, g, nil, clock), Group: g, Rows: st,
		Web: func() string { return "http://mbp.tail.ts.net:7690" }, StatePath: filepath.Join(dir, "alerts.json"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: clock})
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
	g.hub.got = make(chan wire.WaitReport, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.r.Run(ctx) }()
	next := func() wire.WaitReport {
		t.Helper()
		select {
		case r := <-g.hub.got:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("no report")
		}
		return wire.WaitReport{}
	}
	if first := next(); len(first.Waits) != 0 || len(first.Machines) != 1 {
		t.Fatalf("first report %+v", first)
	}
	// The alerts went on with the first answer: a full report follows at once.
	next()
	if g.book.Apply([]wire.Event{startRow("hook:w1", "mbp", "s1", 0, `{"reason":"permission"}`)}) {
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
	g.hub.answer = wire.WaitReportAnswer{Settings: wire.ReporterSettings{Requests: allRequests}, EverySec: 600}
	g.book.Apply([]wire.Event{startRow("hook:w1", "mbp", "s1", 0, `{"reason":"permission"}`)})
	if wait := g.r.Tick(context.Background()); wait != 10*time.Minute {
		t.Fatalf("wait %v", wait)
	}
	if st := g.r.Status(); st.State != wire.AlertsOff || st.LastReportAt == nil {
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
	if st := g.r.Status(); st.State != wire.AlertsNotHome || st.Device != "DEV1" {
		t.Fatalf("status %+v", st)
	}
}

func TestReporterLeavesTheTextOutByDefault(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	g.book.Apply([]wire.Event{startRow("hook:w1", "mbp", "s1", 0, `{"reason":"question","question":"Keep version 1?"}`)})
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
	g.book.Apply([]wire.Event{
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
	runs, runsErr := []wire.VerifyRun{queued("mbp", "mbp", oldest)}, error(nil)
	cfg := g.r.cfg
	cfg.Runs = func(context.Context) ([]wire.VerifyRun, error) { return runs, runsErr }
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
	runs, runsErr = []wire.VerifyRun{queued("mbp", "mbp", clock().Add(-6*time.Minute))}, nil
	restart()
	check("a restart at 6 min")
}

func TestReporterWritesOneRowForEachOutcome(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	at := t0.Add(10 * time.Minute)
	g.hub.answer.Outcomes = []wire.AlertOutcome{
		{Seq: 1, At: at, Kind: wire.OutcomeSent, Wait: "hook:w1", Request: wire.AlertQuestion, Machine: "mini", Session: "work:OVERSIRE-835",
			Repo: "oversire/oversire", Item: "OVERSIRE-835", WaitedSec: 602, DelayMin: 10, Channels: 1},
		{Seq: 2, At: at, Kind: wire.OutcomeSkipped, Wait: "hook:w2", Request: wire.AlertPlan, Machine: "mini", Reason: "answered", WaitedSec: 240},
		{Seq: 3, At: at, Kind: wire.OutcomeChannelPaused, Channel: "ch_1", ChannelKind: "discord", ChannelName: "Old server", Status: 404},
		{Seq: 4, At: at, Kind: wire.OutcomeSkipped, Wait: "verify-queue:mbp:1", Request: wire.AlertVerifyQueue, Machine: "mbp",
			Session: "verify-queue:mbp", Reason: "sessionGone", WaitedSec: 960},
	}
	g.hub.answer.Cursor = 4
	g.r.Tick(context.Background())
	g.r.Tick(context.Background())
	if ack := g.hub.last(t).Ack; ack != 4 {
		t.Fatalf("ack %d", ack)
	}
	got, err := g.rows.Between(context.Background(), []string{wire.KindAlertSent, wire.KindAlertSkipped, wire.KindAlertChannelPaused}, t0, t0.Add(time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("rows %d", len(got))
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		wire.KindAlertSent:          "Alert sent: question, after 10 min, to 1 channel",
		wire.KindAlertSkipped:       "No alert: plan answered after 4 min",
		wire.KindAlertChannelPaused: "Alert channel Old server paused: Discord gave 404",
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

func TestReporterStopsOnUnauthorized(t *testing.T) {
	g := newRig(t)
	g.hub.err = ErrUnauthorized
	g.r.Tick(context.Background())
	if st := g.r.Status(); st.State != wire.AlertsRefused || st.Error == "" {
		t.Fatalf("status %+v", st)
	}
	g.r.Tick(context.Background())
	if g.hub.count() != 1 {
		t.Fatal("a refused reporter reports again")
	}
	h := &fakeHub{answer: onAnswer(false)}
	g.r.SetHub(h, "DEV2")
	g.r.Tick(context.Background())
	if h.count() != 1 || g.r.Status().State != wire.AlertsReporting {
		t.Fatalf("status after a new credential %+v", g.r.Status())
	}
}

func TestReporterKeepsEndsAfterAFailedPost(t *testing.T) {
	g := newRig(t)
	g.enable(false)
	g.book.Apply([]wire.Event{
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
	if st := g.r.Status(); st.State != wire.AlertsSilent || st.Error != "offline" {
		t.Fatalf("status %+v", st)
	}
	g.hub.err = nil
	g.r.Tick(context.Background())
	if ended := g.hub.last(t).Ended; len(ended) != 1 || ended[0].ID != "hook:w1" || ended[0].End != wire.EndAnswer {
		t.Fatalf("ended %+v", ended)
	}
	g.r.Tick(context.Background())
	if ended := g.hub.last(t).Ended; len(ended) != 0 {
		t.Fatalf("ended again %+v", ended)
	}
}

func TestHTTPHubPostsTheReport(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/alerts/report" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(`{"settings":{"enabled":true,"requests":["plan"],"includeText":false},"everySec":60,"outcomes":[],"cursor":7}`))
	}))
	defer srv.Close()
	h := &HTTPHub{Base: srv.URL + "/", Token: "tok"}
	ans, err := h.Report(context.Background(), wire.WaitReport{Machine: "mbp", At: t0})
	if err != nil || ans.Cursor != 7 || !ans.Settings.Enabled {
		t.Fatal(ans, err)
	}
	status = http.StatusUnauthorized
	if _, err := h.Report(context.Background(), wire.WaitReport{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	status = http.StatusForbidden
	if _, err := h.Report(context.Background(), wire.WaitReport{}); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
}
