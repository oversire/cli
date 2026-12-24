package wire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestAgentAccountDefFixtures(t *testing.T) {
	roundTrip[AgentAccountDef](t, "agent-account-def")
	roundTrip[AgentAccountView](t, "agent-account-view")
	roundTrip[AgentAccountCheck](t, "agent-account-check")
	roundTrip[AgentAccountImportPlan](t, "agent-account-import-plan")
	roundTrip[AgentAccountImportResult](t, "agent-account-import-result")
	roundTrip[AgentDef](t, "agent-def")
	roundTrip[AgentList](t, "agent-list")
	roundTrip[AgentTestResult](t, "agent-test-result")
	roundTrip[LaunchRequest](t, "launch-request")
	roundTrip[DaemonSession](t, "daemon-session")
	roundTrip[AgentAccountsPage](t, "agent-accounts-page")
}

func TestAgentAccountEnvFixtures(t *testing.T) {
	for name, data := range fixtures(t, "agent-account-env") {
		var c struct {
			Def     AgentAccountDef   `json:"def"`
			Preview []AgentEnvPreview `json:"preview"`
		}
		if err := Decode(data, &c); err != nil {
			t.Fatal(name, err)
		}
		got, _ := json.Marshal(c.Def.Preview())
		want, _ := json.Marshal(c.Preview)
		if string(got) != string(want) {
			t.Errorf("%s: preview\nwant %s\ngot  %s", name, want, got)
		}
		if p := c.Def.Problems(); len(p) > 0 {
			t.Errorf("%s: %v", name, p)
		}
		plain, secrets := c.Def.StartEnv()
		for _, r := range c.Preview {
			switch {
			case r.Secret && !contains(secrets, r.Key):
				t.Errorf("%s: %s is not in the secret keys", name, r.Key)
			case !r.Secret && r.Value != nil && plain[r.Key] != *r.Value:
				t.Errorf("%s: %s = %q", name, r.Key, plain[r.Key])
			}
		}
		if len(plain)+len(secrets) != len(c.Preview) {
			t.Errorf("%s: env has %d keys, preview has %d", name, len(plain)+len(secrets), len(c.Preview))
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestAgentCommandFixtures(t *testing.T) {
	for name, data := range fixtures(t, "agent-command") {
		var c struct {
			Def     AgentDef `json:"def"`
			Command string   `json:"command"`
		}
		if err := Decode(data, &c); err != nil {
			t.Fatal(name, err)
		}
		if got := c.Def.StartCommand(); got != c.Command {
			t.Errorf("%s: command %q, want %q", name, got, c.Command)
		}
	}
}

func TestModeFlags(t *testing.T) {
	if f, ok := ModeFlags("claude", ModeSkip); !ok || !reflect.DeepEqual(f, []string{"--dangerously-skip-permissions"}) {
		t.Fatal(f, ok)
	}
	for _, c := range []struct {
		harness string
		mode    AgentMode
	}{{"codex", ModePlan}, {"pi", ModeSkip}, {"claude", "later"}, {"claude", ""}} {
		if f, ok := ModeFlags(c.harness, c.mode); ok || f != nil {
			t.Errorf("%s %s: %v %v", c.harness, c.mode, f, ok)
		}
	}
	if got := (AgentDef{Name: "c", CLI: "codex", Mode: ModePlan, Flags: []string{"--search"}}).StartCommand(); got != "codex --search" {
		t.Fatal(got)
	}
}

func TestFlagProblems(t *testing.T) {
	if p := FlagProblems([]string{"--verbose", "--add-dir ../docs"}); len(p) != 0 {
		t.Fatal(p)
	}
	for _, f := range []string{"--a; rm x", "$(x)", "a\nb", "", strings.Repeat("x", 201), "a\x01b"} {
		if p := FlagProblems([]string{f}); len(p) != 1 {
			t.Errorf("%q: %v", f, p)
		}
	}
	if p := FlagProblems(make([]string, 21)); len(p) == 0 {
		t.Fatal("21 flags")
	}
}

func TestAccountIDForm(t *testing.T) {
	for _, id := range []string{"claude:btd", "claude:zai-2", "codex:main"} {
		if !ValidAccountID(id) {
			t.Errorf("%s", id)
		}
	}
	for _, id := range []string{"claude", "Claude:x", "claude:btd:x", "claude:", ":x", "claude:-x", "1claude:x"} {
		if ValidAccountID(id) {
			t.Errorf("%s", id)
		}
	}
	d := AgentAccountDef{ID: "codex:main", Harness: "claude", Provider: ProviderAnthropic, Login: AccountLoginSubscription}
	if p := d.Problems(); len(p) != 1 || !strings.Contains(p[0], "must be codex") {
		t.Fatal(p)
	}
	if d.ID, d.Harness = "claude", "claude"; len(d.Problems()) != 1 {
		t.Fatal(d.Problems())
	}
}

func TestLoginAccountID(t *testing.T) {
	if id := LoginAccountID("claude"); id != "claude:login" || !ValidAccountID(id) {
		t.Fatal(id)
	}
	if h, ok := LoginHarness("codex:login"); !ok || h != "codex" {
		t.Fatal(h, ok)
	}
	for _, id := range []string{"claude:btd", "claude:login-2", "login", "Claude:login"} {
		if _, ok := LoginHarness(id); ok {
			t.Errorf("%s is a login id", id)
		}
	}
	if l := LoginLabel("claude"); l != "Claude · Mac login" {
		t.Fatal(l)
	}
	d := AgentAccountDef{ID: "claude:login", Harness: "claude", Provider: ProviderAnthropic, Login: AccountLoginSubscription, Env: []AgentEnvVar{}}
	if p := d.Problems(); len(p) != 1 || !strings.Contains(p[0], "name login") {
		t.Fatal(p)
	}
}

func TestAccountDisplayLabel(t *testing.T) {
	d := AgentAccountDef{ID: "claude:btd", Harness: "claude"}
	if d.DisplayLabel() != "Claude · Btd" {
		t.Fatal(d.DisplayLabel())
	}
	if d.Label = "Claude BTD"; d.DisplayLabel() != "Claude BTD" {
		t.Fatal(d.DisplayLabel())
	}
}

func TestAccountProblems(t *testing.T) {
	val := func(s string) *string { return &s }
	base := func() AgentAccountDef {
		return AgentAccountDef{ID: "claude:btd", Harness: "claude", Provider: ProviderAnthropic, Login: AccountLoginOAuth, SecretKey: "CLAUDE_CODE_OAUTH_TOKEN"}
	}
	cases := []struct {
		name string
		edit func(*AgentAccountDef)
		want int
	}{
		{"valid", func(*AgentAccountDef) {}, 0},
		{"no secret key", func(d *AgentAccountDef) { d.SecretKey = "" }, 1},
		{"secret key on subscription", func(d *AgentAccountDef) { d.Login = AccountLoginSubscription }, 1},
		{"reserved secret key", func(d *AgentAccountDef) { d.SecretKey = "OVERSIRE_X" }, 1},
		{"http to a public host", func(d *AgentAccountDef) { d.BaseURL = "http://api.example.com/v1" }, 1},
		{"https", func(d *AgentAccountDef) { d.BaseURL = "https://api.z.ai/api/anthropic" }, 0},
		{"http to localhost", func(d *AgentAccountDef) { d.BaseURL = "http://localhost:4000" }, 0},
		{"http to a lan host", func(d *AgentAccountDef) { d.BaseURL = "http://gw.lan/v1" }, 0},
		{"http to loopback", func(d *AgentAccountDef) { d.BaseURL = "http://127.0.0.1:8080" }, 0},
		{"http to ipv6 loopback", func(d *AgentAccountDef) { d.BaseURL = "http://[::1]:8080" }, 0},
		{"ftp", func(d *AgentAccountDef) { d.BaseURL = "ftp://x.example.com" }, 1},
		{"user", func(d *AgentAccountDef) { d.BaseURL = "https://u:p@x.example.com" }, 1},
		{"query", func(d *AgentAccountDef) { d.BaseURL = "https://x.example.com/?k=v" }, 1},
		{"space", func(d *AgentAccountDef) { d.BaseURL = "https://x.example.com/a b" }, 1},
		{"no host", func(d *AgentAccountDef) { d.BaseURL = "https://" }, 1},
		{"env key set by the base URL", func(d *AgentAccountDef) {
			d.BaseURL = "https://x.example.com"
			d.Env = []AgentEnvVar{{Key: "ANTHROPIC_BASE_URL", Value: val("x")}}
		}, 1},
		{"env key set by the provider", func(d *AgentAccountDef) {
			d.Provider = ProviderBedrock
			d.Env = []AgentEnvVar{{Key: "CLAUDE_CODE_USE_BEDROCK", Value: val("1")}}
		}, 1},
		{"env key of the secret", func(d *AgentAccountDef) { d.Env = []AgentEnvVar{{Key: "CLAUDE_CODE_OAUTH_TOKEN", Secret: true}} }, 1},
		{"bad alias and empty model", func(d *AgentAccountDef) { d.Models = map[string]string{"opus": "m", "tiny": "m", "haiku": ""} }, 2},
		{"too many env rows", func(d *AgentAccountDef) {
			for i := 0; i <= MaxAccountEnv; i++ {
				d.Env = append(d.Env, AgentEnvVar{Key: "K" + strings.Repeat("A", i), Value: val("v")})
			}
		}, 1},
		{"reserved env key", func(d *AgentAccountDef) { d.Env = []AgentEnvVar{{Key: "OVERSIRE_X", Value: val("v")}} }, 1},
		{"plain row with no value", func(d *AgentAccountDef) { d.Env = []AgentEnvVar{{Key: "A"}} }, 1},
		{"long label", func(d *AgentAccountDef) { d.Label = strings.Repeat("x", 81) }, 1},
	}
	for _, c := range cases {
		d := base()
		c.edit(&d)
		if p := d.Problems(); len(p) != c.want {
			t.Errorf("%s: %d problems, want %d: %v", c.name, len(p), c.want, p)
		}
		if (d.Check() != nil) != (c.want > 0) {
			t.Errorf("%s: Check %v", c.name, d.Check())
		}
	}
}

func TestAccountUsableOn(t *testing.T) {
	d := AgentAccountDef{}
	if !d.UsableOn("mbp") {
		t.Fatal("all machines")
	}
	if d.Machines = []string{"mini"}; d.UsableOn("mbp") || !d.UsableOn("mini") {
		t.Fatal("machines")
	}
}

func TestAccountEnvKeepsASecretRowWithoutValue(t *testing.T) {
	d := AgentAccountDef{ID: "claude:a", Harness: "claude", Login: AccountLoginSubscription,
		Env: []AgentEnvVar{{Key: "TOKEN", Secret: true}, {Key: "NAME", Value: new("x")}}}
	plain, secrets := d.StartEnv()
	if !reflect.DeepEqual(plain, map[string]string{"NAME": "x"}) || !reflect.DeepEqual(secrets, []string{"TOKEN"}) {
		t.Fatal(plain, secrets)
	}
}

func TestResolvedCommand(t *testing.T) {
	for _, c := range []struct {
		command, name, key, title string
		want                      string // the command, or the problem
	}{
		{command: "claude -n {name}", name: "FRITZ-7", want: "claude -n FRITZ-7"},
		{command: "claude -n {name} --permission-mode plan", name: "Fix the S3 retry", want: "claude -n 'Fix the S3 retry' --permission-mode plan"},
		{command: "  claude -n {name} --append '{KEY}' {key} {title} ", name: "ENG-4", key: "ENG-4", title: "Don't; break | it\nnow",
			want: "claude -n ENG-4 --append 'ENG-4' eng-4 'Dont  break   it now'"},
		{command: "c {name} {KEY} {title}", key: "a/b:c.d_e-f", title: "$(rm -rf ~)", want: "c '' a/b:c.d_e-f ' rm -rf ~)'"},
		{command: `/opt/bin/claude --append-system-prompt "be brief"`, want: `/opt/bin/claude --append-system-prompt "be brief"`},
		{command: "   ", want: "Type a command."},
		{command: "{name} claude", want: "Start with a program name."},
		{command: "claude -n {item}", want: "Unknown placeholder {item}. Use {name}, {KEY}, {key} or {title}."},
		{command: "claude -n 'x", want: "A quote is open. Close it, or remove it."},
		{command: `claude -n "x`, want: "A quote is open. Close it, or remove it."},
		{command: "claude; rm", want: "Remove the shell operator ;."},
		{command: "claude | tee", want: "Remove the shell operator |."},
		{command: "claude & x", want: "Remove the shell operator &."},
		{command: "claude `x`", want: "Remove the shell operator `."},
		{command: "claude $(x)", want: "Remove the shell operator $(."},
		{command: "claude > x", want: "Remove the shell operator >."},
		{command: "claude < x", want: "Remove the shell operator <."},
		{command: "claude\nrm", want: "Remove the shell operator newline."},
	} {
		got, err := (AgentDef{Command: c.command}).ResolvedCommand(c.name, c.key, c.title)
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.command, got, c.want)
		}
	}
}
