package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/runtime/orca"
	"github.com/oversire/cli/wire"
)

// TestServeFeatures starts a test daemon with its own folder and port. whoami lists the CI features,
// and the CI route answers 503 because no app is connected.
func TestServeFeatures(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the daemon")
	}
	dir := t.TempDir()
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
	cmd.Env = append(os.Environ(), "OVERSIRE_DAEMON_HOME="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	var info wire.DaemonInfo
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
	for _, f := range []string{wire.FeatureMirrorCI, wire.FeatureCI, wire.FeatureLinks, wire.FeatureCIHistory, wire.FeatureVerifyFindings, wire.FeatureVerifyFindingsAI, wire.FeatureTestMaps, wire.FeatureCIStats} {
		if !slices.Contains(info.Features, f) {
			t.Errorf("features %v have no %q", info.Features, f)
		}
	}
	if info.Listen.Web != base {
		t.Errorf("listen.web %q", info.Listen.Web)
	}
	if resp, err := http.Get(base + "/go/item/OVERSIRE-1"); err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("go: %v %v", resp, err)
	} else {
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
	var page wire.WorktreeBindingsPage
	json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || page.Bindings == nil {
		t.Fatalf("worktree bindings gave %d %+v", resp.StatusCode, page)
	}
	resp, err = http.Get(base + "/v1/test-maps?repo=o/r")
	if err != nil {
		t.Fatal(err)
	}
	var maps wire.TestMapsPage
	json.NewDecoder(resp.Body).Decode(&maps)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || maps.Maps == nil {
		t.Fatalf("test maps gave %d %+v", resp.StatusCode, maps)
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
	var trees wire.WorktreesPage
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
