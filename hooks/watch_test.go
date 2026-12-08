package hooks

import (
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func TestWatchStale(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	orca := wire.DaemonSession{ID: "s1", Harness: "claude", Sources: []string{wire.SessionSourceOrca}}
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	for _, c := range []struct {
		name  string
		state wire.HookState
		turn  *wire.DaemonSession
		at    time.Time
		call  *time.Time
		want  wire.HookProblem
	}{
		{name: "no unhooked turn", state: wire.HooksInstalled},
		{name: "an orca turn and no call", state: wire.HooksInstalled, turn: &orca, at: ago(2), want: wire.HookStale},
		{name: "an old call", state: wire.HooksInstalled, turn: &orca, at: ago(2), call: new(ago(30)), want: wire.HookStale},
		{name: "a recent call", state: wire.HooksInstalled, turn: &orca, at: ago(2), call: new(ago(5))},
		{name: "an old turn", state: wire.HooksInstalled, turn: &orca, at: ago(20)},
		{name: "a hook session", state: wire.HooksInstalled, turn: &wire.DaemonSession{Harness: "claude", Sources: []string{"orca", "hook"}}, at: ago(2)},
		{name: "a wire session", state: wire.HooksInstalled, turn: &wire.DaemonSession{Harness: "claude", Sources: []string{"wire"}}, at: ago(2)},
		{name: "another harness", state: wire.HooksInstalled, turn: &wire.DaemonSession{Harness: "pi", Sources: []string{"orca"}}, at: ago(2)},
		{name: "untrusted", state: wire.HooksUntrusted, turn: &orca, at: ago(2)},
		{name: "missing", state: wire.HooksMissing, turn: &orca, at: ago(2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := NewWatch(func() time.Time { return now })
			if c.turn != nil {
				w.OnSession(*c.turn, string(wire.PhaseWorking), c.at)
				w.OnSession(*c.turn, string(wire.PhaseDone), c.at)
			}
			if c.call != nil {
				w.Call("claude", *c.call)
			}
			st := w.Annotate([]wire.HarnessHooks{{Name: "claude", Hooks: c.state}})
			if st[0].Problem != c.want {
				t.Fatalf("problem %q, want %q", st[0].Problem, c.want)
			}
			if (c.call != nil) != (st[0].LastCall != nil) || c.call != nil && !st[0].LastCall.Equal(*c.call) {
				t.Fatalf("last call %v", st[0].LastCall)
			}
		})
	}
}

func TestWatchKeepsAnExeProblem(t *testing.T) {
	now := time.Now()
	w := NewWatch(func() time.Time { return now })
	w.OnSession(wire.DaemonSession{Harness: "claude", Sources: []string{"orca"}}, string(wire.PhaseFailed), now)
	st := w.Annotate([]wire.HarnessHooks{{Name: "claude", Hooks: wire.HooksOutdated, Problem: wire.HookExeMissing}})
	if st[0].Problem != wire.HookExeMissing {
		t.Fatalf("%+v", st[0])
	}
	var none *Watch
	none.Call("claude", now)
	none.OnSession(wire.DaemonSession{Harness: "claude"}, "done", now)
	if got := none.Annotate(st); got[0].Problem != wire.HookExeMissing {
		t.Fatalf("nil watch %+v", got)
	}
}
