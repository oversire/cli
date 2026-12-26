package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// overseen is a live worker session with an overseer.
func overseen(id, key string) session.DaemonSession {
	s := live(id, key)
	s.Overseer = "ov1"
	return s
}

// wsRoot and groupDir are absolute on each OS.
var (
	wsRoot   = filepath.Join(os.TempDir(), "ws")
	groupDir = filepath.Join(wsRoot, ".wt", "oversire-12")
)

func startReq() StartRequest {
	return StartRequest{Key: "oversire-12", Harness: "codex", Model: "gpt-5", Dir: groupDir, Plan: "Build it.", Overseer: "ov1"}
}

func wantKind(t *testing.T, err error, k app.Kind) {
	t.Helper()
	var e *app.Refusal
	if !errors.As(err, &e) || e.Kind != k {
		t.Fatalf("want %s, got %v", k, err)
	}
}

func TestStartLaunchesAKeyedInPlaceSession(t *testing.T) {
	r := newRig(t, nil)
	req := startReq()
	req.Effort = "high"
	rec, reused, err := r.e.Start(context.Background(), req)
	if err != nil || reused {
		t.Fatalf("%v reused %v", err, reused)
	}
	if len(r.orders.launches) != 1 {
		t.Fatalf("launches %v", r.orders.launches)
	}
	l := r.orders.launches[0]
	if l.Key != "work:OVERSIRE-12" || l.Item == nil || l.Item.Key != "OVERSIRE-12" || !l.InPlace || l.Repo != groupDir ||
		l.Overseer != "ov1" || l.Agent != "codex" || l.Model != "gpt-5" || l.Effort != "high" {
		t.Fatalf("request %+v", l)
	}
	// The start waits for a free slot for the budget of the worker.
	if ord := r.orders.orders[0]; !ord.ExpiresAt.Equal(t0.Add(DefaultBudget)) {
		t.Fatalf("order %+v", ord)
	}
	if !strings.HasPrefix(l.Prompt, "Build it.") || !strings.Contains(l.Prompt, "oversire worker done --verdict done|blocked") || !strings.Contains(l.Prompt, "Do not push.") {
		t.Fatalf("prompt %q", l.Prompt)
	}
	if rec.Session != "s1" || rec.Key != "work:OVERSIRE-12" || rec.State != StateWorking || rec.Budget != DefaultBudget || !rec.StartedAt.Equal(t0) || rec.Overseer != "ov1" {
		t.Fatalf("record %+v", rec)
	}
	if saved, _ := r.store.Load("s1"); saved.Plan != "Build it." || saved.Dir != groupDir {
		t.Fatalf("saved %+v", saved)
	}
	got := r.got()
	if len(got) != 1 || got[0].Kind != KindWorkerStarted || got[0].Actor != ActorOverseer || got[0].Session != "ov1" ||
		got[0].Payload["harness"] != "codex" || got[0].Payload["reused"] != false {
		t.Fatalf("changes %+v", got)
	}
}

func TestStartRefusesBadInput(t *testing.T) {
	r := newRig(t, nil)
	for _, mod := range []func(*StartRequest){
		func(s *StartRequest) { s.Key = "" }, func(s *StartRequest) { s.Harness = "" }, func(s *StartRequest) { s.Overseer = "" },
		func(s *StartRequest) { s.Dir = "rel" }, func(s *StartRequest) { s.Budget = -1 },
	} {
		req := startReq()
		mod(&req)
		_, _, err := r.e.Start(context.Background(), req)
		wantKind(t, err, app.Invalid)
	}
	if len(r.orders.launches) != 0 {
		t.Fatal("a bad request launched")
	}
}

func TestSecondStartGivesTheLiveSession(t *testing.T) {
	r := newRig(t, nil)
	first, _, err := r.e.Start(context.Background(), startReq())
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Hour)
	r.orders.started.Reused = true
	req := startReq()
	req.Overseer, req.Budget = "ov2", 9*time.Hour
	rec, reused, err := r.e.Start(context.Background(), req)
	if err != nil || !reused {
		t.Fatalf("%v reused %v", err, reused)
	}
	if rec.Overseer != "ov2" || !rec.StartedAt.Equal(first.StartedAt) || rec.Budget != DefaultBudget || !rec.LastAction.Equal(t0.Add(time.Hour)) {
		t.Fatalf("record %+v", rec)
	}
	if all, _ := r.store.List(); len(all) != 1 {
		t.Fatalf("records %+v", all)
	}
	if got := r.got(); len(got) != 2 || got[1].Payload["reused"] != true || got[1].Session != "ov2" {
		t.Fatalf("changes %+v", got)
	}
}

func TestStartMapsARuntimeRefusal(t *testing.T) {
	r := newRig(t, nil)
	r.orders.err = runtime.ErrConflict
	_, _, err := r.e.Start(context.Background(), startReq())
	wantKind(t, err, app.Conflict)
	if len(r.got()) != 0 {
		t.Fatal("a failed start wrote a change")
	}
}

// OVERSIRE-1156: a session worker of a run starts on the account of its agent, and its record names the run.
func TestStartUsesTheAccountOfTheAgent(t *testing.T) {
	r := newRig(t, nil)
	req := startReq()
	req.Account, req.Run = "codex:glm", "r-4a44bd"
	rec, _, err := r.e.Start(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if l := r.orders.launches[0]; l.DefinedAccount != "codex:glm" {
		t.Fatalf("request %+v", l)
	}
	if saved, _ := r.store.Load("s1"); rec.Run != "r-4a44bd" || saved.Run != "r-4a44bd" {
		t.Fatalf("record %+v, saved %+v", rec, saved)
	}
}

func TestStartPassesTheRunToThePrompt(t *testing.T) {
	r := newRig(t, nil)
	req := startReq()
	req.Run = "r-4a44bd"
	if _, _, err := r.e.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if p := r.orders.launches[0].Prompt; !strings.HasPrefix(p, "Build it.") || !strings.Contains(p, "You are the worker for OVERSIRE-12 of the run r-4a44bd. An overseer reads your work and answers you.\n") ||
		!strings.Contains(p, "--report-file <file>") || strings.Contains(p, "--note") {
		t.Fatalf("prompt %q", p)
	}
}

// pacer is a fake Pacer: it holds each start, or none, and keeps the asks.
type pacer struct {
	hold  pace.PaceHold
	ok    bool
	calls [][4]string
}

func (p *pacer) Hold(_ context.Context, item, harness, defined string, work pace.PaceWork) (pace.PaceHold, bool) {
	p.calls = append(p.calls, [4]string{item, harness, defined, string(work)})
	return p.hold, p.ok
}

func TestStartHeldByThePaceLaunchesNothing(t *testing.T) {
	r := newRig(t, nil)
	p := &pacer{ok: true, hold: pace.PaceHold{Account: "codex-11111111111111111111", State: pace.PaceAhead, Text: "Codex Plus …1111 is ahead of its pace."}}
	r.e.WithPace(p)
	_, _, err := r.e.Start(context.Background(), startReq())
	var held *HeldError
	if !errors.As(err, &held) || held.Hold != p.hold || err.Error() != p.hold.Text {
		t.Fatalf("want a HeldError, got %v", err)
	}
	if len(r.orders.launches) != 0 || len(r.got()) != 0 {
		t.Fatal("a held start launched or wrote a change")
	}
	if len(p.calls) != 1 || p.calls[0] != [4]string{"OVERSIRE-12", "codex", "", string(pace.PaceWorkDelegated)} {
		t.Fatalf("the start asks the pace of the key and the harness for delegated work: %v", p.calls)
	}
	// A bad request stops before the pace.
	req := startReq()
	req.Overseer = ""
	_, _, _ = r.e.Start(context.Background(), req)
	if len(p.calls) != 1 {
		t.Fatalf("a bad request asked the pace: %v", p.calls)
	}
}

// OVERSIRE-1156: a start of a run asks the pace for a run, on the account of the agent of the worker.
func TestStartOfARunAsksThePaceForTheRun(t *testing.T) {
	r := newRig(t, nil)
	p := &pacer{ok: true, hold: pace.PaceHold{Account: "codex:11111111111111111111", State: pace.PaceAhead, Text: "ahead"}}
	r.e.WithPace(p)
	req := startReq()
	req.Run, req.Account = "r-4a44bd", "codex:glm"
	_, _, err := r.e.Start(context.Background(), req)
	var held *HeldError
	if !errors.As(err, &held) || len(r.orders.launches) != 0 {
		t.Fatalf("want a HeldError and no launch, got %v", err)
	}
	if len(p.calls) != 1 || p.calls[0] != [4]string{"OVERSIRE-12", "codex", "codex:glm", string(pace.PaceWorkRun)} {
		t.Fatalf("the start asks the pace of the account of the agent for a run: %v", p.calls)
	}
	// A start with an account and no run stays a delegated start: the account goes to the launch only.
	p.ok = false
	req.Run = ""
	if _, _, err = r.e.Start(context.Background(), req); err != nil || p.calls[1] != [4]string{"OVERSIRE-12", "codex", "", string(pace.PaceWorkDelegated)} ||
		r.orders.launches[0].DefinedAccount != "codex:glm" {
		t.Fatalf("%v %v %+v", err, p.calls, r.orders.launches[0])
	}
}

func TestStartOfALiveWorkerSkipsThePace(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	p := &pacer{ok: true, hold: pace.PaceHold{State: pace.PaceAhead, Text: "ahead"}}
	r.e.WithPace(p)
	rec, reused, err := r.e.Start(context.Background(), startReq())
	if err != nil || reused || rec.Session != "s1" {
		t.Fatalf("%+v %v reused %v", rec, err, reused)
	}
	if len(p.calls) != 0 {
		t.Fatalf("a live worker is no new start: %v", p.calls)
	}
}

func TestEachOrderHasANewID(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	if err := r.e.Send(ctx, "s1", "one"); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Send(ctx, "s1", "two"); err != nil {
		t.Fatal(err)
	}
	if len(r.orders.sends) != 2 || r.orders.sends[0].Order == r.orders.sends[1].Order || !strings.HasPrefix(r.orders.sends[0].Order, "worker-send-") ||
		!r.orders.orders[0].ExpiresAt.Equal(t0.Add(orderTTL)) {
		t.Fatalf("%+v %+v", r.orders.sends, r.orders.orders)
	}
}

func TestDoneSetsAwaitingCheck(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	r.e.Poll = 5 * time.Millisecond
	rec, err := r.e.Done(context.Background(), "OVERSIRE-12", "done", "Tests pass.")
	if err != nil || rec.State != StateAwaitingCheck || rec.Verdict != "done" || rec.Note != "Tests pass." {
		t.Fatalf("%+v %v", rec, err)
	}
	got := r.got()
	if len(got) != 1 || got[0].Kind != KindWorkerDone || got[0].Actor != ActorWorker || got[0].Session != "s1" || got[0].Payload["verdict"] != "done" {
		t.Fatalf("changes %+v", got)
	}
	w, err := r.e.Wait(context.Background(), "s1", time.Second)
	if err != nil || w.Reason != WakeDone || w.Header.Verdict != "done" || w.Header.Note != "Tests pass." {
		t.Fatalf("%+v %v", w, err)
	}
	if err := r.e.Send(context.Background(), "s1", "Fix the gaps."); err != nil {
		t.Fatal(err)
	}
	if got, err := r.e.Read(context.Background(), "s1", "overseer", 0); err != nil || got.Header.Verdict != "" {
		t.Fatalf("a stale report: %+v %v", got.Header, err)
	}
	blocked, err := r.e.Done(context.Background(), "s1", "blocked", strings.Repeat("x", 400))
	if err != nil || blocked.State != StateBlocked || len([]rune(blocked.Note)) != maxDoneNote {
		t.Fatalf("%+v %v", blocked, err)
	}
	if w, err = r.e.Wait(context.Background(), "s1", time.Second); err != nil || w.Reason != WakeDone {
		t.Fatalf("blocked: %+v %v", w, err)
	}
}

func TestDoneRefusesABadVerdict(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	_, err := r.e.Done(context.Background(), "s1", "pass", "")
	wantKind(t, err, app.Invalid)
	_, err = r.e.Done(context.Background(), "nope", "done", "")
	wantKind(t, err, app.NotFound)
}

func TestSendMarksOriginOverseer(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	if _, err := r.e.Done(ctx, "s1", "done", ""); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Minute)
	if err := r.e.Send(ctx, "OVERSIRE-12", "Fix the tests."); err != nil {
		t.Fatal(err)
	}
	s := r.orders.sends[0]
	if s.Rt != agent.RuntimeOversire || s.P.Text != "Fix the tests." || s.P.Origin != session.OriginOverseer || s.P.Session.ID != "s1" {
		t.Fatalf("%+v", s)
	}
	rec, _ := r.store.Load("s1")
	if rec.State != StateWorking || !rec.LastAction.Equal(t0.Add(time.Minute)) {
		t.Fatalf("record %+v", rec)
	}
	last := r.got()[1]
	if last.Kind != KindWorkerNudged || last.Payload["how"] != "send" || last.Actor != ActorOverseer || last.Session != "ov1" {
		t.Fatalf("change %+v", last)
	}
	wantKind(t, r.e.Send(ctx, "s1", " "), app.Invalid)
}

// TestWakeSendsAsSystem: the continue prompt of the pace is a turn of the daemon. The worker works again, and no
// row of an action of the overseer comes.
func TestWakeSendsAsSystem(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	if _, err := r.e.Done(ctx, "s1", "done", ""); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Minute)
	if err := r.e.Wake(ctx, "OVERSIRE-12", "continue: the pace is back."); err != nil {
		t.Fatal(err)
	}
	s := r.orders.sends[0]
	if s.Rt != agent.RuntimeOversire || s.P.Text != "continue: the pace is back." || s.P.Origin != session.OriginSystem || s.P.Session.ID != "s1" {
		t.Fatalf("%+v", s)
	}
	rec, _ := r.store.Load("s1")
	if rec.State != StateWorking || !rec.LastAction.IsZero() {
		t.Fatalf("record %+v: the wake is not an action of the overseer", rec)
	}
	if got := r.got(); len(got) != 1 || got[0].Kind != KindWorkerDone {
		t.Fatalf("the wake wrote a change: %+v", got)
	}
	wantKind(t, r.e.Wake(ctx, "s1", " "), app.Invalid)
}

// TestEscalateTakesPace: the daemon escalates a worker that did no work after the continues of the pace.
func TestEscalateTakesPace(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	if err := r.e.Escalate(ctx, "s1", "No work after 3 continues.", ReasonPace); err != nil {
		t.Fatal(err)
	}
	got := r.got()
	if len(got) != 1 || got[0].Kind != KindWorkerEscalated || got[0].Actor != ActorSystem || got[0].Payload["reason"] != "pace" ||
		got[0].Payload["question"] != "No work after 3 continues." {
		t.Fatalf("changes %+v", got)
	}
	if rec, _ := r.store.Load("s1"); rec.Escalation == nil || rec.Escalation.Reason != ReasonPace {
		t.Fatalf("record %+v", rec)
	}
	err := r.e.Escalate(ctx, "s1", "Q?", "other")
	wantKind(t, err, app.Invalid)
	if !strings.Contains(err.Error(), "overseer, fallback, budget or pace") {
		t.Fatalf("refusal %q", err)
	}
}

func TestAnswerSendsTheTextAsOther(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	r.watch.set("s1", runtime.Inspection{Session: session.RunnerSession{State: session.SessionWaitingInput,
		Question: &session.RunnerQuestion{ID: "q-1", Items: []session.RunnerQuestionItem{{ID: "i1", Text: "Which store?"}}}}})
	if err := r.e.Answer(ctx, "s1", Answer{Question: "q-1", Text: "Use sqlite."}); err != nil {
		t.Fatal(err)
	}
	a := r.orders.sends[0].P.Answer
	if a == nil || a.ID != "q-1" || len(a.Items) != 1 || a.Items[0].ID != "i1" || a.Items[0].Other != "Use sqlite." {
		t.Fatalf("%+v", r.orders.sends[0].P)
	}
	wantKind(t, r.e.Answer(ctx, "s1", Answer{Question: "q-9", Text: "x"}), app.Conflict)
	wantKind(t, r.e.Answer(ctx, "s1", Answer{Question: "esc-1", Text: "x"}), app.Conflict)
	wantKind(t, r.e.Answer(ctx, "s1", Answer{Question: "q-1"}), app.Invalid)

	yes := true
	if err := r.e.Answer(ctx, "s1", Answer{Permission: "p-1", Allow: &yes}); err != nil {
		t.Fatal(err)
	}
	p := r.orders.sends[1].P.Permission
	if p == nil || p.ID != "p-1" || !p.Allow {
		t.Fatalf("%+v", r.orders.sends[1].P)
	}
	wantKind(t, r.e.Answer(ctx, "s1", Answer{Permission: "p-1"}), app.Invalid)
	wantKind(t, r.e.Answer(ctx, "s1", Answer{}), app.Invalid)
	got := r.got()
	if len(got) != 2 || got[0].Kind != KindWorkerAnswered || got[0].Payload["request"] != "question" || got[1].Payload["allow"] != true {
		t.Fatalf("changes %+v", got)
	}
}

func TestInterruptCallsTheChatSource(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	if err := r.e.Interrupt(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	got := r.got()
	if r.ints.Load() != 1 || len(got) != 1 || got[0].Kind != KindWorkerNudged || got[0].Payload["how"] != "interrupt" {
		t.Fatalf("%d %+v", r.ints.Load(), got)
	}
}

func TestStopEndsTheSessionAndTheRecord(t *testing.T) {
	r := newRig(t, nil)
	ctx := context.Background()
	if _, _, err := r.e.Start(ctx, startReq()); err != nil {
		t.Fatal(err)
	}
	r.book.byID["s1"] = overseen("s1", "work:OVERSIRE-12")
	if err := r.e.Escalate(ctx, "s1", "Which db?", ReasonOverseer); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Stop(ctx, "OVERSIRE-12"); err != nil {
		t.Fatal(err)
	}
	rec, _ := r.store.Load("s1")
	if len(r.orders.stops) != 1 || r.orders.stops[0].ID != "s1" || rec.State != StateStopped || rec.Escalation != nil {
		t.Fatalf("%+v %+v", r.orders.stops, rec)
	}
}

func TestWaitUsesInspectForAnOverseenSession(t *testing.T) {
	r := newRig(t, turnsTo(2), overseen("s1", "work:OVERSIRE-12"))
	r.e.Poll = 5 * time.Millisecond
	q := func(id string) runtime.Inspection {
		return runtime.Inspection{Session: session.RunnerSession{State: session.SessionWaitingInput,
			Question: &session.RunnerQuestion{ID: id, Items: []session.RunnerQuestionItem{{ID: "i", Text: "Which store?"}}}}}
	}
	ctx := context.Background()
	r.watch.set("s1", q("q-1"))
	w, err := r.e.Wait(ctx, "s1", time.Second)
	if err != nil || w.Reason != WakeQuestion || w.Header.Request != "question q-1 Which store?" {
		t.Fatalf("%+v %v", w, err)
	}
	r.watch.set("s1", q("esc-5"))
	if w, err = r.e.Wait(ctx, "s1", 50*time.Millisecond); err != nil || w.Reason != WakeNone {
		t.Fatalf("esc: %+v %v", w, err)
	}
	r.watch.set("s1", runtime.Inspection{Session: session.RunnerSession{State: session.SessionWaitingInput}})
	if w, _ = r.e.Wait(ctx, "s1", time.Second); w.Reason != WakeInput {
		t.Fatalf("turn end: %+v", w)
	}
	r.watch.set("s1", runtime.Inspection{Session: session.RunnerSession{State: session.SessionWaitingPermission, Permission: &session.PermissionPrompt{ID: "p", Tool: "Bash", Text: "rm x"}}})
	if w, _ = r.e.Wait(ctx, "s1", time.Second); w.Reason != WakePermission || w.Header.Request != "permission p Bash rm x" {
		t.Fatalf("permission: %+v", w)
	}
	r.watch.set("s1", runtime.Inspection{Session: session.RunnerSession{State: session.SessionFailed}})
	if w, _ = r.e.Wait(ctx, "s1", time.Second); w.Reason != WakeFailed {
		t.Fatalf("failed: %+v", w)
	}
	r.watch.set("s1", runtime.Inspection{Session: session.RunnerSession{State: session.SessionDone}})
	if w, _ = r.e.Wait(ctx, "s1", time.Second); w.Reason != WakeDone {
		t.Fatalf("done: %+v", w)
	}
}

func TestHeaderTakesTokensAndTheRequestFromInspect(t *testing.T) {
	r := newRig(t, turnsTo(2), overseen("s1", "work:OVERSIRE-12"))
	r.watch.set("s1", runtime.Inspection{Tokens: 4200, Session: session.RunnerSession{State: session.SessionWaitingPermission,
		Permission: &session.PermissionPrompt{ID: "p", Tool: "Bash", Text: "npm test"}}})
	got, err := r.e.Read(context.Background(), "s1", "overseer", 0)
	if err != nil || got.Header.Tokens != 4200 || got.Header.Request != "permission p Bash npm test" {
		t.Fatalf("%+v %v", got.Header, err)
	}
	r.watch.err = runtime.ErrUnsupported
	if got, err = r.e.Read(context.Background(), "s1", "overseer", 0); err != nil || got.Header.Tokens != 0 {
		t.Fatalf("no oversight: %+v %v", got.Header, err)
	}
}

func TestEscalateRefusesASecondOpenEscalation(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	ctx := context.Background()
	if err := r.e.Escalate(ctx, "s1", "Which db?", ReasonOverseer); err != nil {
		t.Fatal(err)
	}
	wantKind(t, r.e.Escalate(ctx, "s1", "Another?", ReasonOverseer), app.Conflict)
	wantKind(t, r.e.Escalate(ctx, "s1", "", ReasonOverseer), app.Conflict)
	calls := r.watch.calls()
	if len(calls) != 1 || calls[0].Q == nil || !strings.HasPrefix(calls[0].Q.ID, "esc-") || calls[0].Q.Items[0].Text != "Which db?" || calls[0].Q.Items[0].Kind != session.QuestionFree || !calls[0].Q.Items[0].AllowsOther {
		t.Fatalf("calls %+v", calls)
	}
	got := r.got()
	if len(got) != 1 || got[0].Kind != KindWorkerEscalated || got[0].Actor != ActorOverseer || got[0].Payload["reason"] != "overseer" || got[0].Payload["question"] != "Which db?" {
		t.Fatalf("changes %+v", got)
	}
}

func TestEscalateWithNoQuestionPublishesTheOpenAsk(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	if err := r.e.Escalate(context.Background(), "s1", "", ReasonOverseer); err != nil {
		t.Fatal(err)
	}
	if calls := r.watch.calls(); len(calls) != 1 || calls[0].Q != nil {
		t.Fatalf("calls %+v", calls)
	}
	if rec, _ := r.store.Load("s1"); rec.Escalation == nil || rec.Escalation.ID != "" || rec.Escalation.Reason != ReasonOverseer {
		t.Fatalf("record %+v", rec)
	}
}

func TestEscalateMapsTheRuntimeRefusal(t *testing.T) {
	r := newRig(t, nil, overseen("s1", "work:OVERSIRE-12"))
	r.watch.escEr = runtime.ErrConflict
	wantKind(t, r.e.Escalate(context.Background(), "s1", "Q?", ReasonOverseer), app.Conflict)
	if rec, _ := r.store.Load("s1"); rec.Escalation != nil || len(r.got()) != 0 {
		t.Fatalf("a refused escalation left a trace: %+v", rec)
	}
	wantKind(t, r.e.Escalate(context.Background(), "s1", "Q?", "other"), app.Invalid)
}
