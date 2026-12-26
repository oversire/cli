package orca

import (
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

func TestPlanAgent(t *testing.T) {
	cases := []struct {
		name, id, model, effort, base string
		want                          agentPlan
	}{
		{"omp", "omp", "", "", "", agentPlan{Pane: true, Command: "omp"}},
		{"omp with a model and an effort", "omp", "m", "high", "", agentPlan{Pane: true, Command: "omp --model m --thinking high"}},
		{"codex with a model", "codex", "gpt-5.5", "max", "", agentPlan{Pane: true, Command: "codex -m gpt-5.5 -c model_reasoning_effort=xhigh"}},
		{"cursor with brackets", "cursor", "claude-opus-4-8[effort=high]", "", "", agentPlan{Pane: true, Command: "cursor --model 'claude-opus-4-8[effort=high]'"}},
		{"opencode", "opencode", "", "", `{"mcp":{}}`, agentPlan{Pane: true, Command: "opencode"}},
		{"opencode with a model", "opencode", "opencode-go/deepseek-v4.1-flash", "", `{"mcp":{}}`, agentPlan{Pane: true, Command: "opencode",
			Env: map[string]string{opencodeEnv: `{"mcp":{},"model":"opencode-go/deepseek-v4.1-flash"}`}}},
		{"opencode with a model and no base", "opencode", "m", "", "", agentPlan{Pane: true, Command: "opencode", Env: map[string]string{opencodeEnv: `{"model":"m"}`}}},
		{"opencode with an effort", "opencode", "m", "high", "", agentPlan{Why: "OverSire cannot give opencode the effort high."}},
		{"opencode with a bad base", "opencode", "m", "", "nope", agentPlan{Why: "OverSire cannot give opencode the model m."}},
		{"opencode2", "opencode2", "m", "", "", agentPlan{Why: "OverSire does not know how to start opencode2."}},
		{"a kind that agent-wire does not know", "openclaude", "m", "", "", agentPlan{Why: "OverSire does not know how to start openclaude."}},
		{"a kind with an effort and no model flag", "openclaude", "m", "low", "", agentPlan{Why: "OverSire cannot give openclaude the effort low."}},
	}
	for _, c := range cases {
		got := planAgent(c.id, c.model, c.effort, c.base)
		if got.Pane != c.want.Pane || got.Command != c.want.Command || got.Why != c.want.Why || !sameEnv(got.Env, c.want.Env) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func sameEnv(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestOpencodeConfigKeepsTheBase(t *testing.T) {
	cases := map[string]struct{ base, want, err string }{
		"keeps the base":   {`{"mcp":{}}`, `{"mcp":{},"model":"m"}`, ""},
		"no base":          {"", `{"model":"m"}`, ""},
		"blank base":       {"  ", `{"model":"m"}`, ""},
		"replaces a model": {`{"model":"old","agent":{"plan":{"model":"p"}}}`, `{"agent":{"plan":{"model":"p"}},"model":"m"}`, ""},
		"not JSON":         {`nope`, "", "not a JSON object"},
		"not an object":    {`[1]`, "", "not a JSON object"},
		"null":             {`null`, "", "not a JSON object"},
	}
	for name, c := range cases {
		got, err := opencodeConfig(c.base, "m")
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: err %v, want %q", name, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %q %v, want %q", name, got, err, c.want)
		}
	}
	// The result is over the Orca limit of 1 MiB.
	big := `{"x":"` + strings.Repeat("a", opencodeConfigMax) + `"}`
	if _, err := opencodeConfig(big, "m"); err == nil || !strings.Contains(err.Error(), "over") {
		t.Fatalf("a big base: %v", err)
	}
}

func TestStartScript(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("Orca is on macOS. The shell and the file modes of Windows differ.")
	}
	o, r := setup()
	if _, err := o.startScript(t.TempDir(), map[string]string{"K": "v"}, []string{"opencode"}); err == nil || !strings.Contains(err.Error(), "no folder for a start script") {
		t.Fatalf("no folder: %v", err)
	}
	scripts := filepath.Join(t.TempDir(), "launch")
	o.WithStartScripts(scripts)
	folder := filepath.Join(t.TempDir(), "it's app")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	script, err := o.startScript(folder, map[string]string{"B": "2", "A": "it's"}, []string{"sh", "-c", "pwd -P; echo \"$K\""})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(script) != scripts || !strings.HasPrefix(filepath.Base(script), "start-") || !strings.HasSuffix(script, ".sh") {
		t.Fatalf("script %q", script)
	}
	st, err := os.Stat(script)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v, %v", st.Mode(), err)
	}
	want := "#!/bin/sh\nrm -f -- \"$0\"\nexport A='it'\\''s'\nexport B='2'\ncd " + shellQuote(folder) + " || exit 1\nexec 'sh' '-c' 'pwd -P; echo \"$K\"'\n"
	if b, err := os.ReadFile(script); err != nil || string(b) != want {
		t.Fatalf("script:\n%s\n%v\nwant:\n%s", b, err, want)
	}
	// A real shell runs the script: it moves into the folder, exports the env and removes itself.
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", script).Output()
	if err != nil || strings.TrimSpace(string(out)) != real {
		t.Fatalf("run: %q %v, want %q", out, err, real)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatalf("the script stays: %v", err)
	}
	if len(r.calls) != 0 {
		t.Fatal("a start script calls no Orca")
	}
	// With no folder, the script does not move.
	script, err = o.startScript("", map[string]string{"K": "v"}, []string{"omp", "--model", "m"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(script); string(b) != "#!/bin/sh\nrm -f -- \"$0\"\nexport K='v'\nexec 'omp' '--model' 'm'\n" {
		t.Fatalf("script:\n%s", b)
	}
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRuntimeAgent(t *testing.T) {
	ok := session.LaunchRequest{Agent: "opencode", RuntimeAgent: "opencode", Prompt: "go"}
	if err := checkRuntimeAgent(ok); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		set  func(*session.LaunchRequest)
		want string
	}{
		"command": {func(r *session.LaunchRequest) { r.Command = "opencode" }, "takes no command."},
		"env":     {func(r *session.LaunchRequest) { r.Env = map[string]string{"K": "v"} }, "takes no env."},
		"envSecrets": {func(r *session.LaunchRequest) {
			r.EnvSecrets = map[string]agentdef.AgentSecretRef{"K": {Agent: "opencode", Scope: agentdef.AgentSecretShared}}
		}, "takes no env."},
		"account":        {func(r *session.LaunchRequest) { r.DefinedAccount = "opencode:ada" }, "takes no account."},
		"effort alone":   {func(r *session.LaunchRequest) { r.Effort = "high" }, "The effort of opencode needs a model."},
		"bad model":      {func(r *session.LaunchRequest) { r.Model = "m; rm -rf ~" }, `The model "m; rm -rf ~" is not valid.`},
		"bad effort":     {func(r *session.LaunchRequest) { r.Model, r.Effort = "m", "high'" }, `The effort "high'" is not valid.`},
		"bad kind":       {func(r *session.LaunchRequest) { r.RuntimeAgent = "open code" }, "is not valid."},
		"brackets model": {func(r *session.LaunchRequest) { r.Model = "a[1]" }, ""},
	}
	for name, c := range cases {
		req := ok
		c.set(&req)
		err := checkRuntimeAgent(req)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	if !slices.Equal([]string{shellValue("a.b/c"), shellValue("a[1]"), shellValue("it's")}, []string{"a.b/c", "'a[1]'", `'it'\''s'`}) {
		t.Fatal("shellValue")
	}
}
