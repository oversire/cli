package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/notify"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// TestServeFeatures starts a test daemon with its own folder and port. whoami lists the CI features,
// and the CI route answers 503 because no app is connected.
func TestServeFeatures(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the daemon")
	}
	// A child of the daemon, such as the login shell that reads the PATH, can still write in dir after the kill.
	dir, err := os.MkdirTemp("", "serve-features")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "oversire")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := fmt.Sprintf(`{"roles":["serve"],"serve":{"port":%d,"tailscale":false}}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// The daemon must not touch the hooks of the user: it gets HOME and USERPROFILE (Windows) as dir, and its home override stops the hook upkeep.
	settings := filepath.Join(dir, ".claude", "settings.json")
	seed, err := hooks.Claude{}.Install(nil, "/gone/oversire")
	if err != nil {
		t.Fatal(err)
	}
	seed = bytes.ReplaceAll(seed, []byte("oversire-hook=2;"), []byte("oversire-hook=1;"))
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, seed, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir)
	shellRan := filepath.Join(dir, "shell-ran")
	if runtime.GOOS != "windows" {
		shell := filepath.Join(dir, "sh")
		if err := os.WriteFile(shell, []byte("#!/bin/sh\n: >\"$OVERSIRE_DAEMON_HOME/shell-ran\"\neval \"$4\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, "SHELL="+shell)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	var info notify.DaemonInfo
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(base + "/v1/whoami")
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&info)
			resp.Body.Close()
			if err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not answer: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(shellRan); err != nil && runtime.GOOS != "windows" {
		t.Errorf("the daemon did not read the PATH of the login shell: %v", err)
	}
	if b, err := os.ReadFile(settings); err != nil || !bytes.Equal(b, seed) {
		t.Errorf("the daemon changed the hooks: %v %s", err, b)
	}
	want := session.HarnessHooks{Name: "claude", Hooks: session.HooksOutdated, Problem: session.HookExeMissing, Exe: "/gone/oversire"}
	if len(info.Harnesses) == 0 || info.Harnesses[0] != want {
		t.Errorf("harnesses %+v", info.Harnesses)
	}
	for _, f := range []string{fleet.FeatureCI, fleet.FeatureLinks, fleet.FeatureCIHistory, fleet.FeatureVerifyFindings, fleet.FeatureVerifyFindingsAI, fleet.FeatureTestMaps, fleet.FeatureCIStats, fleet.FeatureAgentAccounts, fleet.FeatureAgentTime, fleet.FeatureAgentTimeTie, fleet.FeatureArtifacts, fleet.FeatureLaunchTabs, fleet.FeatureActions, fleet.FeatureTickets} {
		if !slices.Contains(info.Features, f) {
			t.Errorf("features %v have no %q", info.Features, f)
		}
	}
	// OVERSIRE-1312: these routes take ?machine=<member> to another machine of the group.
	for _, route := range []string{"GET /v1/sessions/s1/turns", "POST /v1/sessions/s1/handover", "POST /v1/sessions/s1/resume",
		"PUT /v1/sessions/s1/keep-going", "GET /v1/sessions/s1/summary",
		"POST /v1/sessions/s1/summary", "POST /v1/sessions/s1/about", "POST /v1/questions/q1/hold", "GET /v1/questions/q1/given", "POST /v1/runtimes/orca/retry"} {
		method, path, _ := strings.Cut(route, " ")
		req, err := http.NewRequest(method, base+path+"?machine=nope", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(body), "No machine nope in the group.") {
			t.Errorf("%s: %d %s", route, resp.StatusCode, body)
		}
	}
	// Each action of the table has its command: the parity check of the ids that left the app.
	ar, err := http.Get(base + "/v1/actions")
	if err != nil {
		t.Fatal(err)
	}
	var actions app.ActionsPage
	err = json.NewDecoder(ar.Body).Decode(&actions)
	ar.Body.Close()
	if ar.StatusCode != http.StatusOK || err != nil || actions.Actions == nil {
		t.Fatalf("actions gave %d %v", ar.StatusCode, err)
	}
	secret := map[string]bool{}
	for _, a := range actions.Actions {
		if a.Command != "" && !servertest.UsageCovers(cli.UsageText(), a.Command) {
			t.Errorf("%s: %q is not in the usage text", a.ID, a.Command)
		}
		secret[a.ID] = slices.ContainsFunc(a.Args, func(arg app.ActionArg) bool { return arg.Secret })
	}
	// A family that serve does not add is not in the table.
	for _, id := range []string{"alerts.show", "insights.summary", "people.list", "search.all", "runbook.list", "runbook.create",
		"runbook.start", "runbook.approve", "project.runbooks",
		"project.setLook", "project.trackerSettings", "project.memory", "project.setMemory", "project.removeMemory", "vendor.catalog",
		"conduct.preview", "conduct.start", "session.new", "session.options", "worktree.list"} {
		if _, ok := secret[id]; !ok {
			t.Errorf("the table has no %s", id)
		}
	}
	// The tools of MCP stay small, and no tool takes a secret.
	mr, err := http.Post(base+"/v1/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	list, _ := io.ReadAll(mr.Body)
	mr.Body.Close()
	var tools struct {
		Result struct {
			Tools []struct {
				Name, Description string
				InputSchema       struct {
					Properties struct{ Action struct{ Enum []string } }
				}
			}
		}
	}
	if err := json.Unmarshal(list, &tools); err != nil || mr.StatusCode != http.StatusOK {
		t.Fatalf("tools gave %d %v", mr.StatusCode, err)
	}
	if n := len(tools.Result.Tools); n == 0 || n > 128 || len(list) > 40_000 {
		t.Errorf("%d tools in %d bytes", n, len(list))
	}
	for _, tool := range tools.Result.Tools {
		if tool.Description == "" {
			t.Errorf("the tool %s has no description", tool.Name)
		}
		for _, name := range tool.InputSchema.Properties.Action.Enum {
			if secret[tool.Name+"."+name] {
				t.Errorf("the tool %s takes a secret with %s", tool.Name, name)
			}
		}
	}
	if info.Listen.Web != base {
		t.Errorf("listen.web %q", info.Listen.Web)
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := noFollow.Get(base + "/go/item/OVERSIRE-1"); err != nil || resp.Header.Get("Location") != "/ui/item/OVERSIRE-1" {
		t.Errorf("go: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	// The notices, the light and the popover read the stores of the daemon.
	for _, path := range []string{"/v1/notices", "/v1/status-light", "/v1/popover"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
		resp.Body.Close()
	}
	resp, err := http.Get(base + "/v1/ci/status?repo=o/r&ref=main")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("ci status gave %d", resp.StatusCode)
	}
	resp, err = http.Get(base + "/v1/worktree-bindings")
	if err != nil {
		t.Fatal(err)
	}
	var page binding.WorktreeBindingsPage
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || page.Bindings == nil {
		t.Fatalf("worktree bindings gave %d %+v", resp.StatusCode, page)
	}
	resp, err = http.Get(base + "/v1/test-maps?repo=o/r")
	if err != nil {
		t.Fatal(err)
	}
	var maps checks.TestMapsPage
	json.NewDecoder(resp.Body).Decode(&maps)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || maps.Maps == nil {
		t.Fatalf("test maps gave %d %+v", resp.StatusCode, maps)
	}
	// An artifact put through the daemon; its stable link serves the host page in place, and the
	// page of the version runs in the sandboxed /a/ frame.
	preview := filepath.Join(dir, "preview")
	if err := os.MkdirAll(preview, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(preview, "index.html"), []byte("<!doctype html><html><body><h1>Preview</h1></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	putBody, _ := json.Marshal(artifact.ArtifactPut{Tickets: []string{"OVERSIRE-686"}, Dir: preview, Name: "preview", Agent: "cli"})
	pr, err := http.Post(base+"/v1/artifacts/put", "application/json", bytes.NewReader(putBody))
	if err != nil {
		t.Fatal(err)
	}
	var ans artifact.ArtifactAnswer
	json.NewDecoder(pr.Body).Decode(&ans)
	pr.Body.Close()
	if pr.StatusCode != http.StatusOK || ans.Next.Next != "done" || !strings.HasPrefix(ans.Artifact.Local, base+"/artifacts/") || len(ans.Artifact.Local) != len(base+"/artifacts/")+32 {
		t.Fatalf("artifact put gave %d %+v", pr.StatusCode, ans)
	}
	resp, err = http.Get(ans.Artifact.Local)
	if err != nil {
		t.Fatal(err)
	}
	hostHTML, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(hostHTML, []byte(`id="trebi-host"`)) {
		t.Fatalf("the stable link gave %d %s", resp.StatusCode, hostHTML)
	}
	m := regexp.MustCompile(`"/a/[^"]+"`).FindString(string(hostHTML))
	if m == "" {
		t.Fatalf("the host page has no content link: %s", hostHTML)
	}
	resp, err = http.Get(base + strings.Trim(m, `"`))
	if err != nil {
		t.Fatal(err)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	frame, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(frame, []byte("<h1>Preview</h1>")) || !strings.Contains(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("the /a/ reply gave %d %q %s", resp.StatusCode, csp, frame)
	}
	resp, err = http.Get(base + "/artifacts/" + strings.Repeat("0", 32))
	if err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown token gave %v %v", resp, err)
	}
	resp.Body.Close()
	// A daemon with no group is its own home.
	resp, err = http.Get(base + "/v1/agent-accounts")
	if err != nil {
		t.Fatal(err)
	}
	var accounts agent.AgentAccountsPage
	json.NewDecoder(resp.Body).Decode(&accounts)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || accounts.Levels.WarnAt != 70 || accounts.Levels.HighAt != 90 {
		t.Fatalf("agent accounts gave %d %+v", resp.StatusCode, accounts)
	}
	resp, err = http.Get(base + "/v1/verify/settings?repo=o/r")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("verify settings gave %d", resp.StatusCode)
	}
	resp, err = http.Get(base + "/v1/worktrees?changed=1")
	if err != nil {
		t.Fatal(err)
	}
	var trees binding.WorktreesPage
	json.NewDecoder(resp.Body).Decode(&trees)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || trees.Worktrees == nil {
		t.Fatalf("worktrees gave %d %+v", resp.StatusCode, trees)
	}
}

type hintCount struct{ n int }

func (h *hintCount) Hint() { h.n++ }

func TestOrcaHintsFanOut(t *testing.T) {
	w := &hintCount{}
	var none *orca.PollGate
	orcaHints{w, none}.HintPane("t1:l1")
	if w.n != 1 {
		t.Fatalf("the watcher got %d hints", w.n)
	}
}

func TestHookHealth(t *testing.T) {
	ok := session.HarnessHooks{Name: "claude", Hooks: session.HooksInstalled}
	stale := session.HarnessHooks{Name: "claude", Hooks: session.HooksInstalled, Problem: session.HookStale}
	dead := session.HarnessHooks{Name: "codex", Hooks: session.HooksOutdated, Problem: session.HookExeMissing, Exe: "/gone/oversire"}
	none := session.HarnessHooks{Name: "codex", Hooks: session.HooksMissing}
	for want, st := range map[string][]session.HarnessHooks{
		"broken": {stale, dead},
		"stale":  {stale, none},
		"live":   {none, ok},
		"off":    {none, {Name: "claude", Hooks: session.HooksOutdated}},
	} {
		if got := hookHealth(st); got != want {
			t.Errorf("%+v: %s, want %s", st, got, want)
		}
	}
}

func TestKeepHooksOffWithHomeOverride(t *testing.T) {
	o, _ := testOptions(t, "")
	keep := func() func(context.Context) error {
		return newDaemon(cli.New(o).DaemonDeps()).keepHooks(sessionhooks.NewKeepingInstaller(o.Home, o.Exe, o.Paths))
	}
	if keep() != nil {
		t.Fatal("no home must give no task")
	}
	o.Home = t.TempDir()
	t.Setenv("OVERSIRE_RUNNER_HOME", "")
	t.Setenv("OVERSIRE_DAEMON_HOME", t.TempDir())
	if keep() != nil {
		t.Fatal("a home override must give no task")
	}
}

func TestKeepHooksRepairsAtStart(t *testing.T) {
	t.Setenv("OVERSIRE_DAEMON_HOME", "")
	t.Setenv("OVERSIRE_RUNNER_HOME", "")
	o, _ := testOptions(t, "")
	o.Home = t.TempDir()
	o.Exe = filepath.Join(t.TempDir(), "oversire")
	if err := os.WriteFile(o.Exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The hooks call a binary that is gone.
	if _, err := sessionhooks.NewKeepingInstaller(o.Home, "/gone/oversire", o.Paths).Install("claude"); err != nil {
		t.Fatal(err)
	}
	installer := sessionhooks.NewKeepingInstaller(o.Home, o.Exe, o.Paths)
	task := newDaemon(cli.New(o).DaemonDeps()).keepHooks(installer)
	if task == nil {
		t.Fatal("no task")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := task(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(o.Home, ".claude", "settings.json"))
	if err != nil || bytes.Contains(b, []byte("/gone/")) {
		t.Fatalf("%v %s", err, b)
	}
	if st := installer.Status()[0]; st.Name != "claude" || st.Hooks != session.HooksInstalled || st.Problem != "" {
		t.Fatalf("%+v", st)
	}
}

func TestClearOpenCodePaneIDs(t *testing.T) {
	data := t.TempDir()
	db, err := corestore.Open(t.Context(), filepath.Join(data, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()
	clock := func() time.Time { return now }
	kept := func() *session.Book {
		b := session.NewBook("mbp", nil, clock)
		if err := b.Keep(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		return b
	}
	book := kept()
	st := session.PhaseWorking
	book.Apply(session.Patch{ID: "A", Source: session.FromHook, At: now, Runtime: new(agent.RuntimeOrca),
		Harness: new("opencode"), HarnessSession: new("S1"), State: &st})
	book.Apply(session.Patch{ID: "B", Source: session.FromOrca, At: now, Runtime: new(agent.RuntimeOrca),
		Harness: new("opencode"), HarnessSession: new("S2"), State: &st})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := clearOpenCodePaneIDs(t.Context(), book, data, log); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "opencode-pane-ids.cleared")); err != nil {
		t.Fatal(err)
	}
	reload := kept()
	if s, _ := reload.Get("A"); s.HarnessSession != "" {
		t.Fatalf("A %+v", s)
	}
	if s, _ := reload.Get("B"); s.HarnessSession != "S2" {
		t.Fatalf("B %+v", s)
	}
	reload.Apply(session.Patch{ID: "C", Source: session.FromHook, At: now, Runtime: new(agent.RuntimeOrca),
		Harness: new("opencode"), HarnessSession: new("S3"), State: &st})
	if err := reload.Save(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if err := clearOpenCodePaneIDs(t.Context(), reload, data, log); err != nil {
		t.Fatal(err)
	}
	if s, _ := reload.Get("C"); s.HarnessSession != "S3" {
		t.Fatalf("the marker did not stop the second run: %+v", s)
	}
}

// OVERSIRE-1156: the bind hook of the pace registry maps each kind of entry to the patch of the ticket of its key.
func TestPaceBindMapsEachKind(t *testing.T) {
	at := time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)
	store := conduct.NewStore(fleettest.DB(t, t.TempDir()), t.TempDir())
	if err := store.Save(conduct.ConductRun{ID: "r-1", State: conduct.ConductRunning, Started: at, Updated: at, Log: []conduct.ConductLogLine{}, Tickets: []conduct.ConductWorker{
		{Key: "OVERSIRE-1", Blockers: []string{}, External: []string{}, Kind: conduct.ConductSubagent, State: conduct.WorkerStarting},
		{Key: "OVERSIRE-2", Blockers: []string{}, External: []string{}, Kind: conduct.ConductSubagent, State: conduct.WorkerStarting},
		{Key: "OVERSIRE-3", Blockers: []string{}, External: []string{}, Kind: conduct.ConductSession, State: conduct.WorkerWorking},
	}}); err != nil {
		t.Fatal(err)
	}
	p := paceBind{conduct.NewEngine(store, nil, nil, nil)}
	tickets := func() []conduct.ConductWorker {
		r, _ := p.e.Get("r-1")
		return r.Tickets
	}
	// A Claude subagent binds at its first pace check: starting becomes working, with its agent id and its conductor.
	p.bound(pace.Bound{Entry: pace.Entry{ID: "a1", Kind: pace.KindSubagent, Harness: "claude", Session: "s1", Parent: "s1", Agent: "a1", Key: "OVERSIRE-1"}})
	// An OpenCode child: the session of its env is its id.
	p.bound(pace.Bound{Entry: pace.Entry{ID: "ses_child", Kind: pace.KindSubagent, Harness: "opencode", Session: "ses_child", Key: "OVERSIRE-2"}})
	// A session entry only moves the state: a park gives the wake time.
	p.bound(pace.Bound{Entry: pace.Entry{ID: "os1", Kind: pace.KindSession, Harness: "claude", Session: "hs1", Book: "os1", Key: "OVERSIRE-3"}, Verdict: pace.PacePark, Until: &at})
	got := tickets()
	if w := got[0]; w.State != conduct.WorkerWorking || w.Kind != conduct.ConductSubagent || w.Session != "s1" || w.Subagent != "a1" {
		t.Fatalf("the Claude subagent: %+v", w)
	}
	if w := got[1]; w.State != conduct.WorkerWorking || w.Kind != conduct.ConductSubagent || w.Session != "" || w.Subagent != "ses_child" {
		t.Fatalf("the OpenCode child: %+v", w)
	}
	if w := got[2]; w.State != conduct.WorkerParked || w.Kind != conduct.ConductSession || w.Until == nil || !w.Until.Equal(at) || w.Subagent != "" {
		t.Fatalf("the session entry: %+v", w)
	}
	// A go wakes the parked worker. A key of no run changes nothing.
	p.bound(pace.Bound{Entry: pace.Entry{ID: "os1", Kind: pace.KindSession, Key: "OVERSIRE-3"}, Verdict: pace.PaceGo})
	p.bound(pace.Bound{Entry: pace.Entry{ID: "x", Kind: pace.KindSession, Key: "EPIC-4A44BD"}, Verdict: pace.PacePark, Until: &at})
	if w := tickets()[2]; w.State != conduct.WorkerWorking || w.Until != nil || len(tickets()) != 3 {
		t.Fatalf("after the go: %+v", w)
	}
}

// The pace gets the facts of the worker records and of the runs, and its escalation has the reason pace.
func TestPaceReadsWorkersAndRuns(t *testing.T) {
	db, err := corestore.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store, at := worker.NewStore(db), time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	records := paceRecords{store}
	if got, err := records.List(); err != nil || len(got) != 0 {
		t.Fatalf("no record: %+v, %v", got, err)
	}
	if err := store.Save(worker.Record{Session: "w1", Key: "work:OVERSIRE-1", Harness: "claude", State: worker.StateWorking, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	// The pace sees a write of the engine at once: they have one store.
	got, err := records.List()
	want := []pace.WorkerRecord{{Session: "w1", Harness: "claude", Item: "OVERSIRE-1", State: pace.WorkerWorking, UpdatedAt: at}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("records %+v, %v", got, err)
	}
	asks := &spyAsks{}
	if err := (paceWorkers{asks}).Escalate(context.Background(), "w1", "No work."); err != nil || asks.reason != worker.ReasonPace {
		t.Fatalf("escalation %q, %v", asks.reason, err)
	}
	runs := paceRuns{fakeRunbookRuns{
		"rb_1": {Item: session.ItemRef{Key: "OVERSIRE-5"}, Origin: runbook.RunOriginAutopilot},
		"rb_2": {Item: session.ItemRef{Key: "OVERSIRE-6"}},
	}}
	for id, want := range map[string]bool{"rb_1": true, "rb_2": false, "rb_3": false} {
		if key, ok := runs.AutopilotItem(id); ok != want || ok && key != "OVERSIRE-5" {
			t.Errorf("%s: %q %v", id, key, ok)
		}
	}
}

// A parked worker wakes after a restart, and the pace decides the same before and after it (OVERSIRE-1432).
func TestParkedWorkerWakesAfterARestart(t *testing.T) {
	const account, id = "opencode-9c4e7a1b3d5f2ad8", "w1"
	data, config := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 21, 9, 5, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	resets := now.Add(193 * time.Minute)
	accounts := &paceAccounts{}
	use := func(percent float64) {
		accounts.set(agent.AgentAccount{ID: account, Harness: "opencode", ReadAt: now, Source: agent.AgentSourceProbe,
			Limits: &agent.AgentLimits{Windows: []agent.AgentLimitWindow{{Key: "custom", Minutes: 300, UsedPercent: percent, ResetsAt: &resets}}}})
	}
	sessions := session.NewBook("mbp", nil, clock)
	sessions.Apply(session.Patch{ID: id, Source: session.FromWire, Runtime: new(agent.RuntimeOversire), Harness: new("claude"), Key: new("work:OVERSIRE-1"),
		State: new(session.PhaseWaiting), Reason: new(session.ReasonTurnEnd)})
	sessions.SetAccount(id, account)
	workers := &spyWaker{wakes: make(chan string, 1)}

	type daemon struct {
		book  *pace.Book
		waker *pace.Waker
		store *worker.Store
		stop  func()
	}
	start := func() daemon {
		t.Helper()
		dbs, err := openDataFiles(t.Context(), data, config, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		book := pace.NewBook(pace.BookOptions{Settings: pace.NewStore(dbs.core, clock), Accounts: accounts, DB: dbs.core, Clock: clock})
		store := worker.NewStore(dbs.core)
		reg := pace.NewRegistry(book, dbs.core, sessions, paceRecords{store}, nil, clock)
		waker := pace.NewWaker(book, reg, sessions, noPlan{}, nil, workers, nil, nil,
			func() session.AfterLimitSettings { return session.AfterLimitSettings{Cap: 3} }, clock)
		return daemon{book, waker, store, func() {
			ended, end := context.WithCancel(t.Context())
			end()
			if err := errors.Join(book.Run(ended), dbs.close()); err != nil { // the job of the book saves at its end
				t.Fatal(err)
			}
		}}
	}
	// run runs the waker of d until done is true.
	run := func(d daemon, done func() bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan error)
		go func() { ended <- d.waker.Run(ctx) }()
		for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the waker did not do the step")
			}
		}
		cancel()
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
	}

	before := start()
	if err := before.store.Save(worker.Record{Session: id, Key: "work:OVERSIRE-1", Harness: "claude", State: worker.StateWorking, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	use(80)
	before.book.Page("")
	run(before, func() bool { s, _ := sessions.Get(id); return s.State == session.PhaseLimited })
	// 32% is in the margin over the line: the account stays ahead only because it was ahead at 45%.
	for _, percent := range []float64{45, 32} {
		use(percent)
		before.book.Page("")
	}
	hold, held := before.book.Hold(account, pace.PaceWorkDelegated)
	if !held || hold.State != pace.PaceAhead {
		t.Fatalf("hold before the restart: %+v %v", hold, held)
	}
	before.stop()

	after := start()
	defer after.stop()
	if got, ok := after.book.Hold(account, pace.PaceWorkDelegated); !ok || !reflect.DeepEqual(got, hold) {
		t.Fatalf("hold after the restart: %+v, before %+v", got, hold)
	}
	use(20)
	after.book.Page("")
	var woke string
	run(after, func() bool {
		select {
		case woke = <-workers.wakes:
			return true
		default:
			return false
		}
	})
	if !strings.HasPrefix(woke, id+": continue: the pace is back. Ticket OVERSIRE-1.") {
		t.Fatalf("wake %q", woke)
	}
}

type paceAccounts struct {
	mu   sync.Mutex
	page agent.AgentAccountsPage
}

func (a *paceAccounts) set(account agent.AgentAccount) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.page.Accounts = []agent.AgentAccount{account}
}

func (a *paceAccounts) Page() agent.AgentAccountsPage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.page
}

func (a *paceAccounts) ReachAt(string, string, float64) *time.Time { return nil }

type noPlan struct{}

func (noPlan) PlanPace(string, time.Time, string) (session.DaemonSession, error) {
	return session.DaemonSession{}, nil
}
func (noPlan) Expect(string, string) {}

type spyWaker struct {
	pace.WorkerWaker
	wakes chan string
}

func (s *spyWaker) Wake(_ context.Context, ref, text string) error {
	s.wakes <- ref + ": " + text
	return nil
}

type spyAsks struct {
	workerAsks
	reason worker.EscalationReason
}

func (s *spyAsks) Escalate(_ context.Context, _, _ string, reason worker.EscalationReason) error {
	s.reason = reason
	return nil
}

type fakeRunbookRuns map[string]runbook.RunbookRun

func (f fakeRunbookRuns) Get(id string) (runbook.RunbookRun, bool) { run, ok := f[id]; return run, ok }

// A bind on the home is in the index, and calls the sender of the bindings page.
func TestFollowBindings(t *testing.T) {
	log := fleettest.Records(t, t.TempDir(), webserver.RecordShapes(), time.Now)
	x, sent := binding.NewIndex("mbp", nil), 0
	follow := followBindings(x, func() { sent++ })
	log.OnApply(func(ops []fleet.StoreOp, _ int) { follow(ops) })
	device := func() string { return "mbp" }
	b := binding.WorktreeBinding{Key: "P-1", Machine: "mbp", Root: "/w", Group: ".wt/p-1", Mode: binding.WorktreeOwn, Source: "create",
		UpdatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	if err := fleet.NewCollection[binding.WorktreeBinding](log, binding.CollectionWorktreeBindings, device).Put("P-1", b); err != nil {
		t.Fatal(err)
	}
	if _, ok := x.Get("P-1"); !ok || sent != 1 {
		t.Errorf("index %v, sends %d", ok, sent)
	}
	mark := work.ReadMark{ID: "P-1"}
	if err := fleet.NewCollection[work.ReadMark](log, work.CollectionReadMarks, device).Put("P-1", mark); err != nil || sent != 1 {
		t.Errorf("another collection: sends %d, %v", sent, err)
	}
}

func TestHubCredentialsKeepTheRoles(t *testing.T) {
	o, _ := testOptions(t, "")
	_ = o.Paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Name: "mbp", MaxSessions: 3})
	creds := hubCredentials{o.Paths, o.Secrets}
	if _, _, _, ok := creds.Load(context.Background()); ok {
		t.Fatal("an unpaired daemon has a credential")
	}
	if err := creds.Save(context.Background(), "https://hub", vendors.PairResult{Token: "t1", DeviceID: "DEV2", Role: "reporter"}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := o.Paths.LoadConfig()
	if cfg.Has(config.RoleRunner) || cfg.Name != "mbp" || cfg.MaxSessions != 3 || cfg.Device != "DEV2" || cfg.Hub != "https://hub" {
		t.Fatalf("config %#v", cfg)
	}
	hub, device, token, ok := creds.Load(context.Background())
	if !ok || hub != "https://hub" || device != "DEV2" || token != "t1" {
		t.Fatal(hub, device, token, ok)
	}
}
