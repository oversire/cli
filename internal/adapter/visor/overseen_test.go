//go:build !windows

package visor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// counted ends each turn with a result that has usage.
const counted = `while read -r line; do
  case "$line" in
    *'"type":"user"'*) echo '{"type":"assistant","text":"ok"}'; echo '{"type":"result","subtype":"success","usage":{"input":10,"output":5}}';;
  esac
done`

// cached has all token kinds in the usage of the result.
const cached = `while read -r line; do
  case "$line" in
    *'"type":"user"'*) echo '{"type":"assistant","text":"ok"}'; echo '{"type":"result","subtype":"success","usage":{"input":10,"output":5,"cache_read":900,"cache_creation":100}}';;
  esac
done`

// metered sends usage frames before the result: three counts of one call, a second call, and a count with no id.
const metered = `while read -r line; do
  case "$line" in
    *'"type":"user"'*)
      echo '{"type":"usage","input":1,"output":1,"message_id":"m1"}'
      echo '{"type":"usage","input":2,"output":2,"message_id":"m1"}'
      echo '{"type":"usage","input":3,"output":3,"message_id":"m1"}'
      echo '{"type":"usage","input":7,"output":8,"cache_creation":20,"message_id":"m2","parent_tool_use_id":"tool_9"}'
      echo '{"type":"usage","input":99,"output":99}'
      echo '{"type":"assistant","text":"ok"}'
      echo '{"type":"result","subtype":"success","usage":{"input":10,"output":11},"models":[{"model":"m-a","input":6,"output":4},{"model":"m-b","input":4,"output":7}]}';;
  esac
done`

type turnSink chan session.VisorTurn

func (c turnSink) VisorUsage(t session.VisorTurn) { c <- t }

func (c turnSink) next(t *testing.T) session.VisorTurn {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("no usage turn")
		return session.VisorTurn{}
	}
}

func (f fixture) overseen(t *testing.T, name string) session.SessionRef {
	t.Helper()
	st, err := f.rt.Launch(context.Background(), runtime.Order{ID: "o-" + name}, session.LaunchRequest{Repo: f.repo, Name: name, Agent: "fake", Prompt: "go", Overseer: "claude-1"})
	ref := st.Session
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func (f fixture) inspect(t *testing.T, ref session.SessionRef) runtime.Inspection {
	t.Helper()
	in, err := f.rt.Inspect(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestSpecAddsTheOverseerLabelAndAuto(t *testing.T) {
	t.Parallel()
	var spy *startSpy
	f := setupWith(t, chat, Options{}, func(v *agentvisor.Visor) Host {
		spy = &startSpy{Visor: v}
		return spy
	})
	ref := f.overseen(t, "APP-20")
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	spy.mu.Lock()
	sp := spy.spec
	spy.mu.Unlock()
	if sp.Labels[labelOverseer] != "claude-1" || sp.Permissions.Mode != agentwire.PermissionAuto || sp.PromptKind != string(session.OriginOverseer) || sp.Raw["sandbox"] != "danger-full-access" {
		t.Fatalf("overseen spec %#v", sp)
	}
	plain := f.launch(t, "APP-21", runtime.Order{ID: "o2"})
	f.rec.wait(t, plain.ID, session.SessionWaitingInput)
	spy.mu.Lock()
	sp = spy.spec
	spy.mu.Unlock()
	if _, ok := sp.Labels[labelOverseer]; ok || sp.Permissions.Mode != agentwire.PermissionAsk || sp.PromptKind != "" || sp.Raw != nil {
		t.Fatalf("plain spec %#v", sp)
	}
}

func TestAdoptedSessionKeepsTheOverseer(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.overseen(t, "APP-22")
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Stop(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	again := f.again(t, nil)
	s, err := again.session(ref)
	if err != nil || s.overseer != "claude-1" {
		t.Fatalf("adopted session %+v %v", s, err)
	}
}

func TestFirstPromptOfAnOverseenStartIsOverseer(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.overseen(t, "APP-23")
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	u := userTurns(t, ref.ID, f.rt)
	if len(u) != 1 || u[0].Text != "go" || u[0].Origin != session.OriginOverseer {
		t.Fatalf("user turns %+v", u)
	}
}

func TestResultUsageAddsTokens(t *testing.T) {
	t.Parallel()
	f := setup(t, counted, Options{})
	ref := f.launch(t, "APP-24", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	waitFor(t, func() bool { return f.inspect(t, ref).Tokens == 15 })
	if err := f.rt.Send(context.Background(), session.SendPayload{Session: ref, Text: "more"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return f.inspect(t, ref).Tokens == 30 })
}

func TestResultUsageCountsCache(t *testing.T) {
	t.Parallel()
	f := setup(t, cached, Options{})
	ref := f.launch(t, "APP-24", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	waitFor(t, func() bool { return f.inspect(t, ref).Tokens == 1015 })
}

func TestRuntimeSendsVisorTurn(t *testing.T) {
	t.Parallel()
	f := setup(t, metered, Options{})
	sink := make(turnSink, 4)
	f.rt.WithUsage(sink)
	ref := f.launch(t, "APP-24", runtime.Order{ID: "o1"})
	first := sink.next(t)
	if first.Session != ref.ID || first.Harness != "fake" || first.Seq == 0 || first.At.IsZero() {
		t.Fatalf("turn %+v", first)
	}
	if first.Usage.Input != 10 || len(first.Models) != 2 || first.Models[1].Model != "m-b" {
		t.Fatalf("usage %+v models %+v", first.Usage, first.Models)
	}
	m := first.Messages
	if len(m) != 2 || m[0].MessageID != "m1" || m[0].Input != 3 || m[1].MessageID != "m2" || m[1].CacheCreation != 20 || m[1].ParentToolUseID != "tool_9" {
		t.Fatalf("messages %+v", m)
	}
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Send(context.Background(), session.SendPayload{Session: ref, Text: "more"}); err != nil {
		t.Fatal(err)
	}
	second := sink.next(t)
	if second.Seq <= first.Seq || len(second.Messages) != 2 || second.Messages[0].Input != 3 {
		t.Fatalf("the second turn starts with no old messages: %+v", second)
	}
	u, ok := f.rt.SessionUsage(context.Background(), ref.ID)
	if !ok || u.Total.Input != 20 || u.Seq < second.Seq {
		t.Fatalf("visor usage %+v %v", u, ok)
	}
	sp, ok := f.rt.SessionSpans(context.Background(), ref.ID, 0)
	if !ok || sp.Seq < second.Seq {
		t.Fatalf("visor spans %+v %v", sp, ok)
	}
	if later, ok := f.rt.SessionSpans(context.Background(), ref.ID, sp.Seq); !ok || len(later.Spans) != 0 {
		t.Fatalf("no spans after the last seq: %+v %v", later, ok)
	}
	if _, ok := f.rt.SessionSpans(context.Background(), "s-nope", 0); ok {
		t.Fatal("an unknown session gives spans")
	}
}

func TestInspectGivesTheLastTurnAndAnUnknownSessionIsNotFound(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-25", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if in := f.inspect(t, ref); in.LastTurn.IsZero() || !in.AskedAt.IsZero() {
		t.Fatalf("inspection %+v", in)
	}
	_, err := f.rt.Inspect(context.Background(), session.SessionRef{ID: "s-nope"})
	if !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestPublishHidesTheAskOfAnOverseenSession(t *testing.T) {
	t.Parallel()
	f := setup(t, asks, Options{})
	ref := f.overseen(t, "APP-26")
	s := f.rec.wait(t, ref.ID, session.SessionWaitingPermission)
	if s.Permission != nil || s.Question != nil {
		t.Fatalf("the report shows the ask: %+v", s)
	}
	in := f.inspect(t, ref)
	if in.Session.Permission == nil || in.Session.Permission.ID != "p-1" || in.AskedAt.IsZero() {
		t.Fatalf("inspection %+v", in)
	}
	f.rec.mu.Lock()
	defer f.rec.mu.Unlock()
	for _, r := range f.rec.all {
		if r.Permission != nil {
			t.Fatalf("a report shows the ask: %+v", r)
		}
	}
}

func TestEscalateNilPublishesTheOpenAsk(t *testing.T) {
	t.Parallel()
	f := setup(t, asks, Options{})
	ref := f.overseen(t, "APP-27")
	f.rec.wait(t, ref.ID, session.SessionWaitingPermission)
	if err := f.rt.Escalate(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	s, _ := f.rec.latest(ref.ID)
	if s.Permission == nil || s.Permission.ID != "p-1" {
		t.Fatalf("report %+v", s)
	}
	if err := f.rt.Send(context.Background(), session.SendPayload{Session: ref, Permission: &session.PermissionAnswer{ID: "p-1", Allow: true}}); err != nil {
		t.Fatal(err)
	}
	s = f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if s.Permission != nil {
		t.Fatalf("report %+v", s)
	}
}

func escalation(id string) *session.RunnerQuestion {
	return &session.RunnerQuestion{ID: id, AskedAt: time.Now().UTC(), Items: []session.RunnerQuestionItem{
		{ID: "q", Text: "Which database?", Kind: session.QuestionFree, AllowsOther: true}}}
}

func TestEscalateQuestionSurvivesATurnEnd(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ctx := context.Background()
	ref := f.overseen(t, "APP-28")
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Escalate(ctx, ref, escalation("esc-1")); err != nil {
		t.Fatal(err)
	}
	if s, _ := f.rec.latest(ref.ID); s.Question == nil || s.Question.ID != "esc-1" {
		t.Fatalf("report %+v", s)
	}
	if err := f.rt.Escalate(ctx, ref, escalation("esc-2")); !errors.Is(err, runtime.ErrConflict) {
		t.Fatalf("a second question: %v", err)
	}
	if err := f.rt.Escalate(ctx, ref, escalation("other")); err == nil {
		t.Fatal("an id with no esc- prefix")
	}
	// The agent writes text and ends a turn.
	if err := f.rt.Send(ctx, session.SendPayload{Session: ref, Text: "more", Origin: session.OriginOverseer}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		lines, _ := f.rt.Read(ctx, ref, 10)
		return strings.Count(strings.Join(lines, "\n"), "turn ") == 2
	})
	if s, _ := f.rec.latest(ref.ID); s.Question == nil || s.Question.ID != "esc-1" || s.State != session.SessionWaitingInput {
		t.Fatalf("report after the turn %+v", s)
	}
	if in := f.inspect(t, ref); in.Session.Question == nil || !in.AskedAt.IsZero() {
		t.Fatalf("inspection %+v", in)
	}
}

func TestEscalateAnswerGoesToTheWorkerAsUserText(t *testing.T) {
	t.Parallel()
	var host *recordingHost
	f := setupWith(t, chat, Options{}, func(v *agentvisor.Visor) Host { host = &recordingHost{Host: v}; return host })
	ctx := context.Background()
	ref := f.overseen(t, "APP-29")
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Escalate(ctx, ref, escalation("esc-1")); err != nil {
		t.Fatal(err)
	}
	a := session.QuestionAnswer{ID: "esc-1", Items: []session.QuestionAnswerItem{{ID: "q", Other: "Use SQLite."}}}
	if err := f.rt.Send(ctx, session.SendPayload{Session: ref, Answer: &a}); err != nil {
		t.Fatal(err)
	}
	if got := host.last(); got.Text != "Use SQLite." || got.Kind != string(session.OriginUser) {
		t.Fatalf("input %+v", got)
	}
	waitFor(t, func() bool { return len(userTurns(t, ref.ID, f.rt)) == 2 })
	if u := userTurns(t, ref.ID, f.rt); u[1].Text != "Use SQLite." || u[1].Origin != session.OriginUser {
		t.Fatalf("user turns %+v", u)
	}
	if s, _ := f.rec.latest(ref.ID); s.Question != nil {
		t.Fatalf("report %+v", s)
	}
	if err := f.rt.Send(ctx, session.SendPayload{Session: ref, Answer: &a}); !errors.Is(err, ErrAnswered) {
		t.Fatalf("a repeat: %v", err)
	}
}

func TestEscalateAnswerNeedsText(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ctx := context.Background()
	ref := f.overseen(t, "APP-30")
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Escalate(ctx, ref, escalation("esc-1")); err != nil {
		t.Fatal(err)
	}
	a := session.QuestionAnswer{ID: "esc-1", Items: []session.QuestionAnswerItem{{ID: "q"}}}
	if err := f.rt.Send(ctx, session.SendPayload{Session: ref, Answer: &a}); err == nil {
		t.Fatal("an empty answer")
	}
	if in := f.inspect(t, ref); in.Session.Question == nil {
		t.Fatal("the question closed")
	}
}

func TestOverseenPermissionUsesTheLongTimeout(t *testing.T) {
	t.Parallel()
	f := setup(t, asks, Options{PermissionTimeout: time.Minute, OverseenTimeout: 2 * time.Hour})
	ref := f.overseen(t, "APP-31")
	plain := f.launch(t, "APP-32", runtime.Order{ID: "o2"})
	f.rec.wait(t, ref.ID, session.SessionWaitingPermission)
	f.rec.wait(t, plain.ID, session.SessionWaitingPermission)
	for _, c := range []struct {
		ref  session.SessionRef
		want time.Duration
	}{{ref, 2 * time.Hour}, {plain, time.Minute}} {
		in := f.inspect(t, c.ref)
		if got := in.Session.Permission.ExpiresAt.Sub(in.AskedAt); got != c.want {
			t.Errorf("expiry %s, want %s", got, c.want)
		}
	}
}

func TestNewDefaultsTheOverseenTimeout(t *testing.T) {
	t.Parallel()
	if got := New(Options{}, nil, nil, nil).opts.OverseenTimeout; got != 40*time.Minute {
		t.Fatal(got)
	}
}
