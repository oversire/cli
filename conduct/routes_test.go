package conduct

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// homeIs is a ci.HomeFinder. An empty base means that this machine is home.
type homeIs struct{ base string }

func (h homeIs) MirrorHome() (string, string, bool) { return h.base, "tok", h.base == "" }
func (h homeIs) Info() (string, string)             { return "g", "mbp" }
func (h homeIs) Self() wire.GroupMember             { return wire.GroupMember{Machine: "mini"} }

// serve puts the routes on a loopback mux and on a Tailscale mux, as the server does.
// On Tailscale, "Bearer good" is an app and "Bearer peer" is the daemon of mini, which forwards with "tok".
func serve(t *testing.T, routes []server.Route) (loop, tailnet string) {
	t.Helper()
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	peer := server.Caller{DeviceID: "D2", Name: "mini", Kind: string(wire.DeviceDaemon), Machine: "mini"}
	callers := map[string]server.Caller{
		"Bearer good": {DeviceID: "D1", Name: "mba app", Kind: string(wire.DeviceApp), Machine: "mba"},
		"Bearer peer": peer, "Bearer tok": peer,
	}
	for _, r := range routes {
		if r.Access != server.Member {
			t.Fatalf("%s is not for members", r.Pattern)
		}
		loopMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
		netMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			c, ok := callers[req.Header.Get("Authorization")]
			if !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), c)))
		})
	}
	l, n := httptest.NewServer(loopMux), httptest.NewServer(netMux)
	t.Cleanup(func() { l.Close(); n.Close() })
	return l.URL, n.URL
}

func send(t *testing.T, method, url, body string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

// homeEngine is an engine on a temporary folder with the runs, as the daemon makes it at its start.
func homeEngine(t *testing.T, runs ...wire.ConductRun) *Engine {
	t.Helper()
	s := NewStore(t.TempDir())
	for _, r := range runs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	e := NewEngine(s, nil, nil)
	e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	return e
}

func TestRoutesGetAndList(t *testing.T) {
	e := homeEngine(t, run("r-a", wire.ConductRunning, t0), run("r-b", wire.ConductDone, t2))
	loop, _ := serve(t, NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	var list []wire.ConductRun
	for _, c := range []struct{ query, ids string }{
		{"", "r-b r-a"}, {"?open=1", "r-a"}, {"?worker=OVERSIRE-1068", "r-b r-a"}, {"?open=1&worker=OVERSIRE-1068", "r-a"}, {"?worker=OVERSIRE-9", ""},
	} {
		code, body := send(t, "GET", loop+"/v1/runs"+c.query, "")
		if code != 200 || json.Unmarshal([]byte(body), &list) != nil || list == nil || ids(list) != c.ids {
			t.Errorf("%s: %d %s", c.query, code, body)
		}
	}
	if code, body := send(t, "GET", loop+"/v1/runs/r-a", ""); code != 200 || !strings.Contains(body, `"id":"r-a"`) || !strings.Contains(body, `"state":"running"`) {
		t.Fatal(code, body)
	}
	if code, body := send(t, "GET", loop+"/v1/runs/r-nope", ""); code != 404 || body != `{"error":"There is no run r-nope."}` {
		t.Fatal(code, body)
	}
}

func TestRoutesRefuseADaemonWrite(t *testing.T) {
	e := homeEngine(t, run("r-a", wire.ConductRunning, t0))
	loop, tailnet := serve(t, NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	const no = `{"error":"Only an app or the CLI changes a run."}`
	for _, verb := range []string{"pause", "resume", "stop"} {
		if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/"+verb, "", "Authorization", "Bearer peer"); code != 403 || body != no {
			t.Errorf("daemon %s: %d %s", verb, code, body)
		}
	}
	if code, _ := send(t, "POST", tailnet+"/v1/runs/r-a/pause", ""); code != 401 {
		t.Fatal("no credential", code)
	}
	if code, body := send(t, "GET", tailnet+"/v1/runs/r-a", "", "Authorization", "Bearer peer"); code != 200 {
		t.Fatal("a daemon reads", code, body)
	}
	// The call of the CLI of mini that its daemon forwards passes. The agent header names the actor.
	fwd := []string{"Authorization", "Bearer tok", server.ForwardedHeader, "1", server.ViaHeader, "cli@mini", server.AgentHeader, "claude/s1"}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/pause", "", fwd...); code != 200 || !strings.Contains(body, `"reason":"Paused by claude/s1."`) {
		t.Fatal("a forwarded CLI call", code, body)
	}
	r, _ := e.Get("r-a")
	if last := r.Log[len(r.Log)-1]; last.Kind != "conduct.paused" || last.Actor != "claude/s1" || last.ActorType != wire.ActorAgent {
		t.Fatalf("%+v", last)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/pause", "", "Authorization", "Bearer good"); code != 409 || !strings.Contains(body, "Only a running run can pause") {
		t.Fatal("the app gets the refusal of the engine", code, body)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/resume", "", "Authorization", "Bearer good"); code != 200 || !strings.Contains(body, `"state":"running"`) {
		t.Fatal("an app changes a run", code, body)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-nope/stop", "", "Authorization", "Bearer good"); code != 404 {
		t.Fatal(code, body)
	}

	// The CLI on a member goes through the daemon of the member to home.
	member := homeEngine(t)
	memberLoop, _ := serve(t, NewRoutes(member, ci.NewForward(homeIs{base: loop}, http.DefaultClient), "mini", nil).Routes())
	if code, body := send(t, "GET", memberLoop+"/v1/runs", ""); code != 200 || !strings.Contains(body, `"id":"r-a"`) {
		t.Fatal("a member forwards a read", code, body)
	}
	if code, body := send(t, "POST", memberLoop+"/v1/runs/r-a/stop", ""); code != 200 || !strings.Contains(body, `"state":"stopped"`) {
		t.Fatal("a member forwards a write", code, body)
	}
	if r, _ := e.Get("r-a"); r.State != wire.ConductStopped || len(member.runs) != 0 {
		t.Fatalf("home %s, member runs %d", r.State, len(member.runs))
	}
}

// usage is a usage row of a harness session, with input tokens only.
func usage(id, session, sub string, at time.Time, input int64) wire.TokenUsage {
	return wire.TokenUsage{ID: "claude:" + id, At: at, Machine: "mbp", Harness: "claude", Model: "m", Session: session, Subagent: sub,
		Tokens: wire.TokenCounts{Input: input}}
}

func TestGetFillsTheTokens(t *testing.T) {
	st, err := events.Open(filepath.Join(t.TempDir(), "events.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := run("r-a", wire.ConductRunning, t0)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	r.Tickets = []wire.ConductWorker{
		{Key: "OVERSIRE-1068", Kind: wire.ConductSubagent, State: wire.WorkerWorking, Subagent: "a1b2", Started: &t1},
		{Key: "OVERSIRE-1091", Kind: wire.ConductSubagent, State: wire.WorkerWorking, Subagent: "ses_child", Started: &t2},
		{Key: "OVERSIRE-1098", Kind: wire.ConductSession, State: wire.WorkerWorking, Session: "w-root", Started: &t1},
		{Key: "OVERSIRE-1082", Kind: wire.ConductSubagent, State: wire.WorkerOpen},
	}
	// The conductor session is ses_1. The rows of a child carry the root session in session and the child id in subagent.
	// The rows before a start, and the rows of another session, are out of scope.
	if _, err := st.AppendUsage(context.Background(), []wire.TokenUsage{
		usage("main", "ses_1", "", t0.Add(10*time.Minute), 1000), usage("main-before", "ses_1", "", t0.Add(-time.Hour), 7),
		usage("child-a1b2", "ses_1", "a1b2", t1.Add(time.Minute), 100), usage("child-a1b2-before", "ses_1", "a1b2", t1.Add(-time.Minute), 5),
		usage("child-ses", "ses_1", "ses_child", t2.Add(time.Minute), 200),
		usage("root-main", "w-root", "", t1.Add(time.Minute), 300), usage("root-sub", "w-root", "sub1", t1.Add(time.Minute), 30),
		usage("other", "ses_9", "", t0.Add(time.Hour), 9999),
	}); err != nil {
		t.Fatal(err)
	}
	// r-b has a started worker that used no tokens. It is newer, so the list has it first.
	quiet := run("r-b", wire.ConductRunning, t1)
	quiet.Tickets[0].State, quiet.Tickets[0].Subagent = wire.WorkerWorking, "a9"
	e := homeEngine(t, r, quiet)
	loop, _ := serve(t, NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp", st.UsageSum).Routes())
	var one wire.ConductRun
	var list []wire.ConductRun
	if code, body := send(t, "GET", loop+"/v1/runs/r-a", ""); code != 200 || json.Unmarshal([]byte(body), &one) != nil {
		t.Fatal(code, body)
	}
	if code, body := send(t, "GET", loop+"/v1/runs", ""); code != 200 || json.Unmarshal([]byte(body), &list) != nil || ids(list) != "r-b r-a" {
		t.Fatal(code, body)
	}
	// The run counts the conductor and the three workers: 1000 + 100 + 200 + 300 + 30. The read fills the get and the list.
	want := map[string]int64{"OVERSIRE-1068": 100, "OVERSIRE-1091": 200, "OVERSIRE-1098": 330}
	for _, got := range []wire.ConductRun{one, list[1]} {
		if got.Tokens == nil || got.Tokens.Input != 1630 || got.Tokens.Output != 0 {
			t.Errorf("tokens of the run %+v", got.Tokens)
		}
		for _, w := range got.Tickets {
			if n, started := want[w.Key]; started {
				if w.Tokens == nil || w.Tokens.Input != n {
					t.Errorf("%s: tokens %+v, want input %d", w.Key, w.Tokens, n)
				}
			} else if w.Tokens != nil {
				t.Errorf("%s is not started and has tokens %+v", w.Key, w.Tokens)
			}
		}
	}
	if list[0].Tokens != nil || list[0].Tickets[0].Tokens != nil {
		t.Errorf("a run with no usage rows has tokens %+v %+v", list[0].Tokens, list[0].Tickets[0].Tokens)
	}
	// The read fills a copy: the engine keeps no tokens.
	if kept, _ := e.Get("r-a"); kept.Tokens != nil || kept.Tickets[0].Tokens != nil {
		t.Errorf("the engine keeps tokens %+v", kept.Tokens)
	}
}

func TestGetWithNoTokenReaderFillsNothing(t *testing.T) {
	e := homeEngine(t, run("r-a", wire.ConductRunning, t0))
	loop, _ := serve(t, NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	for _, path := range []string{"/v1/runs/r-a", "/v1/runs"} {
		if code, body := send(t, "GET", loop+path, ""); code != 200 || strings.Contains(body, `"tokens"`) {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
}
