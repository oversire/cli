//go:build !windows

package visor

import (
	"cmp"
	"context"
	"os"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// TestLive runs a real harness. Set OVERSIRE_LIVE=1, and OVERSIRE_LIVE_AGENT for an agent other than claude.
func TestLive(t *testing.T) {
	if os.Getenv("OVERSIRE_LIVE") != "1" {
		t.Skip("set OVERSIRE_LIVE=1 to run a real harness")
	}
	t.Parallel()
	agent := cmp.Or(os.Getenv("OVERSIRE_LIVE_AGENT"), "claude")
	repo := gitRepo(t)
	v, err := agentvisor.New(context.Background(), agentvisor.Options{Home: shortHome(t), Client: "oversire-live"})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	rt := New(Options{Runner: "live", DataDir: t.TempDir()}, v, proc.Local{}, rec)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	defer v.Close(ctx)
	defer rt.Close(ctx)
	if err := rt.Boot(ctx); err != nil {
		t.Fatal(err)
	}

	st, err := rt.Launch(ctx, runtime.Order{ID: "live"}, session.LaunchRequest{Repo: repo, Name: "LIVE-1", Agent: agent, Prompt: "Answer with the one word hello. Do not use tools."})
	ref := st.Session
	if err != nil {
		t.Fatal(err)
	}
	for {
		s, _ := rec.latest(ref.ID)
		if s.State == session.SessionWaitingInput {
			t.Logf("summary %q", s.Summary)
			break
		}
		if s.State.Ended() {
			t.Fatalf("session ended: %s", s.Error)
		}
		if ctx.Err() != nil {
			t.Fatal("no answer in time")
		}
		time.Sleep(200 * time.Millisecond)
	}
	lines, err := rt.Read(ctx, ref, 20)
	if err != nil || len(lines) < 2 {
		t.Fatalf("read %q %v", lines, err)
	}
	if err := rt.Stop(ctx, ref); err != nil {
		t.Fatal(err)
	}
}
