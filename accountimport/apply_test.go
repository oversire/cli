package accountimport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/oversire/cli/wire"
)

type call struct {
	method, path string
	body         []byte
}

// fakeHome keeps the calls. A path in fail gives an error. A path in agents answers a GET with that agent.
type fakeHome struct {
	calls  []call
	fail   map[string]string
	agents map[string]wire.AgentDef
}

func (f *fakeHome) Do(_ context.Context, method, path string, in, out any) error {
	var b []byte
	if in != nil {
		b, _ = json.Marshal(in)
	}
	f.calls = append(f.calls, call{method, path, b})
	if msg, ok := f.fail[method+" "+path]; ok {
		return &Error{Status: 400, Msg: msg}
	}
	if method == http.MethodGet && (path == "/v1/agents" || path == "/v1/agent-accounts") {
		return nil
	}
	if method == http.MethodGet {
		if a, ok := f.agents[strings.TrimPrefix(path, "/v1/agents/")]; ok && out != nil {
			b, _ := json.Marshal(wire.AgentView{Def: a})
			return json.Unmarshal(b, out)
		}
		return &Error{Status: http.StatusNotFound, Msg: "none"}
	}
	return nil
}

func (f *fakeHome) paths() []string {
	var out []string
	for _, c := range f.calls {
		if c.method != http.MethodGet {
			out = append(out, c.method+" "+c.path)
		}
	}
	return out
}

func importPlan(t *testing.T, scripts map[string]string, cmds map[string]string, agents bool) (wire.AgentAccountImportPlan, Values) {
	return scan(t, Input{Home: bin(t, scripts), Commands: cmds, Agents: agents})
}

func TestApplyOrder(t *testing.T) {
	p, v := importPlan(t, map[string]string{"claude-btd": oauthScript, "claudez": script("fake-zai-key-ZZ12", "export API_TIMEOUT_MS='3000000'\nexport EXTRA_SECRET=fake-extra-9X9X\n")},
		map[string]string{"claude-btd": "claude-btd --dangerously-skip-permissions"}, true)
	h := &fakeHome{agents: map[string]wire.AgentDef{"claude-btd": {Name: "claude-btd", CLI: "claude", Command: "claude-btd --dangerously-skip-permissions", Env: []wire.AgentEnvVar{}}}}
	res, err := Apply(context.Background(), p, v, h)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"PUT /v1/agent-accounts/claude:btd",
		"PUT /v1/agent-secrets/account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN",
		"PUT /v1/agents/claude-btd",
		"PUT /v1/agent-accounts/claude:zai",
		"PUT /v1/agent-secrets/account/claude:zai/ANTHROPIC_AUTH_TOKEN",
		"PUT /v1/agent-secrets/account/claude:zai/EXTRA_SECRET",
		"PUT /v1/agents/claudez",
	}
	if got := h.paths(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls\n%s", strings.Join(got, "\n"))
	}
	if len(res.Failed) != 0 || strings.Join(res.Accounts, ",") != "claude:btd,claude:zai" || strings.Join(res.Agents, ",") != "claude-btd,claudez" || len(res.Secrets) != 3 ||
		res.Secrets[0] != "account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN" {
		t.Fatalf("result %+v", res)
	}
	// The value is only in the body of a secret call.
	for _, c := range h.calls {
		isSecret := strings.Contains(c.path, "/v1/agent-secrets/")
		if !isSecret && (strings.Contains(string(c.body), fakeToken) || strings.Contains(string(c.body), "fake-zai-key-ZZ12") || strings.Contains(c.path, "fake")) {
			t.Errorf("a value is in %s %s", c.method, c.path)
		}
		if isSecret && !strings.Contains(string(c.body), `"value"`) {
			t.Errorf("no value in %s", c.path)
		}
	}
	var acc wire.AgentAccountDef
	json.Unmarshal(h.calls[1].body, &acc)
	if acc.ID != "claude:btd" || acc.ImportedFrom != "claude-btd" || acc.Login != wire.AccountLoginOAuth {
		t.Errorf("account %+v", acc)
	}
	var zai wire.AgentAccountDef
	for _, c := range h.calls {
		if c.method == http.MethodPut && c.path == "/v1/agent-accounts/claude:zai" {
			json.Unmarshal(c.body, &zai)
		}
	}
	if zai.BaseURL != "https://api.z.ai/api/anthropic" || len(zai.Env) != 2 || zai.Env[0].Key != "API_TIMEOUT_MS" || *zai.Env[0].Value != "3000000" || !zai.Env[1].Secret || zai.Env[1].Value != nil {
		t.Errorf("zai %+v", zai)
	}
	var ag wire.AgentDef
	for _, c := range h.calls {
		if c.method == http.MethodPut && c.path == "/v1/agents/claude-btd" {
			json.Unmarshal(c.body, &ag)
		}
	}
	if ag.Account != "claude:btd" || ag.Command != "" || ag.Mode != wire.ModeSkip {
		t.Errorf("agent %+v", ag)
	}
}

func TestApplyPartialFailure(t *testing.T) {
	p, v := importPlan(t, map[string]string{"claude-btd": oauthScript, "claude-ocral": strings.ReplaceAll(oauthScript, fakeToken, "fake-other-3")}, nil, false)
	h := &fakeHome{fail: map[string]string{"PUT /v1/agent-secrets/account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN": "bad value " + fakeToken}}
	res, err := Apply(context.Background(), p, v, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 1 || res.Failed[0].Script != "claude-btd" || strings.Contains(res.Failed[0].Error, fakeToken) || !strings.Contains(res.Failed[0].Error, "«value»") {
		t.Fatalf("failed %+v", res.Failed)
	}
	if strings.Join(res.Accounts, ",") != "claude:btd,claude:ocral" || len(res.Secrets) != 1 || res.Secrets[0] != "account/claude:ocral/CLAUDE_CODE_OAUTH_TOKEN" {
		t.Fatalf("result %+v", res)
	}
}

func TestApplySkipsSkipped(t *testing.T) {
	body := script("fake-zai-key-ZZ12", "")
	p, v := importPlan(t, map[string]string{"claudez": body, "claudezf": body}, nil, false)
	h := &fakeHome{}
	res, _ := Apply(context.Background(), p, v, h)
	if len(res.Accounts) != 1 || len(h.paths()) != 2 {
		t.Fatalf("calls %v", h.paths())
	}
}

func TestApplyKeepsLabelAndMachines(t *testing.T) {
	p, v := importPlan(t, map[string]string{"claude-btd": oauthScript}, nil, false)
	h := &getHome{fakeHome: fakeHome{}, view: wire.AgentAccountView{Def: wire.AgentAccountDef{ID: "claude:btd", Label: "Mine", Machines: []string{"mbp"}}}}
	if _, err := Apply(context.Background(), p, v, h); err != nil {
		t.Fatal(err)
	}
	var d wire.AgentAccountDef
	json.Unmarshal(h.calls[1].body, &d)
	if d.Label != "Mine" || len(d.Machines) != 1 {
		t.Errorf("%+v", d)
	}
}

type getHome struct {
	fakeHome
	view wire.AgentAccountView
}

func (g *getHome) Do(ctx context.Context, method, path string, in, out any) error {
	if method == http.MethodGet && strings.HasPrefix(path, "/v1/agent-accounts/") {
		g.calls = append(g.calls, call{method, path, nil})
		b, _ := json.Marshal(g.view)
		return json.Unmarshal(b, out)
	}
	return g.fakeHome.Do(ctx, method, path, in, out)
}

func TestFromScript(t *testing.T) {
	cases := map[string]struct {
		in   wire.AgentDef
		want wire.AgentDef
	}{
		"mode":  {wire.AgentDef{Command: "claude-btd --dangerously-skip-permissions"}, wire.AgentDef{Mode: wire.ModeSkip}},
		"plan":  {wire.AgentDef{Command: "claude-btd --permission-mode plan --dangerously-skip-permissions"}, wire.AgentDef{Mode: wire.ModePlan, Flags: []string{"--dangerously-skip-permissions"}}},
		"model": {wire.AgentDef{Command: "claude-btd -n {name} --model sonnet --effort high"}, wire.AgentDef{Model: "sonnet", Effort: "high"}},
		"extra": {wire.AgentDef{Command: "claude-btd --verbose"}, wire.AgentDef{Flags: []string{"--verbose"}}},
		"shell": {wire.AgentDef{Command: "claude-btd --x ; rm"}, wire.AgentDef{Command: "claude --x ; rm"}},
	}
	for name, c := range cases {
		d := c.in
		fromScript(&d, "claude")
		if d.Command != c.want.Command || d.Mode != c.want.Mode || d.Model != c.want.Model || d.Effort != c.want.Effort || strings.Join(d.Flags, " ") != strings.Join(c.want.Flags, " ") {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestLoopHomeError(t *testing.T) {
	h := NewLoopHome(func() string { return "" })
	var e *Error
	if err := h.Do(context.Background(), "GET", "/x", nil, nil); !errors.As(err, &e) || e.Status != 503 {
		t.Errorf("err %v", err)
	}
}
