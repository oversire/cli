package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

func init() {
	internalRoutesFor("the daemons send their agent account rows to home", "POST /v1/agent-accounts/report")
	internalRoutesFor("home asks a member to read its agent accounts for a refresh", "POST /v1/agent-accounts/read")
	coverRoute("GET /v1/agent-accounts", "agent account limits")
	coverRoute("POST /v1/agent-accounts/ack", "agent account limits ack")
	coverRoute("PUT /v1/agent-accounts/levels", "agent account limits levels")
}

// limitsDaemon serves the agent account routes from a fixture page and keeps the calls.
type limitsDaemon struct {
	mu     sync.Mutex
	page   []byte
	calls  []string
	bodies []string
	status int
}

func newLimitsDaemon(t *testing.T, fixture string) *limitsDaemon {
	t.Helper()
	page, err := os.ReadFile("../../contract/fixtures/agent-accounts-page/" + fixture + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return &limitsDaemon{page: page}
}

func (d *limitsDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, r.Method+" "+r.URL.RequestURI())
	if d.status != 0 {
		w.WriteHeader(d.status)
		json.NewEncoder(w).Encode(map[string]string{"error": "mini is home", "home": "mini"})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/agent-accounts":
		w.Write(d.page)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/agent-accounts/ack":
		body, _ := io.ReadAll(r.Body)
		d.bodies = append(d.bodies, string(body))
		var req wire.AgentAccountAckRequest
		json.Unmarshal(body, &req)
		res := wire.AgentAccountAckResult{Acks: []wire.AgentAccountAck{}}
		if req.Account != "" || req.Undo {
			res.Acks = append(res.Acks, wire.AgentAccountAck{Account: req.Account, Window: "five_hour", Level: wire.AgentLevelWarn})
		}
		json.NewEncoder(w).Encode(res)
	case r.Method == http.MethodPut && r.URL.Path == "/v1/agent-accounts/levels":
		body, _ := io.ReadAll(r.Body)
		d.bodies = append(d.bodies, string(body))
		var lv wire.AgentLimitLevels
		json.Unmarshal(body, &lv)
		lv.Via = ""
		json.NewEncoder(w).Encode(lv)
	default:
		http.NotFound(w, r)
	}
}

// ackBody gives the one ack body that the daemon got.
func (d *limitsDaemon) ackBody(t *testing.T) wire.AgentAccountAckRequest {
	t.Helper()
	if len(d.bodies) != 1 {
		t.Fatalf("bodies %v calls %v", d.bodies, d.calls)
	}
	var req wire.AgentAccountAckRequest
	if err := json.Unmarshal([]byte(d.bodies[0]), &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestLimitsPrintsTheAccounts(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC) }
	c.zone = time.UTC
	fakeDaemon(t, c, newLimitsDaemon(t, "four"))
	if err := c.limits(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"▲ Warn", "◆ High", "■ Reached", "Claude Max …3f2a", "on mbp, mini", "acknowledged", "82%", "full in ~28m",
		"resets 11:00 (in 1h 0m)", "weekly/opus", "<25%", "shared/reviewer/CLAUDE_CODE_OAUTH_TOKEN", "Levels: Warn at 70%, High at 90%. Home: mini."} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

func TestLimitsJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != strings.TrimSpace(string(d.page)) {
		t.Fatalf("json %s", out)
	}
}

func TestLimitsRefreshSendsTheQuery(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "empty")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"--refresh"}); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 1 || d.calls[0] != "GET /v1/agent-accounts?refresh=1" {
		t.Fatalf("calls %v", d.calls)
	}
}

func TestLimitsAckShortID(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"ack", "3f2a", "--window", "five_hour"}); err != nil {
		t.Fatal(err)
	}
	want := wire.AgentAccountAckRequest{Account: "claude-7c1e9a40b25d3f8e3f2a", Window: "five_hour", Level: wire.AgentLevelWarn, Via: "cli"}
	if got := d.ackBody(t); got != want {
		t.Fatalf("body %+v", got)
	}
	if !strings.Contains(out.String(), "Acknowledged 1 window.") {
		t.Fatalf("output %q", out)
	}
}

func TestLimitsAckByACodexAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"CODEX_THREAD_ID": "x1"})
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"ack", "3f2a", "--window", "five_hour"}); err != nil {
		t.Fatal(err)
	}
	if got := d.ackBody(t); got.Agent != "codex/x1" {
		t.Fatalf("body %+v", got)
	}
}

func TestLimitsAckSecretRef(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"ack", "shared/reviewer/CLAUDE_CODE_OAUTH_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	if got := d.ackBody(t); got.Account != "claude-e2d4f6a8c0b1d3e5f7a9" || got.Level != "" {
		t.Fatalf("body %+v", got)
	}
}

func TestLimitsAckAll(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"ack"}); err != nil {
		t.Fatal(err)
	}
	if d.bodies[0] != `{"via":"cli"}` || len(d.calls) != 1 {
		t.Fatalf("calls %v bodies %v", d.calls, d.bodies)
	}
	if !strings.Contains(out.String(), "Nothing to acknowledge.") {
		t.Fatalf("output %q", out)
	}
}

func TestLimitsAckAmbiguous(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	d.page = []byte(strings.Replace(string(d.page), "claude-19af0c3d5e7b2a4c6d80", "claude-19af0c3d5e7b2a4c3f2a", 1))
	fakeDaemon(t, c, d)
	err := c.limits(context.Background(), []string{"ack", "…3f2a"})
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "claude-7c1e9a40b25d3f8e3f2a") || !strings.Contains(err.Error(), "claude-19af0c3d5e7b2a4c3f2a") {
		t.Fatalf("err %v", err)
	}
	if len(d.bodies) != 0 {
		t.Fatalf("bodies %v", d.bodies)
	}
	if err := c.limits(context.Background(), []string{"ack", "3f2"}); exitCode(err) != 2 {
		t.Fatalf("short: %v", err)
	}
	if err := c.limits(context.Background(), []string{"ack", "ffff"}); exitCode(err) != -1 || !strings.Contains(err.Error(), "No agent account ffff.") {
		t.Fatalf("none: %v", err)
	}
}

func TestLimitsAckUndo(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"ack", "--undo", "claude-7c1e9a40b25d3f8e3f2a", "--window", "five_hour"}); err != nil {
		t.Fatal(err)
	}
	if got := d.ackBody(t); !got.Undo || got.Level != "" || got.Account != "claude-7c1e9a40b25d3f8e3f2a" {
		t.Fatalf("body %+v", got)
	}
	if !strings.Contains(out.String(), "Removed 1 acknowledge.") {
		t.Fatalf("output %q", out)
	}
}

func TestLimitsAckByAnAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "5b1e2c4d"
		}
		return ""
	}
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"ack"}); err != nil {
		t.Fatal(err)
	}
	if got := d.ackBody(t); got.Agent != "claude/5b1e2c4d" {
		t.Fatalf("body %+v", got)
	}
	d.bodies = nil
	if err := c.limits(context.Background(), []string{"ack", "--harness", "codex", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if got := d.ackBody(t); got.Agent != "codex/s9" {
		t.Fatalf("body %+v", got)
	}
	c.getenv = func(string) string { return "" }
	if err := c.limits(context.Background(), []string{"ack", "--harness", "codex"}); exitCode(err) != 2 {
		t.Fatalf("harness with no session: %v", err)
	}
}

func TestLimitsLevelsShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"levels"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "Warn at 70%, High at 90%.\n" || len(d.calls) != 1 {
		t.Fatalf("output %q calls %v", out, d.calls)
	}
}

func TestLimitsLevelsSetOne(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	fakeDaemon(t, c, d)
	if err := c.limits(context.Background(), []string{"levels", "--warn", "60"}); err != nil {
		t.Fatal(err)
	}
	if len(d.bodies) != 1 || d.bodies[0] != `{"warnAt":60,"highAt":90,"via":"cli"}` {
		t.Fatalf("bodies %v", d.bodies)
	}
	if out.String() != "Warn at 60%, High at 90%.\n" {
		t.Fatalf("output %q", out)
	}
	if err := c.limits(context.Background(), []string{"levels", "--warn", "95"}); exitCode(err) != 2 || len(d.bodies) != 1 {
		t.Fatalf("bad levels: %v %v", err, d.bodies)
	}
}

func TestLimitsOnAMember(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newLimitsDaemon(t, "four")
	d.status = http.StatusConflict
	fakeDaemon(t, c, d)
	for _, args := range [][]string{nil, {"ack"}, {"levels"}} {
		err := c.limits(context.Background(), args)
		if exitCode(err) != -1 || err.Error() != "mini is home" {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestLimitsNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	off := false
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port, Tailscale: &off}}); err != nil {
		t.Fatal(err)
	}
	if err := c.limits(context.Background(), nil); exitCode(err) != 3 {
		t.Fatalf("err %v", err)
	}
}

func TestLimitsUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{"a", "b"}, {"--bad"}, {"ack", "a", "b"}, {"levels", "x"}} {
		if err := c.limits(context.Background(), args); exitCode(err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
