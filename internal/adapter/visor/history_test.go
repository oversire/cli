//go:build !windows

package visor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
	"github.com/oversire/cli/internal/session/runtime"
)

// withID tells its harness session id, then answers each prompt with one turn.
const withID = `while read -r line; do
  case "$line" in
    *'"type":"user"'*) echo '{"type":"init","session_id":"sess-1"}'; echo '{"type":"assistant","text":"hi"}'; echo '{"type":"result","subtype":"success"}';;
  esac
done`

// projects makes a Claude projects folder with the basic fixture as the transcript of sess-1.
func projects(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", "session-digest", "claude", "basic.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "projects")
	if err := os.MkdirAll(filepath.Join(root, "-wt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "-wt", "sess-1.jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func readers(root string) func(string) (digest.Reader, error) {
	return func(h string) (digest.Reader, error) {
		if h != "fake" {
			return nil, errors.New("unknown harness " + h)
		}
		return digest.NewTranscriptReader(agentwire.Claude, filepath.Dir(root)), nil
	}
}

func TestHistory(t *testing.T) {
	t.Parallel()
	f := setup(t, withID, Options{})
	root := projects(t)
	f.rt.digests = readers(root)
	ctx := context.Background()
	ref := f.launch(t, "APP-7", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)

	reg := runtime.NewRegistry(f.rt)
	res, err := reg.Do(ctx, ID, runtime.Order{ID: "o2"}, session.HistoryPayload{Session: ref})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Digest
	if d == nil || d.Source != session.DigestFromRunner || d.Harness != digest.Claude || d.Turns == 0 {
		t.Fatalf("%+v", d)
	}

	// A new runtime finds the harness session in the events of the visor.
	again := f.again(t, nil)
	again.digests = readers(root)
	if d2, err := again.History(ctx, ref, session.HistoryBudget{}); err != nil || d2.SessionID != d.SessionID {
		t.Fatal(d2, err)
	}
	if _, err := again.History(ctx, session.SessionRef{ID: "s-00"}, session.HistoryBudget{}); err == nil {
		t.Fatal("an unknown session passed")
	}
	if err := os.Remove(filepath.Join(root, "-wt", "sess-1.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := again.History(ctx, ref, session.HistoryBudget{}); err == nil || !strings.Contains(err.Error(), "no fake transcript") {
		t.Fatal(err)
	}
	again.digests = digest.ForUser
	if _, err := again.History(ctx, ref, session.HistoryBudget{}); err == nil || !strings.Contains(err.Error(), `"fake"`) {
		t.Fatal(err)
	}
}

func TestHistoryOfOldSession(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	_ = os.MkdirAll(filepath.Join(data, "sessions"), 0o700)
	_ = os.WriteFile(filepath.Join(data, "sessions", "s-0b.json"), []byte(`{"agent":"fake","harnessSession":"sess-1"}`), 0o600)
	rt := New(Options{DataDir: data}, nil, nil, nil)
	rt.digests = readers(projects(t))
	if d, err := rt.History(context.Background(), session.SessionRef{ID: "s-0b"}, session.HistoryBudget{}); err != nil || d.Turns == 0 {
		t.Fatal(d, err)
	}
}

func TestHistoryWithoutHarnessID(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	f.rt.digests = readers(t.TempDir())
	ref := f.launch(t, "APP-8", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if _, err := f.rt.History(context.Background(), ref, session.HistoryBudget{}); err == nil || !strings.Contains(err.Error(), "no fake session id") {
		t.Fatal(err)
	}
}
