package questions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/vendors"
)

// fakeScreen gives frames. perSend: the next frame after each send (the flow files). Else the next frame after each read; the last frame stays.
type fakeScreen struct {
	mu      sync.Mutex
	frames  [][]string
	i       int
	perSend bool
	sends   []string
	enters  []bool
	reads   int
}

func (f *fakeScreen) Read(_ context.Context, _ string, _ int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if len(f.frames) == 0 {
		return nil, nil
	}
	s := f.frames[min(f.i, len(f.frames)-1)]
	if !f.perSend {
		f.i++
	}
	return s, nil
}

func (f *fakeScreen) Send(_ context.Context, _, text string, enter bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, text)
	f.enters = append(f.enters, enter)
	if f.perSend {
		f.i++
	}
	return nil
}

func (f *fakeScreen) show(perSend bool, frames ...[]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frames, f.i, f.perSend = frames, 0, perSend
}

func (f *fakeScreen) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.sends...)
}

// fakeFiles gives one transcript file for each folder.
type fakeFiles struct{ file string }

func (f *fakeFiles) Tail(path string, n int) ([]byte, error) { return os.ReadFile(path) }
func (f *fakeFiles) Find(_ context.Context, cwd, _, _ string) ([]string, error) {
	if cwd == "/w" && f.file != "" {
		return []string{f.file}, nil
	}
	return nil, nil
}

type events struct {
	mu  sync.Mutex
	all []vendors.ProviderEvent
}

func (e *events) Append(ev vendors.ProviderEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = append(e.all, ev)
}

func (e *events) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.all)
}

const (
	pane     = "tab1:leaf1"
	term     = "term_form"
	flowTool = "toolu_01Eo8u8RwXETDbPyaRoFUVy8"
)

var t0 = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

type rig struct {
	book   *session.Book
	screen *fakeScreen
	files  *fakeFiles
	log    *events
	ch     *Channel
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{book: session.NewBook("mbp", "", nil, func() time.Time { return t0 }), screen: &fakeScreen{}, files: &fakeFiles{}, log: &events{}}
	r.ch = NewChannel(r.book, r.screen, r.files, r.log, func() time.Time { return t0 })
	r.ch.Wait = 0
	return r
}

// session puts an Orca session into the book.
func (r *rig) session(state session.SessionPhase, tool, message string) {
	p := session.Patch{ID: pane, Source: session.FromHook, At: t0, Runtime: ptr(agent.RuntimeOrca), Harness: ptr("claude"),
		Terminal: ptr(term), Cwd: ptr("/w"), State: &state, Tool: &tool}
	if message != "" {
		p.LastMessage = &message
	}
	r.book.Apply(p)
}

func (r *rig) open(t *testing.T) session.DaemonQuestion {
	t.Helper()
	r.ch.Check(context.Background(), pane)
	qs := r.ch.Open()
	if len(qs) != 1 {
		t.Fatalf("open: %+v", qs)
	}
	return qs[0]
}

func frame(t *testing.T, i int) []string {
	return screen(t, "flow-2.1.308-"+[]string{"00", "01", "02", "03", "04", "05", "06", "07", "08", "09", "10"}[i])
}

type flowKeys struct {
	Transcript string                       `json:"transcript"`
	Answer     []session.QuestionAnswerItem `json:"answer"`
	Sends      []string                     `json:"sends"`
	Pages      []struct {
		First, Last int
		Answer      []session.QuestionAnswerItem `json:"answer"`
		Sends       []string                     `json:"sends"`
	} `json:"pages"`
}

func readKeys(t *testing.T) flowKeys {
	data, err := os.ReadFile(filepath.Join(screensDir, "flow-2.1.308.keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	var k flowKeys
	if err := json.Unmarshal(data, &k); err != nil {
		t.Fatal(err)
	}
	return k
}

func TestFormFromTheTranscriptSendsTheRecordedKeys(t *testing.T) {
	r := newRig(t)
	k := readKeys(t)
	r.files.file = filepath.Join(screensDir, k.Transcript)
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.screen.show(true, frame(t, 0))
	q := r.open(t)
	if q.ID != "form:"+flowTool || q.Source != session.SourceTranscript || !q.Answerable || len(q.Items) != 2 {
		t.Fatalf("question: %+v", q)
	}
	var frames [][]string
	for i := 0; i <= 10; i++ {
		frames = append(frames, frame(t, i))
	}
	r.screen.show(true, frames...)
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: k.Answer})
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("answer: %+v %v", res, err)
	}
	if got := r.screen.sent(); !reflect.DeepEqual(got, k.Sends) {
		t.Errorf("sends %q, want %q", got, k.Sends)
	}
	for _, e := range r.screen.enters {
		if e {
			t.Error("a form key has no Enter")
		}
	}
	if len(r.ch.Open()) != 0 {
		t.Error("the question is still open")
	}
	again, _ := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: k.Answer})
	if again.Result != session.AnswerAlreadyAnswered {
		t.Errorf("a second answer: %+v", again)
	}
	if g, _ := r.ch.Given(context.Background(), q.ID); g == nil || !reflect.DeepEqual(g.Items, k.Answer) {
		t.Errorf("given: %+v", g)
	}
}

// With no transcript, the channel answers one page at a time: Store, then Tests, then the review page.
func TestFormFromTheScreenIsAnsweredPageByPage(t *testing.T) {
	r := newRig(t)
	r.ch.tr = nil
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	for _, p := range readKeys(t).Pages {
		r.screen.show(true, frame(t, p.First))
		q := r.open(t)
		if q.Source != session.SourceScreen || len(q.Items) != 1 || q.Items[0].ID != p.Answer[0].ID {
			t.Fatalf("page %d: %+v", p.First, q)
		}
		if !strings.HasPrefix(q.ID, "form:"+pane+":") {
			t.Errorf("page id %s", q.ID)
		}
		var frames [][]string
		for i := p.First; i <= p.Last; i++ {
			frames = append(frames, frame(t, i))
		}
		r.screen.show(true, frames...)
		before := len(r.screen.sent())
		res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: p.Answer})
		if err != nil || res.Result != session.AnswerSent {
			t.Fatalf("page %d: %+v %v", p.First, res, err)
		}
		if got := r.screen.sent()[before:]; !reflect.DeepEqual(got, p.Sends) {
			t.Errorf("page %d sends %q, want %q", p.First, got, p.Sends)
		}
		if p.Answer[0].ID == ReviewID && q.Items[0].Why != "Which store? → JSON\nWhich tests? → Unit, perf" {
			t.Errorf("review why %q", q.Items[0].Why)
		}
	}
}

func TestFormAnsweredInTheTerminalSendsNoKey(t *testing.T) {
	r := newRig(t)
	r.files.file = filepath.Join(screensDir, "ask-flow-open.jsonl")
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.screen.show(true, frame(t, 0))
	q := r.open(t)
	r.screen.show(true, frame(t, 10))
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{
		{ID: "q1", Choices: []string{"JSON"}}, {ID: "q2", Choices: []string{"Unit"}}}})
	if err != nil || res.Result != session.AnswerAlreadyAnswered {
		t.Fatalf("%+v %v", res, err)
	}
	if len(r.screen.sent()) != 0 {
		t.Errorf("sends %q", r.screen.sent())
	}
}

func TestFormThatChangesStopsTheKeys(t *testing.T) {
	r := newRig(t)
	r.files.file = filepath.Join(screensDir, "ask-flow-open.jsonl")
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.screen.show(true, frame(t, 0))
	q := r.open(t)
	r.screen.show(false, frame(t, 0), screen(t, "form-single-2.1.308"))
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{
		{ID: "q1", Choices: []string{"JSON"}}, {ID: "q2", Choices: []string{"Unit"}}}})
	if err != nil || res.Result != session.AnswerError || res.Code != session.CodeFormChanged {
		t.Fatalf("%+v %v", res, err)
	}
	if got := r.screen.sent(); !reflect.DeepEqual(got, []string{"2"}) {
		t.Errorf("no key after the other form showed: %q", got)
	}
}

func TestBadAnswer(t *testing.T) {
	r := newRig(t)
	r.files.file = filepath.Join(screensDir, "ask-flow-open.jsonl")
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.screen.show(true, frame(t, 0))
	q := r.open(t)
	_, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: "q1", Choices: []string{"Redis"}}}})
	if err == nil || !strings.Contains(err.Error(), ErrBadAnswer.Error()) {
		t.Errorf("err %v", err)
	}
	if res, _ := r.ch.Answer(context.Background(), "form:nothing", session.QuestionAnswer{}); res.Result != session.AnswerGone {
		t.Errorf("unknown id: %+v", res)
	}
}

// cursorOn gives the screen with the cursor on choice n.
func cursorOn(lines []string, n int) []string {
	out := make([]string, len(lines))
	for i, row := range lines {
		r := []rune(row)
		if _, _, ok := option(string(r)); ok {
			for j, c := range r {
				if c == '❯' {
					r[j] = ' '
				}
			}
		}
		if m, _, ok := option(string(r)); ok && m == n {
			for j, c := range r {
				if c >= '0' && c <= '9' {
					if j >= 2 {
						r[j-2] = '❯'
					}
					break
				}
			}
		}
		out[i] = string(r)
	}
	return out
}

const command = "git -C . status --short > status.txt"

func TestPermissionFromTheScreen(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "Bash", "")
	r.book.Apply(session.Patch{ID: pane, Source: session.FromHook, At: t0, ToolInput: ptr(command)})
	r.screen.show(false, screen(t, "permission-bash-2.1.308"))
	q := r.open(t)
	if q.Via != session.ViaPermission || q.Source != session.SourceScreen || !strings.HasPrefix(q.ID, "form:"+pane+":") {
		t.Fatalf("question: %+v", q)
	}
	if it := q.Items[0]; it.ID != ItemPermission || it.Header != "Bash" || it.Text != command || it.Kind != session.QuestionSingle || len(it.Options) != 4 {
		t.Fatalf("item: %+v", it)
	}

	// The transcript gives the call.
	dir := t.TempDir()
	file := filepath.Join(dir, "s.jsonl")
	_ = os.WriteFile(file, []byte(`{"message":{"content":[{"type":"tool_use","id":"toolu_bash","name":"Bash","input":{"command":"`+command+`"}}]}}`), 0o600)
	r.files.file = file
	r.ch.set(session.DaemonSession{ID: pane}, nil, "")
	if q := r.open(t); q.ID != "form:toolu_bash" {
		t.Errorf("id %s", q.ID)
	}
}

func TestTextForAPermission(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "Bash", "")
	bash := screen(t, "permission-bash-2.1.308")
	r.screen.show(false, bash)
	q := r.open(t)
	typing := screen(t, "permission-amend-typing-2.1.308")
	r.screen.show(false, bash, bash, cursorOn(bash, 2), cursorOn(bash, 3), cursorOn(bash, 4), typing, typing, screen(t, "turn-question-2.1.308"))
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemPermission, Other: "use git status without a file"}}})
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("%+v %v", res, err)
	}
	if got := r.screen.sent(); !reflect.DeepEqual(got, []string{KeyDown, KeyDown, KeyDown, KeyTab, "use git status without a file", KeyEnter}) {
		t.Errorf("sends %q", got)
	}
}

func TestTextForAPlan(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "ExitPlanMode", "")
	plan := screen(t, "plan-approval-2.1.308")
	r.screen.show(false, plan)
	q := r.open(t)
	if q.Items[0].ID != ItemPlan || q.Items[0].Header != "Plan" {
		t.Fatalf("item: %+v", q.Items[0])
	}
	r.screen.show(false, plan, plan, cursorOn(plan, 4), screen(t, "plan-feedback-typing-2.1.308"), screen(t, "turn-question-2.1.308"))
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemPlan, Other: "use one step only"}}})
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("%+v %v", res, err)
	}
	if got := r.screen.sent(); !reflect.DeepEqual(got, []string{"4", "use one step only", KeyEnter}) {
		t.Errorf("sends %q", got)
	}
}

func TestPromptThatMovesStopsTheKeys(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "Bash", "")
	bash := screen(t, "permission-bash-2.1.308")
	r.screen.show(false, bash)
	q := r.open(t)
	r.screen.show(false, bash, bash, cursorOn(bash, 3))
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemPermission, Other: "no"}}})
	if err != nil || res.Code != session.CodeFormChanged {
		t.Fatalf("%+v %v", res, err)
	}
	if got := r.screen.sent(); !reflect.DeepEqual(got, []string{KeyDown}) {
		t.Errorf("the user moved the cursor: %q", got)
	}
}

func TestPromptAnsweredInTheTerminalSendsNoKey(t *testing.T) {
	for _, after := range []string{"turn-question-2.1.308", "permission-edit-2.1.308"} {
		r := newRig(t)
		r.session(session.PhaseWaiting, "Bash", "")
		r.screen.show(false, screen(t, "permission-bash-2.1.308"))
		q := r.open(t)
		r.screen.show(false, screen(t, after))
		res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemPermission, Choices: []string{"Yes"}}}})
		if err != nil || res.Result != session.AnswerAlreadyAnswered {
			t.Errorf("%s: %+v %v", after, res, err)
		}
		if len(r.screen.sent()) != 0 {
			t.Errorf("%s: sends %q", after, r.screen.sent())
		}
	}
}

func hookEvent(t *testing.T, name string) hooks.Event {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "hooks", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var head struct {
		Name string `json:"hook_event_name"`
	}
	_ = json.Unmarshal(data, &head)
	return hooks.Event{Harness: "claude", Name: head.Name, Payload: data, At: t0.Add(time.Second), Session: pane}
}

func TestHookFormOpensAndCloses(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.ch.OnHook(hookEvent(t, "PreToolUse-AskUserQuestion"))
	qs := r.ch.Open()
	if len(qs) != 1 {
		t.Fatalf("open: %+v", qs)
	}
	q := qs[0]
	want := session.DaemonQuestionItem{ID: "q1", Header: "Database", Text: "Which database?", Kind: session.QuestionSingle, AllowsOther: true,
		Options: []session.QuestionOption{{Label: "Postgres", Detail: "Use Postgres"}, {Label: "SQLite", Detail: "Use SQLite"}}}
	if q.ID != "form:toolu_01Q" || q.Source != session.SourceHook || q.Via != session.ViaForm || !q.Answerable || q.Terminal != term ||
		!reflect.DeepEqual(q.Items, []session.DaemonQuestionItem{want}) || !q.AskedAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("question: %+v", q)
	}
	if r.log.count() != 1 {
		t.Errorf("events: %d", r.log.count())
	}
	// A check keeps the exact form, with no read of the screen.
	r.ch.Check(context.Background(), pane)
	if r.screen.reads != 0 || len(r.ch.Open()) != 1 {
		t.Errorf("reads %d, open %d", r.screen.reads, len(r.ch.Open()))
	}

	r.ch.OnHook(hookEvent(t, "PostToolUse-AskUserQuestion"))
	if len(r.ch.Open()) != 0 {
		t.Fatal("PostToolUse closes the form")
	}
	g, err := r.ch.Given(context.Background(), "form:toolu_01Q")
	if err != nil || g == nil || !reflect.DeepEqual(g.Items, []session.QuestionAnswerItem{{ID: "q1", Choices: []string{"Postgres"}}}) {
		t.Errorf("given: %+v %v", g, err)
	}
	if r.log.count() != 2 {
		t.Errorf("events: %d", r.log.count())
	}
	if res, _ := r.ch.Answer(context.Background(), "form:toolu_01Q", session.QuestionAnswer{}); res.Result != session.AnswerAlreadyAnswered {
		t.Errorf("a closed question: %+v", res)
	}
}

func TestQuestionChannelIgnoresOpenCodeQuestion(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "question", "")
	data := []byte(`{"session_id":"ses_1","cwd":"/w","hook_event_name":"PreToolUse","tool_name":"question","tool_use_id":"call_3",` +
		`"tool_input":{"questions":[{"question":"Which database?","header":"Database","options":[{"label":"Postgres","description":""}]}]}}`)
	r.ch.OnHook(hooks.Event{Harness: "opencode", Name: "PreToolUse", Payload: data, At: t0.Add(time.Second), Session: pane})
	if qs := r.ch.Open(); len(qs) != 0 {
		t.Fatalf("a form opened: %+v", qs)
	}
}

func TestHookFormStaysAfterItsPermissionRequest(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.ch.OnHook(hookEvent(t, "PreToolUse-AskUserQuestion"))
	r.ch.OnHook(hookEvent(t, "PermissionRequest-AskUserQuestion"))
	if qs := r.ch.Open(); len(qs) != 1 || qs[0].ID != "form:toolu_01Q" || qs[0].Via != session.ViaForm {
		t.Fatalf("open: %+v", qs)
	}
}

func TestHookPlanApproval(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "ExitPlanMode", "")
	r.ch.OnHook(hookEvent(t, "PreToolUse-ExitPlanMode"))
	q := r.ch.Open()[0]
	if q.ID != "form:toolu_01P" || q.Via != session.ViaPermission || q.Items[0].ID != ItemPlan || q.Items[0].Kind != session.QuestionApprove ||
		q.Items[0].Text != "1. Add the route.\n2. Add a test." || !q.Items[0].AllowsOther {
		t.Fatalf("question: %+v", q)
	}
	// The screen gives the choices. Allow picks the last "Yes" choice.
	plan := screen(t, "plan-approval-2.1.308")
	r.screen.show(false, plan, plan, plan, screen(t, "turn-question-2.1.308"))
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemPlan, Choices: []string{session.OptionAllow}}}})
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("%+v %v", res, err)
	}
	if got := r.screen.sent(); !reflect.DeepEqual(got, []string{"3"}) {
		t.Errorf("sends %q", got)
	}
}

func TestHookPermissionTakesTheChoicesFromTheScreen(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "Bash", "")
	r.ch.OnHook(hookEvent(t, "PermissionRequest"))
	q := r.ch.Open()[0]
	if q.Via != session.ViaPermission || q.Source != session.SourceHook || q.Items[0].Kind != session.QuestionApprove || q.Items[0].Header != "Bash" ||
		q.Items[0].Text != "rm -rf build" || q.ID != "form:"+pane+":"+fnv("Bash\nrm -rf build") {
		t.Fatalf("question: %+v", q)
	}
	// Before the prompt shows, the hook question stays.
	r.screen.show(false, screen(t, "turn-question-2.1.308"))
	r.ch.Check(context.Background(), pane)
	if got := r.ch.Open()[0]; !reflect.DeepEqual(got, q) {
		t.Fatalf("changed: %+v", got)
	}
	r.screen.show(false, screen(t, "permission-bash-2.1.308"))
	r.ch.Check(context.Background(), pane)
	got := r.ch.Open()[0]
	if got.ID != q.ID || got.Items[0].Kind != session.QuestionSingle || len(got.Items[0].Options) != 4 || got.Items[0].Text != "rm -rf build" {
		t.Fatalf("merged: %+v", got)
	}
	// The prompt left the screen: the user answered it in the terminal.
	r.screen.show(false, screen(t, "no-form-answered"))
	r.ch.Check(context.Background(), pane)
	if open := r.ch.Open(); len(open) != 1 || open[0].Via != session.ViaWaiting {
		t.Fatalf("after: %+v", open)
	}
}

func TestHookPermissionFindsTheCallInTheTranscript(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "Bash", "")
	file := filepath.Join(t.TempDir(), "s.jsonl")
	_ = os.WriteFile(file, []byte(`{"message":{"content":[{"type":"tool_use","id":"toolu_rm","name":"Bash","input":{"command":"rm -rf build"}}]}}`), 0o600)
	ev := hookEvent(t, "PermissionRequest")
	var m map[string]any
	_ = json.Unmarshal(ev.Payload, &m)
	m["transcript_path"] = file
	ev.Payload, _ = json.Marshal(m)
	r.ch.OnHook(ev)
	if q := r.ch.Open()[0]; q.ID != "form:toolu_rm" {
		t.Errorf("id %s", q.ID)
	}
}

func TestStopGivesATurnQuestion(t *testing.T) {
	r := newRig(t)
	msg := "I found two options.\n\nShould I use Postgres?"
	r.session(session.PhaseDone, "", msg)
	r.ch.OnHook(hookEvent(t, "Stop-question"))
	qs := r.ch.Open()
	if len(qs) != 1 {
		t.Fatalf("open: %+v", qs)
	}
	q := qs[0]
	want := session.DaemonQuestionItem{ID: session.ItemReply, Text: "Should I use Postgres?", Why: msg, Kind: session.QuestionFree, Options: []session.QuestionOption{}}
	if q.Via != session.ViaTurn || q.ID != "turn:"+pane+":"+"1792659600000" || !q.Answerable || !reflect.DeepEqual(q.Items, []session.DaemonQuestionItem{want}) {
		t.Fatalf("question: %+v", q)
	}
	r.ch.Check(context.Background(), pane)
	if r.screen.reads != 0 || len(r.ch.Open()) != 1 || r.ch.Open()[0].ID != q.ID {
		t.Fatal("a check keeps the turn question with no screen read")
	}
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: "Yes, use it"}}})
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("%+v %v", res, err)
	}
	if !reflect.DeepEqual(r.screen.sends, []string{"Yes, use it"}) || !r.screen.enters[0] {
		t.Errorf("sends %q %v", r.screen.sends, r.screen.enters)
	}
	r.ch.Check(context.Background(), pane)
	if len(r.ch.Open()) != 0 {
		t.Error("a sent turn question does not open again")
	}
}

func TestTurnAnsweredInTheTerminal(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseDone, "", "Added the line.\n\nDo you want a third line?")
	q := r.open(t)
	r.session(session.PhaseWorking, "", "")
	res, err := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: "Yes"}}})
	if err != nil || res.Result != session.AnswerAlreadyAnswered || len(r.screen.sent()) != 0 {
		t.Fatalf("%+v %v %q", res, err, r.screen.sent())
	}
	r.ch.Check(context.Background(), pane)
	if len(r.ch.Open()) != 0 {
		t.Error("a working session has no question")
	}
}

func TestWaitingWithAnEmptyScreen(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "WebFetch", "")
	q := r.open(t)
	if q.Via != session.ViaWaiting || q.Answerable || q.ID != "wait:"+pane+":1792659600000" || q.Items[0].Text != WaitingText {
		t.Fatalf("question: %+v", q)
	}
	res, _ := r.ch.Answer(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemWait, Other: "x"}}})
	if res.Result != session.AnswerError || res.Code != CodeNotAnswerable || len(r.screen.sent()) != 0 {
		t.Errorf("%+v", res)
	}
}

func TestCLISessionIsNotAnswerable(t *testing.T) {
	r := newRig(t)
	r.book.Apply(session.Patch{ID: pane, Source: session.FromHook, At: t0, Runtime: ptr(agent.RuntimeCLI), Harness: ptr("claude"),
		Cwd: ptr("/w"), State: ptr(session.PhaseWaiting)})
	r.ch.OnHook(hookEvent(t, "PreToolUse-AskUserQuestion"))
	q := r.ch.Open()[0]
	if q.Answerable || q.Items[0].Why != "Answer in the terminal on mbp." {
		t.Fatalf("question: %+v", q)
	}
	r.ch.Check(context.Background(), pane)
	if r.screen.reads != 0 || r.ch.Open()[0].ID != q.ID {
		t.Error("a cli session keeps the hook question with no read")
	}
}

func TestRunChecksOnBookChanges(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.ch.Run(ctx) }()
	time.Sleep(20 * time.Millisecond) // Run subscribes to the book
	r.session(session.PhaseDone, "", "Done.\n\nShould I push?")
	deadline := time.Now().Add(2 * time.Second)
	for len(r.ch.Open()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if qs := r.ch.Open(); len(qs) != 1 || qs[0].Via != session.ViaTurn {
		t.Errorf("open: %+v", qs)
	}
	r.session(session.PhaseWorking, "", "")
	deadline = time.Now().Add(2 * time.Second)
	for len(r.ch.Open()) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(r.ch.Open()) != 0 {
		t.Error("the question stays open for a working session")
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestRoutes(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.ch.OnHook(hookEvent(t, "PreToolUse-AskUserQuestion"))
	mux := http.NewServeMux()
	for _, rt := range r.ch.Routes() {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/v1/questions")
	if err != nil {
		t.Fatal(err)
	}
	var page session.DaemonQuestionsPage
	_ = json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	if len(page.Questions) != 1 || page.Questions[0].ID != "form:toolu_01Q" {
		t.Fatalf("page: %+v", page)
	}

	resp, _ = http.Post(srv.URL+"/v1/questions/form:gone/answer", "application/json", strings.NewReader(`{"id":"form:gone","items":[]}`))
	var res session.DaemonAnswerResult
	_ = json.NewDecoder(resp.Body).Decode(&res)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || res.Result != session.AnswerGone {
		t.Errorf("gone: %d %+v", resp.StatusCode, res)
	}

	resp, _ = http.Post(srv.URL+"/v1/questions/form:toolu_01Q/answer", "application/json", strings.NewReader(`{"id":"form:toolu_01Q","items":[{"id":"q9","choices":[]}]}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad answer: %d", resp.StatusCode)
	}

	resp, _ = http.Get(srv.URL + "/v1/questions/form:toolu_01Q/given")
	body := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if v, ok := body["answer"]; !ok || v != nil {
		t.Errorf("given: %+v", body)
	}
}

// A dismissed question leaves GET /v1/questions. Recent keeps it, and each closed one with how it ended.
func TestDismissAndRecent(t *testing.T) {
	answer := func(t *testing.T, r *rig, id string) {
		t.Helper()
		a := session.QuestionAnswer{ID: id, Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: "Yes"}}}
		if _, err := r.ch.Answer(context.Background(), id, a); err != nil {
			t.Fatal(err)
		}
	}
	check := func(r *rig) { r.ch.Check(context.Background(), pane) }
	for _, tc := range []struct {
		name  string
		close func(t *testing.T, r *rig, id string)
		want  string
	}{
		{"our answer", answer, session.QuestionAnswered},
		{"the terminal", func(_ *testing.T, r *rig, _ string) { r.session(session.PhaseWorking, "", ""); check(r) }, session.QuestionAnswered},
		{"an answer after the terminal", func(t *testing.T, r *rig, id string) {
			r.session(session.PhaseWorking, "", "")
			answer(t, r, id)
		}, session.QuestionRaced},
		{"the session failed", func(_ *testing.T, r *rig, _ string) { r.session(session.PhaseFailed, "", ""); check(r) }, session.QuestionGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.session(session.PhaseDone, "", "Added it.\n\nShall I go on?")
			q := r.open(t)
			url := r.serve(t)
			list := func(query string) []session.QuestionView {
				t.Helper()
				resp, err := http.Get(url + "/v1/questions" + query)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var page struct{ Questions []session.QuestionView }
				_ = json.NewDecoder(resp.Body).Decode(&page)
				return page.Questions
			}
			dismiss := func(id string) int {
				t.Helper()
				resp, err := http.Post(url+"/v1/questions/"+id+"/dismiss", "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				return resp.StatusCode
			}
			events := r.log.count()
			if got, unknown := dismiss(q.ID), dismiss("form:nope"); got != http.StatusOK || unknown != http.StatusNotFound || r.log.count() != events+1 {
				t.Fatalf("dismiss %d, unknown %d, events %d", got, unknown, r.log.count()-events)
			}
			if all := list("?all=1"); len(list("")) != 0 || len(r.ch.Open()) != 1 || len(all) != 1 || !all[0].Dismissed || all[0].State != session.QuestionOpen {
				t.Fatalf("list %+v, all %+v", list(""), all)
			}
			tc.close(t, r, q.ID)
			if all := list("?all=1"); len(all) != 1 || all[0].State != tc.want || len(r.ch.Open()) != 0 {
				t.Fatalf("all: %+v", all)
			}
		})
	}
}

type noHits struct{}

func (noHits) Search(context.Context, string, string) ([]string, error) { return nil, nil }

// After a restart no hook gave the transcript path, and orca search does not read the question of a tool call.
func TestFormFromTheFileOfTheHarnessSession(t *testing.T) {
	projects := t.TempDir()
	dir := filepath.Join(projects, ProjectDir("/w"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ask, err := os.ReadFile(filepath.Join(screensDir, "ask-flow-open.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	own, other := filepath.Join(dir, "s1.jsonl"), filepath.Join(dir, "s2.jsonl")
	if err := os.WriteFile(own, ask, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(own, t0, t0); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.ch = NewChannel(r.book, r.screen, NewFiles(projects, noHits{}), r.log, func() time.Time { return t0 })
	r.session(session.PhaseWaiting, "AskUserQuestion", "")
	r.book.Apply(session.Patch{ID: pane, Source: session.FromHook, At: t0, HarnessSession: ptr("s1")})
	r.screen.show(true, frame(t, 0))
	q := r.open(t)
	if q.Source != session.SourceTranscript || len(q.Items) != 2 {
		t.Fatalf("%s %d items", q.Source, len(q.Items))
	}
}

// option gives the number and text of a numbered option row: "❯ 1. SQLite" gives 1 and "SQLite".
func option(row string) (int, string, bool) {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(row), "❯"))
	dot := strings.IndexByte(t, '.')
	if dot <= 0 || !strings.HasPrefix(t[dot+1:], " ") {
		return 0, "", false
	}
	n, err := strconv.Atoi(t[:dot])
	if err != nil || n < 0 || strings.ContainsAny(t[:dot], "+-") {
		return 0, "", false
	}
	return n, strings.TrimSpace(t[dot+1:]), true
}

func TestQuestionEventDefaultsToCLI(t *testing.T) {
	r := newRig(t)
	r.ch.event(session.DaemonSession{ID: "s1", Machine: "mbp", Cwd: "/w/app", State: session.PhaseWaiting}, "q1", t0)
	if r.log.count() != 1 {
		t.Fatalf("events: %d", r.log.count())
	}
	ev := r.log.all[0]
	want := vendors.AccountID{Provider: agent.RuntimeCLI, ID: "mbp"}
	if ev.Provider != agent.RuntimeCLI || ev.Account != want || ev.Kind != "session" || ev.Action != "question" {
		t.Fatalf("event: %+v", ev)
	}
}

func TestAllowedPermissionMakesNoQuestion(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseWorking, "Bash", "")
	ev := hookEvent(t, "PermissionRequest")
	ev.Approval = &session.HookApproval{Verdict: session.VerdictAllowed, Rule: session.RuleWorktreeBash}
	r.ch.OnHook(ev)
	if len(r.ch.Open()) != 0 {
		t.Fatalf("open: %+v", r.ch.Open())
	}
	// A held call asks as before.
	ev.Approval = &session.HookApproval{Verdict: session.VerdictHeld, Group: session.GroupPush}
	r.session(session.PhaseWaiting, "Bash", "")
	r.ch.OnHook(ev)
	if len(r.ch.Open()) != 1 {
		t.Fatalf("open: %+v", r.ch.Open())
	}
}

type watcher struct {
	mu     sync.Mutex
	opened []string
	closed []string
}

func (w *watcher) Opened(_ session.DaemonSession, q session.DaemonQuestion) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.opened = append(w.opened, q.ID)
}

func (w *watcher) Closed(_ session.DaemonSession, q session.DaemonQuestion) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = append(w.closed, q.ID)
}

type planFor map[string]*session.KeepGoingPlan

func (p planFor) Plan(id string) *session.KeepGoingPlan { return p[id] }

type rowLog struct{ rows []event.Draft }

func (l *rowLog) AddSession(_ context.Context, _ string, d event.Draft) {
	l.rows = append(l.rows, d)
}

func TestObserverSeesOpenAndClose(t *testing.T) {
	r := newRig(t)
	w := &watcher{}
	r.ch.WithObserver(w)
	r.session(session.PhaseDone, "", "Added the line.\n\nDo you want a third line?")
	q := r.open(t)
	r.ch.Check(context.Background(), pane)
	if !reflect.DeepEqual(w.opened, []string{q.ID}) || len(w.closed) != 0 {
		t.Fatalf("opened %v closed %v: a check of the same question opens it once", w.opened, w.closed)
	}
	r.session(session.PhaseWorking, "", "")
	r.ch.Check(context.Background(), pane)
	if !reflect.DeepEqual(w.closed, []string{q.ID}) {
		t.Fatalf("closed %v", w.closed)
	}
}

func TestOpenCarriesThePlan(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseDone, "", "Added the line.\n\nShall I go on?")
	q := r.open(t)
	plan := &session.KeepGoingPlan{State: session.KeepGoingPlanned, Reply: "Yes, continue."}
	r.ch.WithPlans(planFor{q.ID: plan})
	got := r.ch.Open()
	if len(got) != 1 || got[0].KeepGoing != plan {
		t.Fatalf("open: %+v", got)
	}
	if again, _, ok := r.ch.Lookup(q.ID); !ok || again.ID != q.ID {
		t.Error("Lookup finds the open question")
	}
	if _, _, ok := r.ch.Lookup("other"); ok {
		t.Error("Lookup does not find an unknown question")
	}
}

func TestAnswerSystemWritesNoHumanRow(t *testing.T) {
	r := newRig(t)
	rows := &rowLog{}
	r.ch.WithEvents(rows)
	r.session(session.PhaseDone, "", "Added the line.\n\nShall I go on?")
	q := r.open(t)
	a := session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: "Yes, continue."}}}
	res, err := r.ch.AnswerSystem(context.Background(), q.ID, a)
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("%+v %v", res, err)
	}
	if len(rows.rows) != 0 || !reflect.DeepEqual(r.screen.sent(), []string{"Yes, continue."}) {
		t.Fatalf("rows %+v sent %q", rows.rows, r.screen.sent())
	}
	h := newRig(t)
	rows = &rowLog{}
	h.ch.WithEvents(rows)
	h.session(session.PhaseDone, "", "Added the line.\n\nShall I go on?")
	q = h.open(t)
	a.ID = q.ID
	if _, err := h.ch.Answer(context.Background(), q.ID, a); err != nil || len(rows.rows) != 1 || rows.rows[0].Kind != session.KindQuestionAnswered {
		t.Fatalf("a human answer writes its row: %+v %v", rows.rows, err)
	}
}

func TestTouchAppendsEvent(t *testing.T) {
	r := newRig(t)
	r.session(session.PhaseDone, "", "Added the line.\n\nShall I go on?")
	before := r.log.count()
	r.ch.Touch(pane)
	if r.log.count() != before+1 {
		t.Fatalf("events %d, was %d", r.log.count(), before)
	}
}

type decisions struct{ got []string }

func (d *decisions) Decided(session string, at time.Time) {
	d.got = append(d.got, session+"@"+at.Format(time.RFC3339Nano))
}

func TestChannelAnswerTellsTheDecision(t *testing.T) {
	r := newRig(t)
	d := &decisions{}
	r.ch.WithDecisions(d)
	r.session(session.PhaseWaiting, "Bash", "")
	bash := screen(t, "permission-bash-2.1.308")
	r.screen.show(false, bash)
	q := r.open(t)
	r.screen.show(false, bash, bash, cursorOn(bash, 2), screen(t, "turn-question-2.1.308"))
	res, err := r.ch.AnswerSystem(context.Background(), q.ID, session.QuestionAnswer{ID: q.ID, Items: []session.QuestionAnswerItem{{ID: ItemPermission, Choices: []string{"Yes"}}}})
	if err != nil || res.Result != session.AnswerSent {
		t.Fatalf("%+v %v", res, err)
	}
	if want := pane + "@" + t0.Format(time.RFC3339Nano); len(d.got) != 1 || d.got[0] != want {
		t.Fatalf("decisions %v, want %s", d.got, want)
	}

	// A form answer is no permission: the transcript span of the tool is the wait already.
	f := newRig(t)
	f.ch.WithDecisions(d)
	d.got = nil
	k := readKeys(t)
	f.files.file = filepath.Join(screensDir, k.Transcript)
	f.session(session.PhaseWaiting, "AskUserQuestion", "")
	f.screen.show(true, frame(t, 0))
	fq := f.open(t)
	var frames [][]string
	for i := 0; i <= 10; i++ {
		frames = append(frames, frame(t, i))
	}
	f.screen.show(true, frames...)
	if res, err := f.ch.Answer(context.Background(), fq.ID, session.QuestionAnswer{ID: fq.ID, Items: k.Answer}); err != nil || res.Result != session.AnswerSent {
		t.Fatalf("form: %+v %v", res, err)
	}
	if len(d.got) != 0 {
		t.Fatalf("a form answer tells a decision: %v", d.got)
	}
}
