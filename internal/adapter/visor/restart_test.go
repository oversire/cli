//go:build !windows

package visor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

// gated runs the first part of each turn, then waits for the file $GATE.
const gated = `while read -r line; do
  case "$line" in
    *'"type":"user"'*)
      echo '{"type":"init","session_id":"v1"}'
      echo '{"type":"assistant","text":"step1"}'
      while [ ! -f "$GATE" ]; do sleep 0.05; done
      echo '{"type":"assistant","text":"step2"}'
      echo '{"type":"result","subtype":"success","session_id":"v1"}';;
  esac
done`

// heldVisor runs the fake harness in a holder process, so a session lives through a restart of the visor.
func heldVisor(t *testing.T, home, gate string) *agentvisor.Visor {
	t.Helper()
	v, err := agentvisor.New(context.Background(), agentvisor.Options{
		Home: home, Client: "oversire-test",
		Env: map[string]string{agentwire.FakeScriptEnv: gated, "GATE": gate},
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestRestartDuringTurn restarts the daemon (the runtime and its visor) during a turn. The session goes on,
// its state stays right, and it is not "working" after the turn ends.
func TestRestartDuringTurn(t *testing.T) {
	t.Parallel()
	home, data := shortHome(t), t.TempDir()
	gate := filepath.Join(home, "gate")
	repo := gitRepo(t)
	ctx := context.Background()
	item := &session.ItemRef{Project: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ocral"}, ID: "p", Key: "APP"}, ID: "9a", Key: "APP-5", URL: "https://x/APP-5"}

	v := heldVisor(t, home, gate)
	rec := &recorder{}
	rt := New(Options{Runner: "r1", DataDir: data, Fake: true}, v, proc.Local{}, rec)
	if err := rt.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := rt.Launch(ctx, runtime.Order{ID: "o1"}, session.LaunchRequest{Repo: repo, Item: item, Agent: "fake", Prompt: "go"})
	ref := st.Session
	if err != nil {
		t.Fatal(err)
	}
	rec.wait(t, ref.ID, session.SessionWorking)
	waitFor(t, func() bool {
		lines, _ := rt.Read(ctx, ref, 10)
		return slices.Contains(lines, "step1")
	})
	rt.Close(ctx)
	if err := v.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// The daemon starts again during the turn.
	v = heldVisor(t, home, gate)
	t.Cleanup(func() { _ = v.Close(context.Background()) })
	rec = &recorder{}
	rt = New(Options{Runner: "r1", DataDir: data, Fake: true}, v, proc.Local{}, rec)
	if err := rt.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close(context.Background()) })
	s, ok := rec.latest(ref.ID)
	if !ok || s.State != session.SessionWorking || s.Order != "o1" || s.Item == nil || s.Item.Key != "APP-5" || s.Session != ref {
		t.Fatalf("after the restart %#v", s)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s = rec.wait(t, ref.ID, session.SessionWaitingInput)
	if s.Summary != "step2" || s.Error != "" {
		t.Fatalf("after the turn %#v", s)
	}
	lines, _ := rt.Read(ctx, ref, 10)
	if !slices.Equal(lines, []string{"> go", "step1", "step2"}) {
		t.Fatalf("lines %q", lines)
	}

	// The session resumes for the next turn in a new holder.
	if err := rt.Send(ctx, session.SendPayload{Session: ref, Text: "more"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"> go", "step1", "step2", "> more", "step1", "step2"}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		lines, _ := rt.Read(ctx, ref, 10)
		if slices.Equal(lines, want) {
			break
		}
		if time.Now().After(deadline) {
			s, _ := rec.latest(ref.ID)
			t.Fatalf("lines %q, state %s", lines, s.State)
		}
	}
	rec.wait(t, ref.ID, session.SessionWaitingInput)
	stop, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := rt.Stop(stop, ref); err != nil {
		t.Fatal(err)
	}
	rec.wait(t, ref.ID, session.SessionDone)
}

// spyHost records each Events call. A hook runs one time in the replay of a session.
type spyHost struct {
	Host
	mu            sync.Mutex
	calls         []eventsCall
	atUsage, atEv func()
}

type eventsCall struct {
	session string
	after   uint64
}

func (h *spyHost) SessionUsage(ctx context.Context, id string) (agentvisor.SessionUsage, error) {
	if f := h.atUsage; f != nil {
		h.atUsage = nil
		f()
	}
	return h.Host.SessionUsage(ctx, id)
}

func (h *spyHost) Events(ctx context.Context, f agentvisor.Filter, after uint64) (*agentvisor.EventStream, error) {
	h.mu.Lock()
	h.calls = append(h.calls, eventsCall{f.Session, after})
	h.mu.Unlock()
	if run := h.atEv; run != nil && f.Session != "" {
		h.atEv = nil
		run()
	}
	return h.Host.Events(ctx, f, after)
}

// TestBootAfterOtherSessions boots when the last events of the visor belong to a session of another
// backend. Boot reads only the events of its own sessions, and none of a session that ended long ago.
func TestBootAfterOtherSessions(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ctx := context.Background()
	ref := f.launch(t, "A-1", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	ended := f.launch(t, "A-2", runtime.Order{ID: "o2"})
	f.rec.wait(t, ended.ID, session.SessionWaitingInput)
	if err := f.rt.Stop(ctx, ended); err != nil {
		t.Fatal(err)
	}
	f.rec.wait(t, ended.ID, session.SessionDone)
	other, err := f.visor.Start(ctx, agentvisor.StartSpec{Harness: "fake", WorkingDir: t.TempDir(), Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		s, err := f.visor.Session(ctx, other.ID)
		return err == nil && s.State == agentvisor.StateIdle
	})
	f.rt.Close(ctx)
	info, err := f.visor.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	vid, _ := f.rt.visorID(ref.ID)

	rec, host := &recorder{}, &spyHost{Host: f.visor}
	rt := New(Options{Runner: "r1", DataDir: f.data, Fake: true}, host, proc.Local{}, rec)
	rt.now = func() time.Time { return time.Now().Add(forget + time.Hour) }
	t.Cleanup(func() { rt.Close(context.Background()) })
	if err := rt.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	if s, ok := rec.latest(ref.ID); !ok || s.State != session.SessionWaitingInput {
		t.Fatalf("after boot %#v", s)
	}
	if rt.Known(ended.ID) {
		t.Fatal("a session that ended long ago is back")
	}
	want := []eventsCall{{vid, 0}, {"", info.Seq}}
	if !slices.Equal(host.calls, want) {
		t.Fatalf("events calls %v, want %v", host.calls, want)
	}
}

// TestBootAppliesEachEventOnce runs a turn while Boot reads the events of the session.
func TestBootAppliesEachEventOnce(t *testing.T) {
	t.Parallel()
	for name, hook := range map[string]func(h *spyHost, turn func()){
		"before the last seq is read": func(h *spyHost, turn func()) { h.atUsage = turn },
		"after the last seq is read":  func(h *spyHost, turn func()) { h.atEv = turn },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, chat, Options{})
			ctx := context.Background()
			ref := f.launch(t, "A-1", runtime.Order{ID: "o1"})
			f.rec.wait(t, ref.ID, session.SessionWaitingInput)
			f.rt.Close(ctx)
			vid, _ := f.rt.visorID(ref.ID)

			host := &spyHost{Host: f.visor}
			hook(host, func() {
				if _, err := f.visor.Send(ctx, vid, agentvisor.Input{Text: "more"}); err != nil {
					t.Error(err)
				}
				waitFor(t, func() bool {
					s, err := f.visor.Session(ctx, vid)
					return err == nil && s.Turns == 2 && s.State == agentvisor.StateIdle
				})
			})
			rt := New(Options{Runner: "r1", DataDir: f.data, Fake: true}, host, proc.Local{}, &recorder{})
			t.Cleanup(func() { rt.Close(context.Background()) })
			if err := rt.Boot(ctx); err != nil {
				t.Fatal(err)
			}
			want := []string{"> go", "turn 1", "> more", "turn 2"}
			var lines []string
			waitFor(t, func() bool {
				lines, _ = rt.Read(ctx, ref, 10)
				return len(lines) >= len(want)
			})
			// A later turn shows that no event of the second turn comes again.
			if err := rt.Send(ctx, session.SendPayload{Session: ref, Text: "last"}); err != nil {
				t.Fatal(err)
			}
			want = append(want, "> last", "turn 3")
			waitFor(t, func() bool {
				lines, _ = rt.Read(ctx, ref, 10)
				return slices.Contains(lines, "turn 3")
			})
			if !slices.Equal(lines, want) {
				t.Fatalf("lines %q, want %q", lines, want)
			}
		})
	}
}
