//go:build darwin || linux

package arbor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/arbor/hub"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

func TestMain(m *testing.M) {
	if os.Getenv("OVERSIRE_ARBOR_TEST_WORKER") == "1" && len(os.Args) > 3 && os.Args[1] == "arbor" && os.Args[2] == "worker" {
		if err := hub.RunWorker(context.Background(), os.Args[3:], hub.WorkerOptions{}); err != nil {
			fmt.Fprintln(os.Stderr, "worker:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestKeeperRealHub(t *testing.T) {
	t.Setenv("OVERSIRE_ARBOR_TEST_WORKER", "1")
	arborHome, err := os.MkdirTemp("", "arb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(arborHome) })
	port := freePort(t)
	cfg := fmt.Sprintf(`{"port":%d,"serve_tailnet":false}`+"\n", port)
	if err := os.WriteFile(filepath.Join(arborHome, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := config.Paths{Dir: t.TempDir()}
	if err := paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Home: arborHome}}); err != nil {
		t.Fatal(err)
	}
	ws, err := os.MkdirTemp("", "arbws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(ws) })

	rows := &fakeRows{}
	k := NewKeeper(Options{
		Paths: paths, Folders: func(context.Context) []string { return []string{ws} },
		Exe: os.Args[0], Rows: rows, Machine: "mbp", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- k.Run(ctx) }()

	var st wire.ArborState
	deadline := time.Now().Add(15 * time.Second)
	for {
		st = k.State()
		if st.State == wire.ArborRunning && st.Loopback != "" {
			break
		}
		if st.State == wire.ArborFailed {
			t.Fatalf("keeper failed: %+v", st)
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("timeout waiting for the hub; last state %+v", st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.HasPrefix(st.Loopback, "http://127.0.0.1:") || st.Owner != hubOwner {
		t.Fatalf("state = %+v", st)
	}

	client, err := NewHubClient(arborHome)
	if err != nil {
		t.Fatal(err)
	}
	info, err := client.Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	extra, err := os.MkdirTemp("", "arbws2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(extra) })
	added, err := client.AddWorkspace(ctx, info, extra)
	if err != nil {
		t.Fatalf("AddWorkspace: %v", err)
	}
	if !added.Added || added.Root == "" {
		t.Fatalf("added = %+v", added)
	}
	resp, err := http.Get(info.Loopback() + "/v1/health")
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health %d: %s", resp.StatusCode, body)
	}
	var health struct {
		Kind string `json:"kind"`
		PID  int    `json:"pid"`
	}
	if err := json.Unmarshal(body, &health); err != nil || health.Kind != "hub" || health.PID != os.Getpid() {
		t.Fatalf("health %s err %v", body, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run does not end")
	}
	if _, err := os.Stat(filepath.Join(arborHome, "server.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("server.json after stop: %v", err)
	}
}
