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

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/agent-secrets", "agent secret ls")
	coverRoute("PUT /v1/agent-secrets/{scope}/{agent}/{key}", "agent secret set")
	coverRoute("DELETE /v1/agent-secrets/{scope}/{agent}/{key}", "agent secret rm")
}

// secretsDaemon serves the secret routes and keeps what it gets.
type secretsDaemon struct {
	mu     sync.Mutex
	calls  []string
	bodies []string
	list   []wire.AgentSecretKey
	status int
}

func (s *secretsDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, r.Method+" "+r.URL.EscapedPath())
	var b wire.AgentSecretSet
	json.NewDecoder(r.Body).Decode(&b)
	s.bodies = append(s.bodies, b.Value)
	if s.status != 0 {
		w.WriteHeader(s.status)
		json.NewEncoder(w).Encode(map[string]string{"error": "mini is home."})
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/agent-secrets":
		json.NewEncoder(w).Encode(wire.AgentSecretList{Secrets: s.list})
	case r.Method == http.MethodPut:
		json.NewEncoder(w).Encode(wire.AgentSecretKey{Scope: "shared", Agent: "claude", Key: "TOKEN", SetAt: time.Now()})
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func TestSecretsSetReadsStdin(t *testing.T) {
	const value = "s3cr3t-value-ZZ9"
	c, out, _ := testCLI(t, value+"\n")
	d := &secretsDaemon{}
	fakeDaemon(t, c, d)
	if err := c.agent(context.Background(), []string{"secret", "set", "TOKEN", "--agent", "claude"}); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 1 || d.calls[0] != "PUT /v1/agent-secrets/shared/claude/TOKEN" || d.bodies[0] != value {
		t.Fatalf("calls %v bodies %v", d.calls, d.bodies)
	}
	if strings.Contains(out.String(), value) || !strings.Contains(out.String(), "Secret TOKEN of claude is set") {
		t.Fatalf("output %q", out.String())
	}
	// A value in argv is not a flag or an argument of the command.
	c2, _, _ := testCLI(t, "")
	d2 := &secretsDaemon{}
	fakeDaemon(t, c2, d2)
	err := c2.agent(context.Background(), []string{"secret", "set", "TOKEN", value, "--agent", "claude"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || strings.Contains(err.Error(), value) || len(d2.calls) != 0 {
		t.Fatalf("argv value: %v calls %v", err, d2.calls)
	}
}

func TestSecretsSetRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		stdin string
		args  []string
	}{
		"empty stdin":  {"", []string{"set", "TOKEN", "--agent", "claude"}},
		"new line":     {"\n", []string{"set", "TOKEN", "--agent", "claude"}},
		"no agent":     {"v\n", []string{"set", "TOKEN"}},
		"bad key":      {"v\n", []string{"set", "9BAD", "--agent", "claude"}},
		"reserved key": {"v\n", []string{"set", "OVERSIRE_X", "--agent", "claude"}},
		"too long":     {strings.Repeat("a", wire.MaxEnvValue+1), []string{"set", "TOKEN", "--agent", "claude"}},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := testCLI(t, tc.stdin)
			d := &secretsDaemon{}
			fakeDaemon(t, c, d)
			err := c.agent(context.Background(), append([]string{"secret"}, tc.args...))
			var ee *exitError
			if !errors.As(err, &ee) || ee.code != 2 || len(d.calls) != 0 {
				t.Fatalf("err %v calls %v", err, d.calls)
			}
		})
	}
}

func TestSecretsSetScopeAndStar(t *testing.T) {
	c, _, _ := testCLI(t, "v")
	d := &secretsDaemon{}
	fakeDaemon(t, c, d)
	if err := c.agent(context.Background(), []string{"secret", "set", "--agent", "*", "--scope", "mbp", "TOKEN"}); err != nil {
		t.Fatal(err)
	}
	if d.calls[0] != "PUT /v1/agent-secrets/mbp/%2A/TOKEN" || d.bodies[0] != "v" {
		t.Fatalf("calls %v bodies %v", d.calls, d.bodies)
	}
}

func TestSecretsSetKeepsDaemonRefusal(t *testing.T) {
	c, _, _ := testCLI(t, "topsecret\n")
	fakeDaemon(t, c, &secretsDaemon{status: http.StatusConflict})
	err := c.agent(context.Background(), []string{"secret", "set", "TOKEN", "--agent", "claude"})
	if err == nil || err.Error() != "mini is home." {
		t.Fatalf("err %v", err)
	}
}

func TestSecretsLsNoValues(t *testing.T) {
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	d := &secretsDaemon{list: []wire.AgentSecretKey{
		{Scope: "shared", Agent: "claude", Key: "ANTHROPIC_AUTH_TOKEN", SetAt: at},
		{Scope: "shared", Agent: "codex", Key: "OPENAI_API_KEY", SetAt: at},
	}}
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, d)
	if err := c.agent(context.Background(), []string{"secret", "ls", "--agent", "claude"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "1 secret.\n") || !strings.Contains(got, "ANTHROPIC_AUTH_TOKEN") || strings.Contains(got, "OPENAI_API_KEY") ||
		!strings.Contains(got, "AGENT") {
		t.Fatalf("output:\n%s", got)
	}

	c, out, _ = testCLI(t, "")
	fakeDaemon(t, c, d)
	if err := c.agent(context.Background(), []string{"secret", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var list wire.AgentSecretList
	if err := json.Unmarshal(out.Bytes(), &list); err != nil || len(list.Secrets) != 2 || strings.Contains(out.String(), "value") {
		t.Fatalf("json %q err %v", out.String(), err)
	}

	c, out, _ = testCLI(t, "")
	fakeDaemon(t, c, d)
	if err := c.agent(context.Background(), []string{"secret", "ls", "--agent", "none", "--json"}); err != nil || strings.TrimSpace(out.String()) != `{"secrets":[]}` {
		t.Fatalf("empty json %q err %v", out.String(), err)
	}
}

func TestSecretsRm(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &secretsDaemon{}
	fakeDaemon(t, c, d)
	if err := c.agent(context.Background(), []string{"secret", "rm", "TOKEN", "--agent", "claude", "--scope", "shared"}); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 1 || d.calls[0] != "DELETE /v1/agent-secrets/shared/claude/TOKEN" || !strings.Contains(out.String(), "is removed") {
		t.Fatalf("calls %v out %q", d.calls, out.String())
	}
	err := c.agent(context.Background(), []string{"secret", "rm", "TOKEN"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || len(d.calls) != 1 {
		t.Fatalf("no agent: %v", err)
	}
}

func TestSecretsUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{nil, {"x"}, {"ls", "extra"}} {
		var ee *exitError
		if err := c.agent(context.Background(), append([]string{"secret"}, args...)); !errors.As(err, &ee) || ee.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
