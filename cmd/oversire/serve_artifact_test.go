package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/core/event"
)

// TestNewWithKindCanvas (OVERSIRE-982) runs new --kind canvas against a daemon of the test: the draft holds the
// starter of a canvas, and the artifact.created event names the kind.
func TestNewWithKindCanvas(t *testing.T) {
	base, dlog := artifactTestDaemon(t)
	defer func() {
		if t.Failed() {
			t.Logf("DAEMON LOG:\n%s", dlog.String())
		}
	}()
	o, out := testOptions(t, "")
	port := strings.TrimPrefix(base, "http://127.0.0.1:")
	if err := os.WriteFile(o.Paths.Config(), []byte(`{"serve":{"port":`+port+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := cli.New(o).Dispatch(context.Background(), []string{"artifact", "new", "--kind", "canvas", "--name", "flow", "--title", "Flow", "--ticket", "ACME-142"})
	if err != nil {
		t.Fatal(err)
	}
	draft := ""
	for _, line := range strings.Split(out.String(), "\n") {
		if after, ok := strings.CutPrefix(line, "Draft: "); ok {
			draft = after
		}
	}
	if draft == "" {
		t.Fatalf("no draft line: %q", out.String())
	}
	for _, f := range []string{"canvas.json", "trebi.json", "house.css"} {
		if _, err := os.Stat(filepath.Join(draft, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	// The daemon writes the rows of the events table from a queue, so the row lands a moment later.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var page event.EventPage
		resp, err := http.Get(base + "/v1/items/ACME-142/events?kinds=artifact.created")
		if err != nil {
			t.Fatal(err)
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) == 1 {
			if !strings.Contains(string(page.Events[0].Payload), `"kind":"canvas"`) {
				t.Fatalf("the event has no kind: %+v", page.Events[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("events %+v", page.Events)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// artifactTestDaemon builds the daemon, runs it in its own folder and port, and gives the base of its /v1 API and
// the log of the daemon.
func artifactTestDaemon(t *testing.T) (string, *bytes.Buffer) {
	log := &bytes.Buffer{}
	t.Helper()
	if testing.Short() {
		t.Skip("builds and runs the daemon")
	}
	dir, err := os.MkdirTemp("", "artifact-daemon")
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
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir)
	cmd.Stderr, cmd.Stdout = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(base + "/v1/whoami")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not answer: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return base, log
}
