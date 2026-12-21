package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/conduct"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoutes("conduct status", "GET /v1/runs", "GET /v1/runs/{id}")
	coverRoute("POST /v1/runs/{id}/pause", "conduct pause")
	coverRoute("POST /v1/runs/{id}/resume", "conduct resume")
	coverRoute("POST /v1/runs/{id}/stop", "conduct stop")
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

// conductDaemon runs a real daemon with the conduct routes, the runs and an events store for the tokens.
// It points the config of c at the daemon and gives the store of the usage rows.
func conductDaemon(t *testing.T, c *cli, runs ...wire.ConductRun) *events.Store {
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
	e := conduct.NewEngine(s, nil, nil)
	routes := conduct.NewRoutes(e, ci.NewForward(homeIs{}, http.DefaultClient), "mbp", rows.UsageSum).Routes()
	appDaemon(t, c, routes...)
	return rows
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
	rows := conductDaemon(t, c, conductRunOf("r-4a44bd", wire.ConductRunning, "ses_1", 0))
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
	for _, sub := range []string{"status", "pause", "resume", "stop"} {
		if !usageHas("conduct", sub) {
			t.Errorf("the usage does not name conduct %s", sub)
		}
	}
}
