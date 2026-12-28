package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/server/servertest"
)

func TestMain(m *testing.M) {
	for _, k := range []string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "PI_SESSION_ID", "OMP_BASH_SESSION", "OVERSIRE_SESSION"} {
		os.Unsetenv(k)
	}
	// The visor of a live test starts the test binary as its holder: `oversire visor hold`.
	if len(os.Args) > 1 && os.Args[1] == "visor" {
		if err := visorCLI(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// testOptions are the values of a CLI for a test. The test can change them before cli.New.
func testOptions(t *testing.T, stdin string) (cli.Options, *bytes.Buffer) {
	dir := t.TempDir()
	paths := config.Paths{Dir: dir}
	run := &servertest.NoRun{}
	out := &bytes.Buffer{}
	log := slog.New(slog.DiscardHandler)
	return cli.Options{
		Version: version, Paths: paths, In: strings.NewReader(stdin), Out: out, Log: log,
		Secrets:     secret.New(run, "windows", secret.Daemon, paths.Token(), nil),
		ClientStore: secret.New(run, "windows", secret.Client, filepath.Join(dir, "client.token"), nil),
		Service:     service.NewManager("linux", dir, 1000, "/bin/oversire", run),
		Exe:         "/bin/oversire",
		Getenv:      func(string) string { return "" },
		// No test reaches the Orca of the user.
		FindOrca:  func() (string, bool) { return filepath.Join(dir, "no-orca"), false },
		NewPeer:   func(hc *http.Client) fleet.Remote { return peer.New(hc) },
		HubPair:   hub.Pair,
		VisorHook: visorHook,
		Restore:   restorer(log),
	}, out
}

// pairedCLI is a CLI on a machine with no daemon, paired with a daemon that has routes.
func pairedCLI(t *testing.T, routes ...webserver.Route) *cli.CLI {
	t.Helper()
	target := servertest.NewTarget(t, servertest.TargetOptions{Peers: peer.New(http.DefaultClient), Routes: routes})
	invite, err := target.Joins.Invite()
	if err != nil {
		t.Fatal(err)
	}
	o, _ := testOptions(t, invite.Code+"\n")
	servertest.ClosedPort(t, o.Paths)
	if err := cli.New(o).Dispatch(context.Background(), []string{"client", "pair", target.Server.URL, "-", "--name", "mba"}); err != nil {
		t.Fatal(err)
	}
	return cli.New(o) // the CLI of the pair command stays on the local daemon
}

func TestReloadOnce(t *testing.T) {
	o, _ := testOptions(t, "")
	run := &servertest.NoRun{}
	o.Service = service.NewManager("darwin", t.TempDir(), 501, "/bin/oversire", run)
	env := map[string]string{"XPC_SERVICE_NAME": service.Current().Label}
	o.Getenv = func(k string) string { return env[k] }
	c := cli.New(o)
	old := strings.Replace(o.Service.Template(), "Interactive", "Standard", 1)
	if err := os.MkdirAll(filepath.Dir(o.Service.PlistPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.Service.PlistPath(), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	count := func() (n int) {
		for _, call := range run.Calls {
			if call[0] == "launchctl" && call[1] == "bootstrap" {
				n++
			}
		}
		return n
	}
	reload := func() bool { return newDaemon(c.DaemonDeps()).reloadServiceIfOld(context.Background(), data) }
	if !reload() || count() != 1 {
		t.Fatalf("calls %q", run.Calls)
	}
	if reload() || count() != 1 {
		t.Fatalf("second call ran: %q", run.Calls)
	}
	// A child process of another job does not reload.
	os.Remove(filepath.Join(data, "service-reload"))
	clear(env)
	if reload() || count() != 1 {
		t.Fatalf("not the daemon: %q", run.Calls)
	}
}
