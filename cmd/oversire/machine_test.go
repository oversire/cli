package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/group/peers", "group peers")
	coverRoute("POST /v1/group/ask", "group ask")
	coverAction("machine.sessions", "machine sessions")
	coverAction("session.read", "machine read")
	coverAction("order.get", "machine order")
	coverAction("session.ask", "machine ask")
	coverAction("order.start", "machine start")
	coverAction("question.answerRemote", "machine answer")
}

// macDaemon serves mux as the daemon of c on a free port of a test server. No test reaches port 7690.
func macDaemon(t *testing.T, c *cli, mux *http.ServeMux) {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
}

func TestMachineSessions(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "2 sessions.", `[
		{"id":"s1","machine":"mba","runtime":"orca","harness":"claude","cwd":"/r","repo":"oversire","branch":"oversire-7","state":"working","lastMessage":"Fixing\nthe test","stateSince":"2026-11-09T09:00:00Z","updatedAt":"2026-11-09T09:00:00Z","sources":[]},
		{"id":"s2","machine":"mba","runtime":"orca","harness":"codex","cwd":"/r","state":"waiting","reason":"question","stateSince":"2026-11-09T09:00:00Z","updatedAt":"2026-11-09T09:00:00Z","sources":[]}]`)
	if err := c.dispatch(context.Background(), []string{"machine", "sessions", "mba"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "machine.sessions" || string(call.Args) != `{"machine":"mba"}` {
		t.Fatal(call)
	}
	got := out.String()
	if !strings.HasPrefix(got, "2 sessions.\n") || !strings.Contains(got, "s1  claude") || !strings.Contains(got, "Fixing the test") || !strings.Contains(got, "s2  codex") {
		t.Fatalf("got\n%s", got)
	}
}

func TestMachineSessionsOffline(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "mba is offline. Last seen 2 h ago.", `{"offline":true}`)
	if err := c.dispatch(context.Background(), []string{"machine", "sessions", "mba"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "mba is offline. Last seen 2 h ago.\n" {
		t.Fatal(out)
	}
}

func TestMachineReadOrderAnswer(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "claude on mba: working.", `{"session":{"id":"s1","prompt":"Fix\nit"},"screen":["line 1","line 2"]}`)
	if err := c.dispatch(context.Background(), []string{"machine", "read", "mba", "s1", "--lines", "20"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "session.read" || string(call.Args) != `{"lines":20,"machine":"mba","session":"s1"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if want := "claude on mba: working.\nPrompt: Fix it\nline 1\nline 2\n"; out.String() != want {
		t.Fatalf("got\n%s", out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"machine", "read", "mba", "s1"}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"machine":"mba","session":"s1"}` {
		t.Fatal(string(app.last(t).Args))
	}

	out.Reset()
	answerWith(app, wire.AppCallOK, "The order is done.", `{"state":"done","result":{"paneKey":"s9","lines":["a"]}}`)
	if err := c.dispatch(context.Background(), []string{"machine", "order", "mba", "o1"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "order.get" || string(call.Args) != `{"id":"o1","machine":"mba"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if want := "The order is done.\nSession: s9\na\n"; out.String() != want {
		t.Fatalf("got\n%s", out)
	}

	answerWith(app, wire.AppCallOK, "The answer is sent.", `null`)
	if err := c.dispatch(context.Background(), []string{"machine", "answer", "mba", "q1", "--item", "i1", "--choice", "SQLite", "--note", "n"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "question.answerRemote" || string(call.Args) != `{"answers":{"i1":["SQLite"]},"id":"q1","machine":"mba","note":"n"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if err := c.dispatch(context.Background(), []string{"question", "answer", "q2", "--machine", "mba", "--item", "i2", "Because."}); err != nil {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"answers":{"i2":"Because."},"id":"q2","machine":"mba"}` {
		t.Fatal(string(app.last(t).Args))
	}
}

func TestMachineUsageErrors(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	for _, args := range [][]string{
		{"machine"}, {"machine", "nope"}, {"machine", "sessions"}, {"machine", "read", "mba"}, {"machine", "read", "mba", "s1", "--lines", "500"},
		{"machine", "order", "mba"}, {"machine", "ask", "mba", "s1"}, {"machine", "ask", "mba", "s1", " "}, {"machine", "ask", "mba", "s1", "x", "--timeout", "600"},
		{"machine", "start", "mba", "OVERSIRE-1"}, {"machine", "start", "mba", "--repo", "/r"},
		{"machine", "answer", "mba", "q1", "--choice", "A"}, {"question", "answer", "q1", "--machine", "mba", "text"}, {"machine", "answer"},
	} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if app.count() != 0 {
		t.Fatal("an app call went out")
	}
}

func TestMachineAskHumanOnly(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "It uses SQLite.", `{"reply":"It uses SQLite."}`)
	if err := c.dispatch(context.Background(), []string{"machine", "ask", "mba", "s1", "Which database?", "--timeout", "30"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "session.ask" || string(call.Args) != `{"machine":"mba","readOnly":true,"session":"s1","text":"Which database?","timeoutSec":30}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if out.String() != "It uses SQLite.\n" {
		t.Fatal(out)
	}
	if err := c.dispatch(context.Background(), []string{"machine", "ask", "mba", "s1", "Edit it", "--write"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(app.last(t).Args), `"readOnly":false`) {
		t.Fatal(string(app.last(t).Args))
	}

	answerWith(app, wire.AppCallNotAllowed, "Only a human runs session.ask.", "")
	err := c.dispatch(context.Background(), []string{"machine", "ask", "mba", "s1", "Hi", "--harness", "claude", "--session", "x1"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Only a human") {
		t.Fatal(err)
	}
	if call := app.last(t); call.Agent != "claude x1" {
		t.Fatal(call)
	}
}

func TestMachineStartHumanOnly(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, wire.AppCallOK, "Order o7 starts OVERSIRE-9 on mba. Read it with order.get.", `{"id":"o7"}`)
	if err := c.dispatch(context.Background(), []string{"machine", "start", "mba", "OVERSIRE-9", "--repo", "/r/oversire", "--agent", "codex"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "order.start" || string(call.Args) != `{"agent":"codex","key":"OVERSIRE-9","machine":"mba","repo":"/r/oversire"}` {
		t.Fatal(call.Action, string(call.Args))
	}
	if !strings.HasPrefix(out.String(), "Order o7 starts") {
		t.Fatal(out)
	}
	answerWith(app, wire.AppCallNotAllowed, "Only a human runs order.start.", "")
	err := c.dispatch(context.Background(), []string{"machine", "start", "mba", "OVERSIRE-9", "--repo", "/r", "--harness", "claude"})
	if exitCode(err) != 1 {
		t.Fatal(err)
	}
	if string(app.last(t).Args) != `{"key":"OVERSIRE-9","machine":"mba","repo":"/r"}` {
		t.Fatal(string(app.last(t).Args))
	}
}

func TestGroupPeers(t *testing.T) {
	c, out, _ := testCLI(t, "")
	mux := http.NewServeMux()
	peers := []wire.DaemonInfo{
		{Machine: "mba", Version: "0.3.40", Group: "g1", Listen: wire.DaemonListen{Loopback: "127.0.0.1:7690", Tailscale: "100.64.0.2:7690"}},
		{Machine: "mini", Version: "0.3.39"},
	}
	status := http.StatusOK
	mux.HandleFunc("GET /v1/group/peers", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		if status != http.StatusOK {
			json.NewEncoder(w).Encode(map[string]string{"error": "Tailscale is not running."})
			return
		}
		json.NewEncoder(w).Encode(peers)
	})
	macDaemon(t, c, mux)
	if err := c.dispatch(context.Background(), []string{"group", "peers"}); err != nil {
		t.Fatal(err)
	}
	want := "MACHINE  VERSION  GROUP  ADDRESS\nmba      0.3.40   g1     100.64.0.2:7690\nmini     0.3.39   -      -\n"
	if out.String() != want {
		t.Fatalf("got\n%s", out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"group", "peers", "--json"}); err != nil || !strings.Contains(out.String(), `"machine": "mba"`) {
		t.Fatal(err, out)
	}
	out.Reset()
	peers = nil
	if err := c.dispatch(context.Background(), []string{"group", "peers"}); err != nil || !strings.HasPrefix(out.String(), "No other daemon") {
		t.Fatal(err, out)
	}
	status = http.StatusServiceUnavailable
	if err := c.dispatch(context.Background(), []string{"group", "peers"}); err == nil || !strings.Contains(err.Error(), "Tailscale is not running.") {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"group", "peers", "x"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestGroupAsk(t *testing.T) {
	c, out, _ := testCLI(t, "")
	mux := http.NewServeMux()
	var body map[string]string
	fail := false
	mux.HandleFunc("POST /v1/group/ask", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "content type", http.StatusForbidden)
			return
		}
		json.NewDecoder(r.Body).Decode(&body)
		if fail {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": "This machine is in a group already."})
			return
		}
		json.NewEncoder(w).Encode(wire.JoinPending{Request: "r1", Confirm: "4821", ExpiresAt: time.Now().Add(5 * time.Minute)})
	})
	macDaemon(t, c, mux)
	if err := c.dispatch(context.Background(), []string{"group", "ask", "100.64.0.2:7690"}); err != nil {
		t.Fatal(err)
	}
	if body["host"] != "100.64.0.2:7690" {
		t.Fatal(body)
	}
	if got := out.String(); !strings.Contains(got, "Request r1 sent to 100.64.0.2:7690. Confirm code: 4821.") || !strings.Contains(got, "oversire group approve r1") {
		t.Fatalf("got\n%s", got)
	}
	fail = true
	if err := c.dispatch(context.Background(), []string{"group", "ask", "mba"}); err == nil || !strings.Contains(err.Error(), "in a group already") {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"group", "ask"}, {"group", "ask", "a", "b"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
