package agentaccount

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
)

// outboxHome is a Home with a fixed answer.
type outboxHome struct {
	base, token string
	self        bool
}

func (h outboxHome) HomeEndpoint() (string, string, bool) { return h.base, h.token, h.self }

// failRemote fails each call: the outbox on home must not call it.
type failRemote struct{ t *testing.T }

func (f failRemote) Do(context.Context, string, string, string, any, any) error {
	f.t.Error("an HTTP call on home")
	return fleet.ErrDown
}

const homeBase = "http://home"

// homeServer answers the report route with codes, then with page. It keeps each report.
type homeServer struct {
	mu      sync.Mutex
	codes   []int
	page    agent.AgentAccountsPage
	reports []agent.AgentAccountReport
	tokens  []string
}

func (h *homeServer) Do(_ context.Context, method, url, token string, in, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reports = append(h.reports, in.(agent.AgentAccountReport))
	h.tokens = append(h.tokens, token)
	if method != "POST" || url != homeBase+"/v1/agent-accounts/report" {
		return &fleet.RemoteError{Code: 404}
	}
	if len(h.codes) > 0 {
		code := h.codes[0]
		h.codes = h.codes[1:]
		if code != 200 {
			return &fleet.RemoteError{Code: code, Body: []byte("down\n")}
		}
	}
	raw, err := json.Marshal(h.page)
	*out.(*json.RawMessage) = raw
	return err
}

func (h *homeServer) setCodes(codes ...int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.codes = codes
}

func (h *homeServer) sent() []agent.AgentAccountReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]agent.AgentAccountReport(nil), h.reports...)
}

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// fakeTimers records each wait of the outbox. The test fires the timer of each wait.
type fakeTimers struct {
	waits chan time.Duration
	fire  chan time.Time
}

func newFakeTimers() *fakeTimers {
	return &fakeTimers{waits: make(chan time.Duration, 16), fire: make(chan time.Time)}
}

func (f *fakeTimers) after(d time.Duration) <-chan time.Time {
	f.waits <- d
	return f.fire
}

// next gives the next wait of the outbox.
func (f *fakeTimers) next(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-f.waits:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("the outbox does not wait")
		return 0
	}
}

func runOutbox(t *testing.T, o *Outbox) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = o.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func TestOutboxOnHomeMergesInProcess(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 80, time.Time{})), nil)
	tb.Tick(context.Background())
	tl := newTestLedger(t)
	o := NewOutbox(tb.Book, tl.Ledger, outboxHome{self: true}, failRemote{t}, quietLog())
	if err := o.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	page := tl.Page()
	if len(page.Accounts) != 1 || page.Accounts[0].ID != claudeID || page.Accounts[0].Machines[0] != "mbp" {
		t.Fatalf("page %+v", page.Accounts)
	}
}

func TestOutboxPostsToHome(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 10, time.Time{})), nil)
	tb.Tick(context.Background())
	h := &homeServer{page: agent.AgentAccountsPage{Accounts: []agent.AgentAccount{{ID: claudeID, Level: agent.AgentLevelWarn}}, Levels: agent.DefaultAgentLimitLevels}}
	o := NewOutbox(tb.Book, nil, outboxHome{base: homeBase, token: "tok"}, h, quietLog())
	if err := o.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := h.sent()
	h.mu.Lock()
	tokens := h.tokens
	h.mu.Unlock()
	if len(got) != 1 || tokens[0] != "tok" || got[0].Machine != "mbp" || len(got[0].Accounts) != 1 || got[0].Accounts[0].ID != claudeID {
		t.Fatalf("reports %+v tokens %v", got, tokens)
	}
	// The page sets the level of home: the cadence is now 2 min.
	tb.now = t0.Add(WarnEvery)
	if n := tb.Tick(context.Background()); n != 1 {
		t.Fatalf("+2 min reads %d", n)
	}
}

func TestOutboxErrorNamesTheAnswer(t *testing.T) {
	tb := newTestBook(t, &fakeLogins{}, nil)
	h := &homeServer{codes: []int{409}}
	o := NewOutbox(tb.Book, nil, outboxHome{base: homeBase}, h, quietLog())
	err := o.Flush(context.Background())
	if err == nil || err.Error() != "agentaccount: the home answered 409 down" {
		t.Fatalf("err %v", err)
	}
}

func TestOutboxBackoff(t *testing.T) {
	tb := newTestBook(t, &fakeLogins{}, nil)
	h := &homeServer{page: agent.AgentAccountsPage{Levels: agent.DefaultAgentLimitLevels}}
	h.setCodes(503, 503, 503, 200, 503)
	ft := newFakeTimers()
	o := NewOutbox(tb.Book, nil, outboxHome{base: homeBase, token: "tok"}, h, quietLog())
	o.after = ft.after
	drain(tb.Book)
	stop := runOutbox(t, o)
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, PollEvery, 2 * time.Second}
	for i, w := range want {
		if d := ft.next(t); d != w {
			t.Fatalf("wait %d: %v, want %v", i, d, w)
		}
		if i < len(want)-1 {
			ft.fire <- time.Time{}
		}
	}
	stop()
	if n := len(h.sent()); n != 5 {
		t.Fatalf("posts %d", n)
	}
}

func TestOutboxSendsOnlyTheNewest(t *testing.T) {
	f := oneClaude(account(claudeID, 10, time.Time{}))
	tb := newTestBook(t, f, nil)
	tb.Tick(context.Background())
	drain(tb.Book)
	h := &homeServer{page: agent.AgentAccountsPage{Levels: agent.DefaultAgentLimitLevels}}
	h.setCodes(503)
	ft := newFakeTimers()
	o := NewOutbox(tb.Book, nil, outboxHome{base: homeBase}, h, quietLog())
	o.after = ft.after
	stop := runOutbox(t, o)
	if d := ft.next(t); d != 2*time.Second {
		t.Fatalf("retry wait %v", d)
	}
	for _, used := range []float64{20, 30} {
		f.mu.Lock()
		f.reads[claudeLogin().key()] = account(claudeID, used, time.Time{})
		f.mu.Unlock()
		tb.ReadNow(context.Background())
	}
	select {
	case d := <-ft.waits:
		t.Fatalf("a change during the retry wait made a new wait %v", d)
	default:
	}
	ft.fire <- time.Time{}
	if d := ft.next(t); d != PollEvery {
		t.Fatalf("wait after the send %v", d)
	}
	stop()
	got := h.sent()
	if len(got) != 2 {
		t.Fatalf("posts %d", len(got))
	}
	if u := got[1].Accounts[0].Limits.Windows[0].UsedPercent; u != 30 {
		t.Fatalf("sent use %v, want the newest 30", u)
	}
}

func TestOutboxSendsAfterAChange(t *testing.T) {
	f := oneClaude(account(claudeID, 10, time.Time{}))
	tb := newTestBook(t, f, nil)
	drain(tb.Book)
	h := &homeServer{page: agent.AgentAccountsPage{Levels: agent.DefaultAgentLimitLevels}}
	ft := newFakeTimers()
	o := NewOutbox(tb.Book, nil, outboxHome{base: homeBase}, h, quietLog())
	o.after = ft.after
	stop := runOutbox(t, o)
	defer stop()
	if d := ft.next(t); d != PollEvery {
		t.Fatalf("idle wait %v", d)
	}
	tb.ReadNow(context.Background())
	if d := ft.next(t); d != afterEdit {
		t.Fatalf("wait after a change %v", d)
	}
	ft.fire <- time.Time{}
	if d := ft.next(t); d != PollEvery {
		t.Fatalf("idle wait %v", d)
	}
	if got := h.sent(); len(got) != 2 || len(got[1].Accounts) != 1 {
		t.Fatalf("reports %+v", got)
	}
}
