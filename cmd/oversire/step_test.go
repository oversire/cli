package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/notify"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

// bookLauncher is a runtime that starts each session in the book at once, with the start key, as orders.Runner does.
type bookLauncher struct {
	book *session.Book
	mu   sync.Mutex
	reqs []session.LaunchRequest
}

func (l *bookLauncher) Launch(_ context.Context, rt string, _ runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	l.mu.Lock()
	l.reqs = append(l.reqs, r)
	id := fmt.Sprintf("s%d", len(l.reqs))
	l.mu.Unlock()
	working := session.PhaseWorking
	l.book.Apply(session.Patch{ID: id, Source: session.FromWire, Runtime: &rt, Key: &r.Key, Prompt: &r.Prompt, State: &working})
	return runtime.Started{Session: session.SessionRef{ID: id}, PaneKey: id, TurnStarted: true}, nil
}

func (l *bookLauncher) Stop(context.Context, string, runtime.Order, session.SessionRef) error {
	return nil
}

type onePicker struct{}

func (onePicker) Pick(context.Context, string) (string, error) { return agent.RuntimeOversire, nil }

// stepDaemon runs a real server with the runbook engine on a free loopback port, and points the config of c at it.
func stepDaemon(t *testing.T, c *cli) (base string, runs <-chan runbook.RunbookRun) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	off := false
	cfg := config.ServeConfig{Port: port, Tailscale: &off}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	events := vendors.NewHints(10)
	book := session.NewBook("mbp", events, nil)
	info := func() notify.DaemonInfo {
		return notify.DaemonInfo{Machine: "mbp", Version: "test", Contract: fleet.DaemonContract}
	}
	srv := webserver.NewServer(cfg, info, nil, events, book, nil)
	srv.Log = c.log
	out := make(chan runbook.RunbookRun, 64)
	engine := runbook.NewEngine(fleettest.DB(t, t.TempDir()), &bookLauncher{book: book}, onePicker{}, book, "mbp",
		func(_ context.Context, r runbook.RunbookRun) { out <- r }, nil)
	engine.Log = c.log
	srv.Handle(webserver.NewRunbookRuns(engine, func() string { return "" }).Routes()...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Run(ctx); close(done) }()
	go func() { _ = engine.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	base = "http://127.0.0.1:" + strconv.Itoa(port)

	for i := 0; ; i++ {
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), time.Second)
		if err == nil {
			conn.Close()
			return base, out
		}
		if i == 100 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// await reads the runs that the engine tells until f is true for one.
func await(t *testing.T, runs <-chan runbook.RunbookRun, f func(runbook.RunbookRun) bool) runbook.RunbookRun {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case r := <-runs:
			if f(r) {
				return r
			}
		case <-timeout:
			t.Fatal("no run")
		}
	}
}

func working(step string) func(runbook.RunbookRun) bool {
	return func(r runbook.RunbookRun) bool {
		return r.Current == step && len(r.Steps) > 0 && r.Steps[len(r.Steps)-1].State == runbook.StepWorking
	}
}

// TestStepDoneRunsATwoStepRunbook is the check of OVERSIRE-352: a test daemon runs a two-step runbook against a fake runtime.
// The review passes, so its fix step does not run.
func TestStepDoneRunsATwoStepRunbook(t *testing.T) {
	c, out, _ := testCLI(t, "")
	base, runs := stepDaemon(t, c)
	ctx := context.Background()
	d, _ := c.daemonClient()
	start := runbook.RunbookStart{
		Item: session.ItemRef{Project: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ocral"}, ID: "p1", Key: "OVERSIRE"}, ID: "i1", Key: "OVERSIRE-341"},
		Repo: "/r/app", Agents: map[string]session.AgentLaunch{"claude": {CLI: "claude"}},
		Runbook: settings.Runbook{ID: "two", Name: "Two", Steps: []settings.RunbookStep{
			{ID: "plan", Name: "Plan", Agent: "claude", Prompt: "Plan {key}. Then run {done} --verdict done."},
			{ID: "review", Name: "Review", Agent: "claude", Prompt: "Review {key}. Then run {done} --verdict pass.", Review: &settings.Review{Fix: "fix", Rounds: 1}},
			{ID: "fix", Name: "Fix", Agent: "claude", Prompt: "Fix {key}. Then run {done} --verdict done."},
		}},
	}
	var run runbook.RunbookRun
	if err := d.call(ctx, "POST", "/v1/runbook-runs", start, &run); err != nil {
		t.Fatal(err)
	}
	await(t, runs, working("plan"))
	step := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.dispatch(ctx, append([]string{"step", "done", "--run", run.ID}, args...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.TrimSpace(out.String())
	}
	if s := step("--step", "plan", "--verdict", "done", "--note", strings.Repeat("x", 400)); s != "Step 1 of 3 Plan: done. Next: Review." {
		t.Fatal(s)
	}
	r := await(t, runs, working("review"))
	if len([]rune(r.Steps[0].Note)) != runbook.MaxNote {
		t.Fatal("the note is not cut")
	}
	if s := step("--step", "review", "--verdict", "pass"); s != "Step 2 of 3 Review: pass. Next: done." {
		t.Fatal(s)
	}
	r = await(t, runs, func(r runbook.RunbookRun) bool { return r.State == runbook.RunDone })
	if trail := fmt.Sprintf("%d %s %s", len(r.Steps), r.Steps[2].Step, r.Steps[2].State); trail != "3 fix skipped" {
		t.Fatal(trail)
	}

	err := c.dispatch(ctx, []string{"step", "done", "--run", run.ID, "--step", "plan", "--verdict", "done"})
	if err == nil || err.Error() != "The run is done." {
		t.Fatal(err)
	}
	if err := c.dispatch(ctx, []string{"step", "done", "--run", run.ID, "--step", "plan"}); err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Fatal(err)
	}
	if err := c.dispatch(ctx, []string{"step", "done", "--run", "rb_00000000", "--step", "plan", "--verdict", "done"}); err == nil || err.Error() != "There is no run rb_00000000." {
		t.Fatal(err)
	}
	resp, err := http.Get(base + "/v1/runbook-runs?item=OVERSIRE-341&open=1")
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(err, resp)
	}
	var open []runbook.RunbookRun
	_ = json.NewDecoder(resp.Body).Decode(&open)
	resp.Body.Close()
	if open == nil || len(open) != 0 {
		t.Fatal(open)
	}
}

func TestStepDoneWithNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	err := c.dispatch(context.Background(), []string{"step", "done", "--run", "rb_1", "--step", "plan", "--verdict", "done"})
	if err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatal(err)
	}
}
