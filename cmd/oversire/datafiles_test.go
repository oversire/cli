package main

import (
	"context"
	"database/sql"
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

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/usage"
)

// A real daemon starts with the events.db of an old daemon. The old rows keep their seqs.
func TestDaemonMovesTheOldEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the daemon")
	}
	// A child of the daemon can still write in dir after the kill.
	dir, err := os.MkdirTemp("", "move-events")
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
	data := filepath.Join(dir, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "..", "internal", "usage", "testdata", "old-events.sql"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", "file:"+filepath.Join(data, "events.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UnixMilli()
	for _, q := range []string{
		string(schema),
		fmt.Sprintf(`INSERT INTO events (seq, id, at, seen_at, kind, actor_type, actor, via, summary)
			VALUES (41, 'old:event', %[1]d, %[1]d, 'turn.ended', 'agent', 'claude', 'hook', 'an old row')`, at),
		fmt.Sprintf(`INSERT INTO usage (seq, id, at, seen_at, machine, harness, model, session, phase, input, output, cache_read,
			cache_write_5m, cache_write_1h, reasoning) VALUES (7, 'claude:old', %[1]d, %[1]d, 'mbp', 'claude', 'm', 's1', 'work', 1, 2, 0, 0, 0, 0)`, at),
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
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
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	cmd := exec.CommandContext(ctx, bin, "daemon", "run")
	env := append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir, "HOME="+dir, "USERPROFILE="+dir, "SHELL=")
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	get := func(path string, out any) {
		t.Helper()
		for {
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
			if err == nil {
				defer resp.Body.Close()
				if err := json.NewDecoder(resp.Body).Decode(out); err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("GET %s: %s %v", path, resp.Status, err)
				}
				return
			}
			if ctx.Err() != nil {
				t.Fatalf("the daemon did not answer: %v", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	var events event.EventPage
	get("/v1/events/rows?limit=1", &events)
	if len(events.Events) != 1 || events.Events[0].ID != "old:event" || events.Events[0].Seq != 41 {
		t.Errorf("events: %+v", events.Events)
	}
	var usage usage.TokenUsageRowsPage
	get("/v1/usage/rows", &usage)
	if len(usage.Rows) != 1 || usage.Rows[0].ID != "claude:old" || usage.Next != 7 {
		t.Errorf("usage: %+v", usage)
	}

	t.Run("a command, its row and its log line have one trace", func(t *testing.T) {
		run := func(args ...string) []byte {
			t.Helper()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %v\n%s", args, err, out)
			}
			return out
		}
		file := filepath.Join(dir, "applied.json")
		if err := os.WriteFile(file, []byte(`[{"item":"TREBI-12","summary":"Merged into TREBI-10"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		run("ticket", "applied", "groom", "--file", file, "--session", "s1")
		var row event.Record
		var page event.EventPage
		get("/v1/events/rows?limit=100", &page)
		for _, e := range page.Events {
			if e.Kind == groom.KindGroomApplied {
				row = e
			}
		}
		if len(row.Trace) != 32 {
			t.Fatalf("the row has the trace %q", row.Trace)
		}
		if out := run("logs", "--trace", row.Trace); !strings.Contains(string(out), "/v1/events") {
			t.Errorf("the log of the trace has no line of the call:\n%s", out)
		}
	})
}
