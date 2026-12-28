package conduct_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/server"
)

// fakeMembers is the group of the tests: self is the machine of this daemon, home is the machine of home, and eps
// gives the daemon of each machine (its base and its token), as fleet.Roster does.
type fakeMembers struct {
	self, home string
	eps        map[string][2]string
}

func (g fakeMembers) MemberEndpoint(machine string) (string, string, bool) {
	e, ok := g.eps[machine]
	if machine == g.self {
		ok = false
	}
	return e[0], e[1], ok
}

func (g fakeMembers) MirrorHome() (string, string, bool) {
	e := g.eps[g.home]
	return e[0], e[1], g.home == g.self
}

func (g fakeMembers) Self() fleet.GroupMember { return fleet.GroupMember{Machine: g.self} }

func (g fakeMembers) Info() (string, string) { return "g1", g.home }

// Call is the call of fleet.Roster to the daemon of eps: an answer that is not 2xx gives a fleet.RemoteError.
func (g fakeMembers) Call(ctx context.Context, machine, method, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, g.eps[machine][0]+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.eps[machine][1])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return &fleet.RemoteError{Code: resp.StatusCode, Text: e.Error}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// fakeStarter is a WorkerStarter that keeps each request.
type fakeStarter struct {
	mu  sync.Mutex
	got []worker.StartRequest
}

func (s *fakeStarter) Start(_ context.Context, r worker.StartRequest) (worker.Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, r)
	return worker.Record{Session: "s-mini"}, false, nil
}

// daemonOf is the caller that the server sees for the daemon of a machine of the group.
func daemonOf(machine string) server.Caller {
	return server.Caller{Kind: string(fleet.DeviceDaemon), Machine: machine, DeviceID: "d-" + machine}
}

// daemonServer serves routes with a fake auth: "Bearer tok-<machine>" is the daemon of that machine, "Bearer app"
// is an app, and no header is loopback.
func daemonServer(t *testing.T, routes ...server.Route) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c := server.Caller{Loopback: true}
		switch a := req.Header.Get("Authorization"); {
		case a == "Bearer app":
			c = server.Caller{Kind: string(fleet.DeviceApp), DeviceID: "app1", Name: "mba app"}
		case strings.HasPrefix(a, "Bearer tok-"):
			c = daemonOf(strings.TrimPrefix(a, "Bearer tok-"))
		}
		mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), c)))
	}))
	t.Cleanup(s.Close)
	return s
}

// machines is the group of the tests of the remote workers: mbp, home and the machine of the run r-4a44bd, and
// mini, where the run lets session workers start. Each machine has a root with the git repos cli and oversire, and
// a daemon with the remote routes (the daemon of mbp also serves the run, as home does). The run branch of mbp is
// one commit on main in cli. The ticket OVERSIRE-1068 starts, with the worktree of cli.
type machines struct {
	mu      sync.Mutex
	run     conduct.ConductRun // the servers read it while a test changes it: use now and set
	heads   map[string]string  // the run branch of each repo on mbp
	starter *fakeStarter
	roots   map[string]string // machine → its root
	daemons map[string]string // machine → the base URL of its daemon
	conductor,
	mini *conduct.Remote
	gitRoute http.HandlerFunc // of the conductor daemon
}

func newMachines(t *testing.T) *machines {
	t.Helper()
	ctx := context.Background()
	m := &machines{starter: &fakeStarter{}, roots: map[string]string{}, daemons: map[string]string{}}
	eps := map[string][2]string{}
	mount := func(self string, routes ...server.Route) (*conduct.Remote, []server.Route) {
		rm := conduct.NewRemote(fakeMembers{self: self, home: "mbp", eps: eps}, conduct.NewKit(&conduct.RecordingGit{}, verify.NewGit()), m.starter,
			func(context.Context, string) (conduct.ConductRun, error) { return m.now(), nil })
		remote := server.NewConductRemoteRoutes(rm)
		remote.Log = slog.New(slog.DiscardHandler)
		own := remote.Routes()
		s := daemonServer(t, append(own, routes...)...)
		m.daemons[self], m.roots[self], eps[self] = s.URL, gitRoot(t, ctx, "cli", "oversire"), [2]string{s.URL, "tok-" + self}
		return rm, own
	}
	var own []server.Route
	m.conductor, own = mount("mbp", server.Route{Pattern: "GET /v1/runs/{id}", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		server.WriteJSON(w, http.StatusOK, m.now())
	}})
	m.mini, _ = mount("mini")
	m.gitRoute = own[slices.IndexFunc(own, func(r server.Route) bool { return r.Pattern == "GET /v1/conduct/git/{run}/{path...}" })].Handle
	r := run("r-4a44bd", conduct.ConductRunning, t0)
	r.Root, r.Repos, r.Worktree, r.WorkerMachines = m.roots["mbp"], []string{"cli", "oversire"}, filepath.Join(m.roots["mbp"], ".wt", "epic-4a44bd"), []string{"mini"}
	for _, root := range m.roots {
		if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# rules"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k := conduct.NewKit(&conduct.RecordingGit{}, verify.NewGit())
	var err error
	if r.Base, err = k.Branch(ctx, r.Root, "epic-4a44bd", r.Repos); err != nil {
		t.Fatal(err)
	}
	m.heads = map[string]string{"oversire": gitAt(t, ctx, filepath.Join(r.Worktree, "oversire"), "rev-parse", "HEAD")}
	cli := filepath.Join(r.Worktree, "cli")
	if err := os.WriteFile(filepath.Join(cli, "feat.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, ctx, cli, "add", "feat.txt")
	gitAt(t, ctx, cli, "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "-m", "on the run branch")
	m.heads["cli"] = gitAt(t, ctx, cli, "rev-parse", "HEAD")
	r.Tickets = []conduct.ConductWorker{{Key: "OVERSIRE-1068", Title: "Map canvas", Blockers: []string{}, External: []string{}, Repos: []string{"cli"},
		Kind: conduct.ConductSession, State: conduct.WorkerStarting, Branch: "oversire-1068", Group: filepath.Join(r.Root, ".wt", "oversire-1068")}}
	m.set(func(run *conduct.ConductRun) { *run = r })
	return m
}

// now gives a copy of the run.
func (m *machines) now() conduct.ConductRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clone(m.run)
}

// set changes the run.
func (m *machines) set(change func(*conduct.ConductRun)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(&m.run)
}

// remoteStart is the body of the start of OVERSIRE-1068 on mini. On the machines of the tests the roots differ,
// so the body names the root of mini, as worker start --root does.
var remoteStart = conduct.RemoteStart{Run: "r-4a44bd", Key: "OVERSIRE-1068", Harness: "codex", Model: "gpt-5", Effort: "high", Account: "codex:glm", Prompt: "Draw the map.", Overseer: "ses_1"}

func (m *machines) start() conduct.RemoteStart {
	s := remoteStart
	s.Root = m.roots["mini"]
	return s
}

// The run grants the start. Each failed check stops it before any git call.
func TestStartHereRefusesEachFailedCheck(t *testing.T) {
	// fresh gives the run as it is when the start is granted. The reader closes on r.
	fresh := func() conduct.ConductRun {
		r := run("r-4a44bd", conduct.ConductRunning, t0)
		r.Repos, r.WorkerMachines = []string{"cli"}, []string{"mini"}
		r.Tickets[0].Kind, r.Tickets[0].State = conduct.ConductSession, conduct.WorkerStarting
		return r
	}
	r := fresh()
	starter := &fakeStarter{}
	rm := conduct.NewRemote(fakeMembers{self: "mini", home: "mini"}, conduct.NewKit(&conduct.RecordingGit{}, verify.NewGit()), starter,
		func(context.Context, string) (conduct.ConductRun, error) { return r, nil })
	for _, c := range []struct {
		name   string
		change func(*conduct.ConductRun, *conduct.RemoteStart)
		caller server.Caller
		kind   app.Kind
		text   string
	}{
		{"not a daemon", func(*conduct.ConductRun, *conduct.RemoteStart) {}, server.Caller{Loopback: true}, 0, "Only a daemon of the group can start a worker here."},
		{"the daemon of another machine", func(*conduct.ConductRun, *conduct.RemoteStart) {}, daemonOf("mba"), app.Conflict,
			"Only the daemon of mbp starts the workers of the run r-4a44bd. This daemon is mba."},
		{"a closed run", func(r *conduct.ConductRun, _ *conduct.RemoteStart) { r.State = conduct.ConductDone }, daemonOf("mbp"), app.Conflict, "The run r-4a44bd is done."},
		{"a machine that the run does not list", func(r *conduct.ConductRun, _ *conduct.RemoteStart) { r.WorkerMachines = nil }, daemonOf("mbp"), app.Conflict,
			"The run r-4a44bd does not let workers run on mini."},
		{"no ticket", func(_ *conduct.ConductRun, s *conduct.RemoteStart) { s.Key = "OVERSIRE-9" }, daemonOf("mbp"), app.NotFound, "The run r-4a44bd has no ticket OVERSIRE-9."},
		{"a subagent ticket", func(r *conduct.ConductRun, _ *conduct.RemoteStart) { r.Tickets[0].Kind = conduct.ConductSubagent }, daemonOf("mbp"), app.Conflict,
			"The ticket OVERSIRE-1068 is a subagent of the conductor. It runs on mbp."},
		{"a ticket that is not starting", func(r *conduct.ConductRun, _ *conduct.RemoteStart) { r.Tickets[0].State = conduct.WorkerWorking }, daemonOf("mbp"), app.Conflict,
			"The ticket OVERSIRE-1068 is working. It cannot start a worker."},
		{"a root with no repo of the run", func(_ *conduct.ConductRun, s *conduct.RemoteStart) { s.Root = "/nope" }, daemonOf("mbp"), app.Invalid,
			"The root /nope has no git repo cli."},
	} {
		r = fresh()
		s := remoteStart
		c.change(&r, &s)
		got, err := rm.StartHere(context.Background(), c.caller.Machine, c.caller.IsDaemon(), s)
		if got.Session != "" || err == nil || err.Error() != c.text || c.kind != 0 && !c.kind.Of(err) {
			t.Errorf("%s: %+v %v", c.name, got, err)
		}
	}
	if starter.got != nil {
		t.Fatalf("a refused start started a worker: %+v", starter.got)
	}
}

func TestStartHereFetchesMakesTheGroupAndStarts(t *testing.T) {
	ctx := context.Background()
	m := newMachines(t)
	// The route is for a daemon of the group only.
	if code, _ := send(t, http.MethodPost, m.daemons["mini"]+"/v1/conduct/workers", `{"run":"r-4a44bd"}`); code != http.StatusForbidden {
		t.Fatalf("loopback: %d", code)
	}
	got, err := m.mini.StartHere(ctx, "mbp", true, m.start())
	if err != nil {
		t.Fatal(err)
	}
	root, into := m.roots["mini"], conduct.BaseRef+"r-4a44bd/base"
	// The run branch came from the daemon of mbp into the base ref of each repo of the run.
	for repo, head := range m.heads {
		if sha := gitAt(t, ctx, filepath.Join(root, repo), "rev-parse", "--verify", into); sha != head {
			t.Fatalf("%s: the base ref is at %s, not at %s", repo, sha, head)
		}
		if sha := gitAt(t, ctx, filepath.Join(root, ".wt", "epic-4a44bd", repo), "rev-parse", "HEAD"); sha != head ||
			gitAt(t, ctx, filepath.Join(root, ".wt", "epic-4a44bd", repo), "branch", "--show-current") != "" {
			t.Fatalf("%s: the mirror is not detached at the run branch", repo)
		}
	}
	// The group of the ticket forks from the fetched run branch. The other repos are links to the mirror.
	group := filepath.Join(root, ".wt", "oversire-1068")
	if sha := gitAt(t, ctx, filepath.Join(group, "cli"), "rev-parse", "HEAD"); sha != m.heads["cli"] ||
		gitAt(t, ctx, filepath.Join(group, "cli"), "branch", "--show-current") != "oversire-1068" {
		t.Fatalf("the worktree of cli is on %s at %s", gitAt(t, ctx, filepath.Join(group, "cli"), "branch", "--show-current"), sha)
	}
	for link, want := range map[string]string{"oversire": filepath.Join("..", "epic-4a44bd", "oversire"), "AGENTS.md": filepath.Join("..", "..", "AGENTS.md")} {
		if target := linkTarget(t, filepath.Join(group, link)); target != want {
			t.Fatalf("%s links to %s", link, target)
		}
	}
	// The worker starts there with the prompt, the account and the run.
	want := worker.StartRequest{Key: "OVERSIRE-1068", Harness: "codex", Model: "gpt-5", Effort: "high", Dir: group, Plan: "Draw the map.", Overseer: "ses_1",
		Account: "codex:glm", Run: "r-4a44bd"}
	if len(m.starter.got) != 1 || m.starter.got[0] != want {
		t.Fatalf("%+v", m.starter.got)
	}
	if got.Session != "s-mini" || got.Group != group || got.Branch != "oversire-1068" || !reflect.DeepEqual(got.Base, m.heads) {
		t.Fatalf("%+v", got)
	}
	// The group and the mirror that are there serve a second start.
	m.starter.got = nil
	if _, err := m.mini.StartHere(ctx, "mbp", true, m.start()); err != nil || len(m.starter.got) != 1 {
		t.Fatalf("%v %+v", err, m.starter.got)
	}
	// The root of the body (worker start --root) replaces the root of the run.
	s := m.start()
	s.Root = t.TempDir()
	if _, err := m.mini.StartHere(ctx, "mbp", true, s); !app.Invalid.Of(err) || err.Error() != "The root "+s.Root+" has no git repo cli." {
		t.Fatalf("%v", err)
	}
}

func TestStartThereSendsTheBodyAsADaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/conduct/workers" {
			http.NotFound(w, r)
			return
		}
		var got conduct.RemoteStart
		_ = json.NewDecoder(r.Body).Decode(&got)
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer tok-mini" || r.Header.Get("Content-Type") != "application/json" || got != remoteStart {
			server.WriteError(w, http.StatusConflict, fmt.Sprintf("the call is not the start: %+v", got))
			return
		}
		server.WriteJSON(w, http.StatusCreated, conduct.RemoteStarted{Session: "s-mini", Group: "/m/.wt/oversire-1068", Branch: "oversire-1068"})
	}))
	t.Cleanup(srv.Close)
	rm := conduct.NewRemote(fakeMembers{self: "mbp", home: "mbp", eps: map[string][2]string{"mini": {srv.URL, "tok-mini"}}}, nil, nil, nil)
	want := conduct.RemoteStarted{Session: "s-mini", Group: "/m/.wt/oversire-1068", Branch: "oversire-1068"}
	if got, err := rm.StartThere(context.Background(), "mini", remoteStart); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	// A refusal of that daemon comes back with its kind and its text.
	refuses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		server.WriteError(w, http.StatusConflict, "The run r-4a44bd does not let workers run on mini.")
	}))
	t.Cleanup(refuses.Close)
	rm = conduct.NewRemote(fakeMembers{self: "mbp", home: "mbp", eps: map[string][2]string{"mini": {refuses.URL, "tok-mini"}}}, nil, nil, nil)
	if got, err := rm.StartThere(context.Background(), "mini", remoteStart); got.Session != "" || !app.Conflict.Of(err) ||
		err.Error() != "The run r-4a44bd does not let workers run on mini." {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestStartThereWithNoAddress(t *testing.T) {
	rm := conduct.NewRemote(fakeMembers{self: "mbp", home: "mbp"}, nil, nil, nil)
	for _, machine := range []string{"mini", "mbp"} {
		if got, err := rm.StartThere(context.Background(), machine, remoteStart); got.Session != "" || !app.NotFound.Of(err) || err.Error() != machine+" has no address." {
			t.Fatalf("%s: %+v %v", machine, got, err)
		}
	}
}

func TestFetchBackChecksTheReportCommits(t *testing.T) {
	ctx := context.Background()
	m := newMachines(t)
	if _, err := m.mini.StartHere(ctx, "mbp", true, m.start()); err != nil {
		t.Fatal(err)
	}
	// The worker on mini commits on its branch, then reports the commit.
	cli := filepath.Join(m.roots["mini"], ".wt", "oversire-1068", "cli")
	if err := os.WriteFile(filepath.Join(cli, "map.txt"), []byte("a map\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitAt(t, ctx, cli, "add", "map.txt")
	gitAt(t, ctx, cli, "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "-m", "the map")
	head := gitAt(t, ctx, cli, "rev-parse", "HEAD")
	m.set(func(r *conduct.ConductRun) { r.Tickets[0].Machine, r.Tickets[0].Root = "mini", m.roots["mini"] })
	req := conduct.FetchRequest{Run: "r-4a44bd", Key: "OVERSIRE-1068"}
	// A ticket with no report does not come back.
	if got, err := m.conductor.FetchBack(ctx, req); got.Heads["cli"] != "" || !app.Conflict.Of(err) || err.Error() != "The ticket OVERSIRE-1068 has no report from another machine yet." {
		t.Fatalf("%+v %v", got, err)
	}
	m.set(func(r *conduct.ConductRun) {
		r.Tickets[0].State, r.Tickets[0].Report = conduct.WorkerReported, &conduct.ConductReport{Verdict: "done", Commits: map[string]string{"cli": head[:7]}}
	})
	// The branch of the ticket comes from mini into the branch of the ticket on mbp, at the commit of the report.
	got, err := m.conductor.FetchBack(ctx, req)
	if err != nil || !reflect.DeepEqual(got, conduct.Fetched{Heads: map[string]string{"cli": head}}) {
		t.Fatalf("%+v %v", got, err)
	}
	if sha := gitAt(t, ctx, filepath.Join(m.roots["mbp"], "cli"), "rev-parse", "--verify", "refs/heads/oversire-1068"); sha != head {
		t.Fatalf("the branch of the ticket on mbp is at %s, not at %s", sha, head)
	}
	// A head that differs from the report is a conflict.
	m.set(func(r *conduct.ConductRun) { r.Tickets[0].Report.Commits["cli"] = "0000000" })
	if got, err := m.conductor.FetchBack(ctx, req); got.Heads["cli"] != "" || !app.Conflict.Of(err) ||
		err.Error() != fmt.Sprintf("mini has %s for cli, the report says 0000000. The worker did not commit all its work.", head[:7]) {
		t.Fatalf("%+v %v", got, err)
	}
	// A ticket that the run does not have is not found.
	if _, err := m.conductor.FetchBack(ctx, conduct.FetchRequest{Run: "r-4a44bd", Key: "OVERSIRE-9"}); !app.NotFound.Of(err) {
		t.Fatalf("%v", err)
	}
}

// lsRemote runs git ls-remote on the git route of a daemon with the token of a daemon, and gives ref → commit.
func lsRemote(t *testing.T, ctx context.Context, url, token string) map[string]string { //nolint:revive // t comes first in a test helper
	t.Helper()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--refs", url)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Bearer "+token, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git ls-remote: %v: %s", err, out)
	}
	refs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		sha, ref, _ := strings.Cut(line, "\t")
		refs[ref] = sha
	}
	return refs
}

func TestGitRouteRefusesReceivePack(t *testing.T) {
	m := newMachines(t)
	url := m.daemons["mbp"] + "/v1/conduct/git/r-4a44bd/cli.git"
	for _, c := range []struct {
		method, path, auth, ctype string
		code                      int
	}{
		// Only a daemon of the group reads the branches.
		{http.MethodGet, "/info/refs?service=git-upload-pack", "", "", http.StatusForbidden},
		{http.MethodGet, "/info/refs?service=git-upload-pack", "Bearer app", "", http.StatusForbidden},
		// Nothing is pushed: the route is read only.
		{http.MethodGet, "/info/refs?service=git-receive-pack", "Bearer tok-mini", "", http.StatusForbidden},
		{http.MethodPost, "/git-receive-pack", "Bearer tok-mini", "application/x-git-receive-pack-request", http.StatusForbidden},
		// A daemon reads the branches of the run.
		{http.MethodGet, "/info/refs?service=git-upload-pack", "Bearer tok-mini", "", http.StatusOK},
	} {
		if code, _ := send(t, c.method, url+c.path, "", "Authorization", c.auth, "Content-Type", c.ctype); code != c.code {
			t.Errorf("%s %s %q: %d", c.method, c.path, c.auth, code)
		}
	}
	// A repo that the run does not have on this machine, and a path that goes up, are not there.
	for _, path := range []string{"cloud.git/info/refs?service=git-upload-pack", "cli.git/../info/refs?service=git-upload-pack", "cli/info/refs"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/conduct/git/r-4a44bd", nil).WithContext(server.WithCaller(context.Background(), daemonOf("mini")))
		req.SetPathValue("run", "r-4a44bd")
		req.SetPathValue("path", path)
		rec := httptest.NewRecorder()
		m.gitRoute(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestGitRouteShowsOnlyTheRunBranches(t *testing.T) {
	ctx := context.Background()
	m := newMachines(t)
	url, k := func(machine, repo string) string {
		return m.daemons[machine] + "/v1/conduct/git/r-4a44bd/" + repo + ".git"
	}, conduct.NewKit(&conduct.RecordingGit{}, verify.NewGit())
	// On the machine of the run: the run branch, and no other branch (main, or a branch of no run).
	gitAt(t, ctx, filepath.Join(m.roots["mbp"], "cli"), "branch", "secret")
	if refs := lsRemote(t, ctx, url("mbp", "cli"), "tok-mini"); !reflect.DeepEqual(refs, map[string]string{"refs/heads/epic-4a44bd": m.heads["cli"]}) {
		t.Fatalf("%q", refs)
	}
	// On the machine of a worker: the branch of its ticket, and no other branch.
	if _, err := m.mini.StartHere(ctx, "mbp", true, m.start()); err != nil {
		t.Fatal(err)
	}
	gitAt(t, ctx, filepath.Join(m.roots["mini"], ".wt", "oversire-1068", "cli"), "branch", "secret")
	// Until the run says that the ticket is on mini, its daemon has no root for the run.
	if code, _ := send(t, http.MethodGet, url("mini", "cli")+"/info/refs?service=git-upload-pack", "", "Authorization", "Bearer tok-mbp"); code != http.StatusNotFound {
		t.Fatalf("%d", code)
	}
	m.set(func(r *conduct.ConductRun) { r.Tickets[0].Machine, r.Tickets[0].Root = "mini", m.roots["mini"] })
	head := gitAt(t, ctx, filepath.Join(m.roots["mini"], ".wt", "oversire-1068", "cli"), "rev-parse", "HEAD")
	if refs := lsRemote(t, ctx, url("mini", "cli"), "tok-mbp"); !reflect.DeepEqual(refs, map[string]string{"refs/heads/oversire-1068": head}) {
		t.Fatalf("%q", refs)
	}
	// A hidden branch cannot be fetched by name.
	if _, err := k.Fetch(ctx, filepath.Join(m.roots["mini"], "cli"), m.daemons["mbp"], "tok-mini", "r-4a44bd", "cli", "main", "refs/heads/nope"); err == nil {
		t.Fatal("the fetch of main from mbp worked")
	}
}

// A daemon of the group cannot read a commit of a hidden branch, also with its hash.
func TestGitRouteHidesTheOtherCommits(t *testing.T) {
	ctx := context.Background()
	m := newMachines(t)
	cli, url := filepath.Join(m.roots["mbp"], "cli"), m.daemons["mbp"]+"/v1/conduct/git/r-4a44bd/cli.git"
	secret := gitAt(t, ctx, cli, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "secret")
	gitAt(t, ctx, cli, "branch", "secret", secret)
	for _, c := range []struct {
		name, want string
		env        []string
		ok         bool
	}{
		{"the run branch", "refs/heads/epic-4a44bd", nil, true},
		{"the run branch, dumb protocol", "refs/heads/epic-4a44bd", []string{"GIT_SMART_HTTP=0"}, false},
		{"the hidden branch, dumb protocol", "refs/heads/secret", []string{"GIT_SMART_HTTP=0"}, false},
		{"the hidden commit", secret, nil, false},
	} {
		cmd := exec.CommandContext(ctx, "git", "-c", "http.extraHeader=Authorization: Bearer tok-mini", "fetch", "--no-tags", url, c.want)
		cmd.Dir, cmd.Env = gitRoot(t, ctx, "cli")+"/cli", append(os.Environ(), append(c.env, "GIT_TERMINAL_PROMPT=0")...)
		if out, err := cmd.CombinedOutput(); (err == nil) != c.ok {
			t.Errorf("%s: %v: %s", c.name, err, out)
		}
	}
	for _, path := range []string{"/HEAD", "/objects/" + secret[:2] + "/" + secret[2:]} {
		if code, _ := send(t, http.MethodGet, url+path, "", "Authorization", "Bearer tok-mini"); code != http.StatusForbidden {
			t.Errorf("%s: %d", path, code)
		}
	}
	// A client that asks for the hash with no look at the refs.
	body := "0032want " + secret + "\n00000009done\n"
	if _, answer := send(t, http.MethodPost, url+"/git-upload-pack", body, "Authorization", "Bearer tok-mini",
		"Content-Type", "application/x-git-upload-pack-request"); !strings.Contains(answer, "not our ref") {
		t.Errorf("%q", answer)
	}
}

func TestGitRouteRefusesAClosedRun(t *testing.T) {
	m := newMachines(t)
	for _, state := range []conduct.ConductState{conduct.ConductDone, conduct.ConductStopped} {
		m.set(func(r *conduct.ConductRun) { r.State = state })
		code, body := send(t, http.MethodGet, m.daemons["mbp"]+"/v1/conduct/git/r-4a44bd/cli.git/info/refs?service=git-upload-pack", "", "Authorization", "Bearer tok-mini")
		if code != http.StatusConflict || body != fmt.Sprintf(`{"error":"The run r-4a44bd is %s."}`, state) {
			t.Fatalf("%s: %d %s", state, code, body)
		}
	}
	m.set(func(r *conduct.ConductRun) { r.State = conduct.ConductPaused })
	if code, _ := send(t, http.MethodGet, m.daemons["mbp"]+"/v1/conduct/git/r-4a44bd/cli.git/info/refs?service=git-upload-pack", "", "Authorization", "Bearer tok-mini"); code != http.StatusOK {
		t.Fatalf("a paused run is open: %d", code)
	}
}
