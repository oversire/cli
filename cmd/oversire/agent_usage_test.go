package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/usage", "agent usage")
}

var usageNow = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// usageDaemon answers GET /v1/usage with a page and keeps the queries.
type usageDaemon struct {
	mu      sync.Mutex
	queries []url.Values
	page    wire.TokenUsagePage
	raw     string
}

func (u *usageDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch r.URL.Path {
	case "/v1/usage":
		u.queries = append(u.queries, r.URL.Query())
		if u.raw != "" {
			w.Write([]byte(u.raw))
			return
		}
		json.NewEncoder(w).Encode(u.page)
	case "/v1/agent-accounts":
		json.NewEncoder(w).Encode(wire.AgentAccountsPage{Accounts: []wire.AgentAccount{{ID: "claude:abcd3f2a", Harness: "claude"}, {ID: "codex:zzzz9999", Harness: "codex"}}})
	default:
		http.NotFound(w, r)
	}
}

func (u *usageDaemon) last(t *testing.T) url.Values {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.queries) == 0 {
		t.Fatal("no query")
	}
	return u.queries[len(u.queries)-1]
}

func newUsageCLI(t *testing.T, page wire.TokenUsagePage) (*cli, *usageDaemon, func(args ...string) (string, error)) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return usageNow }
	c.zone, _ = time.LoadLocation("Europe/Berlin")
	d := &usageDaemon{page: page}
	fakeDaemon(t, c, d)
	return c, d, func(args ...string) (string, error) {
		out.Reset()
		err := c.dispatch(context.Background(), args)
		return out.String(), err
	}
}

func wantQuery(t *testing.T, got url.Values, want string) {
	t.Helper()
	w, _ := url.ParseQuery(want)
	if got.Encode() != w.Encode() {
		t.Fatalf("query %s, want %s", got.Encode(), w.Encode())
	}
}

func TestAgentUsageDefaultBy(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	if _, err := run("agent", "usage"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "by=agent&tz=Europe/Berlin")
	if _, err := run("agent", "usage", "claude-max"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "agent=claude-max&by=phase&tz=Europe/Berlin")
	if _, err := run("agent", "usage", "--by", "model,day", "--project", "oversire"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "by=model,day&project=oversire&tz=Europe/Berlin")
	if _, err := run("agent", "usage", "--item", "oversire-9", "claude-max"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "agent=claude-max&by=phase&item=OVERSIRE-9&tz=Europe/Berlin")
}

func TestAgentUsageRefusals(t *testing.T) {
	_, _, run := newUsageCLI(t, wire.TokenUsagePage{})
	for _, args := range [][]string{
		{"agent", "usage", "--by", "cost"}, {"agent", "usage", "--by", "agent,phase,model"}, {"agent", "usage", "--since", "soon"},
		{"agent", "usage", "--item", "A-1", "--project", "p"}, {"agent", "usage", "--item", "nokey"}, {"agent", "usage", "a", "b"},
		{"agent", "bogus"}, {"agent"}, {"item", "usage"}, {"epic", "usage", "My title"}, {"agent", "usage", "--bad"},
	} {
		if _, err := run(args...); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestAgentUsageSince(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	for since, want := range map[string]string{
		"30d": "2026-11-14T09:00:00Z", "2w": "2026-11-30T09:00:00Z", "24h": "2026-12-13T09:00:00Z", "today": "2026-12-14", "2026-12-01": "2026-12-01",
		"2026-12-01T10:00:00Z": "2026-12-01T10:00:00Z",
	} {
		if _, err := run("agent", "usage", "--since", since, "--until", "2026-12-10"); err != nil {
			t.Fatal(since, err)
		}
		if q := d.last(t); q.Get("since") != want || q.Get("until") != "2026-12-10" {
			t.Errorf("--since %s sent %v", since, q)
		}
	}
}

func usagePage() wire.TokenUsagePage {
	return wire.TokenUsagePage{By: []string{"agent"}, Total: wire.TokenUsageTotal{Messages: 412, Tokens: wire.TokenCounts{Input: 224, Output: 123349, CacheRead: 17995759, CacheWrite5m: 700000, CacheWrite1h: 47574}},
		Groups: []wire.TokenUsageGroup{
			{Key: map[string]string{"agent": "claude-max"}, Messages: 300, Tokens: wire.TokenCounts{Input: 200, Output: 100000, CacheRead: 17000000, CacheWrite5m: 600000}},
			{Key: map[string]string{"agent": ""}, Messages: 112, Tokens: wire.TokenCounts{Input: 24, Output: 23349, CacheRead: 995759, CacheWrite5m: 100000, CacheWrite1h: 47574}},
		}}
}

func TestAgentUsageTable(t *testing.T) {
	_, _, run := newUsageCLI(t, usagePage())
	out, err := run("agent", "usage")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AGENT", "CACHE WRITE", "CACHE READ", "TOTAL", "MSGS", "claude-max", "(no agent)", "17M", "996K", "Total", "412"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[3], "Total") {
		t.Fatalf("%q", lines)
	}
}

func TestUsageTokens(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 842: "842", 1500: "1.5K", 108000: "108K", 17995759: "18M", 2100000: "2.1M", 1200000000: "1.2B", 1000: "1K"} {
		if got := tokens(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

func TestAgentUsageJSON(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	d.raw = `{"since":"2026-11-14T00:00:00Z","groups":[],"x":1}`
	out, err := run("agent", "usage", "--json")
	if err != nil || out != d.raw+"\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAgentUsageSessionColumns(t *testing.T) {
	p := wire.TokenUsagePage{By: []string{"session"}, Total: wire.TokenUsageTotal{Messages: 2},
		Groups: []wire.TokenUsageGroup{{Key: map[string]string{"session": "0123456789ab", "subagent": "ag1"}, SubagentType: "Explore", Phase: wire.UsageOther, Messages: 1},
			{Key: map[string]string{"session": "0123456789ab", "subagent": ""}, Phase: wire.UsageWork, Messages: 1}}}
	_, _, run := newUsageCLI(t, p)
	out, err := run("agent", "usage", "--by", "session")
	if err != nil || !strings.Contains(out, "01234567  Explore") || !strings.Contains(out, "main") || !strings.Contains(out, "work") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAgentAccountUsageShortID(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	if _, err := run("agent", "account", "usage", "…3f2a"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "account=claude:abcd3f2a&by=agent&tz=Europe/Berlin")
	if _, err := run("agent", "account", "usage", "unknown"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "account=unknown&by=agent&tz=Europe/Berlin")
	if _, err := run("agent", "account", "usage", "claude:personal", "--by", "phase"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "account=claude:personal&by=phase&tz=Europe/Berlin")
	if _, err := run("agent", "account", "usage"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "by=account&tz=Europe/Berlin")
	if _, err := run("agent", "account", "usage", "nope1234"); exitCode(err) != 2 {
		t.Fatalf("%v", err)
	}
}

func TestItemTokens(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	if _, err := run("item", "usage", "oversire-859", "--tree"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "item=OVERSIRE-859&tree=1&by=phase&tz=Europe/Berlin")
	if _, err := run("item", "usage", "OVERSIRE-859", "--by", "agent,model"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "item=OVERSIRE-859&by=agent,model&tz=Europe/Berlin")
}

func TestEpicTokensKey(t *testing.T) {
	c, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	if _, err := run("epic", "usage", "OVERSIRE-844"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "epic=OVERSIRE-844&by=item&tz=Europe/Berlin")
	if _, err := run("epic", "usage", "EPIC-AB12", "--by", "phase"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "epic=EPIC-AB12&by=phase&tz=Europe/Berlin")
	_ = c
}

func TestUsageNoDaemon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	off := false
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port, Tailscale: &off}}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"agent", "usage"}, {"item", "usage", "OVERSIRE-1"}, {"epic", "usage", "OVERSIRE-1"}} {
		out.Reset()
		if err := c.dispatch(context.Background(), args); exitCode(err) != 3 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestUsageOldDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.NotFoundHandler())
	err := c.dispatch(context.Background(), []string{"agent", "usage"})
	if err == nil || !strings.Contains(err.Error(), "does not keep usage. Update it: oversire update") {
		t.Fatalf("%v", err)
	}
}

func TestUsageDaemonRefusal(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "bad usage query: tz"})
	}))
	err := c.dispatch(context.Background(), []string{"agent", "usage"})
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "bad usage query") {
		t.Fatalf("%v", err)
	}
}

func TestAgentCmdRegistry(t *testing.T) {
	saved := agentCmds
	agentCmds = map[string]agentCmd{}
	t.Cleanup(func() { agentCmds = saved })
	var ran []string
	mk := func(path string, order int, human bool) agentCmd {
		return agentCmd{path: path, order: order, usage: "  oversire agent " + path + "\n", human: human,
			run: func(_ *cli, _ context.Context, args []string) error {
				ran = append(ran, path+"|"+strings.Join(args, ","))
				return nil
			}}
	}
	addAgentCmd(mk("account usage", 50, false))
	addAgentCmd(mk("usage", 20, false))
	addAgentCmd(mk("account", 40, true))
	if got := agentUsageLines(); got != "  oversire agent usage\n  oversire agent account\n  oversire agent account usage\n" {
		t.Fatalf("%q", got)
	}
	c, _, _ := testCLI(t, "")
	ctx := context.Background()
	c.agent(ctx, []string{"account", "usage", "x"})
	c.agent(ctx, []string{"account", "set"})
	c.agent(ctx, []string{"usage"})
	if strings.Join(ran, " ") != "account usage|x account|set usage|" {
		t.Fatalf("%v", ran)
	}
	if err := c.agent(ctx, []string{"nope"}); exitCode(err) != 2 {
		t.Fatalf("%v", err)
	}
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "s1"
		}
		return ""
	}
	if err := c.agent(ctx, []string{"account", "set"}); err == nil || exitCode(err) != -1 {
		t.Fatalf("%v", err)
	}
	for name, f := range map[string]func(){
		"path":  func() { addAgentCmd(mk("usage", 99, false)) },
		"order": func() { addAgentCmd(mk("other", 20, false)) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a repeat %s did not panic", name)
				}
			}()
			f()
		}()
	}
}

func TestItemEpicTokensCost(t *testing.T) {
	_, d, run := newUsageCLI(t, wire.TokenUsagePage{})
	if _, err := run("item", "usage", "OVERSIRE-859", "--cost"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "item=OVERSIRE-859&by=phase&cost=1&tz=Europe/Berlin")
	if _, err := run("epic", "usage", "OVERSIRE-844", "--cost"); err != nil {
		t.Fatal(err)
	}
	wantQuery(t, d.last(t), "epic=OVERSIRE-844&by=item&cost=1&tz=Europe/Berlin")
}
