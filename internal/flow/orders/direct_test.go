package orders_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

var now = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

type fakeRuntimes struct {
	mu    sync.Mutex
	calls []orders.WorkOrder
}

func (f *fakeRuntimes) Has(id string) bool { return id == "oversire" }
func (f *fakeRuntimes) Do(_ context.Context, o orders.WorkOrder) (*session.WorkOrderResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, o)
	f.mu.Unlock()
	return &session.WorkOrderResult{Session: &ref}, nil
}

func (f *fakeRuntimes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeAllow struct{ agent string }

func (a fakeAllow) Check(o orders.WorkOrder) error {
	if p, ok := o.Payload.(session.LaunchRequest); ok && p.Agent != a.agent {
		return errors.New("The allow list does not have the agent " + p.Agent + ".")
	}
	return nil
}

type memJournal struct {
	mu   sync.Mutex
	res  map[string]orders.Result
	sent map[string]bool
}

func (j *memJournal) Get(id string) (orders.Result, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, ok := j.res[id]
	return r, ok
}
func (j *memJournal) Put(r orders.Result, _ session.Op) {
	j.mu.Lock()
	j.res[r.Order] = r
	j.mu.Unlock()
}
func (j *memJournal) MarkSent(id string) {
	j.mu.Lock()
	j.sent[id] = true
	j.mu.Unlock()
}

var ref = session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "app/oversire-1"}, ID: "s-1"}

func order(id, agent string, expires time.Time) orders.WorkOrder {
	return orders.WorkOrder{ID: id, Runner: "mbp", Runtime: "oversire", Suggestion: "sg-1", CreatedAt: now, ExpiresAt: expires,
		State: orders.StateQueued, Payload: session.LaunchRequest{Agent: agent, Repo: "/src/app", Prompt: "fix"}}
}

type rig struct {
	runner *orders.Runner
	d      *server.DirectOrders
	rts    *fakeRuntimes
	jr     *memJournal
	srv    *httptest.Server
	mu     sync.Mutex
	caller server.Caller
}

func newRig(t *testing.T) *rig {
	g := &rig{rts: &fakeRuntimes{}, jr: &memJournal{res: map[string]orders.Result{}, sent: map[string]bool{}}, caller: server.Caller{Loopback: true}}
	g.runner = orders.NewRunner(g.rts, fakeAllow{agent: "claude"}, g.jr, func() time.Time { return now })
	g.d = server.NewDirectOrders(g.runner, func() time.Time { return now }, func() string { return "mbp" })
	g.d.Log = slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	for _, r := range g.d.Routes() {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			g.mu.Lock()
			c := g.caller
			g.mu.Unlock()
			ctx := server.WithCaller(obs.WithTrace(req.Context(), obs.Extract(req.Header)), c)
			r.Handle(w, req.WithContext(ctx))
		})
	}
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *rig) setCaller(c server.Caller) {
	g.mu.Lock()
	g.caller = c
	g.mu.Unlock()
}

func (g *rig) post(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(g.srv.URL+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func (g *rig) state(t *testing.T, id string) (int, orders.OrderState) {
	t.Helper()
	resp, err := http.Get(g.srv.URL + "/v1/orders/" + id)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st orders.OrderState
	_ = json.NewDecoder(resp.Body).Decode(&st)
	return resp.StatusCode, st
}

func TestDirectOrder(t *testing.T) {
	g := newRig(t)
	code, body := g.post(t, "/v1/orders", order("wo-1", "claude", now.Add(time.Hour)))
	if code != http.StatusAccepted {
		t.Fatal(code, string(body))
	}
	var acc struct {
		Order orders.WorkOrder `json:"order"`
	}
	if err := json.Unmarshal(body, &acc); err != nil || acc.Order.ID != "wo-1" {
		t.Fatal("answer:", err, string(body))
	}
	g.d.Wait()
	code, st := g.state(t, "wo-1")
	if code != 200 || st.State != orders.StateDone || st.Result == nil || st.Result.Session.ID != "s-1" {
		t.Fatalf("state: %d %+v", code, st)
	}
	if !g.jr.sent["wo-1"] {
		t.Fatal("result not marked sent")
	}
	if code, _ := g.state(t, "wo-nope"); code != 404 {
		t.Fatal("unknown order:", code)
	}
}

func TestDirectRepeatID(t *testing.T) {
	g := newRig(t)
	o := order("wo-1", "claude", now.Add(time.Hour))
	g.post(t, "/v1/orders", o)
	g.d.Wait()
	code, body := g.post(t, "/v1/orders", o)
	g.d.Wait()
	var st orders.OrderState
	_ = json.Unmarshal(body, &st)
	if code != 200 || st.State != orders.StateDone || st.Result.Session.ID != "s-1" {
		t.Fatal(code, string(body))
	}
	if g.rts.count() != 1 {
		t.Fatal("runs:", g.rts.count())
	}
}

func TestDirectExpired(t *testing.T) {
	g := newRig(t)
	g.post(t, "/v1/orders", order("wo-1", "claude", now.Add(-time.Second)))
	g.d.Wait()
	if _, st := g.state(t, "wo-1"); st.State != orders.StateExpired {
		t.Fatal(st)
	}
	if g.rts.count() != 0 {
		t.Fatal("expired order ran")
	}
}

func TestDirectGroupAppSkipsAllowList(t *testing.T) {
	g := newRig(t)
	g.setCaller(server.Caller{DeviceID: "a-1", Kind: string(fleet.DeviceApp), Machine: "mba"})
	g.post(t, "/v1/orders", order("wo-1", "codex", now.Add(time.Hour)))
	g.d.Wait()
	if _, st := g.state(t, "wo-1"); st.State != orders.StateDone || g.rts.count() != 1 {
		t.Fatalf("%+v", st)
	}
}

// emptyAllow is an allow list with no entries.
type emptyAllow struct{}

func (emptyAllow) Check(o orders.WorkOrder) error {
	return errors.New("The allow list does not have the runtime " + o.Runtime + ".")
}

func TestRunnerAllowList(t *testing.T) {
	daemon, trusted := orders.Caller{Daemon: true}, orders.Caller{Trusted: true}
	cases := []struct {
		name   string
		caller orders.Caller
		read   bool // the order reads a session
		pass   bool
	}{
		{"hub order", orders.Caller{}, false, false},
		{"hub read", orders.Caller{}, true, false},
		{"daemon", daemon, false, false},
		{"daemon read", daemon, true, true},
		{"loopback or group app", trusted, false, true},
		{"loopback or group app read", trusted, true, true},
	}
	for _, c := range cases {
		rts := &fakeRuntimes{}
		r := orders.NewRunner(rts, emptyAllow{}, &memJournal{res: map[string]orders.Result{}, sent: map[string]bool{}}, func() time.Time { return now })
		o := order("wo-1", "codex", now.Add(time.Hour))
		if c.read {
			o.Payload = session.ReadPayload{Session: ref, Lines: 10}
		}
		res, _ := r.Run(context.Background(), o, orders.Hooks{Caller: c.caller})
		if c.pass {
			if res.State != orders.ResultDone || rts.count() != 1 {
				t.Errorf("%s: %+v", c.name, res)
			}
			continue
		}
		if res.State != orders.ResultFailed || res.Result == nil || !strings.Contains(res.Result.Error, "allow list") || rts.count() != 0 {
			t.Errorf("%s: %+v", c.name, res)
		}
	}
}

func TestDirectLoopbackSkipsAllowList(t *testing.T) {
	g := newRig(t)
	g.post(t, "/v1/orders", order("wo-1", "codex", now.Add(time.Hour)))
	g.d.Wait()
	if _, st := g.state(t, "wo-1"); st.State != orders.StateDone || g.rts.count() != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestDirectRefusesDaemon(t *testing.T) {
	g := newRig(t)
	g.setCaller(server.Caller{DeviceID: "d-2", Kind: string(fleet.DeviceDaemon), Machine: "mba"})
	for _, path := range []string{"/v1/orders", "/v1/runner-sessions/s-1/permission", "/v1/runner-sessions/s-1/answer"} {
		if code, _ := g.post(t, path, order("wo-1", "claude", now.Add(time.Hour))); code != http.StatusForbidden {
			t.Fatal(path, code)
		}
	}
	read := order("wo-2", "claude", now.Add(time.Hour))
	read.Payload = session.ReadPayload{Session: ref, Lines: 10}
	if code, _ := g.post(t, "/v1/orders", read); code != http.StatusAccepted {
		t.Fatal("daemon read:", code)
	}
	g.setCaller(server.Caller{DeviceID: "a-1", Kind: string(fleet.DeviceApp), Machine: "mba"})
	if code, _ := g.post(t, "/v1/orders", order("wo-1", "claude", now.Add(time.Hour))); code != http.StatusAccepted {
		t.Fatal("app:", code)
	}
	// The daemon of home gives orders, and the allow list does not apply to them.
	g.setCaller(server.Caller{DeviceID: "d-1", Kind: string(fleet.DeviceDaemon), Machine: "mbp"})
	if code, _ := g.post(t, "/v1/orders", order("wo-3", "codex", now.Add(time.Hour))); code != http.StatusAccepted {
		t.Fatal("home:", code)
	}
	g.d.Wait()
	if _, st := g.state(t, "wo-3"); st.State != orders.StateDone {
		t.Fatalf("home: %+v", st)
	}
}

func TestDirectBadBody(t *testing.T) {
	g := newRig(t)
	if code, _ := g.post(t, "/v1/orders", map[string]any{"id": "wo-1", "op": "shell"}); code != http.StatusBadRequest {
		t.Fatal(code)
	}
}

func TestDirectPermission(t *testing.T) {
	g := newRig(t)
	s := session.RunnerSession{ID: "s-1", Runner: "mbp", Session: ref, Order: "wo-1", Agent: "claude", Repo: "/src/app",
		State: session.SessionWaitingPermission, StartedAt: now, UpdatedAt: now,
		Permission: &session.PermissionPrompt{ID: "p-1", Tool: "Bash", Text: "ls", ExpiresAt: now.Add(time.Minute)}}
	g.d.Report(s)
	if code, _ := g.post(t, "/v1/runner-sessions/s-1/permission", map[string]any{"permission": "p-2", "allow": true}); code != http.StatusConflict {
		t.Fatal("wrong prompt:", code)
	}
	if code, _ := g.post(t, "/v1/runner-sessions/s-9/permission", map[string]any{"permission": "p-1", "allow": true}); code != http.StatusNotFound {
		t.Fatal("unknown session:", code)
	}
	if code, _ := g.post(t, "/v1/runner-sessions/s-1/permission", map[string]any{"permission": "p-1"}); code != http.StatusBadRequest {
		t.Fatal("no allow:", code)
	}
	code, body := g.post(t, "/v1/runner-sessions/s-1/permission", map[string]any{"permission": "p-1", "allow": true})
	if code != 200 {
		t.Fatal(code, string(body))
	}
	g.d.Wait()
	if g.rts.count() != 1 {
		t.Fatal("no send order")
	}
	p := g.rts.calls[0].Payload.(session.SendPayload)
	if p.Permission == nil || p.Permission.ID != "p-1" || !p.Permission.Allow || p.Session != ref {
		t.Fatalf("%+v", p)
	}
	if code, _ := g.post(t, "/v1/runner-sessions/s-1/permission", map[string]any{"permission": "p-1", "allow": true}); code != http.StatusConflict {
		t.Fatal("second answer:", code)
	}

	s.ID, s.Permission = "s-2", &session.PermissionPrompt{ID: "p-3", ExpiresAt: now}
	g.d.Report(s)
	if code, _ := g.post(t, "/v1/runner-sessions/s-2/permission", map[string]any{"permission": "p-3", "allow": false}); code != http.StatusGone {
		t.Fatal("expired prompt:", code)
	}
}

func TestDirectAnswer(t *testing.T) {
	g := newRig(t)
	g.d.Report(session.RunnerSession{ID: "s-1", Runner: "mbp", Session: ref, Order: "wo-1", Agent: "claude", State: session.SessionWaitingInput,
		Question: &session.RunnerQuestion{ID: "q-1", Round: 1, AskedAt: now}, StartedAt: now, UpdatedAt: now})
	a := session.QuestionAnswer{ID: "q-1", Items: []session.QuestionAnswerItem{{ID: "i-1", Choices: []string{"yes"}}}}
	if code, _ := g.post(t, "/v1/runner-sessions/s-1/answer", session.QuestionAnswer{ID: "q-2", Items: a.Items}); code != http.StatusConflict {
		t.Fatal("wrong question:", code)
	}
	if code, _ := g.post(t, "/v1/runner-sessions/s-1/answer", map[string]any{"id": "q-1", "items": []any{}, "x": 1}); code != http.StatusBadRequest {
		t.Fatal("unknown field:", code)
	}
	code, body := g.post(t, "/v1/runner-sessions/s-1/answer", a)
	if code != 200 {
		t.Fatal(code, string(body))
	}
	var o orders.WorkOrder
	if err := json.Unmarshal(body, &o); err != nil || !o.ExpiresAt.Equal(now.Add(60*time.Minute)) {
		t.Fatal(err, string(body))
	}
	g.d.Wait()
	if p := g.rts.calls[0].Payload.(session.SendPayload); p.Answer == nil || p.Answer.ID != "q-1" {
		t.Fatalf("%+v", p)
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The order runs after the request ends. Its one line has the request id and the trace.
func TestDirectLogsTheOrderWithTheRequestID(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	g := newRig(t)
	var buf lockedBuf
	g.d.Log = slog.New(slog.NewTextHandler(&buf, nil))
	b, _ := json.Marshal(order("wo-1", "claude", now.Add(time.Hour)))
	req, _ := http.NewRequest(http.MethodPost, g.srv.URL+"/v1/orders", bytes.NewReader(b))
	req.Header.Set(server.RequestID, "0a1b2c3d")
	req.Header.Set("Traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	g.d.Wait()
	line := strings.TrimSpace(buf.String())
	for _, want := range []string{"msg=order ", "order=wo-1", "id=0a1b2c3d", "caller=loopback", "ok=true", "ms=", "trace=" + trace} {
		if strings.Contains(line, "\n") || !strings.Contains(line, want) {
			t.Fatalf("want one line with %q: %s", want, line)
		}
	}
}
