package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("POST /v1/spans/ties", "item time tie")
	coverRoute("GET /v1/spans/untied", "item time untied")
}

// tieDaemon answers the tie routes of OVERSIRE-930 and keeps the calls.
type tieDaemon struct {
	mu     sync.Mutex
	bodies []wire.AgentSpanTieRequest
	agents []string
	query  string
	page   wire.AgentUntiedPage
}

func (d *tieDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "POST /v1/spans/ties":
		var req wire.AgentSpanTieRequest
		json.NewDecoder(r.Body).Decode(&req)
		d.bodies, d.agents = append(d.bodies, req), append(d.agents, r.Header.Get(webserver.AgentHeader))
		res := wire.AgentSpanTieResult{Item: req.Item, Session: "9e4b2d61-0a7c-4f3e", Spans: 184, Usage: 61}
		if req.Untie {
			res.Item = "OVERSIRE-901"
		}
		json.NewEncoder(w).Encode(res)
	case "GET /v1/spans/untied":
		d.query = r.URL.RawQuery
		json.NewEncoder(w).Encode(d.page)
	default:
		http.NotFound(w, r)
	}
}

func newTieCLI(t *testing.T, env map[string]string) (*tieDaemon, func(args ...string) (string, error)) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return usageNow }
	c.zone = time.UTC
	c.getenv = func(k string) string { return env[k] }
	d := &tieDaemon{}
	fakeDaemon(t, c, d)
	return d, func(args ...string) (string, error) {
		out.Reset()
		err := c.dispatch(context.Background(), args)
		return out.String(), err
	}
}

func TestItemTimeTie(t *testing.T) {
	d, run := newTieCLI(t, map[string]string{"CLAUDE_CODE_SESSION_ID": "s2"})
	out, err := run("item", "time", "tie", "oversire-901", "--session", "9e4b2d61", "--agent", "main", "--since", "2026-12-11T14:30:00Z",
		"--until", "2026-12-11")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Tied 184 spans and 61 usage rows of session 9e4b2d61-0a7c-4f3e to OVERSIRE-901.\n" {
		t.Fatalf("%q", out)
	}
	want := wire.AgentSpanTieRequest{Item: "OVERSIRE-901", Session: "9e4b2d61", Agent: "main",
		Since: time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), Until: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)}
	if len(d.bodies) != 1 || d.bodies[0] != want || d.agents[0] != "claude/s2" {
		t.Fatalf("%+v %v", d.bodies, d.agents)
	}
	out, err = run("item", "time", "tie", "OVERSIRE-901", "--session", "9e4b2d61", "--json")
	var res wire.AgentSpanTieResult
	if err != nil || json.Unmarshal([]byte(out), &res) != nil || res.Spans != 184 {
		t.Fatalf("%v %s", err, out)
	}
}

func TestItemTimeUntie(t *testing.T) {
	d, run := newTieCLI(t, nil)
	out, err := run("item", "time", "untie", "--session", "9e4b2d61")
	if err != nil {
		t.Fatal(err)
	}
	if out != "Untied 184 spans and 61 usage rows of session 9e4b2d61-0a7c-4f3e from OVERSIRE-901.\n" {
		t.Fatalf("%q", out)
	}
	if len(d.bodies) != 1 || d.bodies[0] != (wire.AgentSpanTieRequest{Session: "9e4b2d61", Untie: true}) || d.agents[0] != "" {
		t.Fatalf("%+v %v", d.bodies, d.agents)
	}
}

func TestItemTimeUntiedPrints(t *testing.T) {
	d, run := newTieCLI(t, nil)
	d.page = wire.AgentUntiedPage{ActiveMs: 3_840_000, Sessions: []wire.AgentUntiedSession{{Session: "24aa1807-55ab-4c1e", Harness: "claude",
		Machine: "mbp", Repo: "sling", Agents: 2, Spans: 90, First: timeT0, Last: timeT0.Add(time.Hour), ActiveMs: 3_000_000,
		Time: wire.AgentTimeSplit{Model: 2_000_000, Machine: 1_000_000}}}}
	out, err := run("item", "time", "untied", "--project", "sling", "--days", "7", "--limit", "5")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SESSION", "24aa1807 ", "mbp", "sling", "Dec 13 19:31", "33m 20s", "16m 40s", "50m 00s", "1h 04m"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if d.query != "days=7&limit=5&project=sling" {
		t.Fatalf("%q", d.query)
	}
	d.page = wire.AgentUntiedPage{Sessions: []wire.AgentUntiedSession{}}
	if out, _ = run("item", "time", "untied"); out != "No untied agent time.\n" || d.query != "" {
		t.Fatalf("%q %q", out, d.query)
	}
}

func TestItemTimeTieUsage(t *testing.T) {
	_, run := newTieCLI(t, nil)
	for _, args := range [][]string{
		{"item", "time", "tie", "OVERSIRE-901"},
		{"item", "time", "tie", "not a key", "--session", "s1"},
		{"item", "time", "tie", "--session", "s1"},
		{"item", "time", "untie", "OVERSIRE-901", "--session", "s1"},
		{"item", "time", "tie", "OVERSIRE-901", "--session", "s1", "--since", "soon"},
		{"item", "time", "untied", "extra"},
	} {
		_, err := run(args...)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(err.Error(), "oversire item time "+args[2]) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemTimeTieOldDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.NotFoundHandler())
	for _, args := range [][]string{{"item", "time", "tie", "OVERSIRE-901", "--session", "s1"}, {"item", "time", "untied"}} {
		err := c.dispatch(context.Background(), args)
		var ee *exitError
		if err == nil || errors.As(err, &ee) || !strings.Contains(err.Error(), "Update oversire on the home Mac") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
