//go:build !windows

package visor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// tools uses one tool in each turn, then answers.
const tools = `n=0
while read -r line; do
  case "$line" in
    *'"type":"user"'*) n=$((n+1))
      echo "{\"type\":\"tool\",\"id\":\"t$n\",\"name\":\"Bash\",\"input\":\"npm test $n\",\"output\":\"\",\"status\":\"started\"}"
      echo "{\"type\":\"tool\",\"id\":\"t$n\",\"name\":\"Bash\",\"input\":\"npm test $n\",\"output\":\"ok\",\"status\":\"completed\"}"
      echo "{\"type\":\"assistant\",\"text\":\"turn $n\"}"
      echo '{"type":"result","subtype":"success"}';;
  esac
done`

type brief struct {
	seq  int
	role session.TurnRole
	text string
}

func briefs(ts []session.SessionTurn) []brief {
	out := make([]brief, len(ts))
	for i, t := range ts {
		text := t.Text
		if t.Tool != nil {
			text = t.Tool.Name + " " + string(t.Tool.Status) + " " + t.Tool.Input + " " + t.Tool.Summary
		}
		out[i] = brief{t.Seq, t.Role, text}
	}
	return out
}

func equal(t *testing.T, got []session.SessionTurn, want ...brief) {
	t.Helper()
	b := briefs(got)
	if len(b) != len(want) {
		t.Fatalf("turns %+v, want %+v", b, want)
	}
	for i := range b {
		if b[i] != want[i] {
			t.Fatalf("turns %+v, want %+v", b, want)
		}
	}
}

func next(t *testing.T, live <-chan session.SessionTurn) session.SessionTurn {
	t.Helper()
	select {
	case tu, ok := <-live:
		if !ok {
			t.Fatal("the live turns ended")
		}
		return tu
	case <-time.After(5 * time.Second):
		t.Fatal("no live turn")
	}
	return session.SessionTurn{}
}

func TestChatTurns(t *testing.T) {
	t.Parallel()
	f := setup(t, tools, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ref := f.launch(t, "APP-9", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)

	src, err := f.rt.Chat(ctx, session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	history, live, err := src.Turns(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, history,
		brief{1, session.RoleUser, "go"},
		brief{2, session.RoleTool, "Bash done npm test 1 ok"},
		brief{3, session.RoleAssistant, "turn 1"})

	if err := src.Send(ctx, "more"); err != nil {
		t.Fatal(err)
	}
	var got []session.SessionTurn
	for len(got) < 4 {
		got = append(got, next(t, live))
	}
	equal(t, got,
		brief{4, session.RoleUser, "more"},
		brief{5, session.RoleTool, "Bash running npm test 2 "},
		brief{5, session.RoleTool, "Bash done npm test 2 ok"},
		brief{6, session.RoleAssistant, "turn 2"})

	// after gives only the newer turns. The log keeps the last state of a tool turn.
	newer, _, err := src.Turns(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, newer, brief{5, session.RoleTool, "Bash done npm test 2 ok"}, brief{6, session.RoleAssistant, "turn 2"})

	if err := f.rt.Stop(ctx, ref); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-live:
		if ok {
			t.Fatal("a turn after the stop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the live turns did not end with the session")
	}

	// A new runtime builds the turns from the events of the visor: the same seqs, and no live turns.
	again := f.again(t, nil)
	src, _ = again.Chat(ctx, session.DaemonSession{ID: ref.ID})
	history, live, err = src.Turns(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, history, brief{4, session.RoleUser, "more"}, brief{5, session.RoleTool, "Bash done npm test 2 ok"}, brief{6, session.RoleAssistant, "turn 2"})
	if _, ok := <-live; ok {
		t.Fatal("live turns after a restart")
	}

}

func TestChatOfOldSession(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	_ = os.MkdirAll(filepath.Join(data, "sessions"), 0o700)
	lines := `{"seq":1,"role":"user","at":"2026-01-01T00:00:00Z","text":"go"}
{"seq":2,"role":"tool","at":"2026-01-01T00:00:00Z","tool":{"name":"Bash","status":"running"}}
{"seq":2,"role":"tool","at":"2026-01-01T00:00:00Z","tool":{"name":"Bash","status":"done"}}
`
	_ = os.WriteFile(filepath.Join(data, "sessions", "s-0c.turns.jsonl"), []byte(lines), 0o600)
	rt := New(Options{DataDir: data}, nil, nil, nil)
	src, _ := rt.Chat(context.Background(), session.DaemonSession{ID: "s-0c"})
	history, live, err := src.Turns(context.Background(), 0)
	if err != nil || len(history) != 2 || history[1].Tool.Status != session.ToolDone {
		t.Fatalf("%+v %v", history, err)
	}
	if _, ok := <-live; ok {
		t.Fatal("live turns of an old session")
	}
}

func TestChatDeltasThenFullBlock(t *testing.T) {
	t.Parallel()
	f := setup(t, tools, Options{})
	ref := f.launch(t, "APP-9", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	f.rt.mu.Lock()
	s := f.rt.sessions[ref.ID]
	f.rt.mu.Unlock()
	for _, ev := range []agentwire.Event{
		{Type: agentwire.EventAssistant, Text: "Hel", Delta: true},
		{Type: agentwire.EventAssistant, Text: "lo.", Delta: true},
		{Type: agentwire.EventAssistant, Text: "Hello."},
		{Type: agentwire.EventAssistant, Text: "Only", Delta: true},
		{Type: agentwire.EventResult},
	} {
		s.mu.Lock()
		s.handle(ev, time.Now())
		s.mu.Unlock()
	}
	src, err := f.rt.Chat(context.Background(), session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	history, _, err := src.Turns(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, history, brief{4, session.RoleAssistant, "Hello."}, brief{5, session.RoleAssistant, "Only"})
}

func TestChatNonTextEventsKeepTheBlock(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-9", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	f.rt.mu.Lock()
	s := f.rt.sessions[ref.ID]
	f.rt.mu.Unlock()
	one := 1
	for _, ev := range []agentvisor.Event{
		{Type: agentvisor.EventAssistant, Text: "Hel", Delta: true},
		{Type: agentvisor.EventStatus, Status: "running", Background: &one},
		{Type: agentvisor.EventThought, Text: "plan", Delta: true},
		{Type: agentvisor.EventLimits},
		{Type: agentvisor.EventAssistant, Text: "lo.", Delta: true},
		{Type: agentvisor.EventAssistant, Text: "Hello."},
		{Type: agentvisor.EventResult},
	} {
		s.apply(ev)
	}
	src, err := f.rt.Chat(context.Background(), session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	history, _, err := src.Turns(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, history, brief{3, session.RoleAssistant, "Hello."})
}

// thoughts sends a thought before the answer of each turn.
const thoughts = `n=0
while read -r line; do
  case "$line" in
    *'"type":"user"'*) n=$((n+1))
      echo '{"type":"thought","text":"plan","delta":true}'
      echo '{"type":"thought","text":"plan"}'
      echo "{\"type\":\"assistant\",\"text\":\"turn $n\"}"
      echo '{"type":"result","subtype":"success"}';;
  esac
done`

func TestThoughtIsNotAChatTurn(t *testing.T) {
	t.Parallel()
	f := setup(t, thoughts, Options{})
	ref := f.launch(t, "APP-9", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	lines, err := f.rt.Read(context.Background(), ref, 200)
	if err != nil || !slices.Equal(lines, []string{"> go", "turn 1"}) {
		t.Fatalf("lines %q %v", lines, err)
	}
	src, err := f.rt.Chat(context.Background(), session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	history, _, err := src.Turns(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, history, brief{1, session.RoleUser, "go"}, brief{2, session.RoleAssistant, "turn 1"})
}

func TestBackgroundStatusKeepsTheState(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-9", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	f.rt.mu.Lock()
	s := f.rt.sessions[ref.ID]
	f.rt.mu.Unlock()
	one := 1
	s.apply(agentvisor.Event{Type: agentvisor.EventStatus, Status: "running", Background: &one})
	if got := f.inspect(t, ref).Session.State; got != session.SessionWaitingInput {
		t.Fatalf("state %q", got)
	}
	src, err := f.rt.Chat(context.Background(), session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	history, _, err := src.Turns(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, history, brief{1, session.RoleUser, "go"}, brief{2, session.RoleAssistant, "turn 1"})
}

func TestChatClipsTools(t *testing.T) {
	t.Parallel()
	l := newTurnLog()
	l.tool(&agentwire.ToolEvent{ID: "t", Name: "Bash", Input: strings.Repeat("a", 300), Status: "started"}, time.Now())
	l.tool(&agentwire.ToolEvent{ID: "t", Name: "Bash", Output: strings.Repeat("b", 3000), Status: "failed"}, time.Now())
	l.tool(&agentwire.ToolEvent{Name: "Read", Status: "completed"}, time.Now())
	ts := l.turns
	if len(ts) != 2 || ts[0].Seq != 1 || ts[1].Seq != 2 {
		t.Fatalf("%+v", ts)
	}
	tool := ts[0].Tool
	if tool.Status != session.ToolFailed || len([]rune(tool.Input)) != maxToolInput || len([]rune(tool.Summary)) != maxToolSummary {
		t.Fatalf("%+v", tool)
	}
	if ts[1].Tool.Name != "Read" || ts[1].Tool.Status != session.ToolDone {
		t.Fatalf("%+v", ts[1].Tool)
	}
}

func TestChatFromTranscript(t *testing.T) {
	t.Parallel()
	f := setup(t, withID, Options{})
	root := projects(t)
	ctx := context.Background()
	ref := f.launch(t, "APP-7", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Stop(ctx, ref); err != nil {
		t.Fatal(err)
	}
	// A session from before agent-visor has no turn log: the transcript of the harness gives the turns.
	_ = os.MkdirAll(filepath.Join(f.data, "sessions"), 0o700)
	_ = os.WriteFile(filepath.Join(f.data, "sessions", "s-0d.json"), []byte(`{"agent":"fake","harnessSession":"sess-1"}`), 0o600)
	again := New(Options{DataDir: f.data, Fake: true}, nil, nil, nil)
	again.digests = readers(root)
	src, _ := again.Chat(ctx, session.DaemonSession{ID: "s-0d"})
	history, _, err := src.Turns(ctx, 0)
	if err != nil || len(history) < 2 || history[0].Seq != 1 || history[0].Role != session.RoleUser {
		t.Fatalf("%+v %v", history, err)
	}
	newer, _, _ := src.Turns(ctx, 1)
	if len(newer) != len(history)-1 || newer[0].Seq != 2 {
		t.Fatalf("%+v", newer)
	}
	if _, err := again.Chat(ctx, session.DaemonSession{ID: "../x"}); err == nil {
		t.Fatal("a bad session id passed")
	}
	if _, err := again.Terminal(ctx, session.DaemonSession{ID: ref.ID}); err != runtime.ErrNoView {
		t.Fatal(err)
	}
}

// The daemon opens the chat view through the runtime registry.
var (
	_ runtime.Opener       = (*Runtime)(nil)
	_ runtime.StreamStater = (*Runtime)(nil)
)

func TestChatInterrupt(t *testing.T) {
	t.Parallel()
	f := setup(t, tools, Options{})
	ref := f.launch(t, "APP-10", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	src, err := f.rt.Chat(context.Background(), session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.rt.Stop(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if err := src.Interrupt(context.Background()); err == nil {
		t.Fatal("interrupt of an ended session")
	}
}

// userTurns gives the user turns of a session.
func userTurns(t *testing.T, id string, rt *Runtime) []session.SessionTurn {
	t.Helper()
	src, err := rt.Chat(context.Background(), session.DaemonSession{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	all, _, err := src.Turns(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []session.SessionTurn
	for _, tu := range all {
		if tu.Role == session.RoleUser {
			out = append(out, tu)
		}
	}
	return out
}

// recordingHost keeps the inputs that the runtime sends.
type recordingHost struct {
	Host
	mu     sync.Mutex
	inputs []agentvisor.Input
}

func (h *recordingHost) Send(ctx context.Context, id string, in agentvisor.Input) (agentvisor.Delivery, error) {
	h.mu.Lock()
	h.inputs = append(h.inputs, in)
	h.mu.Unlock()
	return h.Host.Send(ctx, id, in)
}

func (h *recordingHost) last() agentvisor.Input {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inputs[len(h.inputs)-1]
}

func TestSayMarksTheUserTurnWithTheOrigin(t *testing.T) {
	t.Parallel()
	var host *recordingHost
	f := setupWith(t, chat, Options{}, func(v *agentvisor.Visor) Host { host = &recordingHost{Host: v}; return host })
	ref := f.launch(t, "APP-11", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)

	s, err := f.rt.session(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.say(context.Background(), "check the tests", session.OriginOverseer); err != nil {
		t.Fatal(err)
	}
	if got := host.last(); got.Text != "check the tests" || got.Kind != "overseer" {
		t.Fatalf("input %+v", got)
	}
	waitFor(t, func() bool { return len(userTurns(t, ref.ID, f.rt)) == 2 })
	if u := userTurns(t, ref.ID, f.rt); u[0].Origin != session.OriginUser || u[1].Origin != session.OriginOverseer || u[1].Text != "check the tests" {
		t.Fatalf("user turns %+v", u)
	}
}

func TestOriginSurvivesTheReplay(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-12", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	if err := f.rt.Send(context.Background(), session.SendPayload{Session: ref, Text: "more", Origin: session.OriginOverseer}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(userTurns(t, ref.ID, f.rt)) == 2 })
	if err := f.rt.Stop(context.Background(), ref); err != nil {
		t.Fatal(err)
	}

	again := f.again(t, nil)
	u := userTurns(t, ref.ID, again)
	if len(u) != 2 || u[0].Origin != session.OriginUser || u[1].Origin != session.OriginOverseer || u[1].Text != "more" {
		t.Fatalf("user turns after the replay %+v", u)
	}
}

func TestRestartPromptGivesOriginSystem(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-13", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	s, err := f.rt.session(ref)
	if err != nil {
		t.Fatal(err)
	}
	s.apply(agentvisor.Event{Type: agentvisor.EventUser, Input: true, Text: restartPrompt, Kind: agentvisor.InputKindRestart, At: time.Now()})
	u := userTurns(t, ref.ID, f.rt)
	if last := u[len(u)-1]; last.Text != restartPrompt || last.Origin != session.OriginSystem {
		t.Fatalf("user turns %+v", u)
	}
}

func TestUserTurnWithNoKindIsUser(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-14", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	s, err := f.rt.session(ref)
	if err != nil {
		t.Fatal(err)
	}
	s.apply(agentvisor.Event{Type: agentvisor.EventUser, Input: true, Text: "old input", At: time.Now()})
	u := userTurns(t, ref.ID, f.rt)
	if last := u[len(u)-1]; last.Text != "old input" || last.Origin != session.OriginUser {
		t.Fatalf("user turns %+v", u)
	}
}

func TestChatSendGivesOriginUser(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	ref := f.launch(t, "APP-15", runtime.Order{ID: "o1"})
	f.rec.wait(t, ref.ID, session.SessionWaitingInput)
	src, err := f.rt.Chat(context.Background(), session.DaemonSession{ID: ref.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Send(context.Background(), "from the app"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(userTurns(t, ref.ID, f.rt)) == 2 })
	if u := userTurns(t, ref.ID, f.rt); u[1].Text != "from the app" || u[1].Origin != session.OriginUser {
		t.Fatalf("user turns %+v", u)
	}
}
