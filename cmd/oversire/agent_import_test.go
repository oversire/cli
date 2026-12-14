package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("POST /v1/agent-accounts/import", "agent account import")
	// The usage line has the dry run as a flag, so both actions name the command.
	coverAction("account.importScan", "agent account import")
	coverAction("account.import", "agent account import")
}

const importFakeToken = "fake-import-token-KK4242"

// importDaemon answers the import route with a fixed result and keeps the requests.
type importDaemon struct {
	mu     sync.Mutex
	bodies []wire.AgentAccountImportRequest
	hdr    []string
	result wire.AgentAccountImportResult
}

func (d *importDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/agent-accounts/import" {
		http.NotFound(w, r)
		return
	}
	var req wire.AgentAccountImportRequest
	json.NewDecoder(r.Body).Decode(&req)
	d.bodies = append(d.bodies, req)
	d.hdr = append(d.hdr, r.Header.Get("X-OverSire-Agent"))
	json.NewEncoder(w).Encode(d.result)
}

func importFixture(t *testing.T) wire.AgentAccountImportResult {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "agent-account-import-result", "user-setup.json"))
	if err != nil {
		entries, _ := os.ReadDir(filepath.Join("..", "..", "contract", "fixtures", "agent-account-import-result"))
		if len(entries) == 0 {
			t.Fatal(err)
		}
		b, _ = os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "agent-account-import-result", entries[0].Name()))
	}
	var r wire.AgentAccountImportResult
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func planResult() wire.AgentAccountImportResult {
	return wire.AgentAccountImportResult{Accounts: []string{}, Agents: []string{}, Secrets: []string{}, Failed: []wire.ImportFailure{},
		Plan: wire.AgentAccountImportPlan{Scripts: []wire.ImportScript{
			{Script: "claude-btd", Path: "/home/u/.local/bin/claude-btd", Account: "claude:btd", Provider: "anthropic", Login: "oauth", SecretKey: "CLAUDE_CODE_OAUTH_TOKEN",
				EnvKeys: []string{}, SecretEnvKeys: []string{"CLAUDE_CODE_OAUTH_TOKEN"}, UsedBy: []string{"claude-btd"}, Agent: "claude-btd"},
			{Script: "claudez", Path: "/home/u/.local/bin/claudez", Account: "claude:zai", Provider: "zai", Login: "api_key", SecretKey: "ANTHROPIC_AUTH_TOKEN",
				BaseURL: "https://api.z.ai/api/anthropic", Models: map[string]string{"opus": "glm-x", "haiku": "glm-air"},
				EnvKeys: []string{"API_TIMEOUT_MS"}, SecretEnvKeys: []string{"ANTHROPIC_AUTH_TOKEN"}, UsedBy: []string{}, Agent: "glm", Exists: true},
			{Script: "claudezf", Path: "/home/u/.local/bin/claudezf", Account: "claude:zai", Provider: "zai", Login: "api_key", EnvKeys: []string{},
				SecretEnvKeys: []string{}, UsedBy: []string{}, Skipped: "Same file as claudez."},
		}}}
}

func TestImportDryRunOutput(t *testing.T) {
	c, _, out := agentCLI(t, "", nil)
	id := &importDaemon{result: planResult()}
	fakeDaemon(t, c, id)
	if err := runArgs(c, "agent", "account", "import", "--dry-run", "--from", "claudez", "--name", "claudez=claude:zai"); err != nil {
		t.Fatal(err)
	}
	if len(id.bodies) != 1 || !id.bodies[0].DryRun || id.bodies[0].From[0] != "claudez" || id.bodies[0].Names["claudez"] != "claude:zai" {
		t.Fatalf("request %+v", id.bodies)
	}
	got := out.String()
	for _, w := range []string{"claude:btd", "claude:zai (exists)", "api.z.ai", "opus,haiku", "API_TIMEOUT_MS", "claude-btd (existing)", "glm", "skipped: Same file as claudez.", "Secret values are not shown."} {
		if !strings.Contains(got, w) {
			t.Errorf("the output has no %q:\n%s", w, got)
		}
	}
	for _, bad := range []string{importFakeToken, "https://api.z.ai/api/anthropic", "glm-x"} {
		if strings.Contains(got, bad) {
			t.Errorf("the output has %q:\n%s", bad, got)
		}
	}
}

func TestImportHumanOnly(t *testing.T) {
	c, _, out := agentCLI(t, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
	id := &importDaemon{result: planResult()}
	fakeDaemon(t, c, id)
	err := runArgs(c, "agent", "account", "import")
	var ee *exitError
	if err == nil || errors.As(err, &ee) && ee.code != 1 || len(id.bodies) != 0 || out.Len() != 0 {
		t.Fatalf("err %v calls %d", err, len(id.bodies))
	}
	// A dry run is free for an agent and carries the agent header.
	if err := runArgs(c, "agent", "account", "import", "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if len(id.bodies) != 1 || id.hdr[0] == "" {
		t.Fatalf("calls %d hdr %v", len(id.bodies), id.hdr)
	}
}

func TestImportJSON(t *testing.T) {
	c, _, out := agentCLI(t, "", nil)
	res := importFixture(t)
	res.Failed = []wire.ImportFailure{}
	id := &importDaemon{result: res}
	fakeDaemon(t, c, id)
	if err := runArgs(c, "agent", "account", "import", "--agents", "--agent-name", "claudez=glm", "--json"); err != nil {
		t.Fatal(err)
	}
	if id.bodies[0].DryRun || !id.bodies[0].Agents || id.bodies[0].AgentNames["claudez"] != "glm" {
		t.Fatalf("request %+v", id.bodies[0])
	}
	var got wire.AgentAccountImportResult
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Accounts) != len(res.Accounts) {
		t.Fatalf("output %s: %v", out.String(), err)
	}
}

func TestImportSummaryAndExit(t *testing.T) {
	c, _, out := agentCLI(t, "", nil)
	res := planResult()
	res.Accounts, res.Agents, res.Secrets = []string{"claude:btd"}, []string{"claude-btd"}, []string{"account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN"}
	res.Failed = []wire.ImportFailure{{Script: "claudez", Error: "bad"}}
	fakeDaemon(t, c, &importDaemon{result: res})
	err := runArgs(c, "agent", "account", "import")
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err %v", err)
	}
	for _, w := range []string{"Imported 1 account, 1 agent and 1 secret.", "Failed: claudez: bad", "still hold a secret", "claude-btd"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("no %q in\n%s", w, out.String())
		}
	}
}

func TestImportUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"--name", "x"}, {"--name", "x=claudebtd"}, {"--agent-name", "=y"}, {"extra"}} {
		c, _, _ := agentCLI(t, "", nil)
		id := &importDaemon{result: planResult()}
		fakeDaemon(t, c, id)
		err := c.agent(context.Background(), append([]string{"account", "import", "--dry-run"}, args...))
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || len(id.bodies) != 0 {
			t.Errorf("%v: err %v", args, err)
		}
	}
}
