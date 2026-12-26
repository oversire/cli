package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent" // the package var agent of routes_settings_test.go takes the name
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

// fake is a runtime with no optional part. The routes call no method of its base part.
type fake struct{ runtime.Runtime }

func (fake) ID() string { return "fake" }

// catalog is a fake with every optional part. down makes it unreachable and its lists fail.
type catalog struct {
	fake
	down     bool
	removed  string
	rm       [2]bool
	revealed session.SessionRef
}

func (c *catalog) ID() string { return "cat" }
func (c *catalog) Probe(context.Context) session.DaemonRuntime {
	d := session.DaemonRuntime{Name: "Cat", Installed: true, Reachable: !c.down, Version: "1.0"}
	if c.down {
		d.Error = "Cat is not running."
	}
	return d
}
func (c *catalog) Repos(context.Context) ([]session.DaemonRepo, error) {
	if c.down {
		return nil, errors.New("down")
	}
	return []session.DaemonRepo{{ID: "r1", Runtime: "cat", Name: "towertail", Path: "/r/towertail"}}, nil
}
func (c *catalog) Workspaces(context.Context) ([]session.DaemonWorkspace, error) {
	if c.down {
		return nil, errors.New("Cat is not running.")
	}
	return []session.DaemonWorkspace{{ID: "w1", Runtime: "cat", Path: "/w/1", Kind: session.KindWorktree}}, nil
}
func (c *catalog) RemoveWorkspace(_ context.Context, id string, force, runHooks bool) (session.WorkspaceRemoval, error) {
	if id != "repo::/w/1" {
		return session.WorkspaceRemoval{}, runtime.ErrNotFound
	}
	c.removed, c.rm = id, [2]bool{force, runHooks}
	return session.WorkspaceRemoval{Warning: "kept the branch"}, nil
}
func (c *catalog) Reveal(_ context.Context, s session.SessionRef) error {
	c.revealed = s
	return nil
}

func newAPI(t *testing.T, rts ...runtime.Runtime) (*httptest.Server, string) {
	dir := t.TempDir()
	api := server.NewRuntimes(runtime.NewRegistry(rts...), dir, slog.New(slog.DiscardHandler), time.Now)
	mux := http.NewServeMux()
	for _, r := range api.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, dir
}

func call(t *testing.T, srv *httptest.Server, method, path string, body any, out any) int {
	t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		_ = json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func TestAPIRuntimes(t *testing.T) {
	srv, _ := newAPI(t, &fake{}, &catalog{down: true})
	var page session.DaemonRuntimesPage
	if code := call(t, srv, "GET", "/v1/runtimes", nil, &page); code != 200 || len(page.Runtimes) != 2 {
		t.Fatal(code, page)
	}
	cat, plain := page.Runtimes[0], page.Runtimes[1]
	if cat.ID != "cat" || cat.Reachable || cat.Error == "" || len(cat.Capabilities) != 0 {
		t.Fatalf("%+v", cat)
	}
	if !plain.Reachable || slices.Contains(plain.Capabilities, runtime.CapReveal) || !slices.Contains(plain.Capabilities, runtime.CapHostFiles) {
		t.Fatalf("%+v", plain)
	}

	srv, _ = newAPI(t, &catalog{})
	_ = call(t, srv, "GET", "/v1/runtimes", nil, &page)
	for _, c := range []string{runtime.CapWorkspaces, runtime.CapReveal, runtime.CapRemoveWorkspace} {
		if !slices.Contains(page.Runtimes[0].Capabilities, c) {
			t.Fatal(c, page.Runtimes[0].Capabilities)
		}
	}
}

func TestAPIRuntimesAddCapabilities(t *testing.T) {
	dir := t.TempDir()
	api := server.NewRuntimes(runtime.NewRegistry(&fake{}, &catalog{down: true}), dir, slog.New(slog.DiscardHandler), time.Now)
	mux := http.NewServeMux()
	for _, r := range api.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	var page session.DaemonRuntimesPage
	_ = call(t, srv, "GET", "/v1/runtimes", nil, &page)
	if slices.Contains(page.Runtimes[1].Capabilities, runtime.CapRunbooks) {
		t.Fatal("runbooks without the engine")
	}
	api.AddCapabilities(runtime.CapRunbooks)
	_ = call(t, srv, "GET", "/v1/runtimes", nil, &page)
	cat, plain := page.Runtimes[0], page.Runtimes[1]
	if len(cat.Capabilities) != 0 || !slices.Contains(plain.Capabilities, runtime.CapRunbooks) {
		t.Fatalf("%+v %+v", cat, plain)
	}
}

func TestRegistryPick(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		rts      []runtime.Runtime
		id, want string
	}{
		{[]runtime.Runtime{&fake{}, &catalog{}}, "", "cat"},
		{[]runtime.Runtime{&fake{}, &catalog{down: true}}, "", "fake"},
		{[]runtime.Runtime{&fake{}, &catalog{}}, "fake", "fake"},
		{[]runtime.Runtime{&catalog{down: true}}, "", ""},
		{[]runtime.Runtime{&fake{}}, "orca", ""},
	}
	for _, c := range cases {
		got, err := runtime.NewRegistry(c.rts...).Pick(ctx, c.id)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("pick %q: %q %v", c.id, got, err)
		}
	}
}

type retrier struct {
	catalog
	tries int
}

func (r *retrier) RetryStream(context.Context) { r.tries++ }
func (r *retrier) StreamState() session.RuntimeStream {
	if r.tries == 0 {
		return session.RuntimeStream{State: session.StreamTextOnly, Reason: "no pairing"}
	}
	return session.RuntimeStream{State: session.StreamLive}
}

func TestAPIRetry(t *testing.T) {
	rt := &retrier{}
	srv, _ := newAPI(t, rt, &fake{})
	var d session.DaemonRuntime
	if code := call(t, srv, "POST", "/v1/runtimes/cat/retry", nil, &d); code != 200 || rt.tries != 1 || d.ID != "cat" || d.Stream == nil || d.Stream.State != session.StreamLive {
		t.Fatal(code, rt.tries, d)
	}
	var plain session.DaemonRuntime
	if code := call(t, srv, "POST", "/v1/runtimes/"+(&fake{}).ID()+"/retry", nil, &plain); code != 200 || !plain.Reachable {
		t.Fatal("a runtime with no retry gives its state", code, plain)
	}
	if code := call(t, srv, "POST", "/v1/runtimes/nope/retry", nil, nil); code != 404 {
		t.Fatal(code)
	}
}

type pairer struct {
	retrier
	link string
}

func (p *pairer) PairStream(_ context.Context, link string) error {
	if link != "good" {
		return errors.New("bad link")
	}
	p.link, p.tries = link, 1
	return nil
}
func (p *pairer) UnpairStream(context.Context) { p.link, p.tries = "", 0 }

func TestAPIPair(t *testing.T) {
	rt := &pairer{}
	srv, _ := newAPI(t, rt, &fake{})
	var d session.DaemonRuntime
	if code := call(t, srv, "POST", "/v1/runtimes/cat/pair", session.RuntimePair{Link: "good"}, &d); code != 200 || rt.link != "good" || d.Stream.State != session.StreamLive {
		t.Fatal(code, d)
	}
	if code := call(t, srv, "POST", "/v1/runtimes/cat/pair", session.RuntimePair{Link: "bad"}, nil); code != 400 {
		t.Fatal(code)
	}
	if code := call(t, srv, "POST", "/v1/runtimes/cat/pair", nil, nil); code != 400 {
		t.Fatal("no link", code)
	}
	if code := call(t, srv, "DELETE", "/v1/runtimes/cat/pair", nil, &d); code != 200 || rt.link != "" || d.Stream.State != session.StreamTextOnly {
		t.Fatal(code, d)
	}
	if code := call(t, srv, "POST", "/v1/runtimes/"+(&fake{}).ID()+"/pair", session.RuntimePair{Link: "good"}, nil); code != 501 {
		t.Fatal("a runtime with no pairing", code)
	}
	if code := call(t, srv, "DELETE", "/v1/runtimes/nope/pair", nil, nil); code != 404 {
		t.Fatal(code)
	}
}

func TestAPIRepos(t *testing.T) {
	srv, _ := newAPI(t, &fake{}, &catalog{})
	var page session.DaemonReposPage
	if code := call(t, srv, "GET", "/v1/repos", nil, &page); code != 200 || len(page.Repos) != 1 || page.Repos[0].Name != "towertail" {
		t.Fatal(code, page)
	}
	srv, _ = newAPI(t, &catalog{down: true})
	if code := call(t, srv, "GET", "/v1/repos", nil, &page); code != 200 || page.Repos == nil || len(page.Repos) != 0 {
		t.Fatal(code, page)
	}
}

func TestAPIWorkspaces(t *testing.T) {
	srv, _ := newAPI(t, &catalog{})
	var page session.DaemonWorkspacesPage
	if code := call(t, srv, "GET", "/v1/workspaces", nil, &page); code != 200 || len(page.Workspaces) != 1 || page.Errors != nil {
		t.Fatal(code, page)
	}
	srv, _ = newAPI(t, &catalog{down: true})
	page = session.DaemonWorkspacesPage{}
	if code := call(t, srv, "GET", "/v1/workspaces", nil, &page); code != 200 || len(page.Workspaces) != 0 || page.Errors["cat"] != "Cat is not running." {
		t.Fatal(code, page)
	}
}

func TestAPIRemoveWorkspace(t *testing.T) {
	c := &catalog{}
	srv, _ := newAPI(t, c, &fake{})
	var res session.WorkspaceRemoval
	// An Orca worktree id has "/" in it. The app escapes it as %2F.
	path := "/v1/workspaces/repo::%2Fw%2F1"
	if code := call(t, srv, "DELETE", path, session.WorkspaceRemove{Runtime: "cat", Force: true}, &res); code != 200 || res.Warning != "kept the branch" {
		t.Fatal(code, res)
	}
	if c.removed != "repo::/w/1" || c.rm != [2]bool{true, false} {
		t.Fatal(c.removed, c.rm)
	}
	cases := []struct {
		path string
		body any
		code int
	}{
		{"/v1/workspaces/nope", session.WorkspaceRemove{Runtime: "cat"}, 404},
		{path, session.WorkspaceRemove{Runtime: "orca"}, 404},
		{path, session.WorkspaceRemove{Runtime: "fake"}, 501},
		{path, map[string]any{"runtime": "cat", "purge": true}, 400},
	}
	for _, tc := range cases {
		if code := call(t, srv, "DELETE", tc.path, tc.body, nil); code != tc.code {
			t.Fatal(tc, code)
		}
	}
}

func TestAPIReveal(t *testing.T) {
	for _, r := range server.NewRuntimes(runtime.NewRegistry(), "", slog.New(slog.DiscardHandler), time.Now).Routes() {
		if (r.Pattern == "POST /v1/reveal") != (r.Access == server.LoopbackOnly) {
			t.Fatal(r.Pattern, r.Access)
		}
	}
	c := &catalog{}
	srv, _ := newAPI(t, c, &fake{})
	s := session.SessionRef{ID: "t-1", Workspace: session.WorkspaceRef{ID: "w1", Account: vendors.AccountID{Provider: "cat", ID: "local"}}}
	if code := call(t, srv, "POST", "/v1/reveal", s, nil); code != 204 || c.revealed != s {
		t.Fatal(code, c.revealed)
	}
	s.Workspace.Account.Provider = "fake"
	if code := call(t, srv, "POST", "/v1/reveal", s, nil); code != 501 {
		t.Fatal(code)
	}
	s.Workspace.Account.Provider = "orca"
	if code := call(t, srv, "POST", "/v1/reveal", s, nil); code != 404 {
		t.Fatal(code)
	}
}

func TestAPIFiles(t *testing.T) {
	srv, dir := newAPI(t, &fake{})
	old := filepath.Join(dir, "old")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	week := time.Now().Add(-8 * 24 * time.Hour)
	_ = os.Chtimes(old, week, week)

	var res session.WorkspaceFilesResult
	body := session.WorkspaceFiles{Files: []session.WorkspaceFile{{Name: "shot.png", Data: []byte{1, 2}}, {Name: "notes.txt", Data: []byte("hi")}}}
	if code := call(t, srv, "POST", "/v1/files", body, &res); code != 200 || len(res.Paths) != 2 {
		t.Fatal(code, res)
	}
	if !strings.HasPrefix(res.Paths[0], dir+string(filepath.Separator)) || filepath.Base(res.Paths[1]) != "notes.txt" || filepath.Dir(res.Paths[0]) != filepath.Dir(res.Paths[1]) {
		t.Fatal(res.Paths)
	}
	if b, err := os.ReadFile(res.Paths[1]); err != nil || string(b) != "hi" {
		t.Fatal(string(b), err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("the old folder stays:", err)
	}

	many := make([]session.WorkspaceFile, server.MaxFiles+1)
	for i := range many {
		many[i] = session.WorkspaceFile{Name: string(rune('a'+i)) + ".txt"}
	}
	bad := [][]session.WorkspaceFile{
		{},
		many,
		{{Name: "../x"}},
		{{Name: "a/b"}},
		{{Name: ".env"}},
		{{Name: ".."}},
		{{Name: "a"}, {Name: "a"}},
		{{Name: "big", Data: make([]byte, server.MaxFileBytes+1)}},
	}
	for _, fs := range bad {
		if code := call(t, srv, "POST", "/v1/files", session.WorkspaceFiles{Files: fs}, nil); code != 400 {
			t.Fatal(len(fs), code)
		}
	}
}

func TestAPILogsAWorkspacesErrorWhenItChanges(t *testing.T) {
	var buf bytes.Buffer
	a := server.NewRuntimes(runtime.NewRegistry(), t.TempDir(), slog.New(slog.NewTextHandler(&buf, nil)), time.Now)
	down := map[string]string{"orca": "Orca is not running."}
	a.LogErrors(down)
	a.LogErrors(down)
	a.LogErrors(map[string]string{"orca": "timeout"})
	a.LogErrors(nil)
	a.LogErrors(nil)
	got := buf.String()
	if strings.Count(got, "level=WARN") != 2 || strings.Count(got, "work again") != 1 || !strings.Contains(got, `err="Orca is not running."`) {
		t.Fatal(got)
	}
}

// mover moves session s1. err is its answer.
type mover struct {
	fake
	err  error
	view session.SessionView
}

func (m *mover) ID() string { return "mover" }
func (m *mover) Handover(_ context.Context, id string, v session.SessionView) error {
	if id != "s1" {
		return runtime.ErrNotFound
	}
	m.view = v
	return m.err
}

func TestAPIHandover(t *testing.T) {
	m := &mover{}
	srv, _ := newAPI(t, &fake{}, m)
	var page session.DaemonRuntimesPage
	_ = call(t, srv, "GET", "/v1/runtimes", nil, &page)
	for _, r := range page.Runtimes {
		if slices.Contains(r.Capabilities, runtime.CapSessionHandover) != (r.ID == "mover") {
			t.Fatalf("%s: %v", r.ID, r.Capabilities)
		}
	}
	if code := call(t, srv, "POST", "/v1/sessions/s1/handover", session.SessionHandover{View: session.SessionViewTerminal}, nil); code != 202 || m.view != session.SessionViewTerminal {
		t.Fatal(code, m.view)
	}
	for _, c := range []struct {
		id   string
		body any
		err  error
		code int
	}{
		{"s1", map[string]string{"view": "web"}, nil, 400},
		{"s1", nil, nil, 400},
		{"s2", session.SessionHandover{View: session.SessionViewChat}, nil, 404},
		{"s1", session.SessionHandover{View: session.SessionViewChat}, runtime.ErrConflict, 409},
		{"s1", session.SessionHandover{View: session.SessionViewTerminal}, runtime.ErrUnsupported, 501},
	} {
		m.err = c.err
		if code := call(t, srv, "POST", "/v1/sessions/"+c.id+"/handover", c.body, nil); code != c.code {
			t.Errorf("%s %v %v: %d, want %d", c.id, c.body, c.err, code, c.code)
		}
	}
}

// kinds is a fake with AgentKinds. Its lists come from the fields.
type kinds struct {
	catalog
	agents []session.RuntimeAgent
	err    error
	models agentdef.AgentModels
	asked  [2]string // the agent and the repo of the last AgentModels
}

func (k *kinds) ID() string { return "kinds" }
func (k *kinds) Agents(context.Context) ([]session.RuntimeAgent, error) {
	return k.agents, k.err
}
func (k *kinds) AgentModels(_ context.Context, agent, repo string) (agentdef.AgentModels, error) {
	k.asked = [2]string{agent, repo}
	return k.models, k.err
}

func TestAPIRuntimeAgents(t *testing.T) {
	k := &kinds{agents: []session.RuntimeAgent{{ID: "opencode", Name: "OpenCode"}, {ID: "omp", Name: "OMP", Default: true}}}
	srv, _ := newAPI(t, k, &fake{})
	var page session.RuntimeAgentsPage
	if code := call(t, srv, "GET", "/v1/runtimes/kinds/agents", nil, &page); code != 200 || page.Runtime != "kinds" || len(page.Agents) != 2 || page.Reason != "" {
		t.Fatalf("%d %+v", code, page)
	}
	// An empty list is a list, with a reason.
	k.agents = nil
	if code := call(t, srv, "GET", "/v1/runtimes/kinds/agents", nil, &page); code != 200 || page.Agents == nil || len(page.Agents) != 0 || page.Reason == "" {
		t.Fatalf("%d %+v", code, page)
	}
	// An error of the runtime is an error of the route.
	k.err = errors.New("Orca is not running.")
	if code := call(t, srv, "GET", "/v1/runtimes/kinds/agents", nil, &page); code != 502 {
		t.Fatal(code)
	}
	// Only the runtime with the part has the capability.
	var runtimes session.DaemonRuntimesPage
	_ = call(t, srv, "GET", "/v1/runtimes", nil, &runtimes)
	for _, r := range runtimes.Runtimes {
		if slices.Contains(r.Capabilities, runtime.CapAgentKinds) != (r.ID == "kinds") {
			t.Fatalf("%s: %v", r.ID, r.Capabilities)
		}
	}
}

func TestAPIRuntimeAgentModels(t *testing.T) {
	k := &kinds{models: agentdef.AgentModels{Agent: "opencode", Source: agentdef.ModelSourceOrca,
		Models: []agentdef.AgentModel{{ID: "opencode-go/deepseek-v4.1-flash", Efforts: []string{"low", "high", "max", "default"}}}}}
	srv, _ := newAPI(t, k, &fake{})
	var m agentdef.AgentModels
	if code := call(t, srv, "GET", "/v1/runtimes/kinds/agents/opencode/models?repo=%2Fr%2Fapp", nil, &m); code != 200 || m.Source != agentdef.ModelSourceOrca || len(m.Models) != 1 {
		t.Fatalf("%d %+v", code, m)
	}
	if k.asked != [2]string{"opencode", "/r/app"} {
		t.Fatal(k.asked)
	}
	_ = call(t, srv, "GET", "/v1/runtimes/kinds/agents/opencode/models", nil, &m)
	if k.asked != [2]string{"opencode", ""} {
		t.Fatal(k.asked)
	}
	// An agent kind that the runtime does not list is not found.
	k.err = fmt.Errorf("%w: Orca does not list the agent openclaude", runtime.ErrNotFound)
	if code := call(t, srv, "GET", "/v1/runtimes/kinds/agents/openclaude/models", nil, &m); code != 404 {
		t.Fatal(code)
	}
	k.err = errors.New("model_catalog_timeout")
	if code := call(t, srv, "GET", "/v1/runtimes/kinds/agents/opencode/models", nil, &m); code != 502 {
		t.Fatal(code)
	}
}

func TestAPIRuntimeAgentsUnsupported(t *testing.T) {
	srv, _ := newAPI(t, &fake{})
	for _, c := range []struct {
		path string
		code int
	}{
		{"/v1/runtimes/fake/agents", 501},
		{"/v1/runtimes/fake/agents/opencode/models", 501},
		{"/v1/runtimes/nope/agents", 404},
		{"/v1/runtimes/nope/agents/opencode/models", 404},
	} {
		if code := call(t, srv, "GET", c.path, nil, nil); code != c.code {
			t.Errorf("%s: %d, want %d", c.path, code, c.code)
		}
	}
}
