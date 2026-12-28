//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/visor"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session/runtime"
)

// TestServeOrder builds the serve role and starts no task. The home takers and the start steps of the keeper run in
// the order of their lists.
func TestServeOrder(t *testing.T) {
	var logs bytes.Buffer
	o, _ := testOptions(t, "")
	o.Log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.Cmds = proc.NewLogged(o.Log)
	// The home override keeps each secret in a file, not in the Keychain.
	t.Setenv("OVERSIRE_DAEMON_HOME", o.Paths.Dir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(o.Paths.Dir, "gitconfig"))
	data := filepath.Join(o.Paths.Dir, "data")
	off := false
	cfg := config.Config{Name: "test", Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: 1, Tailscale: &off}}
	// No Orca and no visor: the build starts no program of them.
	reg := runtime.NewRegistry()
	reps := &reports{}
	local := &localSessions{rt: visor.New(visor.Options{}, nil, nil, nil), log: o.Log}
	probe := agentwire.New(agentwire.Options{ClientName: "oversire", LedgerPath: filepath.Join(data, "agents.json"), Logger: o.Log})
	runner := orders.NewRunner(orderRuntimes{reg}, orders.AllowFile{Path: o.Paths.Allow()}, hub.OpenJournal(o.Paths.Journal()), time.Now)
	dm := newDaemon(cli.New(o).DaemonDeps())
	_, err := dm.serveTasks(t.Context(), cfg, "", reg, data, func() string { return "off" }, runner, reps,
		fleet.NewLoop(dm.newUpdater(), version, time.Now), probe, probe, local)
	if dm.atExit != nil {
		defer dm.atExit()
	}
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		Required string
		Takers   []string
		Starts   []string
		Tasks    []string
	}
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, `"serve: order"`) {
			if err := json.Unmarshal([]byte(line), &got); err != nil {
				t.Fatal(err)
			}
		}
	}
	slices.Sort(got.Tasks)
	if got.Required != "tickets" {
		t.Errorf("required taker %q", got.Required)
	}
	for _, list := range []struct {
		name      string
		got, want []string
	}{
		{"takers", got.Takers, []string{"keeper", "store records", "events", "account ledger", "docs", "settings",
			"vendor accounts", "automation memory", "verify ledger", "test maps", "icons"}},
		{"start steps", got.Starts, []string{"settings signal", "cloud catch up", "runbook seed"}},
		// A test daemon gets no https, usage capture and hook upkeep.
		{"tasks", got.Tasks, []string{
			"account book", "account linker", "account logins", "account outbox", "account secrets", "alerts", "approval follow",
			"arbor", "artifact crops", "artifact feedback", "backup", "capture", "ci index", "ci notify", "ci prune",
			"ci watches", "cloud hints", "data files", "event hints", "event outbox", "event retie", "findings", "git watch",
			"group sync", "hook ingest", "icons", "keep going", "keeper", "notices", "orca watcher",
			"pace book", "pace gate", "pace wake", "poll handover", "problems", "push hooks", "questions", "queue",
			"relations", "reviews", "runbooks", "server", "session book", "spool drain", "store prune", "unsent changes", "verify attest",
			"verify broker", "verify outbox", "verify wrappers", "web base", "webhooks", "workers"}},
	} {
		if !slices.Equal(list.got, list.want) {
			t.Errorf("%s:\n got %q\nwant %q", list.name, list.got, list.want)
		}
	}
}

// A job that ends stops the daemon, also with no error or a panic. A job that ends after a stop does not.
func TestServeJobEnds(t *testing.T) {
	failed := errors.New("boom")
	for name, c := range map[string]struct {
		err     error
		stopped bool
		panics  bool
	}{"no error": {}, "a panic": {panics: true}, "an error": {err: failed}, "after a stop": {err: failed, stopped: true}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.stopped {
				cancel()
			}
			var causes []error
			dm := &daemon{stop: func(cause error) { causes = append(causes, cause) }}
			func() {
				defer func() { _ = recover() }()
				_ = dm.job("a", "ends", func(context.Context) error {
					if c.panics {
						panic("oh")
					}
					return c.err
				}).Jobs[0].Run(ctx)
			}()
			if c.panics {
				if len(causes) != 1 {
					t.Errorf("causes %v, want one", causes)
				}
				return
			}
			var want []error
			if !c.stopped {
				want = []error{taskEnded{c.err}}
			}
			if !slices.Equal(causes, want) {
				t.Errorf("causes %v, want %v", causes, want)
			}
		})
	}
}
