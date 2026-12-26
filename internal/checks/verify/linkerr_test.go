package verify

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// scriptRunner gives one step for each call.
type scriptRunner struct {
	mu    sync.Mutex
	steps []func(s proc.Spec) proc.Result
	calls int
}

func (r *scriptRunner) Run(_ context.Context, s proc.Spec) proc.Result {
	r.mu.Lock()
	step := r.steps[min(r.calls, len(r.steps)-1)]
	r.calls++
	r.mu.Unlock()
	return step(s)
}

func linkRig(t *testing.T, steps ...func(s proc.Spec) proc.Result) (*rig, *scriptRunner, string) {
	t.Helper()
	r := newRig(t, nil)
	sr := &scriptRunner{steps: steps}
	r.b.runner = sr
	slot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(slot, ".build"), 0o755); err != nil {
		t.Fatal(err)
	}
	return r, sr, slot
}

func (r *rig) accept(t *testing.T, argv []string, slot string, withSlot bool) checks.VerifyRun {
	t.Helper()
	var prepare func(context.Context) (Prepared, error)
	if withSlot {
		prepare = func(context.Context) (Prepared, error) { return Prepared{Dir: slot, Cleanup: func() {}}, nil }
	}
	rn := run("vr_link", "klink", checks.VerifyQueued, t0)
	rn.Tool = "swift test"
	if err := r.b.Accept(context.Background(), rn, argv, nil, "", "", func() {}, prepare); err != nil {
		t.Fatal(err)
	}
	return r.finish(t, rn.ID)
}

func TestLinkErrorRetriesClean(t *testing.T) {
	var gone []bool
	linkFail := func(s proc.Spec) proc.Result {
		_, err := os.Stat(filepath.Join(s.Dir, ".build"))
		gone = append(gone, err != nil)
		_, _ = io.WriteString(s.Out, "ld: Undefined symbols for architecture arm64\n")
		return proc.Result{Exit: 1}
	}
	pass := func(s proc.Spec) proc.Result {
		_, err := os.Stat(filepath.Join(s.Dir, ".build"))
		gone = append(gone, err != nil)
		return proc.Result{}
	}
	r, sr, slot := linkRig(t, linkFail, pass)
	done := r.accept(t, []string{"swift", "test", "--filter", "A"}, slot, true)
	if done.State != checks.VerifyPassed || sr.calls != 2 || len(gone) != 2 || gone[0] || !gone[1] {
		t.Fatalf("state %v calls %d build folder gone %v", done.State, sr.calls, gone)
	}
	log, err := r.logs.Tail("vr_link", 20)
	if err != nil || !strings.Contains(log, "link error in the slot") {
		t.Fatalf("log %q %v", log, err)
	}
}

func TestLinkErrorRetriesOnlyOnce(t *testing.T) {
	r, sr, slot := linkRig(t, func(s proc.Spec) proc.Result {
		_, _ = io.WriteString(s.Out, "ld: symbol(s) not found for architecture arm64\n")
		_ = os.MkdirAll(filepath.Join(s.Dir, ".build"), 0o755)
		return proc.Result{Exit: 1}
	})
	if done := r.accept(t, []string{"swift", "test"}, slot, true); done.State != checks.VerifyFailed || sr.calls != 2 {
		t.Fatalf("state %v calls %d", done.State, sr.calls)
	}
}

func TestLinkErrorNoRetryOutsideASlot(t *testing.T) {
	r, sr, slot := linkRig(t, func(s proc.Spec) proc.Result {
		_, _ = io.WriteString(s.Out, "Undefined symbols\n")
		return proc.Result{Exit: 1}
	})
	if done := r.accept(t, []string{"swift", "test"}, slot, false); done.State != checks.VerifyFailed || sr.calls != 1 {
		t.Fatalf("state %v calls %d", done.State, sr.calls)
	}
	if _, err := os.Stat(filepath.Join(slot, ".build")); err != nil {
		t.Fatal("a run outside a slot keeps its build folder")
	}
}

func TestLinkWatchFindsAnErrorAcrossWrites(t *testing.T) {
	w := &linkWatch{w: io.Discard}
	for _, p := range []string{"ok\nUndef", "ined sym", "bols for"} {
		_, _ = io.WriteString(w, p)
	}
	if !w.hit {
		t.Fatal("no hit")
	}
	w = &linkWatch{w: io.Discard}
	_, _ = io.WriteString(w, "Undefined behavior, no symbols\n")
	if w.hit {
		t.Fatal("false hit")
	}
}
