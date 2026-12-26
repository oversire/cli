package pace

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/worker"
)

// Add keeps a row of the Waker.
func (f *fakeEvents) AddSession(_ context.Context, _ string, d wire.EventDraft) {
	f.rows = append(f.rows, d)
}

func (f *fakeEvents) kinds() string {
	var out []string
	for _, d := range f.rows {
		out = append(out, d.Kind)
	}
	return strings.Join(out, " ")
}

// put sets the state of the account glm and signals the watch.
func (m *fakeModel) put(st wire.PaceState) {
	m.mu.Lock()
	m.states[st.Account] = st
	m.mu.Unlock()
	select {
	case m.changes <- struct{}{}:
	default:
	}
}

// fakePlanner is the Resumer: it keeps the last plan and the kept text of each session, and plans in the book.
type fakePlanner struct {
	mu    sync.Mutex
	book  *sessions.Book
	wakes map[string]time.Time
	texts map[string]string
}

func (p *fakePlanner) PlanPace(id string, wake time.Time, text string) (wire.DaemonSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wakes[id], p.texts[id] = wake, text
	p.book.UpdateLimit(id, func(l *wire.SessionLimit) { l.Resume, l.ResumeAt, l.Cap = wire.LimitPlanned, &wake, 3 })
	return wire.DaemonSession{}, nil
}

func (p *fakePlanner) Expect(id, text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.texts[id] = text
}

func (p *fakePlanner) text(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.texts[id]
}

// fakeEngine is the worker engine and its folder: the records, the wakes and the escalations.
type fakeEngine struct {
	records     []worker.Record
	mu          sync.Mutex
	wakes       []string
	escalations []string
}

func (e *fakeEngine) List() ([]worker.Record, error) { return e.records, nil }

func (e *fakeEngine) Wake(_ context.Context, ref, text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.wakes = append(e.wakes, ref+": "+text)
	return nil
}

func (e *fakeEngine) Escalate(_ context.Context, ref, question string, reason worker.EscalationReason) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.escalations = append(e.escalations, ref+" "+string(reason)+" "+question)
	return nil
}

// fakeSender keeps the texts that the daemon sent to a session.
type fakeSender struct {
	mu   sync.Mutex
	sent []string
}

func (s *fakeSender) Send(_ context.Context, d wire.DaemonSession, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, d.ID+": "+text)
	return nil
}

// fakeHeads is the git of the worktree groups.
type fakeHeads struct{ repos []wire.ReviewRepo }

func (h *fakeHeads) GroupRepos(context.Context, string, string) ([]wire.ReviewRepo, bool, error) {
	return h.repos, true, nil
}

const groupCwd = "/ws/.wt/oversire-1068/cli"

func strp(v string) *string { return &v }

// wakeRig is a gate rig with a Waker on the fakes.
type wakeRig struct {
	*gateRig
	t      *testing.T
	plan   *fakePlanner
	sends  *fakeSender
	engine *fakeEngine
	heads  *fakeHeads
	rows   *fakeEvents
	after  wire.AfterLimitSettings
	waker  *Waker
	asker  string // the oversire session that asks the gate
}

func newWakeRig(t *testing.T) *wakeRig {
	t.Helper()
	e := &fakeEngine{records: []worker.Record{}}
	g := &gateRig{model: newModel(), stop: &stopSpy{}, data: t.TempDir(), now: t0}
	g.path = GatePath(g.data)
	clock := func() time.Time { return g.now }
	g.book = sessions.NewBook("mbp", "", nil, clock)
	g.reg = NewRegistry(g.model, g.data, g.book, e, fakeRuns{"rb_1": {ID: "rb_1", Item: wire.ItemRef{Key: "OVERSIRE-1068"}, Origin: wire.RunOriginAutopilot}}, clock)
	g.keep = NewKeeper(g.model, g.reg, g.path, g.stop, clock)
	r := &wakeRig{gateRig: g, t: t, plan: &fakePlanner{book: g.book, wakes: map[string]time.Time{}, texts: map[string]string{}}, sends: &fakeSender{}, engine: e,
		heads: &fakeHeads{repos: []wire.ReviewRepo{{Name: "cli", Commits: []wire.ReviewCommit{{SHA: "7d1e0a2"}}}}},
		rows:  &fakeEvents{}, after: wire.AfterLimitSettings{On: true, WaitSec: 60, Text: "continue", Cap: 3}}
	r.waker = NewWaker(g.model, g.reg, g.book, r.plan, r.sends, e, r.heads, r.rows, func() wire.AfterLimitSettings { return r.after }, func() time.Time { return r.now })
	return r
}

// work puts an oversire session of the item in the book, with the commits of its group.
func (r *wakeRig) work(id, key string) {
	r.session(id, "hs_"+id, "claude", wire.RuntimeOversire, key, glm)
	r.book.Apply(sessions.Patch{ID: id, At: r.now, Cwd: strp(groupCwd)})
}

// turn sets the state of a session from the wire.
func (r *wakeRig) turn(id string, state wire.SessionPhase, reason wire.SessionReason) {
	r.book.Apply(sessions.Patch{ID: id, Source: sessions.SourceWire, At: r.now, State: &state, Reason: &reason})
}

// gate is the call of `oversire pace gate` of the oversire session r.session of the rig.
func (r *wakeRig) gate() wire.PaceGateAnswer {
	r.t.Helper()
	a, err := r.keep.Gate(wire.PaceGateRequest{Harness: "claude", Session: r.asker, OversireSession: r.asker, Key: "oversire-1068"})
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

// subagentGate is the call of `oversire pace gate` of a Claude subagent: its PreToolUse binds the agent id, then
// the command registers it. The book session of the conductor has the commits of the group.
func (r *wakeRig) subagentGate(session, agent string) wire.PaceGateAnswer {
	r.t.Helper()
	r.session("cli:"+session, session, "claude", wire.RuntimeCLI, "", glm)
	r.book.Apply(sessions.Patch{ID: "cli:" + session, At: r.now, Cwd: strp(groupCwd)})
	r.reg.PreTool(paceCall("claude", session, agent, "cli:"+session, "", r.now))
	a, err := r.keep.Gate(wire.PaceGateRequest{Harness: "claude", Session: session, Key: "oversire-1068"})
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

func (r *wakeRig) pass() { r.waker.pass(context.Background()) }

func (r *wakeRig) entry(id string) (Assessed, bool) {
	for _, a := range r.reg.Entries(r.now) {
		if a.ID == id {
			return a, true
		}
	}
	return Assessed{}, false
}

// assertRow fails when the catalog does not take the rows of the rig.
func (r *wakeRig) assertRows(t *testing.T, kinds ...string) {
	t.Helper()
	if got := r.rows.kinds(); got != strings.Join(kinds, " ") {
		t.Fatalf("rows %s, want %v", got, kinds)
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range r.rows.rows {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("row %s: %v", d.Kind, p)
		}
		if d.Actor != rowActor || d.Via != rowVia || d.Item != "OVERSIRE-1068" {
			t.Errorf("row %+v", d)
		}
	}
}

func TestContinuePromptHasTheFacts(t *testing.T) {
	full := ContinuePrompt(ContinueFacts{Key: "OVERSIRE-1068", Commit: "7d1e0a2", Tool: "Bash", Input: "swift test --filter PlanMapViewTests"})
	want := "continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2. Before the park, OverSire refused this call: " +
		"Bash `swift test --filter PlanMapViewTests`. Run it again if you still need it. Run `oversire pace gate` at your next safe point."
	if full != want {
		t.Fatalf("got %q\nwant %q", full, want)
	}
	if got := ContinuePrompt(ContinueFacts{Key: "OVERSIRE-1068", Commit: "7d1e0a2"}); got != "continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2. Run `oversire pace gate` at your next safe point." {
		t.Fatalf("with no refused call: %q", got)
	}
	if got := ContinuePrompt(ContinueFacts{}); got != "continue: the pace is back. Run `oversire pace gate` at your next safe point." {
		t.Fatalf("with no fact: %q", got)
	}
	// The refused call names the shell line of a shell tool, else the input.
	refused := &Refused{Tool: "Bash", Input: `{"command":"go test ./..."}`}
	if got := ContinuePrompt(ContinueFacts{Tool: refused.Tool, Input: refused.line()}); !strings.Contains(got, "this call: Bash `go test ./...`.") || refused.Call() != "Bash `go test ./...`" {
		t.Fatalf("a shell tool: %q %q", got, refused.Call())
	}
	refused = &Refused{Tool: "Edit", Input: `{"file_path":"/x/a.go"}`}
	if refused.Call() != "Edit `{\"file_path\":\"/x/a.go\"}`" || (*Refused)(nil).Call() != "" {
		t.Fatalf("an edit: %q", refused.Call())
	}
	if got := commitText(map[string]string{"cli": "7d1e0a2", "cloud": "3f2a1b"}); got != "cli 7d1e0a2, cloud 3f2a1b" {
		t.Fatalf("two repos: %q", got)
	}
}

func TestWakerParksAtTurnEnd(t *testing.T) {
	r := newWakeRig(t)
	r.asker = "os1"
	r.work("os1", "runbook:rb_1.plan.1")
	st := r.model.set(80)
	r.turn("os1", wire.PhaseWorking, "")
	if a := r.gate(); a.Verdict != wire.PacePark {
		t.Fatalf("the gate did not answer park: %+v", a)
	}
	// The turn runs: no park.
	r.pass()
	if s, _ := r.book.Get("os1"); s.State != wire.PhaseWorking || len(r.plan.wakes) != 0 {
		t.Fatalf("a working session parked: %+v", s)
	}
	// The turn ends with PARKED.
	r.now = t0.Add(time.Minute)
	r.turn("os1", wire.PhaseWaiting, wire.ReasonTurnEnd)
	r.pass()
	s, _ := r.book.Get("os1")
	if l := s.Limit; s.State != wire.PhaseLimited || l == nil || l.Provider != wire.LimitProviderPace || l.Resume != wire.LimitPlanned || l.ResumeAt == nil ||
		!l.ResumeAt.Equal(*st.WakeAt) || l.Cap != 3 || l.Message != "Parked by pace: opencode:glm-coding-max at 80%" || slices.Contains(s.Sources, "pace") {
		t.Fatalf("session %+v limit %+v", s, l)
	}
	if !r.plan.wakes["os1"].Equal(*st.WakeAt) || r.plan.text("os1") != "continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2. Run `oversire pace gate` at your next safe point." {
		t.Fatalf("plan %v text %q", r.plan.wakes["os1"], r.plan.text("os1"))
	}
	r.assertRows(t, wire.KindPaceParked)
	if row := r.rows.rows[0]; row.ID != "pace:os1:parked:"+strconv.FormatInt(r.now.Unix(), 10) || row.Summary != "Parked OVERSIRE-1068: opencode:glm-coding-max at 80%, wake at "+st.WakeAt.In(time.Local).Format("15:04") ||
		!strings.Contains(string(row.Payload), `"kind":"session"`) || !strings.Contains(string(row.Payload), `"resume":"planned"`) {
		t.Fatalf("row %+v %s", row, row.Payload)
	}
	// A second pass parks nothing again.
	r.pass()
	r.assertRows(t, wire.KindPaceParked)
	if len(r.sends.sent) != 0 {
		t.Fatalf("a park sent %v", r.sends.sent)
	}
}

func TestWakerParkHasAPlannedResume(t *testing.T) {
	r := newWakeRig(t)
	r.asker = "os1"
	r.work("os1", "runbook:rb_1.plan.1")
	// The whole account is at its reserve, with no window: no time is known.
	st := r.model.set(80)
	st.Windows, st.Worst, st.WakeAt, st.Until = nil, "", nil, nil
	r.model.put(st)
	r.turn("os1", wire.PhaseWaiting, wire.ReasonTurnEnd)
	r.pass()
	s, _ := r.book.Get("os1")
	// The runbook engine keeps a step whose session is limited with a planned resume.
	if l := s.Limit; s.State != wire.PhaseLimited || l.Resume != wire.LimitPlanned || l.ResumeAt == nil || l.ResetsAt != nil {
		t.Fatalf("the step would end: %+v %+v", s.State, l)
	}
	if a, ok := r.entry("os1"); !ok || a.Until != nil {
		t.Fatalf("entry %+v", a.Entry)
	}
	r.assertRows(t, wire.KindPaceParked)
}

func TestWakerWakesAtResetAndOnPace(t *testing.T) {
	for _, c := range []struct {
		name   string
		wake   wire.PaceWake
		used   float64
		before bool // the time of the reset did not come
		wakes  bool
	}{
		{"reset: before the reset", wire.PaceWakeReset, 40, true, false},
		{"reset: at the reset, but the model still says at reserve", wire.PaceWakeReset, 80, false, false},
		{"reset: at the reset, the account is ahead", wire.PaceWakeReset, 40, false, true},
		{"pace: at the reset, the account is ahead", wire.PaceWakePace, 40, false, false},
		{"pace: on pace", wire.PaceWakePace, 20, false, true},
	} {
		r := newWakeRig(t)
		r.asker = "os1"
		r.work("os1", "runbook:rb_1.plan.1")
		r.model.settings.Wake = c.wake
		st := r.model.set(80)
		r.turn("os1", wire.PhaseWaiting, wire.ReasonTurnEnd)
		r.pass()
		if c.before {
			r.now = st.WakeAt.Add(-time.Second)
		} else {
			r.now = st.WakeAt.Add(time.Second)
		}
		r.model.set(c.used)
		r.pass()
		if woke := r.sends.sent != nil; woke != c.wakes {
			t.Errorf("%s: woke %v, want %v (sends %v)", c.name, woke, c.wakes, r.sends.sent)
		}
		if c.wakes {
			r.assertRows(t, wire.KindPaceParked, wire.KindPaceWoke)
		} else {
			r.assertRows(t, wire.KindPaceParked)
		}
	}
}

func TestWakerWakesAWorkerBySend(t *testing.T) {
	r := newWakeRig(t)
	r.engine.records = []worker.Record{{Session: "w1", Key: "work:OVERSIRE-1068", Harness: "claude", State: worker.StateWorking, UpdatedAt: t0}}
	r.work("w1", "work:OVERSIRE-1068")
	r.model.set(80)
	r.turn("w1", wire.PhaseWaiting, wire.ReasonTurnEnd)
	r.pass()
	if a, ok := r.entry("w1"); !ok || !a.parked() || a.Worker != worker.StateWorking {
		t.Fatalf("the worker did not park: %+v %v", a.Entry, ok)
	}
	prompt := "continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2. Run `oversire pace gate` at your next safe point."
	r.model.set(20)
	r.pass()
	if r.plan.text("w1") != prompt || !slices.Equal(r.engine.wakes, []string{"w1: " + prompt}) || r.sends.sent != nil {
		t.Fatalf("text %q wakes %v sends %v", r.plan.text("w1"), r.engine.wakes, r.sends.sent)
	}
	r.assertRows(t, wire.KindPaceParked, wire.KindPaceWoke)
	if row := r.rows.rows[1]; !strings.Contains(string(row.Payload), `"how":"send"`) || !strings.Contains(string(row.Payload), `"kind":"session"`) ||
		row.Summary != "Woke OVERSIRE-1068: opencode:glm-coding-max back on pace" {
		t.Fatalf("row %+v %s", row, row.Payload)
	}
	// The limit stays until the woken turn: a runbook step with a planned resume does not end.
	if s, _ := r.book.Get("w1"); s.State != wire.PhaseLimited || s.Limit.Resume != wire.LimitPlanned {
		t.Fatalf("after the wake: %+v", s.Limit)
	}
	r.turn("w1", wire.PhaseWorking, "")
	r.pass()
	if s, _ := r.book.Get("w1"); s.State != wire.PhaseWorking || s.Limit != nil {
		t.Fatalf("the woken turn began: %s limit %+v", s.State, s.Limit)
	}
	r.turn("w1", wire.PhaseWaiting, wire.ReasonTurnEnd)
	r.pass()
	r.assertRows(t, wire.KindPaceParked, wire.KindPaceWoke)
	if s, _ := r.book.Get("w1"); s.State != wire.PhaseWaiting {
		t.Fatalf("the woken turn ended at go: %s", s.State)
	}
}

func TestWakerPlansThePluginWake(t *testing.T) {
	r := newWakeRig(t)
	r.session("pane9", "oc9", "opencode", wire.RuntimeOrca, "runbook:rb_1.plan.1", glm)
	r.model.set(80)
	done, turnEnd := wire.PhaseDone, wire.ReasonTurnEnd
	r.book.Apply(sessions.Patch{ID: "pane9", Source: sessions.SourceHook, At: r.now, Runtime: strp(wire.RuntimeOrca), Harness: strp("opencode"), Cwd: strp(groupCwd),
		State: &done, Reason: &turnEnd})
	if a, err := r.keep.Gate(wire.PaceGateRequest{Harness: "opencode", Session: "oc9", PaneKey: "pane9", Key: "oversire-1068"}); err != nil || a.Verdict != wire.PacePark {
		t.Fatalf("the gate: %+v %v", a, err)
	}
	// The Stop of the hook parks the session at once.
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": "oc9"})
	r.waker.OnHook(hooks.Event{Harness: "opencode", Name: "Stop", Session: "pane9", Payload: raw, At: r.now})
	if a, ok := r.entry("pane9"); !ok || !a.parked() || a.Worker != "" {
		t.Fatalf("the session did not park: %+v %v", a.Entry, ok)
	}
	if s, _ := r.book.Get("pane9"); !paceLimited(s) {
		t.Fatalf("session %+v", s)
	}
	r.assertRows(t, wire.KindPaceParked)
	r.now = r.now.Add(time.Hour)
	r.model.set(20)
	r.pass()
	// The plugin sends the prompt at its next tick: the plan is due now, and the daemon sends nothing.
	if !r.plan.wakes["pane9"].Equal(r.now) || r.sends.sent != nil || r.engine.wakes != nil {
		t.Fatalf("plan %v sends %v wakes %v", r.plan.wakes, r.sends.sent, r.engine.wakes)
	}
	r.assertRows(t, wire.KindPaceParked)
	raw, _ = json.Marshal(map[string]any{"hook_event_name": "LimitResumed", "session_id": "oc9", "ok": true})
	r.waker.OnHook(hooks.Event{Harness: "opencode", Name: "LimitResumed", Session: "pane9", Payload: raw, At: r.now})
	r.assertRows(t, wire.KindPaceParked, wire.KindPaceWoke)
	if !strings.Contains(string(r.rows.rows[1].Payload), `"how":"plugin"`) {
		t.Fatalf("row %s", r.rows.rows[1].Payload)
	}
}

// cycle parks and wakes the sessions once more: the account is at the reserve, the turn ends, then the account is
// on pace and the woken turn begins. heads is the state of the commits at the park.
func (r *wakeRig) cycle(t *testing.T, ids []string, heads []wire.ReviewRepo) {
	t.Helper()
	r.heads.repos = heads
	r.now = r.now.Add(time.Minute)
	r.model.set(80)
	for _, id := range ids {
		r.turn(id, wire.PhaseWaiting, wire.ReasonTurnEnd)
	}
	r.pass()
	for _, id := range ids {
		if s, _ := r.book.Get(id); !paceLimited(s) {
			t.Fatalf("%s did not park: %+v", id, s)
		}
	}
	r.now = r.now.Add(time.Hour)
	r.model.set(20)
	r.pass()
	for _, id := range ids {
		if s, _ := r.book.Get(id); s.Limit != nil && s.Limit.Resume == wire.LimitPlanned {
			r.turn(id, wire.PhaseWorking, "")
		}
	}
	r.pass()
}

func TestWakerNeedsYouAfterThreeNoWork(t *testing.T) {
	r := newWakeRig(t)
	r.asker = "os1"
	r.work("os1", "runbook:rb_1.plan.1")
	r.engine.records = []worker.Record{{Session: "w1", Key: "work:OVERSIRE-1068", Harness: "claude", State: worker.StateWorking, UpdatedAt: t0}}
	r.work("w1", "work:OVERSIRE-1068")
	// A Claude subagent a1 of the conductor s1 asks the gate: the answer is park, so it parks.
	r.turn("os1", wire.PhaseWorking, "")
	r.turn("w1", wire.PhaseWorking, "")
	heads := []wire.ReviewRepo{{Name: "cli", Commits: []wire.ReviewCommit{{SHA: "7d1e0a2"}}}}
	r.cycle(t, []string{"os1", "w1"}, heads) // the first park of each one, then a wake
	for range 3 {
		// The conductor continued the subagent. It asks the gate again in park, and parks again.
		r.now = r.now.Add(time.Minute)
		r.model.set(80)
		if a := r.subagentGate("s1", "a1"); a.Verdict != wire.PacePark {
			t.Fatalf("the gate: %+v", a)
		}
		r.pass()
		r.cycle(t, []string{"os1", "w1"}, heads)
	}
	// The fourth park of the subagent, after three wakes with the same commits, goes to Needs you too.
	r.now = r.now.Add(time.Minute)
	r.model.set(80)
	if a := r.subagentGate("s1", "a1"); a.Verdict != wire.PacePark {
		t.Fatalf("the gate: %+v", a)
	}
	r.pass()
	if a, _ := r.entry("a1"); !a.NeedsYou || a.NoWork != 3 || a.Continues != 3 {
		t.Fatalf("the subagent: %+v", a.Entry)
	}
	if s, _ := r.book.Get("os1"); s.Limit.Resume != wire.LimitStopped || s.Limit.ResumeAt != nil {
		t.Fatalf("the book session: %+v", s.Limit)
	}
	if s, _ := r.book.Get("w1"); s.Limit.Resume != wire.LimitStopped || len(r.engine.escalations) != 1 ||
		r.engine.escalations[0] != "w1 pace OVERSIRE-1068 did no work after 3 continues of the pace. Answer to give it 3 more, or stop it." {
		t.Fatalf("the worker: %+v escalations %v", s.Limit, r.engine.escalations)
	}
	var stopped int
	for _, d := range r.rows.rows {
		if d.Kind == wire.KindPaceParked && strings.Contains(string(d.Payload), `"resume":"stopped"`) {
			stopped++
		}
	}
	if stopped != 3 {
		t.Fatalf("%d stopped rows: %s", stopped, r.rows.kinds())
	}
	cat, _ := wire.LoadEventCatalog()
	for _, d := range r.rows.rows {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("row %s: %v", d.Kind, p)
		}
	}
	// A subagent in Needs you is in the list of pace wait, and the pace does not wake it.
	out, err := r.waker.Wait(context.Background(), "s1", 30*time.Millisecond)
	if err != nil || len(out.NeedsYou) != 1 || out.NeedsYou[0].Session != "s1" || out.NeedsYou[0].Key != "OVERSIRE-1068" || out.NeedsYou[0].Continues != 3 {
		t.Fatalf("wait %+v %v", out, err)
	}
	// The park is over: the next park of the subagent is a new count.
	r.model.set(20)
	r.pass()
	if a, _ := r.entry("a1"); a.NeedsYou || a.NoWork != 0 || a.parked() {
		t.Fatalf("after the park: %+v", a.Entry)
	}
}

func TestWakerNewCommitResetsNoWork(t *testing.T) {
	r := newWakeRig(t)
	r.asker = "os1"
	r.work("os1", "runbook:rb_1.plan.1")
	r.turn("os1", wire.PhaseWorking, "")
	same := []wire.ReviewRepo{{Name: "cli", Commits: []wire.ReviewCommit{{SHA: "7d1e0a2"}}}}
	r.cycle(t, []string{"os1"}, same)
	r.cycle(t, []string{"os1"}, same)
	if a, _ := r.entry("os1"); a.NoWork != 1 || a.Continues != 2 {
		t.Fatalf("after two wakes with the same commits: %+v", a.Entry)
	}
	// The woken turn committed: the count starts again.
	r.cycle(t, []string{"os1"}, []wire.ReviewRepo{{Name: "cli", Commits: []wire.ReviewCommit{{SHA: "9f3c2b1"}}}})
	if a, _ := r.entry("os1"); a.NoWork != 0 || a.Continues != 1 {
		t.Fatalf("after a wake with a commit: %+v", a.Entry)
	}
	if s, _ := r.book.Get("os1"); s.State != wire.PhaseWorking || s.Limit != nil {
		t.Fatalf("the woken session works with no limit: %s %+v", s.State, s.Limit)
	}
}

func TestWaitListsTheSubagentsOfTheConductor(t *testing.T) {
	r := newWakeRig(t)
	r.model.set(80)
	for _, s := range []struct{ session, key string }{{"s1", "oversire-1068"}, {"s9", "oversire-1091"}} {
		if a := r.subagentGate(s.session, "a-"+s.session); a.Verdict != wire.PacePark {
			t.Fatalf("the gate: %+v", a)
		}
	}
	r.pass()
	out, err := r.waker.Wait(context.Background(), "s1", time.Second)
	if err != nil || out.Verdict != wire.PaceWait || out.Until == nil || len(out.Accounts) != 1 || out.Accounts[0].Account != glm {
		t.Fatalf("wait %+v %v", out, err)
	}
	r.model.set(20)
	r.pass()
	out, err = r.waker.Wait(context.Background(), "s1", time.Second)
	if err != nil || out.Verdict != wire.PaceGo || len(out.Continue) != 1 || len(out.NeedsYou) != 0 {
		t.Fatalf("go %+v %v", out, err)
	}
	c := out.Continue[0]
	if c.Key != "OVERSIRE-1068" || c.Session != "s1" || c.Parent != "s1" || c.Commit != "7d1e0a2" || c.ParkedAt.IsZero() ||
		c.Prompt != "continue: the pace is back. Ticket OVERSIRE-1068. Go on from commit 7d1e0a2. Run `oversire pace gate` at your next safe point." {
		t.Fatalf("continue %+v", c)
	}
	// With no session, each subagent counts.
	if out, _ = r.waker.Wait(context.Background(), "", time.Second); len(out.Continue) != 2 {
		t.Fatalf("all: %+v", out.Continue)
	}
	// The subagent leaves the list at its next go.
	r.now = r.now.Add(time.Minute)
	if a := r.subagentGate("s1", "a-s1"); a.Verdict != wire.PaceGo {
		t.Fatalf("the gate: %+v", a)
	}
	if out, _ = r.waker.Wait(context.Background(), "s1", time.Second); out.Verdict != wire.PaceGo || len(out.Continue) != 0 {
		t.Fatalf("after the go: %+v", out)
	}
}

func TestWaitGoesWhenNothingIsParkedAndOnPace(t *testing.T) {
	r := newWakeRig(t)
	r.session("cli:s1", "s1", "claude", wire.RuntimeCLI, "", glm)
	// The account of the conductor is at its reserve: the wait times out with its use and wake time.
	st := r.model.set(80)
	began := time.Now()
	out, err := r.waker.Wait(context.Background(), "s1", 60*time.Millisecond)
	if err != nil || out.Verdict != wire.PaceWait || out.Until == nil || !out.Until.Equal(*st.WakeAt) || len(out.Accounts) != 1 || time.Since(began) < 50*time.Millisecond {
		t.Fatalf("wait %+v %v", out, err)
	}
	// On pace, with no parked subagent, the conductor goes.
	r.model.set(20)
	if out, err = r.waker.Wait(context.Background(), "s1", time.Second); err != nil || out.Verdict != wire.PaceGo || out.Accounts[0].State != wire.PaceOnPace {
		t.Fatalf("go %+v %v", out, err)
	}
	// Ahead is not on pace.
	r.model.set(40)
	if out, _ = r.waker.Wait(context.Background(), "s1", 60*time.Millisecond); out.Verdict != wire.PaceWait {
		t.Fatalf("ahead: %+v", out)
	}
	// A conductor with no account and no subagent goes at once.
	if out, err = r.waker.Wait(context.Background(), "nobody", time.Second); err != nil || out.Verdict != wire.PaceGo {
		t.Fatalf("no account: %+v %v", out, err)
	}
}

func TestWaitTimesOut(t *testing.T) {
	r := newWakeRig(t)
	r.model.set(80)
	if a := r.subagentGate("s1", "a1"); a.Verdict != wire.PacePark {
		t.Fatalf("the gate: %+v", a)
	}
	r.pass()
	began := time.Now()
	out, err := r.waker.Wait(context.Background(), "s1", 80*time.Millisecond)
	if err != nil || out.Verdict != wire.PaceWait || len(out.Continue) != 0 || time.Since(began) < 70*time.Millisecond {
		t.Fatalf("wait %+v %v after %v", out, err, time.Since(began))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.waker.Wait(ctx, "s1", time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled wait: %v", err)
	}
}

func TestWaitRoute(t *testing.T) {
	r := newWakeRig(t)
	routes := r.waker.Routes()
	if len(routes) != 1 || routes[0].Pattern != "GET /v1/pace/wait" || routes[0].Access != server.LoopbackOnly {
		t.Fatalf("routes %+v", routes)
	}
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	get := func(query string) (*httptest.ResponseRecorder, wire.PaceWakeAnswer) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/pace/wait?"+query, nil))
		var a wire.PaceWakeAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return w, a
	}
	// The max is above 0 and at most 25 s.
	for _, q := range []string{"max=0s", "max=26s", "max=soon"} {
		if w, _ := get(q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	// A conductor with no account and no parked subagent goes at once: the call does not wait.
	w, a := get("max=25s&session=s1")
	if w.Code != http.StatusOK || a.Verdict != wire.PaceGo || len(a.Accounts) != 0 || len(a.Continue) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w, _ := get(""); w.Code != http.StatusOK {
		t.Fatalf("no max: %d %s", w.Code, w.Body)
	}
}
