package orca

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// agentSetup is setup with the installed agents of the recorded answer and a silent log.
func agentSetup(t *testing.T) (*Orca, *replay) {
	t.Helper()
	o, r := setup()
	o.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	r.on("agent installed", recorded(t, "agent-installed.json"))
	return o, r
}

func TestAgentsReadsInstalled(t *testing.T) {
	o, r := agentSetup(t)
	agents, err := o.Agents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []session.RuntimeAgent{{ID: "claude", Name: "Claude"}, {ID: "opencode", Name: "OpenCode"}, {ID: "omp", Name: "OMP", Default: true}}
	if !slices.Equal(agents, want) {
		t.Fatalf("agents %+v", agents)
	}
	if got := r.args("agent installed"); len(got) != 1 || !slices.Equal(got[0], []string{"agent", "installed", "--json"}) {
		t.Fatalf("agent installed %q", got)
	}
	noEnvironment(t, r)
}

func TestAgentsUsesTheCache(t *testing.T) {
	o, r := agentSetup(t)
	ctx := context.Background()
	for range 3 {
		if _, err := o.Agents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.args("agent installed")); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
	// A list older than 10 minutes is read again.
	o.now = func() time.Time { return time.Now().Add(agentsTTL + time.Second) }
	if _, err := o.Agents(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(r.args("agent installed")); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}
	// A failed read gives an error, not the old list.
	r.on("agent installed", `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca is not running."}}`)
	o.now = func() time.Time { return time.Now().Add(2*agentsTTL + time.Second) }
	if _, err := o.Agents(ctx); err == nil {
		t.Fatal("a failed read gave the old list")
	}
	// A row with no name gets its id. A row with no id is left out.
	o, r = setup()
	r.on("agent installed", `{"ok":true,"result":{"agents":[{"id":"omp","name":"OMP","default":true},{"id":"x"},{"id":""}]}}`)
	agents, err := o.Agents(ctx)
	if want := []session.RuntimeAgent{{ID: "omp", Name: "OMP", Default: true}, {ID: "x", Name: "x"}}; err != nil || !slices.Equal(agents, want) {
		t.Fatalf("agents %+v, %v", agents, err)
	}
}

func TestAgentModelsMapsEfforts(t *testing.T) {
	o, r := agentSetup(t)
	r.on("agent models", recorded(t, "agent-models-opencode.json"))
	ctx := context.Background()
	m, err := o.AgentModels(ctx, "opencode", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Agent != "opencode" || m.Source != agentdef.ModelSourceOrca || m.Reason != "" || len(m.Models) != 108 {
		t.Fatalf("models %+v", m)
	}
	var found bool
	for _, x := range m.Models {
		if x.ID == "opencode-go/deepseek-v4.1-flash" {
			found = true
			if x.Name != "OpenCode Go / DeepSeek V4.1 Flash 1214" || x.IsDefault || !slices.Equal(x.Efforts, []string{"low", "high", "max", "default"}) {
				t.Fatalf("deepseek %+v", x)
			}
		}
		if x.ID == "anthropic/claude-fable-5" && (x.Efforts != nil || x.IsDefault) {
			t.Fatalf("a model with no efforts and no default: %+v", x)
		}
	}
	if !found {
		t.Fatal("deepseek is not in the list")
	}
	if got := r.args("agent models"); len(got) != 1 || !slices.Equal(got[0], []string{"agent", "models", "--agent", "opencode", "--json"}) {
		t.Fatalf("agent models %q", got)
	}
	// The list stays 10 minutes for the agent.
	if _, err := o.AgentModels(ctx, "opencode", ""); err != nil {
		t.Fatal(err)
	}
	if n := len(r.args("agent models")); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
	o.now = func() time.Time { return time.Now().Add(agentsTTL + time.Second) }
	r.on("agent models", recorded(t, "agent-models-opencode.json"))
	if _, err := o.AgentModels(ctx, "opencode", ""); err != nil {
		t.Fatal(err)
	}
	if n := len(r.args("agent models")); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}
	noEnvironment(t, r)
}

func TestAgentModelsPassesTheWorktree(t *testing.T) {
	const other = "/Users/ada/Projects/other"
	otherMain := "r1::" + other
	o, r := agentSetup(t)
	r.on("worktree ps", appPS)
	r.on("agent models", recorded(t, "agent-models-opencode.json"))
	ctx := context.Background()
	if _, err := o.AgentModels(ctx, "opencode", appRepo); err != nil {
		t.Fatal(err)
	}
	want := []string{"agent", "models", "--agent", "opencode", "--worktree", "id:" + main, "--json"}
	if got := r.args("agent models"); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("agent models %q", got)
	}
	// Each repo has its own list, in its own main workspace.
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[{"worktreeId":"`+otherMain+`","path":"`+other+`","isMainWorktree":true}]}}`)
	if _, err := o.AgentModels(ctx, "opencode", other); err != nil {
		t.Fatal(err)
	}
	if got := r.args("agent models"); len(got) != 2 || got[1][5] != "id:"+otherMain {
		t.Fatalf("agent models %q", got)
	}
	// A repo that Orca does not have: the models of the host.
	o, r = agentSetup(t)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("agent models", recorded(t, "agent-models-opencode.json"))
	if _, err := o.AgentModels(ctx, "opencode", "/Users/ada/Projects/nowhere"); err != nil {
		t.Fatal(err)
	}
	if got := r.args("agent models"); len(got) != 1 || slices.Contains(got[0], "--worktree") {
		t.Fatalf("agent models %q", got)
	}
}

func TestAgentModelsRefusesAnAgentThatOrcaDoesNotList(t *testing.T) {
	o, r := agentSetup(t)
	ctx := context.Background()
	if _, err := o.AgentModels(ctx, "openclaude", ""); !errors.Is(err, runtime.ErrNotFound) || len(r.args("agent models")) != 0 {
		t.Fatalf("err %v, calls %q", err, r.calls)
	}
	// Orca refuses an agent too: then the answer of Orca is the error.
	o, r = agentSetup(t)
	r.on("agent models", `{"ok":false,"error":{"code":"agent_unconfigured","message":"Agent omp is disabled on this host.","data":{"agent":"omp","reason":"disabled"}}}`)
	if _, err := o.AgentModels(ctx, "omp", ""); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("err %v", err)
	}
	// Other errors of the listing are errors: a list of yesterday is no answer.
	o, r = agentSetup(t)
	r.on("agent models", `{"ok":false,"error":{"code":"model_catalog_timeout","message":"opencode: Timed out waiting for the provider to finish listing models. Try again."}}`)
	_, err := o.AgentModels(ctx, "opencode", "")
	var e *Error
	if !errors.As(err, &e) || e.Code != "model_catalog_timeout" {
		t.Fatalf("err %v", err)
	}
	// Orca answered with no model: an empty list with a reason.
	r.on("agent models", `{"ok":true,"result":{"agent":"opencode","origin":"probe","models":[]}}`)
	o.now = func() time.Time { return time.Now().Add(agentsTTL + time.Second) }
	m, err := o.AgentModels(ctx, "opencode", "")
	if err != nil || m.Source != agentdef.ModelSourceNone || m.Models == nil || len(m.Models) != 0 || m.Reason == "" {
		t.Fatalf("models %+v, %v", m, err)
	}
	// Orca is off: the list of the agents fails too.
	o, r = setup()
	r.on("agent installed", `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca is not running."}}`)
	if _, err := o.AgentModels(ctx, "opencode", ""); !errors.As(err, &e) || e.Code != "runtime_unavailable" {
		t.Fatalf("err %v", err)
	}
}
