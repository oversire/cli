package pace

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
)

// waitFor fails when ok does not come true in 3 s.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the condition did not come in 3 s")
}

func TestKeeperWritesGateFile(t *testing.T) {
	r := newGateRig(t, nil, nil)
	r.session("cli:s1", "s1", "claude", agent.RuntimeCLI, "", glm)
	r.model.set(52)
	if _, err := r.keep.Gate(PaceGateRequest{Harness: "claude", Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _ = r.keep.Run(ctx); close(done) }()
	stages := func() (Stage, []GateEntry) {
		f, ok := LoadGateFile(r.path, t0)
		if !ok {
			return StageGo, nil
		}
		return f.Entries[0].Stage, f.Entries
	}
	waitFor(t, func() bool { s, _ := stages(); return s == StageGo })
	if _, es := stages(); len(es) != 1 || es[0].Kind != KindSession || !slices.Contains(es[0].IDs, "cli:s1") || es[0].Account != glm || es[0].Label == "" || es[0].UsedPercent != 52 {
		t.Fatalf("entries %+v", es)
	}
	// A change of the model writes the new stage and the wake time.
	st := r.model.set(80)
	waitFor(t, func() bool { s, _ := stages(); return s == StagePark })
	if _, es := stages(); es[0].Until == nil || !es[0].Until.Equal(*st.WakeAt) || es[0].ReservePercent != 20 {
		t.Fatalf("entries %+v", es)
	}
	cancel()
	<-done
}

func TestKeeperInterruptsAfterThreeParkRefusals(t *testing.T) {
	r := newGateRig(t, nil, fakeRuns{"rb_1": ""})
	r.model.set(80)
	r.session("os1", "hs1", "claude", agent.RuntimeOversire, "work:OVERSIRE-1", glm)
	a, err := r.keep.Gate(PaceGateRequest{Harness: "claude", Session: "hs1", OversireSession: "os1"})
	if err != nil || a.Verdict != PacePark || a.Until == nil || a.WakeBy != WakeByDaemon || a.Registered == nil || a.Registered.Session != "hs1" {
		t.Fatalf("answer %+v %v", a, err)
	}
	refuse := func(book string) {
		r.now = r.now.Add(time.Second)
		r.keep.PreTool(paceCall("claude", "hs1", "", book, "pace", r.now))
	}
	for range 2 {
		refuse("os1")
	}
	if r.stop.count() != 0 {
		t.Fatalf("two refusals interrupted %d times", r.stop.count())
	}
	refuse("os1")
	refuse("os1")
	if got := r.stop.count(); got != 1 {
		t.Fatalf("the third refusal interrupts one time, the fourth none: %d", got)
	}
	if e, ses, ok := r.reg.Lookup(paceCall("claude", "hs1", "", "os1", "", r.now)); !ok || e.ParkRefusals != 4 || e.LastRefused == nil || e.LastRefused.Tool != "Bash" || ses.ID != "os1" {
		t.Fatalf("entry %+v session %s %v", e.Entry, ses.ID, ok)
	}
	// An OpenCode session outside the oversire runtime is not interrupted: its plugin aborts it.
	r.session("pane9", "oc9", "opencode", agent.RuntimeOrca, "runbook:rb_1.plan.1", glm)
	if _, err := r.keep.Gate(PaceGateRequest{Harness: "opencode", Session: "oc9", PaneKey: "pane9"}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		refuse("pane9")
	}
	if got := r.stop.count(); got != 1 {
		t.Fatalf("an OpenCode session on Orca: %d", got)
	}
	// A new park interrupts again.
	r.model.set(20)
	r.keep.write(r.now)
	r.model.set(80)
	r.keep.write(r.now)
	for range 3 {
		refuse("os1")
	}
	if got := r.stop.count(); got != 2 {
		t.Fatalf("the second park: %d", got)
	}
}

// OVERSIRE-1156: the gate gives the hook of the binds its verdict with the wake time of a park.
func TestGateGivesTheVerdictToTheHook(t *testing.T) {
	r := newGateRig(t, nil, nil)
	r.session("cli:s1", "s1", "claude", agent.RuntimeCLI, "", glm)
	var got []Bound
	r.reg.OnBind(func(b Bound) { got = append(got, b) })
	req := PaceGateRequest{Harness: "claude", Session: "s1", Key: "oversire-1068"}
	r.model.set(52)
	if a, err := r.keep.Gate(req); err != nil || a.Verdict != PaceGo {
		t.Fatalf("%+v %v", a, err)
	}
	// The bind comes first, then the verdict.
	if len(got) != 2 || got[0].Verdict != "" || got[1].Verdict != PaceGo || got[1].Until != nil || got[1].ID != "cli:s1" || got[1].Key != "OVERSIRE-1068" {
		t.Fatalf("binds %+v", got)
	}
	// A park gives the verdict and the wake time.
	st := r.model.set(80)
	got = nil
	if a, err := r.keep.Gate(req); err != nil || a.Verdict != PacePark {
		t.Fatalf("%+v %v", a, err)
	}
	if len(got) != 1 || got[0].Verdict != PacePark || got[0].Until == nil || !got[0].Until.Equal(*st.WakeAt) {
		t.Fatalf("binds %+v", got)
	}
	// An entry with no key tells the hook nothing.
	got = nil
	if _, err := r.keep.Gate(PaceGateRequest{Harness: "claude", Session: "s9"}); err != nil || len(got) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}
