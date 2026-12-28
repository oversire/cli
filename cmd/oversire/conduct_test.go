package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/conduct"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
	usagestore "github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
)

var conductT0 = time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)

// homeIs is a server.Homes: this machine is home.
type homeIs struct{}

func (homeIs) MirrorHome() (string, string, bool) { return "", "", true }
func (homeIs) Info() (string, string)             { return "g", "mbp" }
func (homeIs) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: "mbp"} }

// conductRunOf makes a run of the epic 4a44bd with three workers and a log of n lines.
func conductRunOf(id string, state conduct.ConductState, session string, n int) conduct.ConductRun {
	at := conductT0
	r := conduct.ConductRun{ID: id, Scope: conduct.ConductScope{Kind: conduct.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path, agent tabs and autopilot"},
		Machine: "mbp", Root: "/Users/fritz/Projects/oversire-workspace", Repos: []string{"oversire", "cli", "cloud"}, Branch: "epic-4a44bd", Worktree: "/Users/fritz/Projects/oversire-workspace/.wt/epic-4a44bd",
		Base: map[string]string{"oversire": "1600f40"}, Files: "/data/conduct-files/" + id, Slots: 4, Workers: conduct.ConductSubagent,
		Gates: conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}}, Conductor: conduct.ConductConductor{Session: session, Harness: "opencode", Model: "glm-5.4"},
		State: state, Started: at, Updated: at, Log: []conduct.ConductLogLine{},
		Tickets: []conduct.ConductWorker{
			{Key: "OVERSIRE-1068", Title: "Map canvas", Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{"oversire"}, Kind: conduct.ConductSubagent, State: conduct.WorkerWorking, Subagent: "ses_d69e0185", Started: &at},
			{Key: "OVERSIRE-1091", Title: "Queue map order", Parent: "OVERSIRE-1090", Blockers: []string{}, External: []string{}, Repos: []string{"oversire"}, Kind: conduct.ConductSubagent, State: conduct.WorkerParked, Subagent: "ses_d69e0201", Started: &at, Until: &at},
			{Key: "OVERSIRE-1098", Title: "Autopilot contract and events", Parent: "OVERSIRE-1097", Blockers: []string{"OVERSIRE-1091"}, External: []string{}, Repos: []string{"oversire", "cli", "cloud"}, Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
		}}
	for i := range n {
		r.Log = append(r.Log, conduct.ConductLogLine{At: at.Add(time.Duration(i) * time.Minute), Text: "line " + string(rune('a'+i)), ActorType: event.ActorSystem, Actor: "oversire"})
	}
	return r
}

// conductRoutes makes the conduct routes on a store with the runs, with an events store for the tokens. The
// daemon knows one agent, codex-general.
func conductRoutes(t *testing.T, runs ...conduct.ConductRun) (*usage.Events, []webserver.Route) {
	t.Helper()
	rows := usagetest.Open(t, time.Now)
	s := conduct.NewStore(fleettest.DB(t, t.TempDir()), t.TempDir())
	for _, r := range runs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	e := conduct.NewEngine(s, nil, nil, nil)
	routes := webserver.NewConductRoutes(e, conduct.NewStarter(e, "mbp"), webserver.NewForward(homeIs{}, http.DefaultClient), "mbp", rows.Usage().UsageSum).Routes()
	return rows, append(routes,
		webserver.Route{Pattern: "GET /v1/agents/{name}", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			webserver.WriteJSON(w, http.StatusOK, agent.AgentView{Def: agent.AgentDef{Name: r.PathValue("name"), CLI: "codex", Effort: "high", Account: "codex:glm"}})
		}},
	)
}

// conductDaemon runs a real daemon with the conduct routes and the runs. It points the config of c at the daemon
// and gives the store of the usage rows and the fake app.
func conductDaemon(t *testing.T, c *cli, runs ...conduct.ConductRun) (*usage.Events, *fakeApp) {
	t.Helper()
	rows, routes := conductRoutes(t, runs...)
	return rows, appDaemon(t, c, routes...)
}

// scopeJSON is the answer of epic.scope for the epic 4a44bd: two leaves, the second blocked by the first.
const scopeJSON = `{"kind":"epic","project":"OVERSIRE","epic":"4a44bd3c-1e9f-4c2a-9a7e-0b5c1d2e3f40","shortId":"4a44bd","item":"EPIC-7C21B1F0C2D4",
"title":"Critical path, agent tabs and autopilot","relations":{"loaded":3,"total":3,"failed":0},
"leaves":[{"key":"OVERSIRE-1068","title":"Map canvas","state":"open","status":"To Do","parent":"OVERSIRE-1064","blockers":[],"external":[],"unknown":[]},
{"key":"OVERSIRE-1072","title":"Queue map order","state":"open","status":"To Do","parent":"OVERSIRE-1070","blockers":["OVERSIRE-1068"],"external":[],"unknown":[]}],
"parents":[{"key":"OVERSIRE-1064","title":"Canvas"},{"key":"OVERSIRE-1070","title":"Queue map"}]}`

// scopeApp answers the app calls of the conduct commands: the scope, the Markdown of the tickets and of their
// parents, and item.start. starts keeps the keys that the CLI marked started.
func scopeApp(app *fakeApp, loaded, total int) *[]string {
	var starts []string
	app.answer = func(call appCall) coreapp.AppCallResult {
		var args struct{ Key string }
		_ = json.Unmarshal(call.Args, &args)
		switch call.Action {
		case "epic.scope":
			return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "Critical path: 2 leaf tickets.", Data: json.RawMessage(strings.Replace(scopeJSON, `"loaded":3,"total":3`, fmt.Sprintf(`"loaded":%d,"total":%d`, loaded, total), 1))}
		case "item.markdown":
			md := "# " + args.Key + "\n\n### Changes\n\n#### cli/conduct/kit.go\n- A change in cli.\n"
			if args.Key == "OVERSIRE-1068" {
				md = "# OVERSIRE-1068 Map canvas\n\n### Changes\n\n#### oversire/Sources/OverSireApp/canvas.swift\n- Draw the map.\n"
			}
			if args.Key == "OVERSIRE-1064" {
				md = "# OVERSIRE-1064 Canvas\n\n## Overview\n\nThe canvas.\n\n---\n\n## Technical plan\n\n### Context\n\nMaps.\n\n### Changes\n\n- x\n"
			}
			return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: args.Key, Data: json.RawMessage(fmt.Sprintf(`{"markdown":%q}`, md))}
		case "item.start":
			starts = append(starts, args.Key)
			return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: args.Key + " started."}
		}
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "ok."}
	}
	return &starts
}

// opencodeChild is the env of a subagent of an OpenCode conductor.
func opencodeChild(k string) string {
	if k == "OPENCODE_SESSION_ID" {
		return "ses_child"
	}
	return ""
}

func fold(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestConductStatusPrintsTheRun(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	conductDaemon(t, c, conductRunOf("r-4a44bd", conduct.ConductRunning, "ses_1", 12), conductRunOf("r-old", conduct.ConductDone, "ses_0", 0))
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"conduct", "status"}); err != nil {
		t.Fatal(err)
	}
	want := fold(`r-4a44bd epic 4a44bd "Critical path, agent tabs and autopilot" · running
  scope    3 leaf tickets in 3 parents · oversire, cli, cloud
  branch   epic-4a44bd from main in each repo
  workers  subagents of the conductor · slots 4
  gates    1 localized · 2 after merges that touch merged files · 3 impacted tests of all suites, then merge to main
  conductor opencode glm-5.4 ses_1
  machine  mbp · /Users/fritz/Projects/oversire-workspace
TICKET STATE KIND SESSION STARTED UNTIL TOKENS TITLE
OVERSIRE-1068 working subagent ses_d69e0185 12-21 20:10 - - Map canvas
OVERSIRE-1091 parked subagent ses_d69e0201 12-21 20:10 12-21 20:10 - Queue map order
OVERSIRE-1098 open subagent - - - - Autopilot contract and events
Log
12-21 20:12 line c
12-21 20:13 line d
12-21 20:14 line e
12-21 20:15 line f
12-21 20:16 line g
12-21 20:17 line h
12-21 20:18 line i
12-21 20:19 line j
12-21 20:20 line k
12-21 20:21 line l`)
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	// A run id shows a run that ended, and --json prints the run.
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "status", "r-old", "--json"}); err != nil {
		t.Fatal(err)
	}
	var r conduct.ConductRun
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.ID != "r-old" || r.State != conduct.ConductDone {
		t.Fatalf("%v %s", err, out)
	}
	if err := c.dispatch(ctx, []string{"conduct", "status", "r-nope"}); err == nil || err.Error() != "There is no run r-nope." {
		t.Fatalf("%v", err)
	}
}

func TestConductStatusShowsTheTokens(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	rows, _ := conductDaemon(t, c, conductRunOf("r-4a44bd", conduct.ConductRunning, "ses_1", 0))
	// The conductor ses_1, the subagent of OVERSIRE-1068 and the subagent of OVERSIRE-1091. A row before the start is out.
	usage := func(id, sub string, min int, in, out int64) usagestore.TokenUsage {
		return usagestore.TokenUsage{ID: "opencode:" + id, At: conductT0.Add(time.Duration(min) * time.Minute), Machine: "mbp", Harness: "opencode", Model: "glm-5.4",
			Session: "ses_1", Subagent: sub, Tokens: usagestore.TokenCounts{Input: in, Output: out}}
	}
	if _, err := rows.Usage().AppendUsage(context.Background(), []usagestore.TokenUsage{
		usage("m0", "", -60, 9_000_000, 0), usage("m1", "", 60, 1_000_000, 100_000),
		usage("c1", "ses_d69e0185", 60, 500_000, 50_000), usage("c2", "ses_d69e0201", 60, 250_000, 25_000),
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"conduct", "status"}); err != nil {
		t.Fatal(err)
	}
	want := fold(`r-4a44bd epic 4a44bd "Critical path, agent tabs and autopilot" · running
  scope    3 leaf tickets in 3 parents · oversire, cli, cloud
  branch   epic-4a44bd from main in each repo
  workers  subagents of the conductor · slots 4
  tokens   1.9M in + out, 57% conductor
  gates    1 localized · 2 after merges that touch merged files · 3 impacted tests of all suites, then merge to main
  conductor opencode glm-5.4 ses_1
  machine  mbp · /Users/fritz/Projects/oversire-workspace
TICKET STATE KIND SESSION STARTED UNTIL TOKENS TITLE
OVERSIRE-1068 working subagent ses_d69e0185 12-21 20:10 - 550K Map canvas
OVERSIRE-1091 parked subagent ses_d69e0201 12-21 20:10 12-21 20:10 275K Queue map order
OVERSIRE-1098 open subagent - - - - Autopilot contract and events`)
	if got := fold(out.String()); !strings.HasPrefix(got, want) {
		t.Fatalf("got\n%s", out)
	}
	// --json has the six kinds of each count.
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "status", "--json"}); err != nil {
		t.Fatal(err)
	}
	var r conduct.ConductRun
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Tokens == nil || r.Tokens.Input != 1_750_000 || r.Tokens.Output != 175_000 ||
		r.Tickets[0].Tokens == nil || r.Tickets[0].Tokens.Output != 50_000 || r.Tickets[2].Tokens != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestConductStatusPicksTheRunOfTheSession(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	conductDaemon(t, c, conductRunOf("r-a", conduct.ConductRunning, "ses_a", 0), conductRunOf("r-b", conduct.ConductRunning, "ses_b", 0))
	ctx := context.Background()
	// The conductor session finds its own run among many.
	c.getenv = func(k string) string {
		if k == "OPENCODE_SESSION_ID" {
			return "ses_b"
		}
		return ""
	}
	if err := c.dispatch(ctx, []string{"conduct", "status", "--json"}); err != nil {
		t.Fatal(err)
	}
	var r conduct.ConductRun
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.ID != "r-b" {
		t.Fatalf("%v %s", err, out)
	}
	// A subagent of the conductor has its own session id. With many open runs, the command asks for the run.
	// The subagent is the actor of the pause.
	c.getenv = opencodeChild
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "pause"}); exitCode(err) != 2 || err.Error() != "Give the run: r-a, r-b." {
		t.Fatalf("%v", err)
	}
	if err := c.dispatch(ctx, []string{"conduct", "pause", "r-b"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "r-b is paused. Paused by opencode/ses_child." {
		t.Fatalf("%q", got)
	}
	// The conductor of r-a finds its run. A paused run is open, so r-b is still a candidate.
	c.getenv = func(k string) string {
		if k == "OPENCODE_SESSION_ID" {
			return "ses_a"
		}
		return ""
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "status", "--json"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.ID != "r-a" {
		t.Fatalf("%v %s", err, out)
	}
}

func TestConductStatusListsManyRuns(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	conductDaemon(t, c, conductRunOf("r-a", conduct.ConductRunning, "ses_a", 0), conductRunOf("r-b", conduct.ConductPaused, "ses_b", 0), conductRunOf("r-done", conduct.ConductDone, "ses_c", 0))
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"conduct", "status"}); err != nil {
		t.Fatal(err)
	}
	want := fold(`2 open runs.
RUN SCOPE STATE WORKERS UPDATED
r-a epic 4a44bd "Critical path, agent tabs and autopilot" running 2 of 4 slots 12-21 20:10
r-b epic 4a44bd "Critical path, agent tabs and autopilot" paused 2 of 4 slots 12-21 20:10`)
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "status", "--json"}); err != nil {
		t.Fatal(err)
	}
	var runs []conduct.ConductRun
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil || len(runs) != 2 {
		t.Fatalf("%v %s", err, out)
	}
	// No open run: the command says so.
	c2, _, _ := testCLI(t, "")
	conductDaemon(t, c2, conductRunOf("r-done", conduct.ConductDone, "ses_c", 0))
	for _, args := range [][]string{{"conduct", "status"}, {"conduct", "stop"}} {
		if err := c2.dispatch(ctx, args); exitCode(err) != 2 || err.Error() != "No run is open." {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestConductPauseResumeStopCallTheirRoutes(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	conductDaemon(t, c, conductRunOf("r-4a44bd", conduct.ConductRunning, "ses_1", 0))
	ctx := context.Background()
	d, _ := c.agentClient()
	stored := func() conduct.ConductRun {
		var r conduct.ConductRun
		if err := d.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape("r-4a44bd"), nil, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	// A subagent of the conductor runs the commands: its name is the actor of the lines.
	c.getenv = opencodeChild
	for _, step := range []struct{ verb, line, kind string }{
		{"pause", "r-4a44bd is paused. Paused by opencode/ses_child.", "conduct.paused"},
		{"resume", "r-4a44bd is running.", "conduct.resumed"},
		{"stop", "r-4a44bd is stopped. Stopped by opencode/ses_child.", "conduct.finished"},
	} {
		out.Reset()
		if err := c.dispatch(ctx, []string{"conduct", step.verb}); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(out.String()); got != step.line {
			t.Fatalf("%s: %q", step.verb, got)
		}
		r := stored()
		if l := r.Log[len(r.Log)-1]; l.Kind != step.kind || l.ActorType != event.ActorAgent || l.Actor != "opencode/ses_child" {
			t.Fatalf("%s: %+v", step.verb, l)
		}
	}
	// A refusal of the daemon exits with 1.
	if err := c.dispatch(ctx, []string{"conduct", "pause", "r-4a44bd"}); err == nil || err.Error() != "The run is stopped." {
		t.Fatalf("%v", err)
	}
	if err := c.dispatch(ctx, []string{"conduct", "stop", "r-nope"}); err == nil || err.Error() != "There is no run r-nope." {
		t.Fatalf("%v", err)
	}
	// No daemon: exit 3.
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.dispatch(ctx, []string{"conduct", "status"}); exitCode(err) != 3 || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
}

func TestConductUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{"conduct"}, {"conduct", "nope"}, {"conduct", "status", "r-a", "r-b"}, {"conduct", "pause", "r-a", "--json"},
		{"conduct", "stop", "r-a", "r-b"}, {"conduct", "resume", "-x"}, {"conduct", "status", "--nope"}, {"conduct", "merge"}, {"conduct", "merge", "a", "b"},
		{"conduct", "merge", "OVERSIRE-1", "--nope"}, {"conduct", "finish", "x"}, {"conduct", "finish", "--run"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d (%v)", args, exitCode(err), err)
		}
	}
	for _, sub := range []string{"status", "pause", "resume", "stop", "start", "next", "bind", "merge", "finish"} {
		if !usageHas("conduct", sub) {
			t.Errorf("the usage does not name conduct %s", sub)
		}
	}
}

// fakeRoot makes a workspace root with a folder for each repo. With git, each is a real repo on main, with an
// origin remote that no command calls. The global git config of the test is a new file with only the identity
// of the commits, so the merges can commit.
func fakeRoot(t *testing.T, git bool, repos ...string) string {
	t.Helper()
	if git {
		cfg := filepath.Join(t.TempDir(), "gitconfig")
		if err := os.WriteFile(cfg, []byte("[user]\n\tname = t\n\temail = t@x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_CONFIG_GLOBAL", cfg)
		t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	}
	root := t.TempDir()
	for _, repo := range repos {
		if err := os.MkdirAll(filepath.Join(root, repo, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		if git {
			for _, args := range [][]string{
				{"init", "-q", "-b", "main", filepath.Join(root, repo)},
				{"-C", filepath.Join(root, repo), "-c", "user.name=t", "-c", "user.email=t@x", "commit", "-q", "--allow-empty", "-m", "first"},
				{"-C", filepath.Join(root, repo), "remote", "add", "origin", "https://github.com/oversire/" + repo + ".git"},
			} {
				if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
					t.Fatalf("git %q: %v: %s", args, err, out)
				}
			}
		}
	}
	return root
}

// storedRun reads the run that the daemon keeps.
func storedRun(ctx context.Context, t *testing.T, c *cli, id string) conduct.ConductRun {
	t.Helper()
	d, err := c.agentClient()
	if err != nil {
		t.Fatal(err)
	}
	var r conduct.ConductRun
	if err := d.call(ctx, http.MethodGet, "/v1/runs/"+id, nil, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestConductStartDryRunPrintsThePlan(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, app := conductDaemon(t, c)
	scopeApp(app, 3, 3)
	c.wd = fakeRoot(t, false, "cli", "oversire")
	ctx := context.Background()
	// The plan comes from the daemon: the CLI and the app show the same lines. Nothing is made and nothing is saved.
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--slots", "2", "--finish", "stop"}); err != nil {
		t.Fatal(err)
	}
	want := fold(`Run r-4a44bd · epic 4a44bd "Critical path, agent tabs and autopilot"
  scope    2 leaf tickets in 2 parents · cli, oversire
  branch   epic-4a44bd from main in each repo
  workers  subagents of the conductor · slots 2 (pace allows 2 starts now)
  gates    1 localized · 2 after merges that touch merged files · 3 impacted tests of all suites, then stop for you
  pace     no account: the conductor session has no account, so the pace holds nothing
  forecast none before 3 merged tickets`)
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(c.wd, ".wt")); err == nil {
		t.Fatal("a dry run made the run worktree")
	}
	// With no set folder, the root of the run is the working folder, as a full path.
	root := c.wd
	c.wd = ""
	t.Chdir(root)
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json"}); err != nil {
		t.Fatal(err)
	}
	var here conduct.ConductPreview
	if err := json.Unmarshal(out.Bytes(), &here); err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.EvalSymlinks(here.Run.Root)
	if want, _ := filepath.EvalSymlinks(root); !filepath.IsAbs(here.Run.Root) || got != want {
		t.Fatalf("root %q, want %q", here.Run.Root, root)
	}
	c.wd = root
	// The scope was read with the epic, and the Markdown of each leaf gave its repos.
	if call := app.calls[0]; call.Action != "epic.scope" || string(call.Args) != `{"epic":"4a44bd"}` {
		t.Fatalf("%s %s", call.Action, call.Args)
	}
	// --json prints the preview, with the choices of the body.
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json", "--finish-check", "cli:go test ./..."}); err != nil {
		t.Fatal(err)
	}
	var p conduct.ConductPreview
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || p.Run.ID != "r-4a44bd" || p.Run.Slots != 4 || len(p.Run.Gates.Extra) != 1 || p.Run.Gates.Extra[0] != "cli:go test ./..." ||
		!reflect.DeepEqual(p.Run.Repos, []string{"cli", "oversire"}) || p.Run.Tickets[0].Repos[0] != "oversire" || p.Allowed != 4 || len(p.Lines) != 7 {
		t.Fatalf("%v %s", err, out)
	}
	// A problem of the start shows in the plan, and the command exits with 1.
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "none.", Data: json.RawMessage(`{"kind":"epic","project":"OVERSIRE","relations":{"loaded":0,"total":0,"failed":0},"leaves":[]}`)}
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run"}); exitCode(err) != 1 || !strings.Contains(out.String(), "  problem  The scope has no leaf ticket.") {
		t.Fatalf("exit %d: %v\n%s", exitCode(err), err, out)
	}
}

func TestConductStartRefusesAPartialScope(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, app := conductDaemon(t, c)
	scopeApp(app, 2, 3)
	c.wd = fakeRoot(t, false, "cli")
	// Relations that did not load can change the order: the start waits for a complete scope.
	err := c.dispatch(context.Background(), []string{"conduct", "start", "4a44bd"})
	if exitCode(err) != 1 || err.Error() != "Relations 2 of 3 loaded: try again." || len(app.calls) != 1 || out.String() != "" {
		t.Fatalf("exit %d: %v (%d app calls)", exitCode(err), err, len(app.calls))
	}
	// A parent item is read by its key.
	scopeApp(app, 3, 3)
	if err := c.dispatch(context.Background(), []string{"conduct", "start", "oversire-1097", "--dry-run"}); err != nil || string(app.calls[1].Args) != `{"key":"OVERSIRE-1097"}` {
		t.Fatalf("%v %s", err, app.calls[1].Args)
	}
}

func TestConductStartUsesTheBookIDOfTheSession(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, app := conductDaemon(t, c)
	scopeApp(app, 3, 3)
	c.wd = fakeRoot(t, false, "cli")
	ctx := context.Background()
	harness, model, defined := "opencode", "glm-5.4", "opencode:glm"
	appBook.Apply(session.Patch{ID: "cli:ses_child", Harness: &harness, Model: &model, DefinedAccount: &defined})
	appBook.Apply(session.Patch{ID: "ses_1", Harness: &harness, Model: &model})
	// A subagent of an OpenCode conductor has the id of its own session: the book id is "cli:" and that id. The
	// harness, the model and the account of the conductor come from that session in the book.
	c.getenv = opencodeChild
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json"}); err != nil {
		t.Fatal(err)
	}
	var p conduct.ConductPreview
	_ = json.Unmarshal(out.Bytes(), &p)
	if p.Run.Conductor.Session != "cli:ses_child" || p.Run.Conductor.Harness != "opencode" || p.Run.Conductor.Model != "glm-5.4" || p.Run.Conductor.Account != "opencode:glm" {
		t.Fatalf("%+v", p.Run.Conductor)
	}
	// In an Orca pane the pane key is the book id. A session that the book does not have gives its harness from the env.
	c.getenv = func(k string) string {
		if k == "ORCA_PANE_KEY" {
			return "pane-7"
		}
		return ""
	}
	out.Reset()
	p = conduct.ConductPreview{}
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json"}); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(out.Bytes(), &p)
	if p.Run.Conductor.Session != "pane-7" || p.Run.Conductor.Model != "" || p.Run.Conductor.Harness != "" {
		t.Fatalf("%+v", p.Run.Conductor)
	}
	// OVERSIRE_SESSION comes first. The flags win over the session; a session with no account gives none.
	c.getenv = func(k string) string {
		if k == "OVERSIRE_SESSION" {
			return "ses_1"
		}
		return ""
	}
	out.Reset()
	p = conduct.ConductPreview{}
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json", "--conductor", "claude:opus"}); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(out.Bytes(), &p)
	if p.Run.Conductor.Session != "ses_1" || p.Run.Conductor.Harness != "claude" || p.Run.Conductor.Model != "opus" || p.Run.Conductor.Account != "" {
		t.Fatalf("%+v", p.Run.Conductor)
	}
}

func TestConductStartRefusesAnotherConductor(t *testing.T) {
	c, _, _ := testCLI(t, "")
	_, app := conductDaemon(t, c)
	scopeApp(app, 3, 3)
	c.wd = fakeRoot(t, false, "cli")
	ctx := context.Background()
	c.getenv = opencodeChild // an OpenCode session runs the command
	const no = "This command makes this session the conductor. To start a conductor on another machine or harness, use --launch."
	for _, args := range [][]string{{"conduct", "start", "4a44bd", "--conductor", "claude"}, {"conduct", "start", "4a44bd", "--machine", "other-mac"}} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 || err.Error() != no {
			t.Errorf("%v: exit %d %v", args, exitCode(err), err)
		}
	}
	// A dry run shows the plan of any conductor.
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--conductor", "claude", "--machine", "other-mac", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	// --launch sends the choices to the actions of the daemon. They have the machine only when the flag gives it.
	for _, tc := range []struct {
		args         []string
		action, want string
	}{
		{[]string{"4a44bd", "--launch", "--conductor", "claude", "--machine", "other-mac", "--repos", "cli,cloud", "--slots", "2"}, "conduct.start",
			`{"epic":"4a44bd","conductor":"claude","machine":"other-mac","repos":["cli","cloud"],"slots":2,"workers":"subagent","agent":"","gateMerge":"touched","finish":"merge","finishCheck":null,"workerMachines":null}`},
		{[]string{"oversire-12", "--launch", "--dry-run"}, "conduct.preview",
			`{"key":"OVERSIRE-12","conductor":"","slots":4,"workers":"subagent","agent":"","gateMerge":"touched","finish":"merge","finishCheck":null,"workerMachines":null}`},
	} {
		app.calls = nil
		if err := c.dispatch(ctx, append([]string{"conduct", "start"}, tc.args...)); err != nil {
			t.Fatal(err)
		}
		var got, want map[string]any
		if len(app.calls) != 1 || app.calls[0].Action != tc.action || json.Unmarshal(app.calls[0].Args, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil ||
			!reflect.DeepEqual(got, want) {
			t.Fatalf("%v: %+v", tc.args, app.calls)
		}
	}
	for _, args := range [][]string{{"conduct", "start"}, {"conduct", "start", "4a44bd", "OVERSIRE-1"}, {"conduct", "start", "4a44bd", "--workers", "session"},
		{"conduct", "start", "4a44bd", "--nope"}} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d %v", args, exitCode(err), err)
		}
	}
}

func TestConductStartMakesTheBranchAndPostsTheRun(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, app := conductDaemon(t, c)
	starts := scopeApp(app, 3, 3)
	ctx := context.Background()
	c.wd = fakeRoot(t, true, "cli", "oversire")
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--slots", "2"}); err != nil {
		t.Fatal(err)
	}
	// The run branch is in each repo of the run, from main, in the run worktree.
	run := filepath.Join(c.wd, ".wt", "epic-4a44bd")
	for _, repo := range []string{"cli", "oversire"} {
		if b, err := exec.Command("git", "-C", filepath.Join(run, repo), "branch", "--show-current").Output(); err != nil || strings.TrimSpace(string(b)) != "epic-4a44bd" {
			t.Fatalf("%s: %q %v", repo, b, err)
		}
	}
	r := storedRun(ctx, t, c, "r-4a44bd")
	if r.Machine != c.machine() || r.Root != c.wd || r.Worktree != run || len(r.Base) != 2 || r.Branch != "epic-4a44bd" || r.Slots != 2 ||
		!reflect.DeepEqual(r.Repos, []string{"cli", "oversire"}) || r.Files == "" || r.Conductor.Session != "" || r.Conductor.Harness != "" {
		t.Fatalf("%+v", r)
	}
	// The tickets are open, in plan order, with the repos of their spec and the blockers of the scope.
	if t0, t1 := r.Tickets[0], r.Tickets[1]; len(r.Tickets) != 2 || t0.State != conduct.WorkerOpen || t0.Repos[0] != "oversire" || t1.Repos[0] != "cli" ||
		!reflect.DeepEqual(t1.Blockers, []string{"OVERSIRE-1068"}) || t0.Parent != "OVERSIRE-1064" || t0.Kind != conduct.ConductSubagent {
		t.Fatalf("%+v %+v", t0, t1)
	}
	// The start marks nothing in the tracker, and prints the run.
	if len(*starts) != 0 || !strings.HasPrefix(fold(out.String()), fold(`r-4a44bd epic 4a44bd "Critical path, agent tabs and autopilot" · running
  scope    2 leaf tickets in 2 parents · cli, oversire
  branch   epic-4a44bd from main in each repo
  workers  subagents of the conductor · slots 2`)) || !strings.Contains(fold(out.String()), "OVERSIRE-1072 open subagent") {
		t.Fatalf("%s", out)
	}
	// A second start is a conflict of the daemon: a refusal exits with 1.
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd"}); exitCode(err) != 1 || !strings.Contains(err.Error(), "is open for this scope") {
		t.Fatalf("exit %d %v", exitCode(err), err)
	}
	// A session worker names its agent: the account of the agent is that of the workers.
	c2, out2, _ := testCLI(t, "")
	_, app2 := conductDaemon(t, c2)
	scopeApp(app2, 3, 3)
	c2.wd = fakeRoot(t, false, "cli")
	if err := c2.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json", "--workers", "session", "--agent", "codex-general"}); err != nil {
		t.Fatal(err)
	}
	var p conduct.ConductPreview
	_ = json.Unmarshal(out2.Bytes(), &p)
	if p.Run.Workers != conduct.ConductSession || p.Run.Agent != "codex-general" || p.Run.AgentAccount != "codex:glm" || p.Run.Tickets[0].Kind != conduct.ConductSession {
		t.Fatalf("%+v", p.Run)
	}
}

// nextRun makes a run of three tickets on a real git root: OVERSIRE-1070 and OVERSIRE-1071 are ready, and
// OVERSIRE-1072 waits for OVERSIRE-1070. The run branch is in each repo.
func nextRun(t *testing.T, c *cli) (conduct.ConductRun, string) {
	t.Helper()
	root := fakeRoot(t, true, "cli", "oversire")
	run := filepath.Join(root, ".wt", "epic-4a44bd")
	if base, err := conduct.NewKit(proc.Local{}, verify.NewGit()).Branch(context.Background(), root, "epic-4a44bd", []string{"cli", "oversire"}); err != nil || len(base) != 2 {
		t.Fatalf("the run worktree: %v", err)
	}
	at := conductT0
	files := t.TempDir()
	r := conduct.ConductRun{ID: "r-4a44bd", Scope: epicScopeOf(), Machine: c.machine(), Root: root, Repos: []string{"cli", "oversire"}, Branch: "epic-4a44bd", Worktree: run,
		Base: map[string]string{}, Files: files, Slots: 4, Workers: conduct.ConductSubagent, Gates: conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}},
		Conductor: conduct.ConductConductor{Session: "ses_1", Harness: "opencode"}, State: conduct.ConductRunning, Started: at, Updated: at, Log: []conduct.ConductLogLine{},
		Tickets: []conduct.ConductWorker{
			{Key: "OVERSIRE-1070", Title: "Queue map", Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{"cli"}, Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
			{Key: "OVERSIRE-1071", Title: "Queue map order", Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{}, Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
			{Key: "OVERSIRE-1072", Title: "Queue map filter", Parent: "OVERSIRE-1064", Blockers: []string{"OVERSIRE-1070"}, External: []string{}, Repos: []string{"cli"}, Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
		}}
	c.wd = root
	return r, files
}

func epicScopeOf() conduct.ConductScope {
	return conduct.ConductScope{Kind: conduct.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path"}
}

func TestConductNextMakesTheGroupAndThePrompt(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r, files := nextRun(t, c)
	_, app := conductDaemon(t, c, r)
	starts := scopeApp(app, 3, 3)
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"conduct", "next"}); err != nil {
		t.Fatal(err)
	}
	// The two ready tickets start: each has a group from the run branch and a prompt file. The third waits.
	prompt := filepath.Join(files, "prompts", "OVERSIRE-1070.md")
	want := fold(`start    OVERSIRE-1070 · ` + prompt + `
start    OVERSIRE-1071 · ` + filepath.Join(files, "prompts", "OVERSIRE-1071.md") + `
2 of 4 slots in use · the pace allows 2 new starts now · 1 wait on a blocker`)
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	// The prompt names the spec files, the worktrees and the links of the group. The spec and the Overview and the
	// Context of the parent are files of the run folder.
	b, err := os.ReadFile(prompt)
	if err != nil {
		t.Fatal(err)
	}
	spec, parent := filepath.Join(files, "specs", "OVERSIRE-1070.md"), filepath.Join(files, "specs", "OVERSIRE-1064.md")
	for _, want := range []string{
		"You are a worker of the conductor run r-4a44bd (epic-4a44bd). You do one ticket: OVERSIRE-1070.",
		"The spec is `" + spec + "`.", "The parent spec of OVERSIRE-1064 is `" + parent + "`: it holds the signatures of the shared types.",
		"Your group: `" + filepath.Join(r.Root, ".wt", "oversire-1070") + "`. Worktrees on branch `oversire-1070` from `epic-4a44bd`:\n- `cli` in `" + filepath.Join(r.Root, ".wt", "oversire-1070", "cli") + "`\n",
		"Symlinks, read-only: `oversire` -> `" + filepath.FromSlash("../epic-4a44bd/oversire") + "`. Never edit through a symlink.",
		"Write `" + filepath.Join(files, "reports", "OVERSIRE-1070.json") + "` as JSON",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the prompt has no %q:\n%s", want, b)
		}
	}
	if sb, err := os.ReadFile(spec); err != nil || !strings.HasPrefix(string(sb), "# OVERSIRE-1070\n\n### Changes") || !strings.Contains(string(sb), "#### cli/conduct/kit.go") {
		t.Fatalf("the spec file: %v\n%s", err, sb)
	}
	if pb, err := os.ReadFile(parent); err != nil || string(pb) != "## Overview\n\nThe canvas.\n\n### Context\n\nMaps." {
		t.Fatalf("the parent spec file: %v\n%s", err, pb)
	}
	group := filepath.Join(r.Root, ".wt", "oversire-1070")
	if b, err := exec.Command("git", "-C", filepath.Join(group, "cli"), "branch", "--show-current").Output(); err != nil || strings.TrimSpace(string(b)) != "oversire-1070" {
		t.Fatalf("the worktree of cli is on %q %v", b, err)
	}
	if target, err := os.Readlink(filepath.Join(group, "oversire")); err != nil || target != filepath.Join("..", "epic-4a44bd", "oversire") {
		t.Fatalf("oversire links to %q %v", target, err)
	}
	// A ticket that names no repo gets the worktrees of all the repos of the run.
	if _, err := os.Stat(filepath.Join(r.Root, ".wt", "oversire-1071", "oversire", ".git")); err != nil {
		t.Fatalf("the group of OVERSIRE-1071 has no worktree of oversire: %v", err)
	}
	// The tracker marks the two tickets started. The run keeps the claims.
	if !reflect.DeepEqual(*starts, []string{"OVERSIRE-1070", "OVERSIRE-1071"}) {
		t.Fatalf("%q", *starts)
	}
	if got := storedRun(ctx, t, c, "r-4a44bd"); got.Tickets[0].State != conduct.WorkerStarting || got.Tickets[2].State != conduct.WorkerOpen {
		t.Fatalf("%+v", got.Tickets)
	}
}

func TestConductNextJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r, files := nextRun(t, c)
	_, app := conductDaemon(t, c, r)
	scopeApp(app, 3, 3)
	answer := app.answer
	// The scope read says that a blocker outside the run opened on OVERSIRE-1071: that ticket waits now.
	app.answer = func(call appCall) coreapp.AppCallResult {
		if call.Action == "epic.scope" {
			return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "1 leaf ticket, 1 with a blocker.", Data: json.RawMessage(
				`{"kind":"epic","project":"OVERSIRE","relations":{"loaded":1,"total":1,"failed":0},"leaves":[{"key":"OVERSIRE-1071","title":"Queue map order",` +
					`"state":"open","status":"To Do","parent":"OVERSIRE-1064","blockers":[],"external":["OVERSIRE-1040"],"unknown":[]}]}`)}
		}
		return answer(call)
	}
	c.getenv = func(k string) string {
		if k == "OVERSIRE_SESSION" {
			return "ses_conductor"
		}
		return ""
	}
	if err := c.dispatch(context.Background(), []string{"conduct", "next", "--json", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	var next conduct.ConductNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || len(next.Start) != 1 || next.Start[0].Key != "OVERSIRE-1070" ||
		next.Start[0].Prompt != filepath.Join(files, "prompts", "OVERSIRE-1070.md") || next.Waits != 2 || next.Running != 1 || next.Allowed != 4 || next.Slots != 4 {
		t.Fatalf("%v %s", err, out)
	}
	// The outside blocker is in the record, and the conductor session of the next call did not replace the bound one.
	stored := storedRun(context.Background(), t, c, "r-4a44bd")
	if !reflect.DeepEqual(stored.Tickets[1].External, []string{"OVERSIRE-1040"}) || stored.Conductor.Session != "ses_1" {
		t.Fatalf("%+v %s", stored.Tickets[1], stored.Conductor.Session)
	}
}

func TestConductNextRefusesAnotherMachine(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r, _ := nextRun(t, c)
	r.Machine = "other-mac"
	conductDaemon(t, c, r)
	// Git runs on the machine of the conductor.
	err := c.dispatch(context.Background(), []string{"conduct", "next"})
	if exitCode(err) != 2 || err.Error() != "The run r-4a44bd is on other-mac. Run the command on that machine." || out.String() != "" {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	// An unknown run, a no app, and a usage error.
	if err := c.dispatch(context.Background(), []string{"conduct", "next", "--run", "r-nope"}); exitCode(err) != 1 || err.Error() != "There is no run r-nope." {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	for _, args := range [][]string{{"conduct", "next", "x"}, {"conduct", "next", "--nope"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d %v", args, exitCode(err), err)
		}
	}
}

func TestConductNextReleasesAFailedGroup(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r, files := nextRun(t, c)
	// The run branch is not in the repos: the group cannot fork from it.
	r.Branch = "epic-missing"
	_, app := conductDaemon(t, c, r)
	starts := scopeApp(app, 3, 3)
	var errOut strings.Builder
	c.errOut = &errOut
	if err := c.dispatch(context.Background(), []string{"conduct", "next", "--json"}); err != nil {
		t.Fatal(err)
	}
	// The failed starts are in the answer with the reason, and the tickets are open again with the reason in their note.
	// A released ticket holds no slot.
	var next conduct.ConductNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || len(next.Start) != 2 || next.Running != 0 || len(next.Held) != 0 {
		t.Fatalf("%v %s", err, out)
	}
	for _, item := range next.Start {
		if item.Prompt != "" || !strings.HasPrefix(item.Note, "The start of "+item.Key+" failed, and the ticket is open again: git worktree add: fatal:") {
			t.Fatalf("%+v", item)
		}
	}
	if stored := storedRun(context.Background(), t, c, "r-4a44bd"); stored.Tickets[0].State != conduct.WorkerOpen || stored.Tickets[1].State != conduct.WorkerOpen ||
		!strings.Contains(stored.Tickets[0].Note, "is open again") {
		t.Fatalf("%+v %+v", stored.Tickets[0], stored.Tickets[1])
	}
	if _, err := os.Stat(filepath.Join(files, "prompts")); err == nil || len(*starts) != 0 {
		t.Fatalf("a failed start wrote a prompt or marked the tracker: %v %q", err, *starts)
	}
	// The text names the released tickets.
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"conduct", "next", "--json"}); err != nil {
		t.Fatal(err)
	}
	if next2 := json.Unmarshal(out.Bytes(), &next); next2 != nil || len(next.Start) != 2 || len(next.Held) != 0 {
		t.Fatalf("%v %s", next2, out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"conduct", "next"}); err != nil {
		t.Fatal(err)
	}
	if got := fold(out.String()); !strings.HasPrefix(got, "released OVERSIRE-1070 · The start of OVERSIRE-1070 failed, and the ticket is open again: ") ||
		!strings.Contains(got, "released OVERSIRE-1071 · ") || !strings.HasSuffix(got, "0 of 4 slots in use · the pace allows 4 new starts now · 1 wait on a blocker") {
		t.Fatalf("got\n%s", out)
	}
}

func TestConductBindCallsItsRoute(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r, _ := nextRun(t, c)
	r.Tickets[0].State, r.Tickets[0].Group, r.Tickets[0].Branch = conduct.WorkerStarting, "/w/.wt/oversire-1070", "oversire-1070"
	at := conductT0
	r.Tickets[0].Started = &at
	conductDaemon(t, c, r)
	ctx := context.Background()
	// The conductor binds the subagent that it spawned, then parks it until a time, then wakes it.
	for _, step := range []struct {
		args []string
		line string
	}{
		{[]string{"conduct", "bind", "oversire-1070", "--subagent", "child-1", "--state", "working"}, "OVERSIRE-1070 is working."},
		{[]string{"conduct", "bind", "OVERSIRE-1070", "--state", "parked", "--until", "2026-12-22T00:23:00Z", "--note", "at the reserve"}, "OVERSIRE-1070 is parked."},
		{[]string{"conduct", "bind", "OVERSIRE-1070", "--state", "working"}, "OVERSIRE-1070 is working."},
	} {
		out.Reset()
		if err := c.dispatch(ctx, step.args); err != nil || strings.TrimSpace(out.String()) != step.line {
			t.Fatalf("%v: %v %q", step.args, err, out)
		}
	}
	w := storedRun(ctx, t, c, "r-4a44bd").Tickets[0]
	if w.Subagent != "child-1" || w.Until != nil || w.Note != "at the reserve" || w.Group != "/w/.wt/oversire-1070" {
		t.Fatalf("%+v", w)
	}
	// A session worker binds the session that runs the command: the book id of the env.
	c.getenv = opencodeChild
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "bind", "OVERSIRE-1071", "--run", "r-4a44bd"}); err != nil || out.String() != "OVERSIRE-1071 is open.\n" {
		t.Fatalf("%v %q", err, out)
	}
	if w := storedRun(ctx, t, c, "r-4a44bd").Tickets[1]; w.Session != "cli:ses_child" || w.State != conduct.WorkerOpen || w.Subagent != "" {
		t.Fatalf("%+v", w)
	}
	// A move that the run refuses exits with 1, and a bad flag with 2.
	if err := c.dispatch(ctx, []string{"conduct", "bind", "OVERSIRE-1071", "--state", "parked"}); exitCode(err) != 1 || !strings.Contains(err.Error(), "cannot become parked") {
		t.Fatalf("exit %d %v", exitCode(err), err)
	}
	if err := c.dispatch(ctx, []string{"conduct", "bind", "OVERSIRE-9", "--state", "working"}); exitCode(err) != 1 || err.Error() != "The run r-4a44bd has no ticket OVERSIRE-9." {
		t.Fatalf("exit %d %v", exitCode(err), err)
	}
	for _, args := range [][]string{{"conduct", "bind"}, {"conduct", "bind", "OVERSIRE-1071", "--state", "merged"}, {"conduct", "bind", "OVERSIRE-1071", "--until", "tomorrow"}} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d %v", args, exitCode(err), err)
		}
	}
}

// TestConductPlaybookCommand: `oversire conduct playbook` prints the playbook of the harness, the caller's by default.
// It needs no daemon.
func TestConductPlaybookCommand(t *testing.T) {
	c, out, run := testCLI(t, "")
	closedPort(t, c)
	var errOut strings.Builder
	c.errOut = &errOut
	c.getenv = opencodeChild
	ctx := context.Background()
	for _, step := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"# Conductor playbook (oversire dev)", "Harness: opencode.", "Workers: subagents of this session.", "`subagent` tool", "conductor of this run."}},
		{[]string{"--harness", "claude", "--run", "r-4a44bd"}, []string{"Harness: claude.", "Agent tool", "conductor of run r-4a44bd.", "`oversire conduct next --json --run r-4a44bd`"}},
		{[]string{"--harness", "bogus"}, []string{"Harness: bogus.", "Workers: oversire worker sessions.", "oversire worker start"}},
	} {
		out.Reset()
		if err := c.dispatch(ctx, append([]string{"conduct", "playbook"}, step.args...)); err != nil {
			t.Fatalf("%v: %v", step.args, err)
		}
		for _, want := range step.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%v: no %q in\n%s", step.args, want, out)
			}
		}
	}
	// A harness with no steps of its own gets a hint on stderr, once by default.
	if errOut.String() != "Give --harness claude|codex|opencode|opencode2 for the steps of that harness.\n" {
		t.Fatalf("stderr %q", errOut.String())
	}
	// A person in a plain terminal has no harness: the playbook names it unknown.
	c.getenv = func(string) string { return "" }
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "playbook"}); err != nil || !strings.Contains(out.String(), "Harness: unknown.") {
		t.Fatalf("%v\n%s", err, out)
	}
	// An unknown flag and an argument are usage errors. Nothing ran a process.
	for _, args := range [][]string{{"conduct", "playbook", "--nope"}, {"conduct", "playbook", "x"}} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d %v", args, exitCode(err), err)
		}
	}
	if len(run.calls) != 0 {
		t.Fatalf("the command ran %v", run.calls)
	}
}

// TestPlaybookCommandsExist fails when the playbook or the worker prompt names an oversire command that the CLI
// does not have.
func TestPlaybookCommandsExist(t *testing.T) {
	files := oversireCommands(conduct.Texts())
	if len(files) != 2 {
		t.Fatalf("the texts are %v", files)
	}
	for p, names := range files {
		if len(names) < 3 {
			t.Errorf("%s names only %d commands", p, len(names))
		}
		for _, name := range names {
			cmd, sub, _ := strings.Cut(name, " ")
			if !usageHas(cmd, sub) {
				t.Errorf("%s names %q, which is not in the usage", p, name)
			}
		}
	}
}

// gitCommitFile writes a file in dir and commits it.
func gitCommitFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "add", ".")
	gitOut(t, dir, "commit", "-q", "-m", "add "+name)
}

// gateFake is the Verify route and the test-map route of the daemon, for the gates of a run. It keeps each
// request. fail says which requests fail. With cached, Verify answers that the pass of the same input is cached.
type gateFake struct {
	mu     sync.Mutex
	maps   map[string]checks.TestMap // owner/name to the map of the repo
	repos  map[string]checks.VerifyRepoSettings
	fail   func(checks.VerifyRequest) bool
	cached bool
	posted []checks.VerifyRequest
	runs   map[string]checks.VerifyRun
}

// newGateFake gives the fake with an active test map for the two repos of the run: go in cli, SwiftPM in oversire.
func newGateFake() *gateFake {
	return &gateFake{maps: map[string]checks.TestMap{
		"oversire/cli":      {Repo: "oversire/cli", State: checks.TestMapActive, Suites: []checks.TestMapSuite{{ID: "go:.", Kind: checks.TestMapGo, Root: "."}}},
		"oversire/oversire": {Repo: "oversire/oversire", State: checks.TestMapActive, Suites: []checks.TestMapSuite{{ID: "swiftpm:.", Kind: checks.TestMapSwiftPM, Root: "."}}},
	}, runs: map[string]checks.VerifyRun{}}
}

func (g *gateFake) routes() []webserver.Route {
	return []webserver.Route{
		{Pattern: "GET /v1/test-maps", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			var page checks.TestMapsPage
			if m, ok := g.maps[r.URL.Query().Get("repo")]; ok {
				page.Maps = []checks.TestMapView{{TestMap: m}}
			}
			webserver.WriteJSON(w, http.StatusOK, page)
		}},
		{Pattern: "GET /v1/verify/settings", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			webserver.WriteJSON(w, http.StatusOK, g.repos[r.URL.Query().Get("repo")])
		}},
		{Pattern: "POST /v1/verify/runs", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			var req checks.VerifyRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			g.mu.Lock()
			defer g.mu.Unlock()
			g.posted = append(g.posted, req)
			// Each run has two test units.
			run := checks.VerifyRun{ID: fmt.Sprintf("vr_%d", len(g.posted)), State: checks.VerifyPassed, Machine: "mbp", Full: req.Full,
				Selection: &checks.VerifySelection{Units: []checks.UnitState{{Name: "TestA", State: checks.UnitPassed}, {Name: "TestB", State: checks.UnitPassed}}}}
			answer := checks.VerifyRan
			if g.cached {
				run.State, answer = checks.VerifyPassed, checks.VerifyCached
			}
			if g.fail != nil && g.fail(req) {
				run.State, run.FailedTests, run.Selection.Units[1].State = checks.VerifyFailed, []string{"TestB"}, checks.UnitFailed
			}
			g.runs[run.ID] = run
			webserver.WriteJSON(w, http.StatusOK, checks.VerifyRunAnswer{Run: run, Answer: answer, Waiter: "w1"})
		}},
		{Pattern: "GET /v1/verify/runs/{id}", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			webserver.WriteJSON(w, http.StatusOK, g.runs[r.PathValue("id")])
		}},
	}
}

// requests gives the requests that the gates posted to Verify.
func (g *gateFake) requests() []checks.VerifyRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.posted)
}

// mergeRun makes a run of the epic 4a44bd on a real git root, with two tickets that reported: the group of each
// is there, and its branch holds one commit in cli. Both have the parent OVERSIRE-1064. The folder of the run
// files has one UI shot of the first ticket. It sets the working folder of c and gives the run.
func mergeRun(t *testing.T, c *cli, gates conduct.ConductGates) conduct.ConductRun {
	t.Helper()
	ctx := context.Background()
	root := fakeRoot(t, true, "cli", "oversire")
	kit := conduct.NewKit(proc.Local{}, verify.NewGit())
	r := conduct.ConductRun{ID: "r-4a44bd", Scope: epicScopeOf(), Machine: c.machine(), Root: root, Repos: []string{"cli", "oversire"}, Branch: "epic-4a44bd",
		Worktree: filepath.Join(root, ".wt", "epic-4a44bd"), Files: t.TempDir(), Slots: 4, Workers: conduct.ConductSubagent, Gates: gates,
		Conductor: conduct.ConductConductor{Session: "ses_1", Harness: "opencode"}, State: conduct.ConductRunning, Started: conductT0, Updated: conductT0, Log: []conduct.ConductLogLine{}}
	var err error
	if r.Base, err = kit.Branch(ctx, root, r.Branch, r.Repos); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{"OVERSIRE-1070", "OVERSIRE-1071"} {
		w := conduct.ConductWorker{Key: key, Title: "Ticket " + key, Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{"cli"},
			Kind: conduct.ConductSubagent, State: conduct.WorkerReported, Branch: strings.ToLower(key),
			Report: &conduct.ConductReport{Verdict: "done", Commits: map[string]string{"cli": "0fb933f"}, Tests: []conduct.ConductTest{{Cmd: "go test ./conduct/", Passed: 5}},
				Differs: []conduct.ConductDiffer{}, Open: []string{}}}
		if _, err := kit.Group(ctx, r, w); err != nil {
			t.Fatal(err)
		}
		gitCommitFile(t, filepath.Join(root, ".wt", w.Branch, "cli"), fmt.Sprintf("conduct/t%d.go", i), "package conduct\n")
		r.Tickets = append(r.Tickets, w)
	}
	if err := os.MkdirAll(filepath.Join(r.Files, "shots", "OVERSIRE-1070"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.Files, "shots", "OVERSIRE-1070", "p1.png"), []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A file of the folder that is not an image is no shot.
	if err := os.WriteFile(filepath.Join(r.Files, "shots", "OVERSIRE-1070", ".DS_Store"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.wd = root
	return r
}

// appCalls gives the calls that the app got.
func appCalls(app *fakeApp) []appCall {
	app.mu.Lock()
	defer app.mu.Unlock()
	return slices.Clone(app.calls)
}

// appArgs gives the arguments of a call.
func appArgs(t *testing.T, call appCall) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(call.Args, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// logKinds gives the kind of each line of the log of a run, and "" for a line with no kind.
func logKinds(r conduct.ConductRun) string {
	kinds := make([]string, len(r.Log))
	for i, l := range r.Log {
		kinds[i] = l.Kind
	}
	return strings.Join(kinds, ",")
}

// branchIsGone tells that repo has no such branch.
func branchIsGone(repo, branch string) bool {
	_, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output()
	return err != nil
}

// gateDaemon runs the daemon on the routes of the run routes and the fake Verify and test-map routes of a gate
// (gateFake). The app answers the calls of the conduct commands, as scopeApp does.
func gateDaemon(t *testing.T, c *cli, runs ...conduct.ConductRun) (*fakeApp, *gateFake) {
	t.Helper()
	g := newGateFake()
	_, routes := conductRoutes(t, runs...)
	app := appDaemon(t, c, append(routes, g.routes()...)...)
	scopeApp(app, 3, 3)
	return app, g
}

func TestConductMergeSkipsGate2WhenTreesDoNotCombine(t *testing.T) {
	// With the mode touched, gate 2 runs only when the run branch moved since the fork of the branch. With the
	// mode each it runs after each merge, and with the mode off never.
	for _, mode := range []struct {
		gate  conduct.ConductMergeGate
		gates int
	}{
		{conduct.MergeGateTouched, 0}, {conduct.MergeGateEach, 1}, {conduct.MergeGateOff, 0},
	} {
		c, out, _ := testCLI(t, "")
		r := mergeRun(t, c, conduct.ConductGates{Merge: mode.gate, Finish: conduct.FinishMerge, Extra: []string{}})
		_, g := gateDaemon(t, c, r)
		dir, cli := filepath.Join(r.Worktree, "cli"), filepath.Join(r.Root, "cli")
		// The group of the worker goes with its branch at the merge: read the tip of the branch before.
		tip := gitOut(t, cli, "rev-parse", "oversire-1070")
		if err := c.dispatch(context.Background(), []string{"conduct", "merge", "oversire-1070", "--run", "r-4a44bd"}); err != nil {
			t.Fatal(err)
		}
		sha, gate := short(gitOut(t, dir, "rev-parse", "HEAD")), "skipped · the run branch did not move since the fork of oversire-1070"
		switch mode.gate {
		case conduct.MergeGateOff:
			gate = "skipped · off"
		case conduct.MergeGateEach:
			gate = "cli · go test ./... · passed (2 tests)"
		}
		want := fold(fmt.Sprintf(`merged   cli %s
gate 2   %s
tracker  comment posted · 1 of 1 shots attached · OVERSIRE-1070 Done · group removed`, sha, gate))
		if got := fold(out.String()); got != want {
			t.Fatalf("mode %s: got\n%s", mode.gate, out)
		}
		// The merge commit has the worker branch as its second parent: no fast forward.
		parents := strings.Fields(gitOut(t, dir, "rev-list", "--parents", "-n", "1", "HEAD"))
		if len(parents) != 3 || parents[2] != tip || !strings.HasPrefix(parents[0], sha) {
			t.Fatalf("the merge commit is %q", parents)
		}
		if posted := g.requests(); len(posted) != mode.gates {
			t.Fatalf("mode %s: %d Verify requests", mode.gate, len(posted))
		} else if len(posted) == 1 {
			// The suite runs in the run worktree with the whole env of the conductor, but no session id of an agent.
			p := posted[0]
			if !reflect.DeepEqual(p.Argv, []string{"go", "test", "./..."}) || p.Dir != dir || p.Full || p.Env["PATH"] == "" || len(p.Env) != len(conduct.GateEnv(os.Environ())) ||
				slices.ContainsFunc([]string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "OPENCODE_SESSION_ID"}, func(k string) bool { _, ok := p.Env[k]; return ok }) {
				t.Fatalf("%+v", p)
			}
		}
	}
}

func TestConductMergeMergesCommentsAndRemovesTheGroup(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r := mergeRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}})
	app, g := gateDaemon(t, c, r)
	ctx := context.Background()
	cli := filepath.Join(r.Root, "cli")
	var shas []string
	for _, key := range []string{"oversire-1070", "oversire-1071"} {
		out.Reset()
		if err := c.dispatch(ctx, []string{"conduct", "merge", key, "--run", "r-4a44bd"}); err != nil {
			t.Fatal(err)
		}
		shas = append(shas, gitOut(t, filepath.Join(r.Worktree, "cli"), "rev-parse", "HEAD"))
	}
	// The second merge combines two trees: gate 2 ran the go suite of cli on the run worktree.
	if got := out.String(); !strings.Contains(got, "gate 2   cli · go test ./... · passed (2 tests)\n") || len(g.requests()) != 1 {
		t.Fatalf("got\n%s (%d requests)", out, len(g.requests()))
	}
	// The run branch has two merge commits. The groups and the branches of the workers are gone.
	if got := gitOut(t, cli, "rev-list", "--merges", "--count", "main..epic-4a44bd"); got != "2" {
		t.Fatalf("%s merge commits on the run branch", got)
	}
	for _, key := range []string{"oversire-1070", "oversire-1071"} {
		if _, err := os.Stat(filepath.Join(r.Root, ".wt", key)); !os.IsNotExist(err) {
			t.Fatalf("the group %s stays: %v", key, err)
		}
		if !branchIsGone(cli, key) {
			t.Fatalf("the branch %s stays", key)
		}
	}
	// The record: both tickets merged, the second with gate 2 and its tree.
	stored := storedRun(ctx, t, c, r.ID)
	a, b := stored.Tickets[0], stored.Tickets[1]
	if stored.State != conduct.ConductRunning || a.State != conduct.WorkerMerged || a.Merged == nil || a.Merge.Gate != nil || a.Merge.Commits["cli"] != shas[0] ||
		b.State != conduct.WorkerMerged || b.Merge == nil || b.Merge.Gate == nil || b.Merge.Gate.State != "passed" || len(b.Merge.Gate.Runs) != 1 ||
		b.Merge.Gate.Runs[0].Verify != "vr_1" || b.Merge.Gate.Trees["cli"] == "" || b.Merge.Commits["cli"] != shas[1] {
		t.Fatalf("%+v\n%+v", a, b)
	}
	if k := logKinds(stored); k != "conduct.merged,conduct.merged" || stored.Log[0].Key != "OVERSIRE-1070" || stored.Log[1].Key != "OVERSIRE-1071" ||
		stored.Log[0].ActorType != event.ActorHuman {
		t.Fatalf("%s %+v", k, stored.Log)
	}
	// The tracker got a comment with the commits and gate 1, the shot of the ticket, and Done.
	calls := appCalls(app)
	actions := make([]string, len(calls))
	for i, call := range calls {
		actions[i] = call.Action
	}
	if !slices.Equal(actions, []string{"item.comment", "item.attach", "item.setStatus", "item.comment", "item.setStatus", "item.setStatus"}) {
		t.Fatalf("%q", actions)
	}
	comment := appArgs(t, calls[0])
	if body, _ := comment["body"].(string); comment["key"] != "OVERSIRE-1070" || !strings.HasPrefix(body, "Merged into `epic-4a44bd`: cli "+shas[0]+".\n") ||
		!strings.Contains(body, "**Gate 1** (the worker)\n\n- `go test ./conduct/`: 5 passed\n") {
		t.Fatalf("%s", body)
	}
	if attach := appArgs(t, calls[1]); attach["key"] != "OVERSIRE-1070" || attach["name"] != "p1.png" || attach["data"] != base64.StdEncoding.EncodeToString([]byte("png")) {
		t.Fatalf("%v", attach)
	}
	if status := appArgs(t, calls[2]); status["key"] != "OVERSIRE-1070" || status["status"] != "done" {
		t.Fatalf("%v", status)
	}
	if parent := appArgs(t, calls[5]); parent["key"] != "OVERSIRE-1064" || parent["status"] != "done" {
		t.Fatalf("%v", parent)
	}
	// A merge again refuses: the ticket is merged.
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "merge", "OVERSIRE-1070", "--run", "r-4a44bd"}); exitCode(err) != 1 ||
		err.Error() != "The ticket OVERSIRE-1070 is merged. Only a ticket that reported done merges." || out.String() != "" {
		t.Fatalf("exit %d: %v %q", exitCode(err), err, out)
	}
}

func TestConductMergeClosesTheParentAfterItsLastChild(t *testing.T) {
	c, _, _ := testCLI(t, "")
	r := mergeRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateOff, Finish: conduct.FinishMerge, Extra: []string{}})
	app, _ := gateDaemon(t, c, r)
	ctx, parent := context.Background(), 0
	for _, key := range []string{"oversire-1070", "oversire-1071"} {
		if err := c.dispatch(ctx, []string{"conduct", "merge", key, "--run", "r-4a44bd"}); err != nil {
			t.Fatal(err)
		}
		// The parent closes after its last ticket of the run, not before.
		parent = 0
		for _, call := range appCalls(app) {
			if call.Action == "item.setStatus" && appArgs(t, call)["key"] == "OVERSIRE-1064" {
				parent++
			}
		}
		if key == "oversire-1070" && parent != 0 || key == "oversire-1071" && parent != 1 {
			t.Fatalf("%s: the parent got %d status calls", key, parent)
		}
	}
}

func TestConductMergeExits4OnConflict(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r := mergeRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}})
	// The run branch moves the file of the first worker after its fork.
	dir := filepath.Join(r.Worktree, "cli")
	gitCommitFile(t, dir, "conduct/t0.go", "package main\n")
	app, g := gateDaemon(t, c, r)
	ctx := context.Background()
	err := c.dispatch(ctx, []string{"conduct", "merge", "oversire-1070", "--run", "r-4a44bd"})
	if exitCode(err) != 4 || err.Error() != "" {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	if want := fold(fmt.Sprintf("conflict cli · conduct/t0.go Resolve the files in %s, then run the command again.", dir)); fold(out.String()) != want {
		t.Fatalf("got\n%s", out)
	}
	// The ticket stays reported with its merge in conflict, and the merge stays open. The tracker heard nothing.
	stored := storedRun(ctx, t, c, r.ID)
	if w := stored.Tickets[0]; stored.State != conduct.ConductRunning || w.State != conduct.WorkerReported || w.Merge == nil || w.Merge.State != "conflict" ||
		!reflect.DeepEqual(w.Merge.Conflicts, []string{"conduct/t0.go"}) {
		t.Fatalf("%+v", w)
	}
	if l := stored.Log[len(stored.Log)-1]; logKinds(stored) != "" || l.Text != "OVERSIRE-1070: merge conflict in conduct/t0.go. Fix the run worktree, then merge OVERSIRE-1070 again." ||
		l.ActorType != event.ActorHuman || gitOut(t, dir, "rev-parse", "-q", "--verify", "MERGE_HEAD") == "" || app.count() != 0 || len(g.requests()) != 0 {
		t.Fatalf("%+v %d app calls", l, app.count())
	}
	// A person resolves the file. The command again commits the merge and runs gate 2 on the files of the run
	// branch since the fork from main.
	if err := os.WriteFile(filepath.Join(dir, "conduct/t0.go"), []byte("package conduct\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "add", "conduct/t0.go")
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "merge", "oversire-1070", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	want := fold(fmt.Sprintf(`merged   cli %s
gate 2   cli · go test ./... · passed (2 tests)
tracker  comment posted · 1 of 1 shots attached · OVERSIRE-1070 Done · group removed`, short(gitOut(t, dir, "rev-parse", "HEAD"))))
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	if stored := storedRun(ctx, t, c, r.ID); stored.Tickets[0].State != conduct.WorkerMerged || len(g.requests()) != 1 {
		t.Fatalf("%+v %d requests", stored.Tickets[0], len(g.requests()))
	}
}

func TestConductMergeExits5OnAFailedGate(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r := mergeRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateEach, Finish: conduct.FinishMerge, Extra: []string{}})
	app, g := gateDaemon(t, c, r)
	g.fail = func(checks.VerifyRequest) bool { return true }
	ctx := context.Background()
	dir := filepath.Join(r.Worktree, "cli")
	err := c.dispatch(ctx, []string{"conduct", "merge", "oversire-1070", "--run", "r-4a44bd"})
	if exitCode(err) != 5 || err.Error() != "" {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
	merge := gitOut(t, dir, "rev-parse", "HEAD")
	want := fold(fmt.Sprintf(`merged   cli %s
gate 2   cli · go test ./... · failed (1 failed) · oversire verify show vr_1 --log
The run is paused: gate 2 failed after OVERSIRE-1070. Fix the run branch, then run the command again.`, short(merge)))
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	// The merge commit stays on the run branch and on the ticket. The ticket stays reported, the run is paused,
	// and the tracker heard nothing.
	stored := storedRun(ctx, t, c, r.ID)
	if w := stored.Tickets[0]; stored.State != conduct.ConductPaused || stored.Reason != "Gate 2 failed after OVERSIRE-1070. Fix the run branch, then merge OVERSIRE-1070 again." ||
		w.State != conduct.WorkerReported || w.Merged != nil || w.Merge == nil || w.Merge.State != "gateFailed" || w.Merge.Commits["cli"] != gitOut(t, dir, "rev-parse", "HEAD") ||
		w.Merge.Gate.State != "failed" || w.Merge.Gate.Runs[0].Failed != 1 {
		t.Fatalf("%s %s %+v", stored.State, stored.Reason, w)
	}
	if l := stored.Log[len(stored.Log)-1]; l.Kind != "conduct.paused" || l.Key != "OVERSIRE-1070" || l.Text != stored.Reason || app.count() != 0 ||
		gitOut(t, filepath.Join(r.Root, "cli"), "rev-list", "--merges", "--count", "main..epic-4a44bd") != "1" {
		t.Fatalf("%+v %d app calls", l, app.count())
	}
	if _, err := os.Stat(filepath.Join(r.Root, ".wt", "oversire-1070")); err != nil {
		t.Fatalf("the group is gone: %v", err)
	}
	// The fix lands on the run branch. The command again merges nothing new: the record and the comment keep
	// the merge commit. The suite of the failed gate runs, and the run goes on.
	g.fail = nil
	gitCommitFile(t, dir, "conduct/fix.go", "package conduct\n")
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "merge", "oversire-1070", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	want = fold(fmt.Sprintf(`merged   cli %s
gate 2   cli · go test ./... · passed (2 tests)
tracker  comment posted · 1 of 1 shots attached · OVERSIRE-1070 Done · group removed`, short(merge)))
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	if stored := storedRun(ctx, t, c, r.ID); stored.State != conduct.ConductRunning || stored.Reason != "" || stored.Tickets[0].State != conduct.WorkerMerged || stored.Tickets[0].Merge.Commits["cli"] != merge ||
		logKinds(stored) != "conduct.paused,conduct.merged,conduct.resumed" {
		t.Fatalf("%s %s %s", stored.State, stored.Reason, logKinds(stored))
	}
	if posted := g.requests(); len(posted) != 2 || !reflect.DeepEqual(posted[0].Argv, posted[1].Argv) || posted[0].Dir != posted[1].Dir {
		t.Fatalf("%+v", posted)
	}
}

// finishRun makes a run whose two tickets merged, for the finish.
func finishRun(t *testing.T, c *cli, gates conduct.ConductGates) conduct.ConductRun {
	t.Helper()
	r := mergeRun(t, c, gates)
	for i := range r.Tickets {
		r.Tickets[i].State = conduct.WorkerMerged
	}
	return r
}

func TestConductFinishMergesMainFirst(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{"cli:echo selftest"}})
	// Main moves in cli after the fork of the run.
	gitCommitFile(t, filepath.Join(r.Root, "cli"), "main.go", "package main\n")
	app, g := gateDaemon(t, c, r)
	if err := c.dispatch(context.Background(), []string{"conduct", "finish", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	cli, over := filepath.Join(r.Root, "cli"), filepath.Join(r.Root, "oversire")
	want := fold(fmt.Sprintf(`main     into epic-4a44bd in cli (%s)
gate 3   cli · go test ./... · passed (2 tests)
gate 3   oversire · swift test · passed (2 tests)
gate 3   cli · sh -c echo selftest · passed (2 tests)
merged   epic-4a44bd → main in cli, oversire (local, not pushed)`, short(gitOut(t, filepath.Join(r.Worktree, "cli"), "rev-parse", "HEAD"))))
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	// Verify got the three runs in the run worktree. No repo needs a full pass, so earlier passes count.
	posted := g.requests()
	if len(posted) != 3 || posted[0].Full || posted[1].Full || posted[2].Full || posted[0].Dir != filepath.Join(r.Worktree, "cli") ||
		posted[1].Dir != filepath.Join(r.Worktree, "oversire") || !reflect.DeepEqual(posted[2].Argv, []string{"sh", "-c", "echo selftest"}) {
		t.Fatalf("%+v", posted)
	}
	// main holds the run branch in cli, with one merge commit whose second parent is the run branch. The run
	// branch of oversire did not move: main stays where it is. The run worktrees stay on the run branch.
	main, wt := cli, filepath.Join(r.Worktree, "cli")
	if parents := strings.Fields(gitOut(t, main, "rev-list", "--parents", "-n", "1", "main")); len(parents) != 3 || parents[2] != gitOut(t, wt, "rev-parse", "HEAD") ||
		gitOut(t, main, "rev-list", "--merges", "--count", "epic-4a44bd..main") != "1" || gitOut(t, wt, "branch", "--show-current") != "epic-4a44bd" {
		t.Fatalf("the merge on main is %q", parents)
	}
	if gitOut(t, over, "rev-parse", "main") != gitOut(t, filepath.Join(r.Worktree, "oversire"), "rev-parse", "HEAD") ||
		gitOut(t, over, "rev-list", "--merges", "--count", "epic-4a44bd..main") != "0" {
		t.Fatal("main of oversire moved")
	}
	// The record: done, with gate 3 and the merges to main.
	stored := storedRun(context.Background(), t, c, r.ID)
	if f := stored.Finish; stored.State != conduct.ConductDone || stored.Ended == nil || f == nil || f.Gate.Gate != 3 || len(f.Gate.Runs) != 3 || len(f.Gate.Trees) != 2 ||
		f.Main["cli"] != gitOut(t, cli, "rev-parse", "main") || f.Main["oversire"] != gitOut(t, over, "rev-parse", "main") || f.Stopped {
		t.Fatalf("%s %+v", stored.State, f)
	}
	if l := stored.Log[len(stored.Log)-1]; logKinds(stored) != ",conduct.finished" || stored.Log[0].Text != "Gate 3 starts." ||
		l.Text != "Run done: epic-4a44bd merged to main in cli, oversire (local, not pushed)." {
		t.Fatalf("%+v", stored.Log)
	}
	// The epic closes in the tracker.
	if calls := appCalls(app); len(calls) != 1 || calls[0].Action != "epic.close" || string(calls[0].Args) != `{"epic":"4a44bd"}` {
		t.Fatalf("%+v", calls)
	}
	// A finish again refuses: the run is done.
	if err := c.dispatch(context.Background(), []string{"conduct", "finish", "--run", "r-4a44bd"}); exitCode(err) != 1 || err.Error() != "The run is done." {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
}

// The app refuses to close an epic that is done already: that is not a failure.
func TestConductFinishNotesAFailedClose(t *testing.T) {
	for _, tc := range []struct{ name, state, stderr string }{
		{"the epic is done", "done", ""},
		{"the epic has open items", "active", "The tracker did not close %s: 1 item is open.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := testCLI(t, "")
			errOut := &bytes.Buffer{}
			c.errOut = errOut
			r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}})
			app, _ := gateDaemon(t, c, r)
			app.answer = func(call appCall) coreapp.AppCallResult {
				if call.Action == "epic.show" {
					return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "ok.", Data: json.RawMessage(fmt.Sprintf(`{"state":%q}`, tc.state))}
				}
				return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallNotAllowed, Summary: "1 item is open."}
			}
			if err := c.dispatch(context.Background(), []string{"conduct", "finish", "--run", "r-4a44bd"}); err != nil {
				t.Fatal(err)
			}
			want := tc.stderr
			if want != "" {
				want = fmt.Sprintf(want, r.Scope.Item)
			}
			if got := errOut.String(); got != want {
				t.Fatalf("stderr %q, want %q", got, want)
			}
		})
	}
}

func TestConductFinishStopsForTheUser(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishStop, Extra: []string{}})
	app, g := gateDaemon(t, c, r)
	ctx := context.Background()
	// The setting stop: gate 3 runs, and the run waits for the user. Nothing merges to main.
	cli, before := filepath.Join(r.Root, "cli"), gitOut(t, filepath.Join(r.Root, "cli"), "rev-parse", "main")
	if err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasSuffix(got, "gate 3   passed · the run waits for you: oversire conduct finish r-4a44bd --merge\n") || app.count() != 0 {
		t.Fatalf("got\n%s", out)
	}
	if stored := storedRun(ctx, t, c, r.ID); stored.State != conduct.ConductWaiting || stored.Reason != "Gate 3 passed. Merge to main with conduct finish --merge." || stored.Ended != nil ||
		!stored.Finish.Stopped || stored.Finish.Gate.State != "passed" || stored.Finish.Main == nil || gitOut(t, cli, "rev-parse", "main") != before {
		t.Fatalf("%s %s %+v", stored.State, stored.Reason, stored.Finish)
	}
	// The user merges: the passed gate 3 on the same trees is used again.
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd", "--merge"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "gate 3   passed on these trees at ") || strings.Contains(got, "gate 3   cli") || len(g.requests()) != 2 {
		t.Fatalf("got\n%s\n%+v", out, g.requests())
	}
	// main holds the run branch of cli. The run branch did not move, so main is at the same commit.
	if stored := storedRun(ctx, t, c, r.ID); stored.State != conduct.ConductDone || stored.Finish.Stopped || len(stored.Finish.Main) != 2 ||
		gitOut(t, cli, "rev-parse", "main") != gitOut(t, filepath.Join(r.Worktree, "cli"), "rev-parse", "HEAD") || app.count() != 1 {
		t.Fatalf("%s %+v %d app calls", stored.State, stored.Finish, app.count())
	}
}

func TestConductFinishMergeReusesAPassedGate(t *testing.T) {
	c, _, _ := testCLI(t, "")
	r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishStop, Extra: []string{}})
	_, g := gateDaemon(t, c, r)
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd"}); err != nil {
		t.Fatal(err)
	}
	// The run branch moves after the stop: the trees are not those of the passed gate, so gate 3 runs again.
	gitCommitFile(t, filepath.Join(r.Worktree, "cli"), "fix.go", "package cli\n")
	if err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd", "--merge"}); err != nil {
		t.Fatal(err)
	}
	posted := g.requests()
	if len(posted) != 4 || storedRun(ctx, t, c, r.ID).State != conduct.ConductDone {
		t.Fatalf("%d requests", len(posted))
	}
}

func TestConductFinishRunsAFullPassWhereItHasAUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		cli  checks.VerifyRepoSettings
		full bool
	}{
		{"the push check warns", checks.VerifyRepoSettings{PushCheck: checks.PushCheckWarn}, false},
		{"the push check blocks", checks.VerifyRepoSettings{PushCheck: checks.PushCheckBlock}, true},
		{"a pass covers a CI job", checks.VerifyRepoSettings{Jobs: []checks.VerifyJobCover{{}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := testCLI(t, "")
			r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}})
			_, g := gateDaemon(t, c, r)
			g.repos = map[string]checks.VerifyRepoSettings{"oversire/cli": tc.cli}
			if err := c.dispatch(context.Background(), []string{"conduct", "finish", "--run", "r-4a44bd"}); err != nil {
				t.Fatal(err)
			}
			if posted := g.requests(); len(posted) != 2 || posted[0].Full != tc.full || posted[1].Full {
				t.Fatalf("%+v", posted)
			}
		})
	}
}

func TestConductFinishStopsOnAProblem(t *testing.T) {
	// A ticket that is not merged or skipped refuses before anything runs.
	c, _, _ := testCLI(t, "")
	r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}})
	r.Tickets[1].State = conduct.WorkerReported
	_, g := gateDaemon(t, c, r)
	ctx := context.Background()
	err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd"})
	if exitCode(err) != 1 || err.Error() != "The ticket OVERSIRE-1071 is reported. Merge or skip each ticket first." || len(g.requests()) != 0 {
		t.Fatalf("exit %d: %v %v", exitCode(err), err, g.requests())
	}
	for _, tc := range []struct {
		name  string
		set   func(t *testing.T, r conduct.ConductRun, g *gateFake)
		code  int
		line  string
		state conduct.ConductState
		fix   func(t *testing.T, r conduct.ConductRun) // what makes the finish able to go on; nil: nothing goes on
	}{
		// Main moves a file that the run branch has: the conflict stays open in the run worktree.
		{"a conflict with main", func(t *testing.T, r conduct.ConductRun, _ *gateFake) {
			// The run branch holds the file of the first worker.
			gitOut(t, filepath.Join(r.Worktree, "cli"), "merge", "--no-ff", "--no-edit", "oversire-1070")
			gitCommitFile(t, filepath.Join(r.Root, "cli"), "conduct/t0.go", "package main\n")
		}, 4, "conflict cli · conduct/t0.go", conduct.ConductWaiting, nil},
		{"a failed gate 3", func(_ *testing.T, _ conduct.ConductRun, g *gateFake) {
			g.fail = func(checks.VerifyRequest) bool { return true }
		},
			5, "The run waits: gate 3 failed. Fix the run branch, then run the command again.", conduct.ConductWaiting, nil},
		// Gate 3 passed, and cli merged to main, but the primary checkout of oversire is not on main: the run
		// stays finishing.
		{"a checkout that is not on main", func(t *testing.T, r conduct.ConductRun, _ *gateFake) {
			gitOut(t, filepath.Join(r.Root, "oversire"), "checkout", "-q", "-b", "other")
		}, 1, "", conduct.ConductFinishing, func(t *testing.T, r conduct.ConductRun) {
			gitOut(t, filepath.Join(r.Root, "oversire"), "checkout", "-q", "main")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			r := finishRun(t, c, conduct.ConductGates{Merge: conduct.MergeGateTouched, Finish: conduct.FinishMerge, Extra: []string{}})
			app, g := gateDaemon(t, c, r)
			tc.set(t, r, g)
			ctx := context.Background()
			err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd"})
			if exitCode(err) != tc.code || (err.Error() != "") != (tc.code == 1) || app.count() != 0 {
				t.Fatalf("exit %d: %v (%d app calls)", exitCode(err), err, app.count())
			}
			// The suite of oversire does not run after the failed suite of cli.
			if tc.code == 5 && (len(g.requests()) != 1 || !strings.Contains(out.String(), "gate 3   stopped · suites that did not run: 1\n")) {
				t.Fatalf("%d requests, got\n%s", len(g.requests()), out)
			}
			if tc.code == 1 && !strings.Contains(err.Error(), "The checkout of oversire is on other, not on main.") {
				t.Fatalf("%v", err)
			}
			if tc.line != "" && !strings.Contains(fold(out.String()), tc.line) {
				t.Fatalf("got\n%s", out)
			}
			// The run waits or stays finishing. The log has the line of the outcome, or only the start of gate 3.
			stored := storedRun(ctx, t, c, r.ID)
			want := ",conduct.finished"
			if tc.state == conduct.ConductFinishing {
				want = "" // only the line of the start of gate 3, with no kind
			}
			if stored.State != tc.state || logKinds(stored) != want || stored.Ended != nil || stored.Finish == nil && tc.state == conduct.ConductWaiting ||
				tc.state == conduct.ConductWaiting && stored.Reason == "" {
				t.Fatalf("%s %s %s", stored.State, stored.Reason, logKinds(stored))
			}
			if tc.fix == nil {
				return
			}
			// The finish again ends the run: main holds the run branch of each repo.
			tc.fix(t, r)
			if err := c.dispatch(ctx, []string{"conduct", "finish", "--run", "r-4a44bd"}); err != nil || storedRun(ctx, t, c, r.ID).State != conduct.ConductDone {
				t.Fatalf("%v", err)
			}
			for _, repo := range r.Repos {
				if got := gitOut(t, filepath.Join(r.Root, repo), "rev-list", "--count", "main.."+r.Branch); got != "0" {
					t.Fatalf("%s: main lacks %s commits of the run branch", repo, got)
				}
			}
		})
	}
}

// noRemoteGit puts a git first in the PATH that refuses each call to a remote and keeps its argv in a file. The
// file is missing when no command made such a call. The other calls go to the real git.
func noRemoteGit(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "remote-calls")
	script := "#!/bin/sh\nfor a in \"$@\"; do\n\tcase \"$a\" in fetch|push|pull|ls-remote) echo \"$*\" >> \"" + log + "\"; exit 1;; esac\ndone\nexec \"" + git + "\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// workerDone makes the work of the worker of ticket i, as `worker done` reports it (OVERSIRE-1156): a commit in
// the worktree of cli of its group, then the state reported with the report of the worker.
func workerDone(t *testing.T, r *conduct.ConductRun, i int) {
	t.Helper()
	w := &r.Tickets[i]
	dir := filepath.Join(w.Group, "cli")
	gitCommitFile(t, dir, strings.ToLower(w.Key)+".txt", "done\n")
	w.State, w.Report = conduct.WorkerReported, &conduct.ConductReport{Verdict: "done", Commits: map[string]string{"cli": gitOut(t, dir, "rev-parse", "HEAD")}}
}

func TestConductLoopOnTwoTickets(t *testing.T) {
	// start, next, merge, next, merge and finish: two merges with no fast forward on the run branch of cli, one
	// merge on its main, and no call to a remote. After each report, the daemon starts again on the run.
	remote := noRemoteGit(t)
	c, out, _ := testCLI(t, "")
	ctx := context.Background()
	c.wd = fakeRoot(t, true, "cli", "oversire")
	run := func(args ...string) {
		t.Helper()
		if err := c.dispatch(ctx, args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	app, _ := gateDaemon(t, c)
	// Both tickets change cli.
	answer := app.answer
	app.answer = func(call appCall) coreapp.AppCallResult {
		if call.Action == "item.markdown" && strings.Contains(string(call.Args), "OVERSIRE-1068") {
			return coreapp.AppCallResult{ID: call.ID, Status: coreapp.AppCallOK, Summary: "OVERSIRE-1068", Data: json.RawMessage(`{"markdown":"# OVERSIRE-1068\n\n#### cli/canvas.go\n- x\n"}`)}
		}
		return answer(call)
	}
	run("conduct", "start", "4a44bd", "--slots", "2", "--gate-merge", "each", "--repos", "cli,oversire")
	run("conduct", "next")
	var gates []*gateFake
	for i, key := range []string{"OVERSIRE-1068", "OVERSIRE-1072"} {
		r := storedRun(ctx, t, c, "r-4a44bd")
		if r.Tickets[i].State != conduct.WorkerStarting || r.Tickets[i].Group == "" {
			t.Fatalf("%s is %s", key, r.Tickets[i].State)
		}
		workerDone(t, &r, i)
		var g *gateFake
		app, g = gateDaemon(t, c, r)
		gates = append(gates, g)
		run("conduct", "merge", key)
		if i == 0 {
			// The second ticket waited for the first: its blocker merged, so it starts now.
			run("conduct", "next")
		}
	}
	run("conduct", "finish")
	// The tickets change cli only: its run branch has the two merges and its main three, the last being the merge
	// of the run branch. The run branch of oversire did not move, so main stays at the first commit. The branches
	// of the workers are gone in each repo. (Each repo starts with one commit that is not a merge.)
	stored := storedRun(ctx, t, c, "r-4a44bd")
	for repo, want := range map[string][2]string{"cli": {"2", "3"}, "oversire": {"0", "0"}} {
		main, wt := filepath.Join(stored.Root, repo), filepath.Join(stored.Worktree, repo)
		if got := gitOut(t, wt, "rev-list", "--merges", "--count", stored.Branch); got != want[0] || gitOut(t, main, "rev-list", "--merges", "--count", "main") != want[1] {
			t.Fatalf("%s: %s merges on the run branch and %s on main\n%s\n%s", repo, got, gitOut(t, main, "rev-list", "--merges", "--count", "main"), out.String(),
				gitOut(t, main, "log", "--oneline", "--graph", "--all"))
		}
		for _, key := range []string{"OVERSIRE-1068", "OVERSIRE-1072"} {
			if !branchIsGone(main, strings.ToLower(key)) {
				t.Fatalf("%s: the branch of %s stays", repo, key)
			}
		}
	}
	// Gate 2 ran after each merge, then gate 3 on the two repos. The run is done and the epic closed.
	if stored.State != conduct.ConductDone || len(stored.Finish.Main) != 2 || len(gates[0].requests()) != 1 || len(gates[1].requests()) != 3 ||
		!strings.HasSuffix(out.String(), "merged   epic-4a44bd → main in cli, oversire (local, not pushed)\n") {
		t.Fatalf("%s %d %d requests\n%s", stored.State, len(gates[0].requests()), len(gates[1].requests()), out.String())
	}
	if calls := appCalls(app); calls[len(calls)-1].Action != "epic.close" {
		t.Fatalf("%+v", calls)
	}
	if _, err := os.Stat(remote); !os.IsNotExist(err) {
		b, _ := os.ReadFile(remote)
		t.Fatalf("a command called a remote: %s", b)
	}
}

// groupRoute answers GET /v1/group with the machines of the group of a test. The first one is home.
func groupRoute(machines ...string) webserver.Route {
	return webserver.Route{Pattern: "GET /v1/group", Access: webserver.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		var members []fleet.GroupMember
		for _, m := range machines {
			members = append(members, fleet.GroupMember{Machine: m})
		}
		webserver.WriteJSON(w, http.StatusOK, fleet.Group{ID: "g", Home: machines[0], Members: members})
	}}
}

// OVERSIRE-1158: the other machines of a run are members of the group, and are not the machine of the run. The
// run keeps the list: it is the grant for the starts of the session workers on those machines.
func TestConductStartChecksTheWorkerMachines(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, routes := conductRoutes(t)
	app := appDaemon(t, c, append(routes, groupRoute(c.machine(), "mac-mini", "macbook-air"))...)
	scopeApp(app, 3, 3)
	c.wd = fakeRoot(t, false, "cli")
	ctx := context.Background()
	for _, tc := range []struct{ machines, text string }{
		{"mac-mini,macbook-pro", "macbook-pro is not a machine of the group. The group has " + c.machine() + ", mac-mini, macbook-air."},
		{c.machine(), "Give only other machines: " + c.machine() + " is the machine of the run."},
	} {
		err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--worker-machines", tc.machines})
		if exitCode(err) != 2 || !strings.HasPrefix(err.Error(), tc.text) {
			t.Errorf("%s: exit %d: %v", tc.machines, exitCode(err), err)
		}
	}
	// The dry run sends the list and names the machines.
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json", "--worker-machines", "mac-mini"}); err != nil {
		t.Fatal(err)
	}
	var p conduct.ConductPreview
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || !reflect.DeepEqual(p.Run.WorkerMachines, []string{"mac-mini"}) {
		t.Fatalf("%v %s", err, out)
	}
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--worker-machines", "mac-mini"}); err != nil ||
		!strings.Contains(out.String(), "  workers on: "+c.machine()+", mac-mini\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	// The start keeps the list in the run.
	c.wd = fakeRoot(t, true, "cli")
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--worker-machines", "mac-mini"}); err != nil {
		t.Fatal(err)
	}
	if r := storedRun(ctx, t, c, "r-4a44bd"); !reflect.DeepEqual(r.WorkerMachines, []string{"mac-mini"}) ||
		!strings.Contains(out.String(), "  workers on: "+c.machine()+", mac-mini\n") {
		t.Fatalf("%q\n%s", r.WorkerMachines, out)
	}
}

// OVERSIRE-1158: before the merge of a ticket whose worker is on another machine, `conduct merge` copies the
// branch of the ticket back, and it keeps the group of that ticket (it is on that machine). conduct merge comes
// with OVERSIRE-1155. Its two lines are the calls below, before Kit.Merge and in place of Kit.RemoveGroup.
func TestConductMergeFetchesARemoteWorkerFirst(t *testing.T) {
	c, out, _ := testCLI(t, "")
	run := conductRunOf("r-4a44bd", conduct.ConductRunning, "ses_1", 0)
	run.Tickets[0].Machine, run.Tickets[0].Root = "mac-mini", "/Users/fritz/Projects/oversire-workspace"
	rec := &recorder{}
	rec.answer = func(w http.ResponseWriter, x call) bool {
		if x.Path != "/v1/conduct/fetch" {
			return false
		}
		if x.Body["key"] == "OVERSIRE-1091" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "mac-mini has 1a2b3c4 for oversire, the report says 0000000. The worker did not commit all its work."})
			return true
		}
		_ = json.NewEncoder(w).Encode(conduct.Fetched{Heads: map[string]string{"oversire": "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4"}})
		return true
	}
	fakeDaemon(t, c, rec)
	d, _ := c.agentClient()
	ctx := context.Background()
	// Only a ticket with a machine is on another machine.
	if !onAnotherMachine(run, "OVERSIRE-1068") || onAnotherMachine(run, "OVERSIRE-1091") {
		t.Fatal("the tickets of another machine are not the ones with a machine")
	}
	if err := c.conductFetchBack(ctx, d, run.ID, "OVERSIRE-1068"); err != nil {
		t.Fatal(err)
	}
	if got := rec.one(t, "/v1/conduct/fetch"); got.Method != "POST" || got.Body["run"] != "r-4a44bd" || got.Body["key"] != "OVERSIRE-1068" {
		t.Fatalf("%+v", got)
	}
	// A failed copy is exit 1 with the text of the daemon.
	err := c.conductFetchBack(ctx, d, run.ID, "OVERSIRE-1091")
	if exitCode(err) != 1 || err.Error() != "mac-mini has 1a2b3c4 for oversire, the report says 0000000. The worker did not commit all its work." || out.Len() != 0 {
		t.Fatalf("exit %d: %v %q", exitCode(err), err, out)
	}
}

// OVERSIRE-1158: the status shows the machine of a session worker on another machine, and the machines of the run.
func TestConductStatusShowsTheMachine(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	run := conductRunOf("r-4a44bd", conduct.ConductRunning, "ses_1", 0)
	run.WorkerMachines, run.Tickets[0].Machine = []string{"mac-mini"}, "mac-mini"
	conductDaemon(t, c, run)
	if err := c.dispatch(context.Background(), []string{"conduct", "status"}); err != nil {
		t.Fatal(err)
	}
	got := fold(out.String())
	for _, want := range []string{
		"workers subagents of the conductor · slots 4 workers on: mbp, mac-mini gates",
		"TICKET STATE KIND SESSION MACHINE STARTED UNTIL TOKENS TITLE",
		"OVERSIRE-1068 working subagent ses_d69e0185 mac-mini 12-21 20:10 - - Map canvas",
		"OVERSIRE-1091 parked subagent ses_d69e0201 - 12-21 20:10 12-21 20:10 - Queue map order",
		"OVERSIRE-1098 open subagent - - - - - Autopilot contract and events",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the status has no %q:\n%s", want, out)
		}
	}
}
