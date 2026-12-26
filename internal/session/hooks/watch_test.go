package hooks

import (
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
)

func TestWatchStale(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	orca := session.DaemonSession{ID: "s1", Harness: "claude", Sources: []string{session.SessionSourceOrca}}
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	for _, c := range []struct {
		name  string
		state session.HookState
		turn  *session.DaemonSession
		at    time.Time
		call  *time.Time
		want  session.HookProblem
	}{
		{name: "no unhooked turn", state: session.HooksInstalled},
		{name: "an orca turn and no call", state: session.HooksInstalled, turn: &orca, at: ago(2), want: session.HookStale},
		{name: "an old call", state: session.HooksInstalled, turn: &orca, at: ago(2), call: new(ago(30)), want: session.HookStale},
		{name: "a recent call", state: session.HooksInstalled, turn: &orca, at: ago(2), call: new(ago(5))},
		{name: "an old turn", state: session.HooksInstalled, turn: &orca, at: ago(20)},
		{name: "a hook session", state: session.HooksInstalled, turn: &session.DaemonSession{Harness: "claude", Sources: []string{"orca", "hook"}}, at: ago(2)},
		{name: "a wire session", state: session.HooksInstalled, turn: &session.DaemonSession{Harness: "claude", Sources: []string{"wire"}}, at: ago(2)},
		{name: "another harness", state: session.HooksInstalled, turn: &session.DaemonSession{Harness: "pi", Sources: []string{"orca"}}, at: ago(2)},
		{name: "untrusted", state: session.HooksUntrusted, turn: &orca, at: ago(2)},
		{name: "missing", state: session.HooksMissing, turn: &orca, at: ago(2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := NewWatch(func() time.Time { return now })
			if c.turn != nil {
				w.OnSession(*c.turn, string(session.PhaseWorking), c.at)
				w.OnSession(*c.turn, string(session.PhaseDone), c.at)
			}
			if c.call != nil {
				w.Call("claude", *c.call)
			}
			st := w.Annotate([]session.HarnessHooks{{Name: "claude", Hooks: c.state}})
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
	w.OnSession(session.DaemonSession{Harness: "claude", Sources: []string{"orca"}}, string(session.PhaseFailed), now)
	st := w.Annotate([]session.HarnessHooks{{Name: "claude", Hooks: session.HooksOutdated, Problem: session.HookExeMissing}})
	if st[0].Problem != session.HookExeMissing {
		t.Fatalf("%+v", st[0])
	}
	var none *Watch
	none.Call("claude", now)
	none.OnSession(session.DaemonSession{Harness: "claude"}, "done", now)
	if got := none.Annotate(st); got[0].Problem != session.HookExeMissing {
		t.Fatalf("nil watch %+v", got)
	}
}
