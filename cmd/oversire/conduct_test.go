package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/conduct"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoutes("conduct status", "GET /v1/runs", "GET /v1/runs/{id}")
	coverRoutes("conduct start", "POST /v1/runs")
	coverRoute("POST /v1/runs/{id}/pause", "conduct pause")
	coverRoute("POST /v1/runs/{id}/resume", "conduct resume")
	coverRoute("POST /v1/runs/{id}/stop", "conduct stop")
	coverRoute("POST /v1/runs/{id}/next", "conduct next")
	coverRoute("PATCH /v1/runs/{id}/workers/{key}", "conduct bind")
	// `conduct merge` comes with OVERSIRE-1155: it copies the branch of a ticket on another machine back first.
	coverRoute("POST /v1/conduct/fetch", "conduct merge")
}

var conductT0 = time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)

// homeIs is a ci.HomeFinder: this machine is home.
type homeIs struct{}

func (homeIs) MirrorHome() (string, string, bool) { return "", "", true }
func (homeIs) Info() (string, string)             { return "g", "mbp" }
func (homeIs) Self() wire.GroupMember             { return wire.GroupMember{Machine: "mbp"} }

// conductRunOf makes a run of the epic 4a44bd with three workers and a log of n lines.
func conductRunOf(id string, state wire.ConductState, session string, n int) wire.ConductRun {
	at := conductT0
	r := wire.ConductRun{ID: id, Scope: wire.ConductScope{Kind: wire.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path, agent tabs and autopilot"},
		Machine: "mbp", Root: "/Users/fritz/Projects/oversire-workspace", Repos: []string{"oversire", "cli", "cloud"}, Branch: "epic-4a44bd", Worktree: "/Users/fritz/Projects/oversire-workspace/.wt/epic-4a44bd",
		Base: map[string]string{"oversire": "1600f40"}, Files: "/data/conduct-files/" + id, Slots: 4, Workers: wire.ConductSubagent,
		Gates: wire.ConductGates{Merge: wire.MergeGateTouched, Finish: wire.FinishMerge, Extra: []string{}}, Conductor: wire.ConductConductor{Session: session, Harness: "opencode", Model: "glm-5.4"},
		State: state, Started: at, Updated: at, Log: []wire.ConductLogLine{},
		Tickets: []wire.ConductWorker{
			{Key: "OVERSIRE-1068", Title: "Map canvas", Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{"oversire"}, Kind: wire.ConductSubagent, State: wire.WorkerWorking, Subagent: "ses_d69e0185", Started: &at},
			{Key: "OVERSIRE-1091", Title: "Queue map order", Parent: "OVERSIRE-1090", Blockers: []string{}, External: []string{}, Repos: []string{"oversire"}, Kind: wire.ConductSubagent, State: wire.WorkerParked, Subagent: "ses_d69e0201", Started: &at, Until: &at},
			{Key: "OVERSIRE-1098", Title: "Autopilot contract and events", Parent: "OVERSIRE-1097", Blockers: []string{"OVERSIRE-1091"}, External: []string{}, Repos: []string{"oversire", "cli", "cloud"}, Kind: wire.ConductSubagent, State: wire.WorkerOpen},
		}}
	for i := range n {
		r.Log = append(r.Log, wire.ConductLogLine{At: at.Add(time.Duration(i) * time.Minute), Text: "line " + string(rune('a'+i)), ActorType: wire.ActorSystem, Actor: "oversire"})
	}
	return r
}

// conductRoutes makes the conduct routes on a store with the runs, with an events store for the tokens. The
// daemon knows one agent, codex-general.
func conductRoutes(t *testing.T, runs ...wire.ConductRun) (*events.Store, []server.Route) {
	t.Helper()
	rows, err := events.Open(filepath.Join(t.TempDir(), "events.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rows.Close() })
	s := conduct.NewStore(filepath.Join(t.TempDir(), "conduct"))
	for _, r := range runs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	e := conduct.NewEngine(s, nil, nil, nil)
	routes := conduct.NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp", rows.UsageSum).Routes()
	return rows, append(routes,
		server.Route{Pattern: "GET /v1/agents/{name}", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			server.WriteJSON(w, http.StatusOK, wire.AgentView{Def: wire.AgentDef{Name: r.PathValue("name"), CLI: "codex", Account: "codex:glm"}})
		}},
	)
}

// conductDaemon runs a real daemon with the conduct routes and the runs. It points the config of c at the daemon
// and gives the store of the usage rows and the fake app.
func conductDaemon(t *testing.T, c *cli, runs ...wire.ConductRun) (*events.Store, *fakeApp) {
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
	app.answer = func(call wire.AppCall) wire.AppCallResult {
		var args struct{ Key string }
		json.Unmarshal(call.Args, &args)
		switch call.Action {
		case "epic.scope":
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "Critical path: 2 leaf tickets.", Data: json.RawMessage(strings.Replace(scopeJSON, `"loaded":3,"total":3`, fmt.Sprintf(`"loaded":%d,"total":%d`, loaded, total), 1))}
		case "item.markdown":
			md := "# " + args.Key + "\n\n### Changes\n\n#### cli/conduct/kit.go\n- A change in cli.\n"
			if args.Key == "OVERSIRE-1068" {
				md = "# OVERSIRE-1068 Map canvas\n\n### Changes\n\n#### oversire/Sources/OverSireApp/canvas.swift\n- Draw the map.\n"
			}
			if args.Key == "OVERSIRE-1064" {
				md = "# OVERSIRE-1064 Canvas\n\n## Overview\n\nThe canvas.\n\n---\n\n## Technical plan\n\n### Context\n\nMaps.\n\n### Changes\n\n- x\n"
			}
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: args.Key, Data: json.RawMessage(fmt.Sprintf(`{"markdown":%q}`, md))}
		case "item.start":
			starts = append(starts, args.Key)
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: args.Key + " started."}
		}
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "ok."}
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
	conductDaemon(t, c, conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 12), conductRunOf("r-old", wire.ConductDone, "ses_0", 0))
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"conduct", "status"}); err != nil {
		t.Fatal(err)
	}
	want := fold(`r-4a44bd epic 4a44bd "Critical path, agent tabs and autopilot" · running
  scope    3 leaf tickets in 3 parents · oversire, cli, cloud
  branch   epic-4a44bd from main in each repo
  workers  subagents of the conductor · slots 4
  gates    1 localized · 2 after merges that touch merged files · 3 full suites and selftest, then merge to main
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
	var r wire.ConductRun
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.ID != "r-old" || r.State != wire.ConductDone {
		t.Fatalf("%v %s", err, out)
	}
	if err := c.dispatch(ctx, []string{"conduct", "status", "r-nope"}); err == nil || err.Error() != "There is no run r-nope." {
		t.Fatalf("%v", err)
	}
}

func TestConductStatusShowsTheTokens(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	rows, _ := conductDaemon(t, c, conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0))
	// The conductor ses_1, the subagent of OVERSIRE-1068 and the subagent of OVERSIRE-1091. A row before the start is out.
	usage := func(id, sub string, min int, in, out int64) wire.TokenUsage {
		return wire.TokenUsage{ID: "opencode:" + id, At: conductT0.Add(time.Duration(min) * time.Minute), Machine: "mbp", Harness: "opencode", Model: "glm-5.4",
			Session: "ses_1", Subagent: sub, Tokens: wire.TokenCounts{Input: in, Output: out}}
	}
	if _, err := rows.AppendUsage(context.Background(), []wire.TokenUsage{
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
  gates    1 localized · 2 after merges that touch merged files · 3 full suites and selftest, then merge to main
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
	var r wire.ConductRun
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Tokens == nil || r.Tokens.Input != 1_750_000 || r.Tokens.Output != 175_000 ||
		r.Tickets[0].Tokens == nil || r.Tickets[0].Tokens.Output != 50_000 || r.Tickets[2].Tokens != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestConductStatusPicksTheRunOfTheSession(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	conductDaemon(t, c, conductRunOf("r-a", wire.ConductRunning, "ses_a", 0), conductRunOf("r-b", wire.ConductRunning, "ses_b", 0))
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
	var r wire.ConductRun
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
	conductDaemon(t, c, conductRunOf("r-a", wire.ConductRunning, "ses_a", 0), conductRunOf("r-b", wire.ConductPaused, "ses_b", 0), conductRunOf("r-done", wire.ConductDone, "ses_c", 0))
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
	var runs []wire.ConductRun
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil || len(runs) != 2 {
		t.Fatalf("%v %s", err, out)
	}
	// No open run: the command says so.
	c2, _, _ := testCLI(t, "")
	conductDaemon(t, c2, conductRunOf("r-done", wire.ConductDone, "ses_c", 0))
	for _, args := range [][]string{{"conduct", "status"}, {"conduct", "stop"}} {
		if err := c2.dispatch(ctx, args); exitCode(err) != 2 || err.Error() != "No run is open." {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestConductPauseResumeStopCallTheirRoutes(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	conductDaemon(t, c, conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0))
	ctx := context.Background()
	d, _ := c.agentClient()
	stored := func() wire.ConductRun {
		var r wire.ConductRun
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
		if l := r.Log[len(r.Log)-1]; l.Kind != step.kind || l.ActorType != wire.ActorAgent || l.Actor != "opencode/ses_child" {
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
	c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.dispatch(ctx, []string{"conduct", "status"}); exitCode(err) != 3 || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("exit %d: %v", exitCode(err), err)
	}
}

func TestConductUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{"conduct"}, {"conduct", "nope"}, {"conduct", "status", "r-a", "r-b"}, {"conduct", "pause", "r-a", "--json"},
		{"conduct", "stop", "r-a", "r-b"}, {"conduct", "resume", "-x"}, {"conduct", "status", "--nope"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d (%v)", args, exitCode(err), err)
		}
	}
	for _, sub := range []string{"status", "pause", "resume", "stop", "start", "next", "bind"} {
		if !usageHas("conduct", sub) {
			t.Errorf("the usage does not name conduct %s", sub)
		}
	}
}

// fakeRoot makes a workspace root with a folder for each repo. With git, each is a real repo on main.
func fakeRoot(t *testing.T, git bool, repos ...string) string {
	t.Helper()
	if git {
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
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
func storedRun(t *testing.T, ctx context.Context, c *cli, id string) wire.ConductRun {
	t.Helper()
	d, err := c.agentClient()
	if err != nil {
		t.Fatal(err)
	}
	var r wire.ConductRun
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
  gates    1 localized · 2 after merges that touch merged files · 3 full suites and selftest, then stop for you
  pace     no account: the conductor session has no account, so the pace holds nothing
  forecast none before 3 merged tickets`)
	if got := fold(out.String()); got != want {
		t.Fatalf("got\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(c.wd, ".wt")); err == nil {
		t.Fatal("a dry run made the run worktree")
	}
	// The scope was read with the epic, and the Markdown of each leaf gave its repos.
	if call := app.calls[0]; call.Action != "epic.scope" || string(call.Args) != `{"epic":"4a44bd"}` {
		t.Fatalf("%s %s", call.Action, call.Args)
	}
	// --json prints the preview, with the choices of the body.
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json", "--finish-check", "cli:go test ./..."}); err != nil {
		t.Fatal(err)
	}
	var p wire.ConductPreview
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || p.Run.ID != "r-4a44bd" || p.Run.Slots != 4 || len(p.Run.Gates.Extra) != 1 || p.Run.Gates.Extra[0] != "cli:go test ./..." ||
		!reflect.DeepEqual(p.Run.Repos, []string{"cli", "oversire"}) || p.Run.Tickets[0].Repos[0] != "oversire" || p.Allowed != 4 || len(p.Lines) != 7 {
		t.Fatalf("%v %s", err, out)
	}
	// A problem of the start shows in the plan, and the command exits with 1.
	app.answer = func(call wire.AppCall) wire.AppCallResult {
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "none.", Data: json.RawMessage(`{"kind":"epic","project":"OVERSIRE","relations":{"loaded":0,"total":0,"failed":0},"leaves":[]}`)}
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
	appBook.Apply(sessions.Patch{ID: "cli:ses_child", Harness: &harness, Model: &model, DefinedAccount: &defined})
	appBook.Apply(sessions.Patch{ID: "ses_1", Harness: &harness, Model: &model})
	// A subagent of an OpenCode conductor has the id of its own session: the book id is "cli:" and that id. The
	// harness, the model and the account of the conductor come from that session in the book.
	c.getenv = opencodeChild
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json"}); err != nil {
		t.Fatal(err)
	}
	var p wire.ConductPreview
	json.Unmarshal(out.Bytes(), &p)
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
	p = wire.ConductPreview{}
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json"}); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(out.Bytes(), &p)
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
	p = wire.ConductPreview{}
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--dry-run", "--json", "--conductor", "claude:opus"}); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(out.Bytes(), &p)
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
	const no = "This command makes this session the conductor. Start a conductor on another machine or harness from the app."
	for _, args := range [][]string{{"conduct", "start", "4a44bd", "--conductor", "claude"}, {"conduct", "start", "4a44bd", "--machine", "other-mac"}} {
		if err := c.dispatch(ctx, args); exitCode(err) != 2 || err.Error() != no {
			t.Errorf("%v: exit %d %v", args, exitCode(err), err)
		}
	}
	// A dry run shows the plan of any conductor.
	if err := c.dispatch(ctx, []string{"conduct", "start", "4a44bd", "--conductor", "claude", "--machine", "other-mac", "--dry-run"}); err != nil {
		t.Fatal(err)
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
	r := storedRun(t, ctx, c, "r-4a44bd")
	if r.Machine != c.machine() || r.Root != c.wd || r.Worktree != run || len(r.Base) != 2 || r.Branch != "epic-4a44bd" || r.Slots != 2 ||
		!reflect.DeepEqual(r.Repos, []string{"cli", "oversire"}) || r.Files == "" || r.Conductor.Session != "" || r.Conductor.Harness != "" {
		t.Fatalf("%+v", r)
	}
	// The tickets are open, in plan order, with the repos of their spec and the blockers of the scope.
	if t0, t1 := r.Tickets[0], r.Tickets[1]; len(r.Tickets) != 2 || t0.State != wire.WorkerOpen || t0.Repos[0] != "oversire" || t1.Repos[0] != "cli" ||
		!reflect.DeepEqual(t1.Blockers, []string{"OVERSIRE-1068"}) || t0.Parent != "OVERSIRE-1064" || t0.Kind != wire.ConductSubagent {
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
	var p wire.ConductPreview
	json.Unmarshal(out2.Bytes(), &p)
	if p.Run.Workers != wire.ConductSession || p.Run.Agent != "codex-general" || p.Run.AgentAccount != "codex:glm" || p.Run.Tickets[0].Kind != wire.ConductSession {
		t.Fatalf("%+v", p.Run)
	}
}

// nextRun makes a run of three tickets on a real git root: OVERSIRE-1070 and OVERSIRE-1071 are ready, and
// OVERSIRE-1072 waits for OVERSIRE-1070. The run branch is in each repo.
func nextRun(t *testing.T, c *cli) (wire.ConductRun, string) {
	t.Helper()
	root := fakeRoot(t, true, "cli", "oversire")
	run := filepath.Join(root, ".wt", "epic-4a44bd")
	if base, err := conduct.NewKit(proc.Local{}, verify.NewGit()).Branch(context.Background(), root, "epic-4a44bd", []string{"cli", "oversire"}); err != nil || len(base) != 2 {
		t.Fatalf("the run worktree: %v", err)
	}
	at := conductT0
	files := t.TempDir()
	r := wire.ConductRun{ID: "r-4a44bd", Scope: epicScopeOf(), Machine: c.machine(), Root: root, Repos: []string{"cli", "oversire"}, Branch: "epic-4a44bd", Worktree: run,
		Base: map[string]string{}, Files: files, Slots: 4, Workers: wire.ConductSubagent, Gates: wire.ConductGates{Merge: wire.MergeGateTouched, Finish: wire.FinishMerge, Extra: []string{}},
		Conductor: wire.ConductConductor{Session: "ses_1", Harness: "opencode"}, State: wire.ConductRunning, Started: at, Updated: at, Log: []wire.ConductLogLine{},
		Tickets: []wire.ConductWorker{
			{Key: "OVERSIRE-1070", Title: "Queue map", Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{"cli"}, Kind: wire.ConductSubagent, State: wire.WorkerOpen},
			{Key: "OVERSIRE-1071", Title: "Queue map order", Parent: "OVERSIRE-1064", Blockers: []string{}, External: []string{}, Repos: []string{}, Kind: wire.ConductSubagent, State: wire.WorkerOpen},
			{Key: "OVERSIRE-1072", Title: "Queue map filter", Parent: "OVERSIRE-1064", Blockers: []string{"OVERSIRE-1070"}, External: []string{}, Repos: []string{"cli"}, Kind: wire.ConductSubagent, State: wire.WorkerOpen},
		}}
	c.wd = root
	return r, files
}

func epicScopeOf() wire.ConductScope {
	return wire.ConductScope{Kind: wire.ConductEpic, Project: "OVERSIRE", ShortID: "4a44bd", Item: "EPIC-7C21B1F0C2D4", Title: "Critical path"}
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
	if b, err := os.ReadFile(prompt); err != nil || !strings.HasPrefix(string(b), "You are a worker of the conductor run r-4a44bd (epic-4a44bd). You do one ticket: OVERSIRE-1070 Queue map.") ||
		!strings.Contains(string(b), "# OVERSIRE-1070\n\n### Changes") || !strings.Contains(string(b), "#### cli/conduct/kit.go") || !strings.Contains(string(b), "## Overview\n\nThe canvas.") ||
		!strings.Contains(string(b), "Folder: "+filepath.Join(r.Root, ".wt", "oversire-1070")+". Branch: oversire-1070, from epic-4a44bd.") ||
		!strings.Contains(string(b), "Read-only links: oversire.") {
		t.Fatalf("%v\n%s", err, b)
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
	if got := storedRun(t, ctx, c, "r-4a44bd"); got.Tickets[0].State != wire.WorkerStarting || got.Tickets[2].State != wire.WorkerOpen {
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
	app.answer = func(call wire.AppCall) wire.AppCallResult {
		if call.Action == "epic.scope" {
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "1 leaf ticket, 1 with a blocker.", Data: json.RawMessage(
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
	var next wire.ConductNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || len(next.Start) != 1 || next.Start[0].Key != "OVERSIRE-1070" ||
		next.Start[0].Prompt != filepath.Join(files, "prompts", "OVERSIRE-1070.md") || next.Waits != 2 || next.Running != 1 || next.Allowed != 4 || next.Slots != 4 {
		t.Fatalf("%v %s", err, out)
	}
	// The outside blocker is in the record, and the conductor session of the next call did not replace the bound one.
	stored := storedRun(t, context.Background(), c, "r-4a44bd")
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
	var next wire.ConductNext
	if err := json.Unmarshal(out.Bytes(), &next); err != nil || len(next.Start) != 2 || next.Running != 0 || len(next.Held) != 0 {
		t.Fatalf("%v %s", err, out)
	}
	for _, item := range next.Start {
		if item.Prompt != "" || !strings.HasPrefix(item.Note, "The start of "+item.Key+" failed, and the ticket is open again: git worktree add: fatal:") {
			t.Fatalf("%+v", item)
		}
	}
	if stored := storedRun(t, context.Background(), c, "r-4a44bd"); stored.Tickets[0].State != wire.WorkerOpen || stored.Tickets[1].State != wire.WorkerOpen ||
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
	r.Tickets[0].State, r.Tickets[0].Group, r.Tickets[0].Branch = wire.WorkerStarting, "/w/.wt/oversire-1070", "oversire-1070"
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
	w := storedRun(t, ctx, c, "r-4a44bd").Tickets[0]
	if w.Subagent != "child-1" || w.Until != nil || w.Note != "at the reserve" || w.Group != "/w/.wt/oversire-1070" {
		t.Fatalf("%+v", w)
	}
	// A session worker binds the session that runs the command: the book id of the env.
	c.getenv = opencodeChild
	out.Reset()
	if err := c.dispatch(ctx, []string{"conduct", "bind", "OVERSIRE-1071", "--run", "r-4a44bd"}); err != nil || out.String() != "OVERSIRE-1071 is open.\n" {
		t.Fatalf("%v %q", err, out)
	}
	if w := storedRun(t, ctx, c, "r-4a44bd").Tickets[1]; w.Session != "cli:ses_child" || w.State != wire.WorkerOpen || w.Subagent != "" {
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

// groupRoute answers GET /v1/group with the machines of the group of a test. The first one is home.
func groupRoute(machines ...string) server.Route {
	return server.Route{Pattern: "GET /v1/group", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
		var members []wire.GroupMember
		for _, m := range machines {
			members = append(members, wire.GroupMember{Machine: m})
		}
		server.WriteJSON(w, http.StatusOK, wire.Group{ID: "g", Home: machines[0], Members: members})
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
	var p wire.ConductPreview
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
	if r := storedRun(t, ctx, c, "r-4a44bd"); !reflect.DeepEqual(r.WorkerMachines, []string{"mac-mini"}) ||
		!strings.Contains(out.String(), "  workers on: "+c.machine()+", mac-mini\n") {
		t.Fatalf("%q\n%s", r.WorkerMachines, out)
	}
}

// OVERSIRE-1158: before the merge of a ticket whose worker is on another machine, `conduct merge` copies the
// branch of the ticket back, and it keeps the group of that ticket (it is on that machine). conduct merge comes
// with OVERSIRE-1155. Its two lines are the calls below, before Kit.Merge and in place of Kit.RemoveGroup.
func TestConductMergeFetchesARemoteWorkerFirst(t *testing.T) {
	c, out, _ := testCLI(t, "")
	run := conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0)
	run.Tickets[0].Machine, run.Tickets[0].Root = "mac-mini", "/Users/fritz/Projects/oversire-workspace"
	rec := &recorder{}
	rec.answer = func(w http.ResponseWriter, x call) bool {
		if x.Path != "/v1/conduct/fetch" {
			return false
		}
		if x.Body["key"] == "OVERSIRE-1091" {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": "mac-mini has 1a2b3c4 for oversire, the report says 0000000. The worker did not commit all its work."})
			return true
		}
		json.NewEncoder(w).Encode(conduct.Fetched{Heads: map[string]string{"oversire": "1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4"}})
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
	run := conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0)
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
