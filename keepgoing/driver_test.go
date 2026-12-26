package keepgoing

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/wire"
)

var asked = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

type fakeSettings struct{ s wire.ApprovalSettings }

func (f *fakeSettings) Get() wire.ApprovalSettings { return f.s }

type fakeQuestions struct {
	mu      sync.Mutex
	open    map[string]wire.DaemonQuestion
	answers []wire.QuestionAnswer
	result  wire.DaemonAnswerResult
	err     error
	touched []string
}

func (f *fakeQuestions) Lookup(id string) (wire.DaemonQuestion, wire.DaemonSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, ok := f.open[id]
	return q, wire.DaemonSession{ID: q.Session}, ok
}

func (f *fakeQuestions) AnswerSystem(_ context.Context, id string, a wire.QuestionAnswer) (wire.DaemonAnswerResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a.ID = id
	f.answers = append(f.answers, a)
	return f.result, f.err
}

func (f *fakeQuestions) Touch(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touched = append(f.touched, session)
}

type fakeSessions struct {
	mu sync.Mutex
	by map[string]*wire.SessionAuto
}

func (f *fakeSessions) Get(id string) (wire.DaemonSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.by[id]
	s := wire.DaemonSession{ID: id}
	if a != nil {
		cp := *a
		s.Auto = &cp
	}
	return s, ok
}

func (f *fakeSessions) UpdateAuto(id string, fn func(*wire.SessionAuto)) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.by[id]
	if !ok {
		return false
	}
	if a == nil {
		a = &wire.SessionAuto{KeepGoing: true}
		f.by[id] = a
	}
	fn(a)
	return true
}

type fakeRows struct{ got []wire.EventDraft }

func (f *fakeRows) AddSession(_ context.Context, _ string, d wire.EventDraft) {
	f.got = append(f.got, d)
}

func (f *fakeRows) kinds() string {
	var out []string
	for _, d := range f.got {
		out = append(out, d.Kind)
	}
	return strings.Join(out, " ")
}

type rig struct {
	d    *Driver
	set  *fakeSettings
	q    *fakeQuestions
	ses  *fakeSessions
	rows *fakeRows
	sw   *approve.Switches
	now  time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	set := wire.DefaultApprovalSettings()
	set.KeepGoing.On = true
	r := &rig{set: &fakeSettings{set}, q: &fakeQuestions{open: map[string]wire.DaemonQuestion{}, result: wire.DaemonAnswerResult{Result: wire.AnswerSent}},
		ses: &fakeSessions{by: map[string]*wire.SessionAuto{"s1": nil}}, rows: &fakeRows{}, now: asked,
		sw: approve.NewSwitches(filepath.Join(t.TempDir(), "switches.json"))}
	r.d = NewDriver(r.set, r.q, r.ses, r.rows, r.sw, func() time.Time { return r.now })
	return r
}

func goOnQuestion(id string) wire.DaemonQuestion {
	return wire.DaemonQuestion{ID: id, Session: "s1", Via: wire.ViaTurn, Answerable: true, AskedAt: asked,
		Items: []wire.DaemonQuestionItem{{ID: session.ItemReply, Text: "Shall I run the full tests now?", Kind: wire.QuestionFree}}}
}

// ask opens a question as the channel does.
func (r *rig) ask(q wire.DaemonQuestion) {
	r.q.open[q.ID] = q
	r.d.Opened(wire.DaemonSession{ID: q.Session}, q)
}

// askIn opens a question with the given session record, as the channel does.
func (r *rig) askIn(s wire.DaemonSession, q wire.DaemonQuestion) {
	r.q.open[q.ID] = q
	r.d.Opened(s, q)
}

func (r *rig) at(sec int) { r.now = asked.Add(time.Duration(sec) * time.Second) }

func (r *rig) payload(t *testing.T, i int) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.rows.got[i].Payload, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPlansAndAnswersAfterTheDelay(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	p := r.d.Plan("turn:s1:1")
	if p == nil || p.State != wire.KeepGoingPlanned || !p.AnswerAt.Equal(asked.Add(120*time.Second)) || p.Reply != "Yes, continue." || p.Limit != 3 {
		t.Fatalf("plan %+v", p)
	}
	r.at(119)
	r.d.Due(context.Background())
	if len(r.q.answers) != 0 {
		t.Fatal("answered too early")
	}
	r.at(120)
	r.d.Due(context.Background())
	if len(r.q.answers) != 1 || r.q.answers[0].Items[0].ID != session.ItemReply || r.q.answers[0].Items[0].Other != "Yes, continue." {
		t.Fatalf("answers %+v", r.q.answers)
	}
	if r.rows.kinds() != wire.KindKeepGoingAnswered {
		t.Fatalf("rows %s", r.rows.kinds())
	}
	row := r.rows.got[0]
	if row.ID != "keepgoing:turn:s1:1:answered" || row.ActorType != wire.ActorSystem || row.Summary != "Keep going answered, 1 of 3 in a row" {
		t.Fatalf("row %+v", row)
	}
	if m := r.payload(t, 0); m["inRow"] != 1.0 || m["limit"] != 3.0 || m["waitedSec"] != 120.0 || m["reply"] != "Yes, continue." {
		t.Fatalf("payload %v", m)
	}
	if a := r.ses.by["s1"]; a.Answered != 1 || a.InRow != 1 {
		t.Fatalf("auto %+v", a)
	}
	if r.d.Plan("turn:s1:1") != nil {
		t.Error("the plan is gone after the answer")
	}
	r.d.Due(context.Background())
	if len(r.q.answers) != 1 {
		t.Fatal("answered twice")
	}
}

func TestAtOnce(t *testing.T) {
	r := newRig(t)
	r.set.s.KeepGoing.AfterSec = 0
	r.ask(goOnQuestion("turn:s1:1"))
	r.d.Due(context.Background())
	if len(r.q.answers) != 1 {
		t.Fatalf("answers %+v", r.q.answers)
	}
}

func TestHumanAnswerCancels(t *testing.T) {
	r := newRig(t)
	q := goOnQuestion("turn:s1:1")
	r.ask(q)
	r.d.Closed(wire.DaemonSession{ID: "s1"}, q)
	r.at(300)
	r.d.Due(context.Background())
	if len(r.q.answers) != 0 || len(r.rows.got) != 0 || r.d.Plan(q.ID) != nil {
		t.Fatalf("answers %+v rows %s", r.q.answers, r.rows.kinds())
	}
}

func TestSameWaitCheck(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	r.q.open = map[string]wire.DaemonQuestion{"turn:s1:2": goOnQuestion("turn:s1:2")}
	r.at(300)
	r.d.Due(context.Background())
	if len(r.q.answers) != 0 || len(r.rows.got) != 0 {
		t.Fatalf("answers %+v rows %s", r.q.answers, r.rows.kinds())
	}
}

func TestLimitStops(t *testing.T) {
	r := newRig(t)
	for i := 1; i <= 3; i++ {
		id := "turn:s1:" + string(rune('0'+i))
		r.ask(goOnQuestion(id))
		r.at(120)
		r.d.Due(context.Background())
		delete(r.q.open, id)
	}
	if len(r.q.answers) != 3 {
		t.Fatalf("answers %d", len(r.q.answers))
	}
	r.ask(goOnQuestion("turn:s1:4"))
	p := r.d.Plan("turn:s1:4")
	if p == nil || p.State != wire.KeepGoingStopped || p.Reason != wire.KeepReasonLimit || p.InRow != 3 {
		t.Fatalf("plan %+v", p)
	}
	r.at(600)
	r.d.Due(context.Background())
	if len(r.q.answers) != 3 {
		t.Fatal("answered over the limit")
	}
	last := len(r.rows.got) - 1
	if r.rows.got[last].Kind != wire.KindKeepGoingSkipped || r.payload(t, last)["reason"] != "limit" || r.rows.got[last].Summary != "Keep going did not answer: limit reached" {
		t.Fatalf("row %+v", r.rows.got[last])
	}
}

func prompt(session, text string) hooks.Event {
	b, _ := json.Marshal(map[string]string{"prompt": text})
	return hooks.Event{Name: "UserPromptSubmit", Session: session, Payload: b}
}

func TestHumanPromptResetsTheCount(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	r.at(120)
	r.d.Due(context.Background())
	r.d.OnHook(prompt("s1", "Stop and wait."))
	if r.ses.by["s1"].InRow != 0 || r.d.count("s1") != 0 {
		t.Fatalf("a prompt that the daemon did not type resets the count: %+v", r.ses.by["s1"])
	}
}

func TestOwnPromptDoesNotReset(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	r.at(120)
	r.d.Due(context.Background())
	if !r.d.FromKeepGoing("s1", "Yes, continue.\n") {
		t.Fatal("the reply is marked")
	}
	if !r.d.FromKeepGoing("s1", "Yes, continue.") {
		t.Fatal("FromKeepGoing does not consume the mark")
	}
	r.d.OnHook(prompt("s1", "Yes, continue."))
	if r.ses.by["s1"].InRow != 1 || r.d.FromKeepGoing("s1", "Yes, continue.") {
		t.Fatalf("auto %+v", r.ses.by["s1"])
	}
}

func TestNotAnswerableSkips(t *testing.T) {
	r := newRig(t)
	q := goOnQuestion("turn:s1:1")
	q.Answerable = false
	r.ask(q)
	p := r.d.Plan(q.ID)
	if p == nil || p.State != wire.KeepGoingSkipped || p.Reason != wire.KeepReasonNotAnswerable {
		t.Fatalf("plan %+v", p)
	}
	if r.rows.kinds() != wire.KindKeepGoingSkipped || r.rows.got[0].Summary != "Keep going did not answer: cannot send" {
		t.Fatalf("rows %+v", r.rows.got)
	}
}

func TestOpenCodeIsNotAnswered(t *testing.T) {
	for _, harness := range []string{"opencode", "opencode2"} {
		r := newRig(t)
		q := goOnQuestion("turn:s1:1")
		r.askIn(wire.DaemonSession{ID: "s1", Harness: harness}, q)
		p := r.d.Plan(q.ID)
		if p == nil || p.State != wire.KeepGoingSkipped || p.Reason != wire.KeepReasonNotAnswerable {
			t.Fatalf("%s: plan %+v", harness, p)
		}
	}
	for _, harness := range []string{"claude", "codex"} {
		r := newRig(t)
		q := goOnQuestion("turn:s1:1")
		r.askIn(wire.DaemonSession{ID: "s1", Harness: harness}, q)
		if p := r.d.Plan(q.ID); p == nil || p.State != wire.KeepGoingPlanned {
			t.Fatalf("%s: plan %+v", harness, p)
		}
	}
}

func TestNotGoOnSkips(t *testing.T) {
	r := newRig(t)
	q := goOnQuestion("turn:s1:1")
	q.Items[0].Text = "Do you want SQLite or JSON?"
	r.ask(q)
	if p := r.d.Plan(q.ID); p == nil || p.Reason != wire.KeepReasonChoice {
		t.Fatalf("plan %+v", p)
	}
	other := goOnQuestion("form:x")
	other.Via = wire.ViaForm
	r.ask(other)
	if r.d.Plan(other.ID) != nil || len(r.rows.got) != 1 {
		t.Fatal("only a turn question gets a plan")
	}
}

func TestHold(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	p, err := r.d.Hold(context.Background(), "turn:s1:1")
	if err != nil || p.State != wire.KeepGoingHeld || p.Reason != wire.KeepReasonHeld || p.AnswerAt != nil {
		t.Fatalf("%+v %v", p, err)
	}
	if r.rows.kinds() != wire.KindKeepGoingSkipped || r.payload(t, 0)["reason"] != "held" {
		t.Fatalf("rows %+v", r.rows.got)
	}
	r.at(600)
	r.d.Due(context.Background())
	if len(r.q.answers) != 0 {
		t.Fatal("a held question gets no answer")
	}
	if _, err := r.d.Hold(context.Background(), "turn:s1:1"); err != nil || len(r.rows.got) != 1 {
		t.Fatalf("a second hold changes nothing: %v", err)
	}
}

func TestHoldWithoutPlan(t *testing.T) {
	r := newRig(t)
	if _, err := r.d.Hold(context.Background(), "turn:s1:9"); !errors.Is(err, ErrNoPlan) {
		t.Fatalf("err %v", err)
	}
	q := goOnQuestion("turn:s1:1")
	q.Answerable = false
	r.ask(q)
	if _, err := r.d.Hold(context.Background(), q.ID); !errors.Is(err, ErrNoPlan) {
		t.Fatalf("a skipped question has no plan to hold: %v", err)
	}
}

func TestSessionSwitchOff(t *testing.T) {
	r := newRig(t)
	r.ask(goOnQuestion("turn:s1:1"))
	auto, err := r.d.SetSession(context.Background(), "s1", false)
	if err != nil || auto.KeepGoing {
		t.Fatalf("%+v %v", auto, err)
	}
	if !r.sw.Off("s1") || r.d.Plan("turn:s1:1") != nil {
		t.Fatal("the switch is off and the plan is gone")
	}
	r.ask(goOnQuestion("turn:s1:2"))
	r.at(600)
	r.d.Due(context.Background())
	if r.d.Plan("turn:s1:2") != nil || len(r.q.answers) != 0 || len(r.rows.got) != 0 {
		t.Fatalf("no plan, no answer, no row: %+v", r.rows.got)
	}
	auto, err = r.d.SetSession(context.Background(), "s1", true)
	if err != nil || !auto.KeepGoing || r.sw.Off("s1") {
		t.Fatalf("%+v %v", auto, err)
	}
	if _, err := r.d.SetSession(context.Background(), "none", true); !errors.Is(err, ErrNoSession) {
		t.Fatalf("err %v", err)
	}
}

func TestGlobalOffMakesNoRow(t *testing.T) {
	r := newRig(t)
	r.set.s.KeepGoing.On = false
	q := goOnQuestion("turn:s1:1")
	q.Answerable = false
	r.ask(q)
	if r.d.Plan(q.ID) != nil || len(r.rows.got) != 0 {
		t.Fatalf("rows %+v", r.rows.got)
	}
	r.set.s.KeepGoing.On = true
	r.ask(goOnQuestion("turn:s1:2"))
	r.set.s.KeepGoing.On = false
	r.at(300)
	r.d.Due(context.Background())
	if len(r.q.answers) != 0 || len(r.rows.got) != 0 || r.d.Plan("turn:s1:2") != nil {
		t.Fatalf("a plan that waits drops when Keep going is off: %+v", r.rows.got)
	}
}

func TestSendErrorSkipsFailed(t *testing.T) {
	r := newRig(t)
	r.q.err = errors.New("no terminal")
	r.ask(goOnQuestion("turn:s1:1"))
	r.at(120)
	r.d.Due(context.Background())
	p := r.d.Plan("turn:s1:1")
	if p == nil || p.State != wire.KeepGoingSkipped || p.Reason != wire.KeepReasonFailed {
		t.Fatalf("plan %+v", p)
	}
	if r.rows.kinds() != wire.KindKeepGoingSkipped || r.payload(t, 0)["reason"] != "failed" || r.d.FromKeepGoing("s1", "Yes, continue.") {
		t.Fatalf("rows %+v", r.rows.got)
	}
	r.d.Due(context.Background())
	if len(r.q.answers) != 1 {
		t.Fatal("no second try")
	}
}

func TestAlreadyAnsweredMakesNoRow(t *testing.T) {
	r := newRig(t)
	r.q.result = wire.DaemonAnswerResult{Result: wire.AnswerAlreadyAnswered}
	r.ask(goOnQuestion("turn:s1:1"))
	r.at(120)
	r.d.Due(context.Background())
	if len(r.rows.got) != 0 || r.d.Plan("turn:s1:1") != nil || r.d.FromKeepGoing("s1", "Yes, continue.") {
		t.Fatalf("rows %+v", r.rows.got)
	}
	if a := r.ses.by["s1"]; a != nil && a.Answered != 0 {
		t.Fatalf("auto %+v", a)
	}
}

func TestSessionEndForgets(t *testing.T) {
	r := newRig(t)
	if _, err := r.d.SetSession(context.Background(), "s1", false); err != nil {
		t.Fatal(err)
	}
	r.set.s.KeepGoing.On = true
	r.d.mu.Lock()
	r.d.inRow["s1"] = 2
	r.d.sent["s1"] = "x"
	r.d.mu.Unlock()
	r.d.OnHook(prompt("s1", "Why does it fail?"))
	r.d.OnHook(hooks.Event{Name: "SessionEnd", Session: "s1"})
	if r.sw.Off("s1") || r.d.count("s1") != 0 || r.d.FromKeepGoing("s1", "x") {
		t.Fatal("the session is forgotten")
	}
	r.askIn(wire.DaemonSession{ID: "s1"}, goOnQuestion("turn:s1:1"))
	if p := r.d.Plan("turn:s1:1"); p == nil || p.State != wire.KeepGoingPlanned {
		t.Fatalf("plan %+v", p)
	}
}

func TestInquiryPromptSkips(t *testing.T) {
	r := newRig(t)
	r.d.OnHook(prompt("s1", "could it just use my authed account?"))
	r.ask(goOnQuestion("turn:s1:1"))
	p := r.d.Plan("turn:s1:1")
	if p == nil || p.State != wire.KeepGoingSkipped || p.Reason != wire.KeepReasonInquiry {
		t.Fatalf("plan %+v", p)
	}
	if r.rows.kinds() != wire.KindKeepGoingSkipped || r.payload(t, 0)["reason"] != "inquiry" ||
		r.rows.got[0].Summary != "Keep going did not answer: a reply to your question" {
		t.Fatalf("rows %+v", r.rows.got)
	}
	r.at(300)
	r.d.Due(context.Background())
	if len(r.q.answers) != 0 {
		t.Fatalf("answers %+v", r.q.answers)
	}
}

func TestTaskPromptPlans(t *testing.T) {
	r := newRig(t)
	r.d.OnHook(prompt("s1", "Can you fix the failing test?"))
	r.ask(goOnQuestion("turn:s1:1"))
	if p := r.d.Plan("turn:s1:1"); p == nil || p.State != wire.KeepGoingPlanned {
		t.Fatalf("plan %+v", p)
	}
}

func TestNextPromptClearsInquiry(t *testing.T) {
	r := newRig(t)
	r.d.OnHook(prompt("s1", "Why does the build fail?"))
	r.ask(goOnQuestion("turn:s1:1"))
	if p := r.d.Plan("turn:s1:1"); p == nil || p.Reason != wire.KeepReasonInquiry {
		t.Fatalf("plan %+v", p)
	}
	r.d.OnHook(prompt("s1", "Yes, do it."))
	r.ask(goOnQuestion("turn:s1:2"))
	if p := r.d.Plan("turn:s1:2"); p == nil || p.State != wire.KeepGoingPlanned {
		t.Fatalf("plan %+v", p)
	}
}

func TestOwnReplyIsNotInquiry(t *testing.T) {
	r := newRig(t)
	r.d.OnHook(prompt("s1", "Fix the failing test."))
	r.ask(goOnQuestion("turn:s1:1"))
	r.at(120)
	r.d.Due(context.Background())
	if len(r.q.answers) != 1 {
		t.Fatalf("answers %+v", r.q.answers)
	}
	r.d.OnHook(prompt("s1", "Yes, continue."))
	r.ask(goOnQuestion("turn:s1:2"))
	p := r.d.Plan("turn:s1:2")
	if p == nil || p.State != wire.KeepGoingPlanned || p.InRow != 1 {
		t.Fatalf("plan %+v", p)
	}
}

func TestInquiryFromTheBook(t *testing.T) {
	r := newRig(t)
	r.askIn(wire.DaemonSession{ID: "s1", Prompt: "Does it work offline?"}, goOnQuestion("turn:s1:1"))
	if p := r.d.Plan("turn:s1:1"); p == nil || p.Reason != wire.KeepReasonInquiry {
		t.Fatalf("plan %+v", p)
	}
}

func TestHookPromptWinsOverTheBook(t *testing.T) {
	r := newRig(t)
	r.d.OnHook(prompt("s1", "Fix it."))
	r.askIn(wire.DaemonSession{ID: "s1", Prompt: "Why?"}, goOnQuestion("turn:s1:1"))
	if p := r.d.Plan("turn:s1:1"); p == nil || p.State != wire.KeepGoingPlanned {
		t.Fatalf("plan %+v", p)
	}
}

func TestNotGoOnBeforeInquiry(t *testing.T) {
	r := newRig(t)
	r.d.OnHook(prompt("s1", "Why does the build fail?"))
	q := goOnQuestion("turn:s1:1")
	q.Items[0].Text = "Do you want SQLite or JSON?"
	r.ask(q)
	if p := r.d.Plan("turn:s1:1"); p == nil || p.Reason != wire.KeepReasonChoice {
		t.Fatalf("plan %+v", p)
	}
}
