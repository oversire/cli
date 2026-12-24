package conduct

import (
	"reflect"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func TestAllowed(t *testing.T) {
	for _, c := range []struct {
		slots, running int
		held           bool
		want           int
	}{{4, 0, false, 4}, {4, 3, false, 4}, {4, 3, true, 3}, {4, 0, true, 0}, {1, 1, true, 1}} {
		if got := Allowed(c.slots, c.running, c.held); got != c.want {
			t.Errorf("Allowed(%d, %d, %v) = %d, want %d", c.slots, c.running, c.held, got, c.want)
		}
	}
}

// mergedRun makes a run whose tickets merged after the given minutes; the rest of the n tickets is open.
func mergedRun(n int, minutes ...int) wire.ConductRun {
	r := run("r-4a44bd", wire.ConductRunning, t0)
	r.Tickets = openTickets(n)
	for i, m := range minutes {
		at := t0.Add(time.Duration(m) * time.Minute)
		r.Tickets[i].State, r.Tickets[i].Started, r.Tickets[i].Merged = wire.WorkerMerged, &t0, &at
	}
	return r
}

func TestForecastNeedsThreeMerged(t *testing.T) {
	for _, r := range []wire.ConductRun{mergedRun(5, 30, 50), mergedRun(3, 30, 50, 40), mergedRun(2, 30, 50)} {
		if f := Forecast(r, 4, t1); f != nil {
			t.Errorf("%d merged: %+v", len(r.Tickets), f)
		}
	}
	// Three merged tickets and one left give a forecast. No allowed slot gives none.
	if f := Forecast(mergedRun(4, 30, 50, 40), 0, t1); f != nil {
		t.Fatalf("%+v", f)
	}
	if f := Forecast(mergedRun(4, 30, 50, 40), 4, t1); f == nil || f.Remaining != 1 || f.MedianSec != 2400 || f.Allowed != 4 {
		t.Fatalf("%+v", f)
	}
	// A skipped ticket is not left.
	skipped := mergedRun(4, 30, 50, 40)
	skipped.Tickets[3].State = wire.WorkerSkipped
	if f := Forecast(skipped, 4, t1); f != nil {
		t.Fatalf("%+v", f)
	}
}

func TestForecastUsesTheMedianAndTheSlots(t *testing.T) {
	// Four tickets merged after 30, 50, 40 and 100 minutes: the median is 45 min. Two are left, with 3 allowed slots:
	// 2 × 45 min ÷ 3 = 30 min from now.
	f := Forecast(mergedRun(6, 30, 50, 40, 100), 3, t1)
	if f == nil || f.Remaining != 2 || f.MedianSec != 2700 || f.Allowed != 3 || !f.Done.Equal(t1.Add(30*time.Minute)) ||
		f.Text != "About 30 m: 2 tickets left, 45 m each, 3 slots." {
		t.Fatalf("%+v", f)
	}
	// One slot, one ticket left: the full median, and the singular words.
	f = Forecast(mergedRun(4, 30, 50, 40), 1, t1)
	if f == nil || f.Text != "About 40 m: 1 ticket left, 40 m each, 1 slot." {
		t.Fatalf("%+v", f)
	}
	// Long durations show the hours; a short one is under a minute.
	r := mergedRun(4, 120, 121, 122)
	if f := Forecast(r, 1, t1); f.Text != "About 2 h 1 m: 1 ticket left, 2 h 1 m each, 1 slot." {
		t.Fatalf("%s", f.Text)
	}
	if long(20*time.Second) != "under 1 m" || long(90*time.Second) != "2 m" {
		t.Fatal("the long form of a duration")
	}
}

func TestPreviewLines(t *testing.T) {
	// A dry run with a forecast: the lines are those of conduct start, then the forecast.
	until := t0.Add(2 * time.Hour)
	p := wire.ConductPreview{Run: mergedRun(5, 30, 50, 40), Allowed: 4, Account: "opencode:glm", Agents: []string{}, Problems: []string{}}
	p.Run.Forecast = Forecast(p.Run, 4, t1)
	lines := PreviewLines(p)
	want := []string{
		`Run r-4a44bd · epic 4a44bd "Critical path"`,
		"  scope    5 leaf tickets in 0 parents · oversire, cli",
		"  branch   epic-4a44bd from main in each repo",
		"  workers  subagents of the conductor · slots 4 (pace allows 4 starts now)",
		"  gates    1 localized · 2 after merges that touch merged files · 3 impacted tests of all suites, then merge to main",
		"  pace     opencode:glm lets the starts now",
		"  forecast About 20 m: 2 tickets left, 40 m each, 4 slots.",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("%q", lines)
	}
	// A held account, problems, and the other labels: one line each, after the pace.
	p.Hold = &wire.PaceHold{Account: "opencode-9c4e", State: wire.PaceAhead, Until: &until, Text: "ahead of its pace"}
	p.Allowed, p.Problems = 0, []string{"The run r-4a44bd is open for this scope.", "OVERSIRE-1081 is a ticket of the open run r-oversire-1080."}
	p.Run = run("r-4a44bd", wire.ConductRunning, t0)
	p.Run.Workers, p.Run.Agent, p.Run.AgentAccount = wire.ConductSession, "codex-general", "codex:glm"
	p.Run.Gates = wire.ConductGates{Merge: wire.MergeGateEach, Finish: wire.FinishStop, Extra: []string{"cli:go test ./..."}}
	lines = PreviewLines(p)
	want = []string{
		`Run r-4a44bd · epic 4a44bd "Critical path"`,
		"  scope    1 leaf ticket in 0 parents · oversire, cli",
		"  branch   epic-4a44bd from main in each repo",
		"  workers  session workers (codex-general, codex:glm) · slots 4 (pace holds the new starts until " + until.Local().Format("15:04") + ")",
		"  gates    1 localized · 2 after each merge · 3 impacted tests of all suites (+1 extra checks), then stop for you",
		"  pace     held: ahead of its pace",
		"  forecast none before 3 merged tickets",
		"  problem  The run r-4a44bd is open for this scope.",
		"  problem  OVERSIRE-1081 is a ticket of the open run r-oversire-1080.",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("got  %q\nwant %q", lines, want)
	}
}
