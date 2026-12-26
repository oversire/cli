package orca

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	agentvisor "github.com/trebi-ai/agent-visor"
	vorca "github.com/trebi-ai/agent-visor/backend/orca"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// fakeHost is the visor with one orca session for each start.
type fakeHost struct {
	starts   []agentvisor.StartSpec
	sessions []agentvisor.Session
	sent     []string
	stopped  []string
}

func (h *fakeHost) Start(_ context.Context, spec agentvisor.StartSpec) (agentvisor.Session, error) {
	h.starts = append(h.starts, spec)
	s := agentvisor.Session{ID: "ses_1", Kind: spec.Kind, State: agentvisor.StateRunning,
		Labels: map[string]string{vorca.LabelTerminal: "h9", vorca.LabelPane: "t9:l9"}}
	h.sessions = append(h.sessions, s)
	return s, nil
}

func (h *fakeHost) Send(_ context.Context, id string, in agentvisor.Input) (agentvisor.Delivery, error) {
	h.sent = append(h.sent, id+" "+in.Text)
	return agentvisor.DeliveryPrompted, nil
}

func (h *fakeHost) Stop(_ context.Context, id string) error {
	h.stopped = append(h.stopped, id)
	return nil
}

func (h *fakeHost) Sessions(_ context.Context, f agentvisor.Filter) ([]agentvisor.Session, error) {
	var out []agentvisor.Session
	for _, s := range h.sessions {
		if s.Kind == f.Kind && s.Labels[vorca.LabelTerminal] == f.Labels[vorca.LabelTerminal] {
			out = append(out, s)
		}
	}
	return out, nil
}

type fakeBackend struct{}

func (b *fakeBackend) Binding(string) (pane, terminal, worktree string, ok bool) {
	return "t9:l9", "h9", "c1", true
}

func TestLaunchInTheVisor(t *testing.T) {
	o, r := setup()
	h := &fakeHost{}
	o.WithVisor(h, &fakeBackend{})
	r.on("repo list", `{"ok":true,"result":{"repos":[{"id":"r1","path":"/src/app"}]}}`)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"r1::/src/app-1","path":"/src/app-1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"sh1","worktreeId":"r1::/src/app-1","tabId":"t1","leafId":"l1"}]}}`)

	item := &session.ItemRef{Key: "eng-4", URL: "https://x/ENG-4"}
	st, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/src/app", Item: item, Agent: "claude", Prompt: "go", Model: "opus"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Session.ID != "h9" || st.Session.Workspace.ID != "c1" || st.PaneKey != "t9:l9" || !st.TurnStarted {
		t.Fatalf("started %#v", st)
	}
	spec := h.starts[0]
	if spec.Kind != vorca.Kind || spec.Harness != "claude" || spec.Prompt != "go" || spec.WorkingDir != "/src/app-1" {
		t.Fatalf("spec %#v", spec)
	}
	if spec.Labels[vorca.LabelWorktree] != "r1::/src/app-1" || spec.Labels[vorca.LabelShell] != "sh1" {
		t.Fatalf("labels %v", spec.Labels)
	}
	if !slices.Equal(spec.Command, []string{"sh", "-c", "claude -n 'eng-4' --model opus"}) {
		t.Fatalf("command %q", spec.Command)
	}
	create := r.args("worktree create")[0]
	if !slices.Contains(create, "--comment") {
		t.Fatalf("create %q", create)
	}
	noEnvironment(t, r)
}

func TestVisorSessionIO(t *testing.T) {
	o, r := setup()
	h := &fakeHost{sessions: []agentvisor.Session{{ID: "ses_1", Kind: vorca.Kind, State: agentvisor.StateIdle, Labels: map[string]string{vorca.LabelTerminal: "h9"}}}}
	o.WithVisor(h, &fakeBackend{})
	ctx := context.Background()
	in := session.SessionRef{ID: "h9"}
	if err := o.Send(ctx, session.SendPayload{Session: in, Text: "next"}); err != nil {
		t.Fatal(err)
	}
	if err := o.Stop(ctx, in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.sent, []string{"ses_1 next"}) || !slices.Equal(h.stopped, []string{"ses_1"}) {
		t.Fatalf("sent %q, stopped %q", h.sent, h.stopped)
	}
	// A terminal that the visor does not follow goes to the Orca CLI.
	r.on("terminal close", `{"ok":true,"result":{}}`)
	if err := o.Stop(ctx, session.SessionRef{ID: "h1"}); err != nil || len(r.args("terminal close")) != 1 {
		t.Fatalf("stop outside the visor: %v %q", err, r.calls)
	}
}

func TestLaunchInTheVisorPassesTheEnv(t *testing.T) {
	o, r := setup()
	h := &fakeHost{}
	o.WithVisor(h, &fakeBackend{})
	r.on("repo list", `{"ok":true,"result":{"repos":[{"id":"r1","path":"/src/app"}]}}`)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"r1::/src/app-1","path":"/src/app-1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"sh1","worktreeId":"r1::/src/app-1","tabId":"t1","leafId":"l1"}]}}`)
	env := map[string]string{"ANTHROPIC_AUTH_TOKEN": "sk-SECRET", "PLAIN": "1"}
	if _, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/src/app", Name: "eng-5", Agent: "claude", Prompt: "go", Env: env}); err != nil {
		t.Fatal(err)
	}
	if got := h.starts[0].Env; got["ANTHROPIC_AUTH_TOKEN"] != "sk-SECRET" || got["PLAIN"] != "1" {
		t.Fatalf("env %v", got)
	}
	for _, c := range append(r.calls, h.starts[0].Command) {
		if strings.Contains(strings.Join(c, " "), "sk-SECRET") {
			t.Fatalf("a value is in argv: %q", c)
		}
	}
}

func TestLaunchWithEnvNeedsTheVisor(t *testing.T) {
	o, r := setup()
	_, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/src/app", Name: "eng-5", Agent: "claude", Prompt: "go", Env: map[string]string{"K": "v"}})
	if err == nil || !strings.Contains(err.Error(), "no visor") || len(r.calls) != 0 {
		t.Fatalf("err %v, calls %q", err, r.calls)
	}
}

func TestVisorTabStartUsesAShellPane(t *testing.T) {
	o, r := tabSetup(t)
	h := &fakeHost{}
	o.WithVisor(h, &fakeBackend{})
	r.on("worktree ps", appPS)
	// The tab start lists the terminals to find the tab, and again to see the shell pane.
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`,
		`{"ok":true,"result":{"terminals":[{"handle":"h1","tabId":"t1","leafId":"l1"}]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	r.on("terminal set-pane-title", `{"ok":true,"result":{}}`)
	req := tabRequest()
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err != nil {
		t.Fatal(err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts %d", len(h.starts))
	}
	spec := h.starts[0]
	if spec.Labels[vorca.LabelShell] != "h1" || spec.Labels[vorca.LabelWorktree] != main || spec.WorkingDir != req.WorkDir {
		t.Fatalf("labels %v, working dir %q", spec.Labels, spec.WorkingDir)
	}
	if c := r.args("terminal create")[0]; slices.Contains(c, "--command") || c[3] != "id:"+main {
		t.Fatalf("the pane is not a shell: %q", c)
	}
	if len(r.args("worktree create")) != 0 || len(r.args("terminal send")) != 0 {
		t.Fatal("the visor types the script: the driver makes no workspace and sends no text")
	}
}

func TestLaunchNoVisorRefusesAccount(t *testing.T) {
	o, r := setup()
	_, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/src/app", Name: "eng-5", Agent: "claude", Prompt: "go", DefinedAccount: "claude:zai"})
	want := "This Orca driver has no visor, so it cannot start an agent with the account claude:zai."
	if err == nil || err.Error() != want || len(r.calls) != 0 {
		t.Fatalf("err %v, calls %q", err, r.calls)
	}
}

func TestVisorOrcaAgentHasTheEnv(t *testing.T) {
	// A pane plan with an env is a normal visor start: the env of the plan goes into the start spec, and the
	// start script of the visor exports it.
	o, r := tabSetup(t)
	h := &fakeHost{}
	o.WithVisor(h, &fakeBackend{})
	t.Setenv(opencodeEnv, `{"mcp":{}}`)
	r.on("worktree ps", appPS)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`,
		`{"ok":true,"result":{"terminals":[{"handle":"h1","tabId":"t1","leafId":"l1"}]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	r.on("terminal set-pane-title", `{"ok":true,"result":{}}`)
	req := tabRequest()
	req.Agent, req.RuntimeAgent, req.Model = opencodeID, opencodeID, "opencode-go/deepseek-v4.1-flash"
	st, err := o.Launch(context.Background(), runtime.Order{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if st.Session.ID != "h9" || st.PaneKey != "t9:l9" || !st.TurnStarted || st.Note != "" {
		t.Fatalf("started %#v", st)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts %d", len(h.starts))
	}
	spec := h.starts[0]
	want := map[string]string{opencodeEnv: `{"mcp":{},"model":"opencode-go/deepseek-v4.1-flash"}`}
	if !maps.Equal(spec.Env, want) || !slices.Equal(spec.Command, []string{"sh", "-c", "opencode"}) {
		t.Fatalf("env %v, command %q", spec.Env, spec.Command)
	}
	if spec.Harness != opencodeID || spec.Prompt != "go" || spec.WorkingDir != req.WorkDir || spec.Labels[vorca.LabelShell] != "h1" {
		t.Fatalf("spec %#v", spec)
	}
	for _, c := range r.calls {
		if strings.Contains(strings.Join(c, " "), "deepseek") || c[0] == "agent" {
			t.Fatalf("the model or an agent command is in a call: %q", c)
		}
	}
	// With no base in the env of the daemon, the config holds the model only. The start needs no tab.
	o, r = setup()
	h = &fakeHost{}
	o.WithVisor(h, &fakeBackend{})
	r.on("repo list", `{"ok":true,"result":{"repos":[{"id":"r1","path":"/src/app"}]}}`)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"r1::/src/app-1","path":"/src/app-1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"sh1","worktreeId":"r1::/src/app-1","tabId":"t1","leafId":"l1"}]}}`)
	t.Setenv(opencodeEnv, "")
	req = session.LaunchRequest{Repo: "/src/app", Name: "eng-5", Agent: opencodeID, RuntimeAgent: opencodeID, Prompt: "go", Model: "m"}
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err != nil {
		t.Fatal(err)
	}
	if got := h.starts[0].Env; !maps.Equal(got, map[string]string{opencodeEnv: `{"model":"m"}`}) {
		t.Fatalf("env %v", got)
	}
}
