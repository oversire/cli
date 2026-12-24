package runbook

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

// TestRuns reads and controls the runs of two daemons through the action table.
func TestRuns(t *testing.T) {
	g := newGroupRig(t)
	g.edit(settings.Projects, func(v map[string]any) {
		runtime := object(v, "runtime")
		list, _ := runtime["runbooks"].([]any)
		gated := wire.Runbook{ID: "gated", Name: "Gated", Steps: []wire.RunbookStep{
			{ID: "plan", Name: "Plan", Agent: "claude", Prompt: prompt("Plan {key}.")},
			{ID: "build", Name: "Build", Agent: "claude", Prompt: prompt("Build {key}."), PauseBefore: true},
			{ID: "review", Name: "Review", Agent: "claude", Prompt: prompt("Review {key}."), Review: &wire.Review{Fix: "fix", Rounds: 1}},
			{ID: "fix", Name: "Fix", Agent: "claude", Prompt: prompt("Fix {key}.")},
		}}
		runtime["runbooks"] = append(list, plain([]wire.Runbook{gated})...)
	})
	runs := NewRuns(g.machines, g.starter, g.books)
	book := action.NewBook(action.Options{Machine: "mbp"})
	book.Add(runs.Actions()...)

	sessionsOn := func(machine string) func() {
		return func() { g.edit(settings.Sessions, func(v map[string]any) { v["sessions"] = machine }) }
	}
	down := func(d bool) func() { return func() { g.down.Store(d) } }
	const unknown3 = "mini is offline. OverSire does not know if FAKE-3 has a run there."

	for _, tc := range []struct {
		before    func()
		verb, ask string
		id        string // the runbook of an InUse row
		want      string // a part of the answer, of its data or of the error. Empty: no error
	}{
		{verb: "status", ask: `{"key":"FAKE-1"}`, want: "FAKE-1 has no runbook run."},
		{verb: "status", ask: `{}`, want: "Give the key of an item, for example OVERSIRE-12."},
		{verb: "approve", ask: `{"key":"FAKE-1"}`, want: "FAKE-1 has no open runbook run."},
		{verb: "start", ask: `{"key":"fake-1","id":"gated"}`, want: "Gated on FAKE-1: Plan (step 1 of 4), "},
		{verb: "start", ask: `{"key":"FAKE-1"}`, want: "FAKE-1 has an open run of Gated. Stop it first."},
		{verb: "status", ask: `{"key":"fake-1"}`, want: "Gated on FAKE-1: Plan (step 1 of 4), working."},
		{verb: "markDone", ask: `{"key":"FAKE-1","step":"nope"}`, want: "Gated has no step nope."},
		{verb: "markDone", ask: `{"key":"FAKE-1","verdict":"pass"}`, want: "Only a review ends with pass or gaps."},
		{verb: "markDone", ask: `{"key":"FAKE-1","verdict":"x"}`, want: "The verdict must be done or blocked."},
		{verb: "pause", ask: `{"key":"FAKE-1"}`, want: "paused."},
		{verb: "resume", ask: `{"key":"FAKE-1"}`, want: "working."},
		{verb: "markDone", ask: `{"key":"FAKE-1"}`, want: "Build (step 2 of 4), waits for your approval."},
		{verb: "approve", ask: `{"key":"FAKE-1"}`, want: "Build (step 2 of 4), "},
		{verb: "skip", ask: `{"key":"FAKE-1"}`, want: "Review (step 3 of 4), "},
		{verb: "markDone", ask: `{"key":"FAKE-1"}`, want: "Give the verdict of the review: pass, gaps or blocked."},
		{verb: "markDone", ask: `{"key":"FAKE-1","verdict":"done"}`, want: "A review ends with pass, gaps or blocked."},
		{verb: "retry", ask: `{"key":"FAKE-1"}`, want: "The step review runs now."},
		{verb: "stop", ask: `{"key":"FAKE-1"}`, want: "stopped."},
		{verb: "status", ask: `{"key":"FAKE-1"}`, want: `"state":"stopped","machine":"mbp"`},
		{verb: "pause", ask: `{"key":"FAKE-1"}`, want: "FAKE-1 has no open runbook run."},

		{before: sessionsOn("mini"), verb: "start", ask: `{"key":"FAKE-2","id":"gated"}`, want: "Gated on FAKE-2: Plan (step 1 of 4), "},
		{verb: "status", ask: `{"key":"FAKE-2"}`, want: `"machine":"mini"`},
		{verb: "pause", ask: `{"key":"FAKE-2"}`, want: "paused."},
		{id: "gated", want: "FAKE-2 has an open run of Gated. Stop the run first."},
		// The sessions machine changed, and mini holds an open run in the memory.
		{before: sessionsOn("mbp"), verb: "status", ask: `{"key":"FAKE-3"}`, want: "FAKE-3 has no runbook run."},
		{before: down(true), verb: "status", ask: `{"key":"FAKE-2"}`, want: "mini is offline. The run of FAKE-2 is there."},
		{verb: "stop", ask: `{"key":"FAKE-2"}`, want: "mini is offline. The run of FAKE-2 is there."},
		{verb: "status", ask: `{"key":"FAKE-3"}`, want: unknown3},
		{id: "mixed", want: "mini is offline. OverSire does not know if a run there uses the runbook."},
		{id: "gated", want: "FAKE-2 has an open run of Gated. Stop the run first."},
		{before: down(false), verb: "status", ask: `{"key":"FAKE-3"}`, want: "FAKE-3 has no runbook run."},
		{verb: "stop", ask: `{"key":"FAKE-2"}`, want: "stopped."},
		{before: down(true), verb: "status", ask: `{"key":"FAKE-3"}`, want: "FAKE-3 has no runbook run."},
		{before: sessionsOn("mini"), verb: "status", ask: `{"key":"FAKE-3"}`, want: unknown3},
		{before: sessionsOn("mbp"), id: "mixed"},
	} {
		if tc.before != nil {
			tc.before()
		}
		var got string
		if tc.id != "" {
			if err := runs.InUse(t.Context(), tc.id); err != nil {
				got = err.Error()
			}
		} else if a, err := book.Run(t.Context(), "runbook."+tc.verb, action.Call{Who: byPerson, Args: json.RawMessage(tc.ask)}); err != nil {
			got = err.Error()
		} else {
			data, _ := json.Marshal(a.Data)
			got = a.Summary + " " + string(data)
		}
		g.home.e.wg.Wait()
		g.mini.e.wg.Wait()
		if !strings.Contains(got, tc.want) || tc.want == "" && got != "" {
			t.Errorf("%s %s %s: %q", tc.verb, tc.ask, tc.id, got)
		}
	}
}
