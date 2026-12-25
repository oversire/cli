package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/runtimes", "runtime ls")
	coverRoute("POST /v1/runtimes/{id}/retry", "runtime retry")
	coverRoute("GET /v1/repos", "runtime repos")
	coverRoute("GET /v1/agents/{agent}/models", "runtime models")
	coverRoute("GET /v1/runtimes/{id}/agents", "runtime agents")
	coverRoute("GET /v1/runtimes/{id}/agents/{agent}/models", "runtime models")
	coverRoute("GET /v1/workspaces", "workspace ls")
	coverRoute("DELETE /v1/workspaces/{id}", "workspace rm")
}

// rtDaemon answers each route with the canned JSON of its "METHOD path" key and records the requests.
type rtDaemon struct {
	mu     sync.Mutex
	answer map[string]any
	reqs   []string
	bodies []string
}

func (d *rtDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.reqs = append(d.reqs, r.Method+" "+r.URL.RequestURI())
	d.bodies = append(d.bodies, string(b))
	v, ok := d.answer[r.Method+" "+r.URL.Path]
	d.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "no route"})
		return
	}
	writeJSON(w, v)
}

func (d *rtDaemon) last() (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reqs[len(d.reqs)-1], d.bodies[len(d.bodies)-1]
}

func rtSetup(t *testing.T, answer map[string]any) (*cli, *strings.Builder, *rtDaemon) {
	t.Helper()
	c, out, _ := testCLI(t, "")
	d := &rtDaemon{answer: answer}
	fakeDaemon(t, c, d)
	sb := &strings.Builder{}
	c.out = sb
	_ = out
	return c, sb, d
}

var orcaRuntime = wire.DaemonRuntime{ID: "orca", Name: "Orca", Installed: true, Reachable: true, Version: "1.2.3",
	Stream: &wire.RuntimeStream{State: wire.StreamLive}}

func TestRuntimeLs(t *testing.T) {
	c, out, d := rtSetup(t, map[string]any{"GET /v1/runtimes": wire.DaemonRuntimesPage{Runtimes: []wire.DaemonRuntime{
		orcaRuntime, {ID: "oversire", Name: "OverSire", Installed: true, Error: "down"}}}})
	if err := c.runtime(context.Background(), []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ID", "orca", "1.2.3", "live", "oversire", "down"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out.Reset()
	if err := c.runtime(context.Background(), []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page wire.DaemonRuntimesPage
	if err := json.Unmarshal([]byte(out.String()), &page); err != nil || len(page.Runtimes) != 2 {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if r, _ := d.last(); r != "GET /v1/runtimes" {
		t.Fatal(r)
	}
	if err := c.runtime(context.Background(), []string{"ls", "extra"}); codeOf(err) != 2 {
		t.Fatalf("extra argument: %v", err)
	}
}

func TestRuntimeRepos(t *testing.T) {
	c, out, _ := rtSetup(t, map[string]any{"GET /v1/repos": wire.DaemonReposPage{Repos: []wire.DaemonRepo{
		{ID: "r1", Runtime: "orca", Name: "oversire", Path: "/w/oversire"}}}})
	if err := c.runtime(context.Background(), []string{"repos"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "/w/oversire") {
		t.Fatal(out)
	}
}

func TestRuntimeRetry(t *testing.T) {
	c, out, d := rtSetup(t, map[string]any{"POST /v1/runtimes/orca/retry": orcaRuntime})
	if err := c.runtime(context.Background(), []string{"retry", "orca"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "POST /v1/runtimes/orca/retry" {
		t.Fatal(r)
	}
	if err := c.runtime(context.Background(), []string{"retry", "orca", "--machine", "mini"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "POST /v1/runtimes/orca/retry?machine=mini" {
		t.Fatal(r)
	}
	if !strings.Contains(out.String(), "Connected orca again.") {
		t.Fatal(out)
	}
	if err := c.runtime(context.Background(), []string{"retry"}); codeOf(err) != 2 {
		t.Fatalf("no id: %v", err)
	}
	if err := c.runtime(context.Background(), []string{"retry", "nope"}); err == nil || !strings.Contains(err.Error(), "no route") {
		t.Fatalf("unknown runtime: %v", err)
	}
}

func TestRuntimeModels(t *testing.T) {
	c, out, d := rtSetup(t, map[string]any{
		"GET /v1/agents/claude/models": wire.AgentModels{Agent: "claude", Source: wire.ModelSourceWire,
			Models: []wire.AgentModel{{ID: "opus", Name: "Opus", IsDefault: true}}},
		"GET /v1/agents/pi/models": wire.AgentModels{Agent: "pi", Source: wire.ModelSourceNone, Reason: "pi cannot list its models."},
	})
	if err := c.runtime(context.Background(), []string{"models", "claude"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "GET /v1/agents/claude/models" || !strings.Contains(out.String(), "opus") {
		t.Fatal(r, out)
	}
	out.Reset()
	if err := c.runtime(context.Background(), []string{"models", "pi"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "pi cannot list its models.") {
		t.Fatal(out)
	}
	if err := c.runtime(context.Background(), []string{"models"}); codeOf(err) != 2 {
		t.Fatalf("no agent: %v", err)
	}
}

func TestRuntimeAgents(t *testing.T) {
	page := wire.RuntimeAgentsPage{Runtime: "orca", Agents: []wire.RuntimeAgent{{ID: "opencode", Name: "OpenCode"}, {ID: "omp", Name: "OMP", Default: true}}}
	c, out, d := rtSetup(t, map[string]any{"GET /v1/runtimes/orca/agents": page})
	ctx := context.Background()
	// The default runtime is orca.
	if err := c.runtime(ctx, []string{"agents"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "GET /v1/runtimes/orca/agents" {
		t.Fatal(r)
	}
	for _, want := range []string{"ID", "opencode", "OpenCode", "omp", "yes"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out.Reset()
	if err := c.runtime(ctx, []string{"agents", "orca", "--json"}); err != nil {
		t.Fatal(err)
	}
	var got wire.RuntimeAgentsPage
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || len(got.Agents) != 2 || got.Runtime != "orca" {
		t.Fatalf("json: %v\n%s", err, out)
	}
	// An empty list shows its reason. An unknown runtime is an error. Two runtimes are a usage error.
	out.Reset()
	c, out, _ = rtSetup(t, map[string]any{"GET /v1/runtimes/orca/agents": wire.RuntimeAgentsPage{Runtime: "orca", Reason: "Orca is not running."}})
	if err := c.runtime(ctx, []string{"agents"}); err != nil || !strings.Contains(out.String(), "No agent kinds for orca. Orca is not running.") {
		t.Fatalf("empty: %v\n%s", err, out)
	}
	if err := c.runtime(ctx, []string{"agents", "nope"}); err == nil || !strings.Contains(err.Error(), "no route") {
		t.Fatalf("unknown runtime: %v", err)
	}
	if err := c.runtime(ctx, []string{"agents", "a", "b"}); codeOf(err) != 2 {
		t.Fatalf("two runtimes: %v", err)
	}
}

func TestRuntimeModelsWithRuntime(t *testing.T) {
	m := wire.AgentModels{Agent: "opencode", Source: wire.ModelSourceOrca, Models: []wire.AgentModel{
		{ID: "opencode-go/deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash", Efforts: []string{"low", "high", "max", "default"}}}}
	c, out, d := rtSetup(t, map[string]any{"GET /v1/runtimes/orca/agents/opencode/models": m})
	ctx := context.Background()
	if err := c.runtime(ctx, []string{"models", "opencode", "--runtime", "orca"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "GET /v1/runtimes/orca/agents/opencode/models" || !strings.Contains(out.String(), "deepseek-v4.1-flash") {
		t.Fatal(r, out)
	}
	out.Reset()
	if err := c.runtime(ctx, []string{"models", "--runtime", "orca", "--repo", "/Users/ada/Projects/app", "opencode", "--json"}); err != nil {
		t.Fatal(err)
	}
	if r, _ := d.last(); r != "GET /v1/runtimes/orca/agents/opencode/models?repo=%2FUsers%2Fada%2FProjects%2Fapp" {
		t.Fatal(r)
	}
	var got wire.AgentModels
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || got.Source != "orca" || len(got.Models) != 1 || len(got.Models[0].Efforts) != 4 {
		t.Fatalf("json: %v\n%s", err, out)
	}
	// --repo needs --runtime. A model with no agent is a usage error.
	if err := c.runtime(ctx, []string{"models", "opencode", "--repo", "/r"}); codeOf(err) != 2 || !strings.Contains(err.Error(), "--repo needs --runtime") {
		t.Fatalf("repo without runtime: %v", err)
	}
	if err := c.runtime(ctx, []string{"models", "--runtime", "orca"}); codeOf(err) != 2 {
		t.Fatalf("no agent: %v", err)
	}
}

func TestWorkspaceLs(t *testing.T) {
	c, out, _ := rtSetup(t, map[string]any{"GET /v1/workspaces": wire.DaemonWorkspacesPage{
		Workspaces: []wire.DaemonWorkspace{{ID: "w1", Runtime: "orca", Kind: wire.KindWorktree, Branch: "oversire-1", Path: "/w/wt", LastActivity: time.Now()}},
		Errors:     map[string]string{"oversire": "not reachable"}}})
	if err := c.workspace(context.Background(), []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"w1", "worktree", "oversire-1", "Error from oversire: not reachable"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

func TestWorkspaceRm(t *testing.T) {
	page := wire.DaemonWorkspacesPage{Workspaces: []wire.DaemonWorkspace{{ID: "w1", Runtime: "orca"}, {ID: "dup", Runtime: "orca"}, {ID: "dup", Runtime: "oversire"}}}
	c, out, d := rtSetup(t, map[string]any{"GET /v1/workspaces": page, "DELETE /v1/workspaces/w1": wire.WorkspaceRemoval{Warning: "a hook failed"}})
	if err := c.workspace(context.Background(), []string{"rm", "w1", "--force", "--run-hooks"}); err != nil {
		t.Fatal(err)
	}
	r, body := d.last()
	var rm wire.WorkspaceRemove
	json.Unmarshal([]byte(body), &rm)
	if r != "DELETE /v1/workspaces/w1" || rm != (wire.WorkspaceRemove{Runtime: "orca", Force: true, RunHooks: true}) {
		t.Fatal(r, body)
	}
	if !strings.Contains(out.String(), "Removed the workspace w1 of orca.") || !strings.Contains(out.String(), "Warning: a hook failed") {
		t.Fatal(out)
	}

	// --runtime skips the list.
	d.mu.Lock()
	d.reqs = nil
	d.mu.Unlock()
	if err := c.workspace(context.Background(), []string{"rm", "--runtime", "orca", "w1"}); err != nil {
		t.Fatal(err)
	}
	if len(d.reqs) != 1 {
		t.Fatalf("requests: %v", d.reqs)
	}

	// Two runtimes with the same id: a usage error, and no delete.
	d.mu.Lock()
	d.reqs = nil
	d.mu.Unlock()
	if err := c.workspace(context.Background(), []string{"rm", "dup"}); codeOf(err) != 2 || !strings.Contains(err.Error(), "--runtime") {
		t.Fatalf("ambiguous: %v", err)
	}
	if len(d.reqs) != 1 || !strings.HasPrefix(d.reqs[0], "GET ") {
		t.Fatalf("requests: %v", d.reqs)
	}
	if err := c.workspace(context.Background(), []string{"rm", "missing"}); err == nil || !strings.Contains(err.Error(), "No workspace missing") {
		t.Fatalf("missing: %v", err)
	}
	if err := c.workspace(context.Background(), []string{"rm"}); codeOf(err) != 2 {
		t.Fatalf("no id: %v", err)
	}
}

func TestWorkspaceRmHelpNamesTheDiskEffect(t *testing.T) {
	if !strings.Contains(workspaceUsage, "deletes the worktree folder") || !strings.Contains(workspaceUsage, "--force removes it and deletes the changes") {
		t.Fatal(workspaceUsage)
	}
}
