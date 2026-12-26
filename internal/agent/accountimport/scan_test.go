package accountimport

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/agent"
)

// bin makes a home folder with the scripts in .local/bin.
func bin(t *testing.T, scripts map[string]string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func scan(t *testing.T, in Input) (agent.AgentAccountImportPlan, Values) {
	t.Helper()
	in.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	p, v, err := Scan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return p, v
}

func row(t *testing.T, p agent.AgentAccountImportPlan, script string) agent.ImportScript {
	t.Helper()
	for _, s := range p.Scripts {
		if s.Script == script {
			return s
		}
	}
	t.Fatalf("no row %s in %+v", script, p)
	return agent.ImportScript{}
}

func script(token, extra string) string {
	return "#!/usr/bin/env bash\nset -euo pipefail\nexport ANTHROPIC_AUTH_TOKEN='" + token + "'\nexport ANTHROPIC_BASE_URL='https://api.z.ai/api/anthropic'\n" + extra + "exec claude \"$@\"\n"
}

func TestPlanHoldsNoValue(t *testing.T) {
	home := bin(t, map[string]string{
		"claude-btd": oauthScript,
		"claudez":    script("fake-zai-key-ZZ12", "export API_TIMEOUT_MS='3000000'\nexport EXTRA_SECRET='fake-extra-9X9X'\n"),
		"cx":         "#!/bin/bash\nexport A=\"$(echo fake-sub-5W5W)\"\nexec claude \"$@\"\n",
		"tool":       "#!/bin/sh\necho fake-tool-8E8E\n",
	})
	p, v := scan(t, Input{Home: home})
	b, _ := json.Marshal(p)
	out := string(b) + fmt.Sprintf("%v|%+v|%#v|%s|%d", v, v, v, v, v)
	vb, _ := json.Marshal(v)
	out += string(vb)
	for _, secret := range []string{fakeToken, "fake-zai-key-ZZ12", "fake-extra-9X9X", "fake-sub-5W5W", "fake-tool-8E8E", "3000000"} {
		if strings.Contains(out, secret) {
			t.Errorf("the output holds %s: %s", secret, out)
		}
	}
	if !strings.Contains(fmt.Sprintf("%v", v), "«values»") {
		t.Error("Values does not print as «values»")
	}
	if got, ok := v.Get("claude-btd", "CLAUDE_CODE_OAUTH_TOKEN"); !ok || got != fakeToken {
		t.Error("the value is not in Values")
	}
	if z := row(t, p, "claudez"); strings.Join(z.SecretEnvKeys, ",") != "ANTHROPIC_AUTH_TOKEN,EXTRA_SECRET" || strings.Join(z.EnvKeys, ",") != "API_TIMEOUT_MS" {
		t.Errorf("keys %+v", z)
	}
	if c := row(t, p, "cx"); c.Skipped == "" || strings.Contains(c.Skipped, "fake") {
		t.Errorf("skipped %q", c.Skipped)
	}
	for _, s := range p.Scripts {
		if s.Script == "tool" {
			t.Error("a script that is not a wrapper is in the plan")
		}
	}
}

func TestPlanSameSecretOneAccount(t *testing.T) {
	body := script("fake-zai-key-ZZ12", "export API_TIMEOUT_MS='3000000'\n")
	p, _ := scan(t, Input{Home: bin(t, map[string]string{"claudez": body, "claudezf": body})})
	a, b := row(t, p, "claudez"), row(t, p, "claudezf")
	if a.Account != "claude:zai" || a.Skipped != "" || b.Account != "claude:zai" || b.Skipped != "Same file as claudez." {
		t.Errorf("rows %+v %+v", a, b)
	}
}

func TestNames(t *testing.T) {
	p, _ := scan(t, Input{Home: bin(t, map[string]string{
		"claude-btd": oauthScript,
		"claudez":    script("fake-zai-key-ZZ12", ""),
		"claudezb":   script("fake-zai-key-OTHER", ""),
	})})
	for script, want := range map[string]string{"claude-btd": "claude:btd", "claudez": "claude:zai", "claudezb": "claude:zai-2"} {
		if got := row(t, p, script).Account; got != want {
			t.Errorf("%s: %s, want %s", script, got, want)
		}
	}
	// An account that exists with another origin keeps its name; an import of the same script updates its own account.
	defs := []agent.AgentAccountDef{{ID: "claude:btd", Harness: "claude"}, {ID: "claude:zai", Harness: "claude", ImportedFrom: "claudez"}}
	p, _ = scan(t, Input{Home: bin(t, map[string]string{"claude-btd": oauthScript, "claudez": script("fake-zai-key-ZZ12", "")}), Defs: defs})
	if a := row(t, p, "claude-btd"); a.Account != "claude:btd-2" || a.Exists {
		t.Errorf("%+v", a)
	}
	if a := row(t, p, "claudez"); a.Account != "claude:zai" || !a.Exists {
		t.Errorf("%+v", a)
	}
	p, _ = scan(t, Input{Home: bin(t, map[string]string{"claude-btd": oauthScript}), Names: map[string]string{"claude-btd": "claude:work"}})
	if a := row(t, p, "claude-btd"); a.Account != "claude:work" {
		t.Errorf("%+v", a)
	}
	p, _ = scan(t, Input{Home: bin(t, map[string]string{"claude-btd": oauthScript}), Names: map[string]string{"claude-btd": "codex:work"}})
	if a := row(t, p, "claude-btd"); a.Skipped == "" {
		t.Errorf("%+v", a)
	}
}

func TestProvider(t *testing.T) {
	mk := func(env string) string { return "#!/bin/sh\n" + env + "exec claude \"$@\"\n" }
	home := bin(t, map[string]string{
		"claude-a": mk("export CLAUDE_CODE_USE_BEDROCK=1\nexport AWS_REGION=us-east-1\n"),
		"claude-b": mk("export CLAUDE_CODE_USE_VERTEX=1\n"),
		"claude-c": mk("export ANTHROPIC_BASE_URL='https://api.z.ai/api/anthropic'\nexport ANTHROPIC_AUTH_TOKEN=fake-c-1\n"),
		"claude-d": mk("export ANTHROPIC_BASE_URL='https://openrouter.ai/api'\nexport ANTHROPIC_AUTH_TOKEN=fake-d-1\n"),
		"claude-e": mk("export ANTHROPIC_BASE_URL='https://llm.example.com/v1'\nexport ANTHROPIC_AUTH_TOKEN=fake-e-1\n"),
		"claude-f": mk("export FOO=bar\n"),
		"codex-g":  "#!/bin/sh\nexport OPENAI_API_KEY=fake-g-1\nexec codex \"$@\"\n",
	})
	p, _ := scan(t, Input{Home: home})
	for script, want := range map[string]agent.AgentProvider{"claude-a": agent.ProviderBedrock, "claude-b": agent.ProviderVertex, "claude-c": agent.ProviderZAI,
		"claude-d": agent.ProviderOpenRouter, "claude-e": agent.ProviderCustom, "claude-f": agent.ProviderAnthropic, "codex-g": agent.ProviderOpenAI} {
		if got := row(t, p, script).Provider; got != want {
			t.Errorf("%s: %s, want %s", script, got, want)
		}
	}
	if a := row(t, p, "claude-a"); strings.Join(a.EnvKeys, ",") != "AWS_REGION" || a.Skipped != "" {
		t.Errorf("%+v", a)
	}
	if g := row(t, p, "codex-g"); g.Account != "codex:g" || g.Login != agent.AccountLoginAPIKey || g.SecretKey != "OPENAI_API_KEY" {
		t.Errorf("%+v", g)
	}
}

func TestAgentOfCommandGetsAccount(t *testing.T) {
	home := bin(t, map[string]string{"claude-btd": oauthScript, "claude-ocral": strings.ReplaceAll(oauthScript, fakeToken, "fake-other-3"), "claudez": script("fake-zai-key-ZZ12", "")})
	cmds := map[string]string{"claude-btd": "claude-btd --dangerously-skip-permissions", "claude": "claude --dangerously-skip-permissions"}
	p, _ := scan(t, Input{Home: home, Commands: cmds})
	if r := row(t, p, "claude-btd"); r.Agent != "claude-btd" || len(r.UsedBy) != 1 || r.UsedBy[0] != "claude-btd" {
		t.Errorf("%+v", r)
	}
	if r := row(t, p, "claude-ocral"); r.Agent != "" {
		t.Errorf("an agent without --agents: %+v", r)
	}
	p, _ = scan(t, Input{Home: home, Commands: cmds, Agents: true, AgentNames: map[string]string{"claudez": "glm"}})
	if r := row(t, p, "claudez"); r.Agent != "glm" {
		t.Errorf("%+v", r)
	}
	if r := row(t, p, "claude-ocral"); r.Agent != "claude-ocral" {
		t.Errorf("%+v", r)
	}
}

func TestScanFromFile(t *testing.T) {
	home := bin(t, map[string]string{"claude-btd": oauthScript, "tool": "#!/bin/sh\necho hi\n"})
	p, _ := scan(t, Input{Home: home, From: []string{"claude-btd"}})
	if len(p.Scripts) != 1 {
		t.Fatalf("%+v", p)
	}
	_, _, err := Scan(context.Background(), Input{Home: home, From: []string{"tool"}})
	if err == nil || !strings.Contains(err.Error(), "not a wrapper script") {
		t.Errorf("err %v", err)
	}
	_, _, err = Scan(context.Background(), Input{Home: home, From: []string{"nothere"}})
	if err == nil {
		t.Error("a missing file is not an error")
	}
}
