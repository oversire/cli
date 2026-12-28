package orca_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// sleepyOrca is a busy Orca CLI: each call but a read waits until open closes.
type sleepyOrca struct {
	open  chan struct{}
	calls sync.Map // command -> *atomic.Int64
}

func (s *sleepyOrca) count(command string) int64 {
	if n, ok := s.calls.Load(command); ok {
		return n.(*atomic.Int64).Load()
	}
	return 0
}

func (s *sleepyOrca) Run(ctx context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
	command := strings.Join(args[:2], " ")
	n, _ := s.calls.LoadOrStore(command, &atomic.Int64{})
	n.(*atomic.Int64).Add(1)
	if command != "terminal read" {
		select {
		case <-s.open:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	switch command {
	case "worktree ps":
		return []byte(`{"ok":true,"result":{"worktrees":[{"worktreeId":"r1::/wt/a","repo":"app","path":"/wt/a"}]}}`), nil, nil
	case "terminal list":
		return []byte(`{"ok":true,"result":{"terminals":[]}}`), nil, nil
	case "terminal read":
		return []byte(`{"ok":true,"result":{"terminal":{"tail":["ready"]}}}`), nil, nil
	}
	return []byte(`{"ok":true,"result":{"repos":[]}}`), nil, nil
}

// The load of OVERSIRE-425: many parallel workspace reads made many slow Orca processes, and cheap calls waited.
func TestManyWorkspaceReadsMakeOneFetch(t *testing.T) {
	slow := &sleepyOrca{open: make(chan struct{})}
	reg := runtime.NewRegistry(orca.New("/bin/orca", slow))
	mux := http.NewServeMux()
	for _, r := range server.NewRuntimes(reg, t.TempDir(), slog.New(slog.DiscardHandler), time.Now).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 32}}

	var wg sync.WaitGroup
	var good atomic.Int64
	for range 16 {
		wg.Go(func() {
			res, err := client.Get(srv.URL + "/v1/workspaces")
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			var page session.DaemonWorkspacesPage
			if json.NewDecoder(res.Body).Decode(&page) == nil && len(page.Workspaces) == 1 {
				good.Add(1)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	// A session read while the workspace fetch runs gets a free slot.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := reg.Do(ctx, orca.ID, runtime.Order{}, session.ReadPayload{Session: session.SessionRef{ID: "h1"}, Lines: 5})
	ended := good.Load()
	close(slow.open)
	if err != nil || len(res.Lines) != 1 || ended != 0 {
		t.Fatalf("read: %+v %v, %d fetches ended", res, err, ended)
	}
	wg.Wait()
	if good.Load() != 16 || slow.count("worktree ps") != 1 || slow.count("terminal list") != 1 {
		t.Fatalf("%d good, worktree ps %d, terminal list %d", good.Load(), slow.count("worktree ps"), slow.count("terminal list"))
	}
}
