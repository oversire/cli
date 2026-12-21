package conduct

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/ci"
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
	loop, _ := serve(t, NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp").Routes())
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
	loop, tailnet := serve(t, NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp").Routes())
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
	memberLoop, _ := serve(t, NewRoutes(member, ci.NewForward(homeIs{base: loop}, http.DefaultClient), "mini").Routes())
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
