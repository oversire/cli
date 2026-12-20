package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/agents", "agent ls")
	coverRoute("GET /v1/agents/{name}", "agent show")
	coverRoute("PUT /v1/agents/{name}", "agent set")
	coverRoute("DELETE /v1/agents/{name}", "agent rm")
	coverRoute("POST /v1/agents/{name}/test", "agent test")
	coverRoute("GET /v1/agent-accounts/{id}", "agent account show")
	coverRoute("PUT /v1/agent-accounts/{id}", "agent account set")
	coverRoute("DELETE /v1/agent-accounts/{id}", "agent account rm")
	coverRoute("POST /v1/agent-accounts/{id}/check", "agent account check")
	coverAction("agent.list", "agent ls")
	coverAction("agent.get", "agent show")
	coverAction("agent.save", "agent set")
	coverAction("agent.test", "agent test")
	coverAction("agent.remove", "agent rm")
	coverAction("account.list", "agent account ls")
	coverAction("account.get", "agent account show")
	coverAction("account.save", "agent account set")
	coverAction("account.check", "agent account check")
	coverAction("account.remove", "agent account rm")
}

// agentsDaemon is a fake home daemon for the agent, account and secret routes.
type agentsDaemon struct {
	mu       sync.Mutex
	agents   map[string]wire.AgentView
	accounts map[string]wire.AgentAccountView
	observed []wire.AgentAccount
	secrets  []wire.AgentSecretKey
	test     wire.AgentTestResult
	check    wire.AgentAccountCheck
	putFails []int // the statuses of the next PUTs; 0 passes
	calls    []string
	agentHdr []string // the X-OverSire-Agent header of each call
	puts     []json.RawMessage
	rmStatus int
	rmMsg    string
}

func newAgentsDaemon() *agentsDaemon {
	return &agentsDaemon{agents: map[string]wire.AgentView{}, accounts: map[string]wire.AgentAccountView{}}
}

func (d *agentsDaemon) agent(a wire.AgentDef) {
	a.UpdatedAt = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	d.agents[a.Name] = wire.AgentView{Def: a, Command: a.StartCommand(), UsedBy: []string{}}
}

func (d *agentsDaemon) account(a wire.AgentAccountDef, agents []string, secrets []wire.AgentSecretKey, observed []string) {
	a.UpdatedAt = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	if a.Env == nil {
		a.Env = []wire.AgentEnvVar{}
	}
	d.accounts[a.ID] = wire.AgentAccountView{Def: a, Agents: agents, Secrets: secrets, Observed: observed, Env: a.Preview()}
}

func (d *agentsDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, r.Method+" "+r.URL.EscapedPath())
	d.agentHdr = append(d.agentHdr, r.Header.Get("X-OverSire-Agent"))
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		reply(map[string]string{"error": msg})
	}
	body, _ := io.ReadAll(r.Body)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/agents", func(_ http.ResponseWriter, r *http.Request) {
		list := wire.AgentList{Agents: []wire.AgentView{}}
		for _, n := range []string{"claude", "glm", "intake"} {
			if v, ok := d.agents[n]; ok {
				list.Agents = append(list.Agents, v)
			}
		}
		reply(list)
	})
	mux.HandleFunc("GET /v1/agents/{name}", func(_ http.ResponseWriter, r *http.Request) {
		if v, ok := d.agents[r.PathValue("name")]; ok {
			reply(v)
			return
		}
		fail(http.StatusNotFound, "No agent "+r.PathValue("name")+".")
	})
	mux.HandleFunc("PUT /v1/agents/{name}", func(_ http.ResponseWriter, r *http.Request) {
		if len(d.putFails) > 0 {
			code := d.putFails[0]
			d.putFails = d.putFails[1:]
			if code != 0 {
				fail(code, "changed")
				return
			}
		}
		d.puts = append(d.puts, body)
		var a wire.AgentDef
		json.Unmarshal(body, &a)
		d.agent(a)
		reply(d.agents[r.PathValue("name")])
	})
	mux.HandleFunc("DELETE /v1/agents/{name}", func(http.ResponseWriter, *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/agents/{name}/test", func(http.ResponseWriter, *http.Request) { reply(d.test) })
	mux.HandleFunc("GET /v1/agent-accounts", func(_ http.ResponseWriter, r *http.Request) {
		page := wire.AgentAccountsPage{Accounts: d.observed, Acks: []wire.AgentAccountAck{}, Levels: wire.DefaultAgentLimitLevels, Home: "mini"}
		for _, v := range d.accounts {
			page.Defined = append(page.Defined, v)
		}
		reply(page)
	})
	mux.HandleFunc("GET /v1/agent-accounts/{id}", func(_ http.ResponseWriter, r *http.Request) {
		if v, ok := d.accounts[r.PathValue("id")]; ok {
			reply(v)
			return
		}
		fail(http.StatusNotFound, "No account "+r.PathValue("id")+".")
	})
	mux.HandleFunc("PUT /v1/agent-accounts/{id}", func(_ http.ResponseWriter, r *http.Request) {
		if len(d.putFails) > 0 {
			code := d.putFails[0]
			d.putFails = d.putFails[1:]
			if code != 0 {
				fail(code, "changed")
				return
			}
		}
		d.puts = append(d.puts, body)
		var a wire.AgentAccountDef
		json.Unmarshal(body, &a)
		d.account(a, nil, nil, nil)
		reply(d.accounts[r.PathValue("id")])
	})
	mux.HandleFunc("DELETE /v1/agent-accounts/{id}", func(_ http.ResponseWriter, r *http.Request) {
		if d.rmStatus != 0 {
			fail(d.rmStatus, d.rmMsg)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/agent-accounts/{id}/check", func(_ http.ResponseWriter, r *http.Request) {
		d.puts = append(d.puts, body)
		reply(d.check)
	})
	mux.HandleFunc("POST /v1/agent-accounts/ack", func(_ http.ResponseWriter, r *http.Request) {
		d.puts = append(d.puts, body)
		reply(wire.AgentAccountAckResult{Acks: []wire.AgentAccountAck{{Account: "obs-zai", Window: "five_hour", Level: wire.AgentLevelWarn}}})
	})
	mux.HandleFunc("GET /v1/agent-secrets", func(http.ResponseWriter, *http.Request) { reply(wire.AgentSecretList{Secrets: d.secrets}) })
	mux.HandleFunc("PUT /v1/agent-secrets/{scope}/{agent}/{key}", func(_ http.ResponseWriter, r *http.Request) {
		d.puts = append(d.puts, body)
		reply(wire.AgentSecretKey{})
	})
	mux.HandleFunc("DELETE /v1/agent-secrets/{scope}/{agent}/{key}", func(http.ResponseWriter, *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.ServeHTTP(w, r)
}

func (d *agentsDaemon) lastPut(t *testing.T, v any) {
	t.Helper()
	if len(d.puts) == 0 {
		t.Fatal("no PUT")
	}
	if err := json.Unmarshal(d.puts[len(d.puts)-1], v); err != nil {
		t.Fatal(err)
	}
}

func str(s string) *string { return &s }

// agentCLI runs a command line against a fake daemon. env sets the env of the CLI, for example an agent session.
func agentCLI(t *testing.T, stdin string, env map[string]string) (*cli, *agentsDaemon, *bytes.Buffer) {
	c, out, _ := testCLI(t, stdin)
	c.zone = time.UTC
	c.getenv = func(k string) string { return env[k] }
	c.errOut = io.Discard
	d := newAgentsDaemon()
	fakeDaemon(t, c, d)
	return c, d, out
}

func runArgs(c *cli, args ...string) error { return c.dispatch(context.Background(), args) }

const fakeEnvValue = "https://secret-env-value.example"

func seedAgents(d *agentsDaemon) {
	d.account(wire.AgentAccountDef{ID: "claude:zai", Harness: "claude", Provider: wire.ProviderZAI, Login: wire.AccountLoginAPIKey,
		SecretKey: "ANTHROPIC_AUTH_TOKEN", BaseURL: "https://api.z.ai/api/anthropic", Models: map[string]string{"opus": "glm-4.6"},
		Env: []wire.AgentEnvVar{{Key: "API_TIMEOUT_MS", Value: str("3000000")}}},
		[]string{"glm"}, []wire.AgentSecretKey{{Scope: "account", Agent: "claude:zai", Key: "ANTHROPIC_AUTH_TOKEN", SetAt: time.Date(2026, 12, 14, 11, 58, 0, 0, time.UTC)}},
		[]string{"obs-zai"})
	d.account(wire.AgentAccountDef{ID: "claude:btd", Harness: "claude", Provider: wire.ProviderAnthropic, Login: wire.AccountLoginOAuth, SecretKey: "CLAUDE_CODE_OAUTH_TOKEN"},
		nil, nil, nil)
	d.account(wire.AgentAccountDef{ID: "claude:personal", Harness: "claude", Provider: wire.ProviderAnthropic, Login: wire.AccountLoginSubscription}, []string{"claude"}, nil, []string{"obs-p"})
	d.agent(wire.AgentDef{Name: "claude", CLI: "claude", Account: "claude:personal", Mode: wire.ModeSkip, Env: []wire.AgentEnvVar{}})
	d.agent(wire.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai", Model: "glm-4.6", Effort: "high", RunsOn: []string{"mbp"},
		Flags: []string{"--verbose"}, Env: []wire.AgentEnvVar{{Key: "BASE", Value: str(fakeEnvValue)}, {Key: "OWN_SECRET", Secret: true}}})
	d.observed = []wire.AgentAccount{{ID: "obs-zai", Harness: "claude", Level: wire.AgentLevelWarn}, {ID: "obs-p", Harness: "claude", Level: wire.AgentLevelOK}}
	d.secrets = []wire.AgentSecretKey{{Scope: "shared", Agent: "glm", Key: "OWN_SECRET", SetAt: time.Now()}, {Scope: "shared", Agent: "*", Key: "ALL_KEY", SetAt: time.Now()}}
}

func TestAgentLs(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "ls"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AGENT", "claude:personal", "glm-4.6", "mbp", "skip"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out.Reset()
	if err := runArgs(c, "agent", "ls", "--json"); err != nil || !strings.Contains(out.String(), `"agents"`) {
		t.Fatalf("json %v %s", err, out)
	}
}

func TestAgentShowNoValue(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "show", "glm"); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, fakeEnvValue) || strings.Contains(text, "3000000") {
		t.Fatalf("a value is in\n%s", text)
	}
	for _, want := range []string{"claude -n {name}", "(derived)", "BASE", "OWN_SECRET", "secret, set", "ANTHROPIC_AUTH_TOKEN", "account", "ALL_KEY", "all agents", "mbp"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
}

func TestAgentSetOnlyGivenFlags(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "set", "glm", "--model", "opus", "--flag", "--debug", "--env", "X=1", "--unset-env", "BASE", "--env-secret", "NEW"); err != nil {
		t.Fatal(err)
	}
	var got wire.AgentDef
	d.lastPut(t, &got)
	if got.Model != "opus" || got.Effort != "high" || got.Account != "claude:zai" || got.CLI != "claude" || !strings.Contains(strings.Join(got.RunsOn, ","), "mbp") {
		t.Fatalf("def %+v", got)
	}
	if strings.Join(got.Flags, " ") != "--verbose --debug" {
		t.Fatalf("flags %v", got.Flags)
	}
	keys := map[string]bool{}
	for _, e := range got.Env {
		keys[e.Key] = e.Secret
	}
	if _, ok := keys["BASE"]; ok || keys["NEW"] != true || !keys["OWN_SECRET"] || len(keys) != 3 {
		t.Fatalf("env %+v", got.Env)
	}
	if !strings.Contains(out.String(), "Agent glm saved.") || !strings.Contains(out.String(), "oversire agent secret set NEW --agent glm") {
		t.Fatalf("output %s", out)
	}
	if err := runArgs(c, "agent", "set", "glm", "--no-account", "--any-machine", "--no-flags", "--model", ""); err != nil {
		t.Fatal(err)
	}
	got = wire.AgentDef{}
	d.lastPut(t, &got)
	if got.Account != "" || len(got.RunsOn) != 0 || len(got.Flags) != 0 || got.Model != "" {
		t.Fatalf("cleared %+v", got)
	}
}

func TestAgentSetNewAndRefusals(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "set", "fresh", "--harness", "codex", "--account", "personal", "--mode", "plan"); err != nil {
		t.Fatal(err)
	}
	var got wire.AgentDef
	d.lastPut(t, &got)
	if got.Name != "fresh" || got.CLI != "codex" || got.Account != "claude:personal" || got.Mode != wire.ModePlan || got.Env == nil {
		t.Fatalf("def %+v", got)
	}
	if !strings.Contains(out.String(), "created") {
		t.Fatalf("output %s", out)
	}
	n := len(d.puts)
	for _, args := range [][]string{{"agent", "set", "glm"}, {"agent", "set", "glm", "--mode", "fast"}, {"agent", "set", "glm", "--account", "x:y", "--no-account"},
		{"agent", "set", "glm", "--env", "NOEQUALS"}} {
		if err := runArgs(c, args...); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(d.puts) != n {
		t.Fatal("a refused command wrote")
	}
}

func TestAgentSetRetryOnStale(t *testing.T) {
	c, d, _ := agentCLI(t, "", nil)
	seedAgents(d)
	d.putFails = []int{http.StatusConflict}
	if err := runArgs(c, "agent", "set", "glm", "--model", "sonnet"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, call := range d.calls {
		if call == "PUT /v1/agents/glm" {
			n++
		}
	}
	if n != 2 || len(d.puts) != 1 {
		t.Fatalf("calls %v", d.calls)
	}
	d.putFails = []int{http.StatusConflict, http.StatusConflict}
	if err := runArgs(c, "agent", "set", "glm", "--model", "opus"); err == nil {
		t.Fatal("two stale answers must fail")
	}
}

func TestAgentRmHumanOnly(t *testing.T) {
	c, d, _ := agentCLI(t, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	err := runArgs(c, "agent", "rm", "glm")
	if err == nil || exitCode(err) != -1 || !strings.Contains(err.Error(), "An agent cannot run oversire agent rm") || len(d.calls) != 0 {
		t.Fatalf("err %v calls %v", err, d.calls)
	}
	for _, args := range [][]string{{"agent", "account", "rm", "claude:zai"}, {"agent", "secret", "set", "K", "--agent", "a"}, {"agent", "secret", "rm", "K", "--agent", "a"}} {
		if err := runArgs(c, args...); err == nil || len(d.calls) != 0 {
			t.Fatalf("%v: %v calls %v", args, err, d.calls)
		}
	}
}

func TestAgentRmSendsNoAgentHeader(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	if err := runArgs(c, "agent", "rm", "glm"); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 1 || d.calls[0] != "DELETE /v1/agents/glm" || d.agentHdr[0] != "" || !strings.Contains(out.String(), "removed") {
		t.Fatalf("calls %v headers %q", d.calls, d.agentHdr)
	}
}

func TestAgentSetSendsAgentHeader(t *testing.T) {
	c, d, _ := agentCLI(t, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	seedAgents(d)
	if err := runArgs(c, "agent", "set", "glm", "--model", "opus"); err != nil {
		t.Fatal(err)
	}
	for i, h := range d.agentHdr {
		if h != "claude/s1" {
			t.Fatalf("call %s sent %q", d.calls[i], h)
		}
	}
}

func TestAgentCallerCodex(t *testing.T) {
	c, d, _ := agentCLI(t, "", map[string]string{"CODEX_THREAD_ID": "x1"})
	seedAgents(d)
	if err := runArgs(c, "agent", "set", "glm", "--model", "opus"); err != nil {
		t.Fatal(err)
	}
	for i, h := range d.agentHdr {
		if h != "codex/x1" {
			t.Fatalf("call %s sent %q", d.calls[i], h)
		}
	}
	n := len(d.calls)
	if err := runArgs(c, "agent", "rm", "glm"); err == nil || !strings.Contains(err.Error(), "An agent cannot run oversire agent rm") || len(d.calls) != n {
		t.Fatalf("err %v calls %v", err, d.calls)
	}
}

func TestAgentCallerOpenCode(t *testing.T) {
	c, d, _ := agentCLI(t, "", map[string]string{"OPENCODE_SESSION_ID": "ses_1"})
	seedAgents(d)
	if err := runArgs(c, "agent", "set", "glm", "--model", "opus"); err != nil {
		t.Fatal(err)
	}
	for i, h := range d.agentHdr {
		if h != "opencode/ses_1" {
			t.Fatalf("call %s sent %q", d.calls[i], h)
		}
	}
	n := len(d.calls)
	if err := runArgs(c, "agent", "rm", "glm"); err == nil || !strings.Contains(err.Error(), "An agent cannot run oversire agent rm") || len(d.calls) != n {
		t.Fatalf("err %v calls %v", err, d.calls)
	}
}

func TestAgentTest(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	d.test = wire.AgentTestResult{Agent: "glm", Account: "claude:zai", Machine: "mbp", OK: true, Model: "glm-4.6", MS: 4200, Text: "ok\n"}
	if err := runArgs(c, "agent", "test", "glm"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Agent glm works on mbp in 4.2 s.", "account: claude:zai", "reply: ok"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	d.test = wire.AgentTestResult{Agent: "glm", Machine: "mbp", Error: "login failed"}
	if err := runArgs(c, "agent", "test", "glm"); err == nil || !strings.Contains(err.Error(), "login failed") {
		t.Fatalf("err %v", err)
	}
	out.Reset()
	if err := runArgs(c, "agent", "test", "glm", "--json"); !errors.Is(err, errSilent) || !strings.Contains(out.String(), `"ok":false`) {
		t.Fatalf("json %v %s", err, out)
	}
}

func TestAgentNoDaemon(t *testing.T) {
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
	if err := runArgs(c, "agent", "ls"); exitCode(err) != 3 {
		t.Fatalf("err %v", err)
	}
	if err := runArgs(c, "agent"); exitCode(err) != 2 {
		t.Fatalf("usage %v", err)
	}
}

func TestAccountLsShowsLinkAndLevel(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "account", "ls"); err != nil {
		t.Fatal(err)
	}
	lines := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			lines[f[0]] = l
		}
	}
	if l := lines["claude:zai"]; !strings.Contains(l, "set on 2026-12-14") || !strings.Contains(l, "glm") || !strings.Contains(l, "▲ Warn") {
		t.Errorf("zai: %q", l)
	}
	if l := lines["claude:btd"]; !strings.Contains(l, "missing") || !strings.HasSuffix(strings.TrimSpace(l), "-") {
		t.Errorf("btd: %q", l)
	}
	if l := lines["claude:personal"]; !strings.Contains(l, "none") || !strings.Contains(l, "ok") {
		t.Errorf("personal: %q", l)
	}
}

func TestAccountShowHidesSecret(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	d.secrets = append(d.secrets, wire.AgentSecretKey{Scope: "account", Agent: "claude:zai", Key: "ANTHROPIC_AUTH_TOKEN"})
	if err := runArgs(c, "agent", "account", "show", "zai"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"claude:zai", "«secret on home»", "https://api.z.ai/api/anthropic", "glm-4.6", "all machines", "(set on 2026-12-14)", "API_TIMEOUT_MS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "secret-value") {
		t.Fatal("a secret value is in the output")
	}
}

func TestAccountSetPartial(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "account", "set", "claude:zai", "--label", "Z.ai", "--model", "haiku=glm-air", "--model", "opus=", "--env", "A=1", "--machines", "mbp,mini"); err != nil {
		t.Fatal(err)
	}
	var got wire.AgentAccountDef
	d.lastPut(t, &got)
	if got.Label != "Z.ai" || got.Provider != wire.ProviderZAI || got.SecretKey != "ANTHROPIC_AUTH_TOKEN" || got.Models["haiku"] != "glm-air" || got.Models["opus"] != "" || len(got.Models) != 1 {
		t.Fatalf("def %+v", got)
	}
	if len(got.Env) != 2 || strings.Join(got.Machines, ",") != "mbp,mini" || !got.UpdatedAt.Equal(time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("def %+v", got)
	}
	if !strings.Contains(out.String(), "Account claude:zai saved.") {
		t.Fatalf("output %s", out)
	}
}

func TestAccountSetNew(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "account", "set", "codex:work", "--login", "api_key", "--secret-key", "OPENAI_API_KEY"); err != nil {
		t.Fatal(err)
	}
	var got wire.AgentAccountDef
	d.lastPut(t, &got)
	if got.Harness != "codex" || got.Provider != wire.ProviderOpenAI || got.Login != wire.AccountLoginAPIKey {
		t.Fatalf("def %+v", got)
	}
	if !strings.Contains(out.String(), "created") || !strings.Contains(out.String(), "oversire agent secret set OPENAI_API_KEY --account codex:work") {
		t.Fatalf("output %s", out)
	}
	n := len(d.puts)
	if err := runArgs(c, "agent", "account", "set", "newname", "--label", "x"); exitCode(err) != 2 || !strings.Contains(err.Error(), "full id") {
		t.Fatalf("short new name: %v", err)
	}
	if err := runArgs(c, "agent", "account", "set", "claude:zai"); exitCode(err) != 2 {
		t.Fatalf("no flags: %v", err)
	}
	if len(d.puts) != n {
		t.Fatal("a refused command wrote")
	}
}

func TestAccountRmInUse(t *testing.T) {
	c, d, _ := agentCLI(t, "", nil)
	d.rmStatus, d.rmMsg = http.StatusConflict, "The account claude:zai is used by the agents glm. Change or remove them first."
	err := runArgs(c, "agent", "account", "rm", "claude:zai")
	if err == nil || exitCode(err) != -1 || !strings.Contains(err.Error(), "agents glm") {
		t.Fatalf("err %v", err)
	}
}

func TestAccountCheck(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	d.check = wire.AgentAccountCheck{Account: "claude:zai", Machine: "mbp", OK: true, Observed: &wire.AgentAccount{ID: "obs-zai", Harness: "claude", Level: wire.AgentLevelOK}}
	if err := runArgs(c, "agent", "account", "check", "claude:zai", "--machine", "mbp"); err != nil {
		t.Fatal(err)
	}
	var body wire.AgentAccountCheckRequest
	d.lastPut(t, &body)
	if body.Machine != "mbp" || !strings.Contains(out.String(), "Account claude:zai on mbp is ok.") {
		t.Fatalf("body %+v output %s", body, out)
	}
	d.check = wire.AgentAccountCheck{Account: "claude:zai", Machine: "mbp", Error: &wire.AgentAccountError{Code: "unavailable", Message: "No login."}}
	if err := runArgs(c, "agent", "account", "check", "claude:zai"); err == nil || !strings.Contains(err.Error(), "unavailable: No login.") {
		t.Fatalf("err %v", err)
	}
}

func TestAccountShortName(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "account", "show", "btd"); err != nil || !strings.Contains(out.String(), "Account claude:btd") {
		t.Fatalf("btd: %v %s", err, out)
	}
	d.account(wire.AgentAccountDef{ID: "codex:zai", Harness: "codex", Provider: wire.ProviderOpenAI, Login: wire.AccountLoginSubscription}, nil, nil, nil)
	err := runArgs(c, "agent", "account", "show", "zai")
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "claude:zai") || !strings.Contains(err.Error(), "codex:zai") {
		t.Fatalf("zai: %v", err)
	}
	if err := runArgs(c, "agent", "account", "show", "nobody"); err == nil || exitCode(err) != -1 {
		t.Fatalf("nobody: %v", err)
	}
}

func TestAccountLimitsDefinedAccount(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "account", "limits", "zai"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "obs-p") || !strings.Contains(out.String(), "▲ Warn") {
		t.Fatalf("output %s", out)
	}
	if err := runArgs(c, "agent", "account", "limits", "btd"); err == nil || !strings.Contains(err.Error(), "agent account check claude:btd") {
		t.Fatalf("no link: %v", err)
	}
}

func TestAccountLimitsSameAsLimits(t *testing.T) {
	for _, fixture := range []string{"empty", "four", "with-defined"} {
		c, out, _ := testCLI(t, "")
		c.clock = func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC) }
		c.zone = time.UTC
		c.errOut = io.Discard
		fakeDaemon(t, c, newLimitsDaemon(t, fixture))
		if err := runArgs(c, "agent", "account", "limits"); err != nil {
			t.Fatal(err)
		}
		want := out.String()
		out.Reset()
		if err := runArgs(c, "limits"); err != nil || out.String() != want {
			t.Fatalf("%s: old name %v\n%s\nwant\n%s", fixture, err, out, want)
		}
	}
}

func TestAccountLimitsAckDefined(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	d.observed[0].Limits = &wire.AgentLimits{Windows: []wire.AgentLimitWindow{{Key: "five_hour", UsedPercent: 80, Level: wire.AgentLevelWarn}}}
	if err := runArgs(c, "agent", "account", "limits", "ack", "zai", "--window", "five_hour"); err != nil {
		t.Fatal(err)
	}
	var req wire.AgentAccountAckRequest
	d.lastPut(t, &req)
	if req.Account != "obs-zai" || req.Level != wire.AgentLevelWarn || !strings.Contains(out.String(), "Acknowledged 1 window.") {
		t.Fatalf("req %+v out %s", req, out)
	}
}

func TestLimitsOldNamePrintsNewName(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var note bytes.Buffer
	c.errOut = &note
	fakeDaemon(t, c, newLimitsDaemon(t, "empty"))
	if err := runArgs(c, "limits", "levels"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note.String(), "oversire limits is an old name. Use: oversire agent account limits") || !strings.Contains(out.String(), "Warn at") {
		t.Fatalf("note %q out %q", note.String(), out)
	}
}

func TestSecretsOldNamePrintsNewName(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var note bytes.Buffer
	c.errOut = &note
	d := &secretsDaemon{}
	fakeDaemon(t, c, d)
	if err := runArgs(c, "secrets", "ls"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note.String(), "oversire secrets is an old name. Use: oversire agent secret") || len(d.calls) != 1 {
		t.Fatalf("note %q calls %v", note.String(), d.calls)
	}
}

func TestAgentSecretSetAccountPath(t *testing.T) {
	const value = "tok-ZZ9-value"
	c, d, out := agentCLI(t, value+"\n", nil)
	seedAgents(d)
	if err := runArgs(c, "agent", "secret", "set", "ANTHROPIC_AUTH_TOKEN", "--account", "zai"); err != nil {
		t.Fatal(err)
	}
	last := d.calls[len(d.calls)-1]
	if last != "PUT /v1/agent-secrets/account/claude:zai/ANTHROPIC_AUTH_TOKEN" && last != "PUT /v1/agent-secrets/account/claude%3Azai/ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("calls %v", d.calls)
	}
	var body wire.AgentSecretSet
	d.lastPut(t, &body)
	if body.Value != value || strings.Contains(out.String(), value) || !strings.Contains(out.String(), "Secret ANTHROPIC_AUTH_TOKEN of account claude:zai is set.") {
		t.Fatalf("body %+v out %s", body, out)
	}
	if err := runArgs(c, "agent", "secret", "set", "K", "--account", "claude:zai", "--agent", "x"); exitCode(err) != 2 {
		t.Fatalf("both: %v", err)
	}
}

func TestAgentSecretSetHumanOnly(t *testing.T) {
	c, d, _ := agentCLI(t, "v\n", map[string]string{"OVERSIRE_SESSION": "s9"})
	err := runArgs(c, "agent", "secret", "set", "K", "--agent", "glm")
	if err == nil || !strings.Contains(err.Error(), "An agent cannot run oversire agent secret set") || len(d.calls) != 0 {
		t.Fatalf("err %v calls %v", err, d.calls)
	}
}

func TestAgentSecretLsAccount(t *testing.T) {
	c, d, out := agentCLI(t, "", nil)
	seedAgents(d)
	d.secrets = append(d.secrets, wire.AgentSecretKey{Scope: "account", Agent: "claude:zai", Key: "ANTHROPIC_AUTH_TOKEN", SetAt: time.Now()})
	if err := runArgs(c, "agent", "secret", "ls", "--account", "claude:zai"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "1 secret.") || !strings.Contains(out.String(), "ANTHROPIC_AUTH_TOKEN") || strings.Contains(out.String(), "OWN_SECRET") {
		t.Fatalf("output %s", out)
	}
}

func TestAddAgentCmdPanicsOnTwice(t *testing.T) {
	for name, a := range map[string]agentCmd{"path": {path: "ls", order: 9999}, "order": {path: "zzz", order: 10}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			addAgentCmd(a)
		}()
	}
}

func TestAgentUsageOrder(t *testing.T) {
	agentCmds["fake"] = agentCmd{path: "fake", order: 15, usage: "  oversire agent fake\n"}
	defer delete(agentCmds, "fake")
	text := agentUsageLines()
	i, j, k := strings.Index(text, "oversire agent test"), strings.Index(text, "oversire agent fake"), strings.Index(text, "oversire agent usage")
	if !(i < j && j < k) {
		t.Fatalf("order %d %d %d", i, j, k)
	}
}
