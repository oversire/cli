package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

var orderAt = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

const (
	orderAddr   = "100.64.0.1:7690"
	orderListed = "The allow list does not have the runtime oversire."
)

var orderRef = session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "app/w"}, ID: "s-1"}

// orderStarts is a runtime that counts the orders. gate holds each order until it closes.
type orderStarts struct {
	mu      sync.Mutex
	n       int
	gate    chan struct{}
	entered chan struct{}
}

func (*orderStarts) Has(id string) bool { return id == "oversire" }

func (s *orderStarts) Do(context.Context, orders.WorkOrder) (*session.WorkOrderResult, error) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	if s.gate != nil {
		s.entered <- struct{}{}
		<-s.gate
	}
	return &session.WorkOrderResult{Session: &orderRef, PaneKey: "s-1"}, nil
}

func (s *orderStarts) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// orderDeny is an allow list with no entry.
type orderDeny struct{}

func (orderDeny) Check(o orders.WorkOrder) error {
	return errors.New("The allow list does not have the runtime " + o.Runtime + ".")
}

type orderJournal struct {
	mu  sync.Mutex
	res map[string]orders.Result
}

func (j *orderJournal) Get(id string) (orders.Result, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, ok := j.res[id]
	return r, ok
}

func (j *orderJournal) Put(r orders.Result, _ session.Op) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.res[r.Order] = r
}

func (*orderJournal) MarkSent(string) {}

// orderTokens checks the group credentials and the browser sessions.
type orderTokens map[string]server.Caller

func (b orderTokens) Verify(token string) (server.Caller, bool) {
	c, ok := b[token]
	return c, ok
}

func (orderTokens) Revoked() <-chan string { return nil }
func (orderTokens) DeviceSeen(string)      {}

// orderDaemon is mbp, the home of the group, with the real access rules in front of the order routes.
type orderDaemon struct {
	runner *orders.Runner
	direct *server.DirectOrders
	rts    *orderStarts
	loop   http.Handler
	tail   http.Handler
}

func newOrderDaemon(t *testing.T) *orderDaemon {
	t.Helper()
	g := &orderDaemon{rts: &orderStarts{}}
	clock := func() time.Time { return orderAt }
	g.runner = orders.NewRunner(g.rts, orderDeny{}, &orderJournal{res: map[string]orders.Result{}}, clock)
	g.direct = server.NewDirectOrders(g.runner, clock, func() string { return "mbp" })
	g.direct.Log = slog.New(slog.DiscardHandler)
	v := orderTokens{
		"app":    {DeviceID: "a1", Name: "mba app", Kind: "app", Machine: "mba"},
		"cli":    {DeviceID: "c1", Name: "CLI on mba", Kind: "cli", Machine: "mba"},
		"member": {DeviceID: "d1", Name: "mba", Kind: "daemon", Machine: "mba"},
		"home":   {DeviceID: "d2", Name: "mbp", Kind: "daemon", Machine: "mbp"},
	}
	s := server.NewServer(config.ServeConfig{}, func() notify.DaemonInfo { return notify.DaemonInfo{Machine: "mbp"} }, v, nil, nil, nil)
	s.Log = slog.New(slog.DiscardHandler)
	s.Browsers = orderTokens{
		"full":   {DeviceID: "w1", Name: "phone", Access: fleet.WebFull},
		"answer": {DeviceID: "w2", Name: "tablet", Access: fleet.WebAnswer},
	}
	s.Handle(g.direct.Routes()...)
	g.loop, g.tail = s.Listeners(netip.MustParseAddrPort(orderAddr).Addr())
	return g
}

// orderCaller is one kind of caller: the listener and the headers of its requests.
type orderCaller struct {
	tail    bool
	headers []string
}

func (g *orderDaemon) call(c orderCaller, method, path, body string) (int, string) {
	h, host := g.loop, "127.0.0.1:7690"
	if c.tail {
		h, host = g.tail, orderAddr
	}
	r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(c.headers); i += 2 {
		r.Header.Set(c.headers[i], c.headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// report puts a session with an open prompt and an open question, for the answer routes.
func (g *orderDaemon) report() {
	g.direct.Report(session.RunnerSession{ID: "s-1", Runner: "mbp", Session: orderRef, Order: "wo-0", Agent: "claude",
		State: session.SessionWaitingPermission, StartedAt: orderAt, UpdatedAt: orderAt,
		Permission: &session.PermissionPrompt{ID: "p-1", Tool: "Bash", Text: "ls", ExpiresAt: orderAt.Add(time.Minute)},
		Question:   &session.RunnerQuestion{ID: "q-1", Round: 1, AskedAt: orderAt}})
}

func orderWith(id string, p session.Payload) orders.WorkOrder {
	return orders.WorkOrder{ID: id, Runner: "mbp", Runtime: "oversire", Suggestion: id, CreatedAt: orderAt,
		ExpiresAt: orderAt.Add(time.Hour), State: orders.StateQueued, Payload: p}
}

func orderStart() session.Payload {
	return session.LaunchRequest{Repo: "/src/app", Agent: "claude", Prompt: "go"}
}

// give sends one order of the op as c and tells what happens: "runs", "refused" (by the allow list),
// else the status and the error text of the answer.
func (g *orderDaemon) give(t *testing.T, c orderCaller, op string) string {
	t.Helper()
	path, ok := "/v1/orders", http.StatusAccepted
	var body any
	switch op {
	case "start":
		body = orderWith("wo-1", orderStart())
	case "send":
		body = orderWith("wo-1", session.SendPayload{Session: orderRef, Text: "go"})
	case "stop":
		body = orderWith("wo-1", session.StopPayload{Session: orderRef})
	case "read":
		body = orderWith("wo-1", session.ReadPayload{Session: orderRef, Lines: 4})
	case "history":
		body = orderWith("wo-1", session.HistoryPayload{Session: orderRef})
	case "permission":
		g.report()
		path, ok, body = "/v1/runner-sessions/s-1/permission", http.StatusOK, map[string]any{"permission": "p-1", "allow": true}
	case "answer":
		g.report()
		path, ok, body = "/v1/runner-sessions/s-1/answer", http.StatusOK,
			session.QuestionAnswer{ID: "q-1", Items: []session.QuestionAnswerItem{{ID: "i-1", Choices: []string{"yes"}}}}
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	before := g.rts.count()
	code, answer := g.call(c, "POST", path, string(b))
	g.direct.Wait()
	starts := g.rts.count() - before
	if code != ok {
		if starts != 0 {
			t.Fatalf("%s: %d, but %d starts", op, code, starts)
		}
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(answer), &e) != nil {
			e.Error = strings.TrimSpace(answer)
		}
		return fmt.Sprintf("%d %s", code, e.Error)
	}
	var got struct {
		ID    string           `json:"id"`
		Order orders.WorkOrder `json:"order"`
	}
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatal(err, answer)
	}
	id := got.ID
	if id == "" {
		id = got.Order.ID
	}
	res, found := g.runner.Result(id)
	switch {
	case found && res.State == orders.ResultDone && starts == 1:
		return "runs"
	case found && res.State == orders.ResultFailed && res.Result.Error == orderListed && starts == 0:
		return "refused"
	}
	return fmt.Sprintf("%+v, %d starts", res, starts)
}

// TestOrderAccess pins who can start agent work on this machine: one row for each kind of caller.
// The allow list has no entry, so "runs" tells that the order skips the list.
func TestOrderAccess(t *testing.T) {
	const (
		runs    = "runs"
		refused = "refused" // the result of the order is failed, with the text of the allow list
		noOrder = "403 only an app gives orders"
		onlyAns = "403 This browser can only read and answer."
		noAuth  = "401 unauthorized"
	)
	ops := []string{"start", "send", "stop", "read", "history", "permission", "answer"}
	every := func(s string) []string { return []string{s, s, s, s, s, s, s} }
	member := []string{noOrder, noOrder, noOrder, runs, runs, noOrder, noOrder}
	web := []string{"Origin", "http://127.0.0.1:7690", server.CSRFHeader, "1"}
	cookie := func(token string) orderCaller {
		return orderCaller{tail: true, headers: []string{"Cookie", "oversire_7690=" + token, "Origin", "http://" + orderAddr, server.CSRFHeader, "1"}}
	}
	bearer := func(token string, more ...string) orderCaller {
		return orderCaller{tail: true, headers: append([]string{"Authorization", "Bearer " + token}, more...)}
	}
	for _, c := range []struct {
		name   string
		caller orderCaller
		want   []string // one for each of ops
	}{
		{"loopback CLI", orderCaller{}, every(runs)},
		{"agent on loopback", orderCaller{headers: []string{app.AgentHeader, "claude"}}, every(runs)},
		{"loopback browser", orderCaller{headers: web}, every(runs)},
		{"loopback browser of another origin", orderCaller{headers: []string{"Origin", "http://evil.test", server.CSRFHeader, "1"}}, every("403 origin not allowed")},
		{"loopback browser with no CSRF header", orderCaller{headers: web[:2]}, every("403 the request needs the header X-OverSire-CSRF")},
		{"paired browser, full", cookie("full"), every(runs)},
		{"paired browser, answer", cookie("answer"), []string{onlyAns, onlyAns, onlyAns, onlyAns, onlyAns, runs, runs}},
		{"unknown browser session", cookie("nope"), every(noAuth)},
		{"paired app", bearer("app"), every(runs)},
		{"paired CLI", bearer("cli"), every(runs)},
		{"daemon of the group, read right", bearer("member"), member},
		{"agent of a daemon of the group", bearer("member", app.AgentHeader, "claude"), member},
		{"daemon of home, write right", bearer("home"), every(runs)},
		{"unknown credential", bearer("nope"), every(noAuth)},
		{"no credential", orderCaller{tail: true}, every(noAuth)},
	} {
		for i, op := range ops {
			t.Run(c.name+"/"+op, func(t *testing.T) {
				if got := newOrderDaemon(t).give(t, c.caller, op); got != c.want[i] {
					t.Errorf("got %q, want %q", got, c.want[i])
				}
			})
		}
	}
}

// The hub and the daemon itself give their orders with no request.
func TestOrderAccessWithNoRequest(t *testing.T) {
	for _, p := range []session.Payload{orderStart(), session.SendPayload{Session: orderRef}, session.StopPayload{Session: orderRef},
		session.ReadPayload{Session: orderRef}, session.HistoryPayload{Session: orderRef}} {
		g := newOrderDaemon(t)
		res, out := g.runner.Run(t.Context(), orderWith("wo-1", p), orders.Hooks{})
		if out != orders.Ran || res.State != orders.ResultFailed || res.Result.Error != orderListed || g.rts.count() != 0 {
			t.Errorf("hub %s: %v %+v, %d starts", p.Op(), out, res.Result, g.rts.count())
		}
	}
	g := newOrderDaemon(t)
	o := runtime.Order{ID: "step-1", ExpiresAt: orderAt.Add(time.Hour)}
	if _, err := g.runner.Launch(t.Context(), "oversire", o, orderStart().(session.LaunchRequest)); err != nil || g.rts.count() != 1 {
		t.Errorf("the daemon itself: %v, %d starts", err, g.rts.count())
	}
}

// An order that runs already waits for its result. It starts no second agent, from the hub or direct.
func TestOrderThatRunsStartsOneAgent(t *testing.T) {
	body, _ := json.Marshal(orderWith("wo-1", orderStart()))
	for _, hubFirst := range []bool{false, true} {
		g := newOrderDaemon(t)
		g.rts.gate, g.rts.entered = make(chan struct{}), make(chan struct{}, 2)
		var hub sync.WaitGroup
		if hubFirst {
			// The hub passes the allow list here only with the facts of a trusted caller: the daemon itself.
			hub.Go(func() {
				_, _ = g.runner.Launch(context.Background(), "oversire", runtime.Order{ID: "wo-1", ExpiresAt: orderAt.Add(time.Hour)}, orderStart().(session.LaunchRequest))
			})
			<-g.rts.entered
		}
		if code, answer := g.call(orderCaller{}, "POST", "/v1/orders", string(body)); code != http.StatusAccepted {
			t.Fatalf("direct: %d %s", code, answer)
		}
		if !hubFirst {
			<-g.rts.entered
			res, out := g.runner.Run(t.Context(), orderWith("wo-1", orderStart()), orders.Hooks{})
			if out != orders.Busy || res.State != "" {
				t.Errorf("the second order: %v %+v", out, res)
			}
		}
		close(g.rts.gate)
		g.direct.Wait()
		hub.Wait()
		if res, ok := g.runner.Result("wo-1"); !ok || res.State != orders.ResultDone || g.rts.count() != 1 {
			t.Errorf("hub first %v: %+v, %d starts", hubFirst, res, g.rts.count())
		}
	}
}
