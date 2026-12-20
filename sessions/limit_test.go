package sessions

import (
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func limitedPatch(id string, d time.Duration, resets time.Time) Patch {
	st := wire.PhaseLimited
	return Patch{ID: id, Source: SourceHook, At: at(d), Runtime: ptr(wire.RuntimeCLI), Harness: ptr("opencode"), Cwd: ptr("/work"),
		State: &st, Limit: &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1308", Message: "limit", ResetsAt: &resets}}
}

func TestLimitedSticksAgainstOrca(t *testing.T) {
	b, _ := newBook("")
	resets := at(time.Hour)
	p := limitedPatch("s", 0, resets)
	p.Runtime = ptr(wire.RuntimeOrca)
	b.Apply(p)
	if s, _ := b.Get("s"); s.State != wire.PhaseLimited || s.Limit == nil {
		t.Fatalf("initial %+v", s)
	}
	done := orca("s", 10*time.Second, wire.PhaseDone)
	b.Apply(done)
	if s, _ := b.Get("s"); s.State != wire.PhaseLimited || s.Reason != "" {
		t.Fatalf("orca done won: %s/%s", s.State, s.Reason)
	}
	b.Apply(orca("s", 20*time.Second, wire.PhaseWorking))
	if s, _ := b.Get("s"); s.State != wire.PhaseWorking {
		t.Fatalf("orca working did not win: %s", s.State)
	}
}

func TestLimitFactsKeepThePlan(t *testing.T) {
	b, _ := newBook("")
	resets := at(time.Hour)
	b.Apply(limitedPatch("s", 0, resets))
	if !b.UpdateLimit("s", func(l *wire.SessionLimit) {
		l.InRow, l.Cap, l.Resume = 2, 3, wire.LimitPlanned
		ra := at(2 * time.Hour)
		l.ResumeAt = &ra
	}) {
		t.Fatal("UpdateLimit failed")
	}
	resets2 := resets.Add(time.Hour)
	b.Apply(Patch{ID: "s", Source: SourceHook, At: at(time.Second),
		Limit: &wire.SessionLimit{Provider: "zai-coding-plan", Code: "1309", Message: "second", ResetsAt: &resets2}})
	s, _ := b.Get("s")
	if s.Limit == nil || s.Limit.Code != "1309" || s.Limit.InRow != 2 || s.Limit.Cap != 3 || s.Limit.Resume != wire.LimitUnknownReset || s.Limit.ResumeAt != nil {
		t.Fatalf("limit %+v", s.Limit)
	}
}

func TestUpdateLimitSends(t *testing.T) {
	b, l := newBook("")
	if b.UpdateLimit("nope", func(*wire.SessionLimit) { t.Fatal("f ran for an unknown id") }) {
		t.Fatal("unknown id gave true")
	}
	b.Apply(orca("o", 0, wire.PhaseWorking))
	b.Flush(at(time.Minute))
	if b.UpdateLimit("o", func(*wire.SessionLimit) {}) {
		t.Fatal("a session with no limit and no limited phase gave true")
	}
	b.Apply(limitedPatch("s", 0, at(time.Hour)))
	b.Flush(at(time.Minute))
	before := len(l.events)
	var actions []string
	b.OnSend(func(_ wire.DaemonSession, action string, _ time.Time) { actions = append(actions, action) })
	if !b.UpdateLimit("s", func(x *wire.SessionLimit) { x.InRow, x.Resume = 1, wire.LimitPlanned }) {
		t.Fatal("UpdateLimit failed")
	}
	s, _ := b.Get("s")
	if s.Limit == nil || s.Limit.InRow != 1 || s.Limit.Resume != wire.LimitPlanned {
		t.Fatalf("limit %+v", s.Limit)
	}
	if len(actions) != 1 || actions[0] != ActionLimit || len(l.events) != before+1 || l.events[len(l.events)-1].Action != ActionLimit {
		t.Fatalf("actions %v events %d %+v", actions, len(l.events), l.events)
	}
	if !strings.Contains(l.events[len(l.events)-1].ID, "-limit-") {
		t.Fatalf("id %q", l.events[len(l.events)-1].ID)
	}
	// The same values send nothing.
	if !b.UpdateLimit("s", func(x *wire.SessionLimit) { x.InRow, x.Resume = 1, wire.LimitPlanned }) || len(actions) != 1 {
		t.Fatalf("same values sent: %v", actions)
	}
}

func TestPruneLimitedAfterTheReset(t *testing.T) {
	b, _ := newBook("")
	resets := at(time.Hour)
	b.Apply(limitedPatch("s", 0, resets))
	b.Prune(resets.Add(DoneTTL - time.Second))
	if _, ok := b.Get("s"); !ok {
		t.Fatal("pruned before resetsAt + DoneTTL")
	}
	b.Prune(resets.Add(DoneTTL + time.Second))
	if _, ok := b.Get("s"); ok {
		t.Fatal("not pruned after resetsAt + DoneTTL")
	}
}

func TestEndClearsLimit(t *testing.T) {
	b, _ := newBook("")
	b.Apply(limitedPatch("s", 0, at(time.Hour)))
	b.Apply(Patch{ID: "s", Source: SourceHook, At: at(time.Second), End: true})
	s, ok := b.Get("s")
	if !ok || s.Limit != nil {
		t.Fatalf("ok %v limit %+v", ok, s.Limit)
	}
}
