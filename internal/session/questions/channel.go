package questions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
)

// Screen reads and types into the terminal of a session.
type Screen interface {
	Read(ctx context.Context, terminal string, lines int) ([]string, error)
	Send(ctx context.Context, terminal, text string, enter bool) error
}

// Transcripts reads the agent transcripts on this machine.
type Transcripts interface {
	Tail(path string, bytes int) ([]byte, error)
	// Find gives the files to try in order: the file of the harness session, the newest file of the folder, then the hits of orca search.
	Find(ctx context.Context, cwd, session, words string) ([]string, error)
}

// ErrBadAnswer: the answer does not fit the question.
var ErrBadAnswer = errors.New("the answer does not fit the question")

// Codes of an AnswerError result. CodeFormOpen and session.CodeFormChanged have the same meaning as in the app.
const (
	CodeFormOpen      = "form_open"
	CodeNotAnswerable = "not_answerable"
)

const (
	// ScreenLines is the number of terminal rows that one read gives.
	ScreenLines = 40
	// PollInterval is the check of the sessions that wait: a form changes page and a prompt can close without a hook.
	PollInterval = 10 * time.Second
	keepClosed   = time.Hour
	keepPast     = 100
)

// Item ids of the questions that are not forms.
const (
	ItemPermission = "permission"
	ItemPlan       = "plan"
	ItemWait       = "wait"
)

// WaitingText is the text of the fallback question of a session that waits with no readable pause.
const WaitingText = "The session waits for you. OverSire cannot read the prompt."

// record is a question and the session it was made from.
type record struct {
	q session.DaemonQuestion
	s session.DaemonSession
	// key keeps the id stable: the prompt key on the screen, or the text of a turn question.
	key    string
	closed time.Time
	raced  bool
}

// keyError is an answer that stopped. It goes out as an AnswerError result.
type keyError struct{ code, message string }

func (e *keyError) Error() string { return e.message }

// Channel finds the pauses of the sessions in the book, from the hooks, the screen and the transcript, and answers them.
type Channel struct {
	book   *session.Book
	screen Screen
	tr     Transcripts
	log    session.Appender
	clock  func() time.Time

	// Tries and Wait: the reads of the screen for each key until the step holds.
	Tries int
	Wait  time.Duration
	Poll  time.Duration

	mu     sync.Mutex
	open   map[string]*record // by session id
	closed map[string]*record // by question id
	past   []session.QuestionView
	// sending and dismissed are by question id.
	sending   map[string]bool
	dismissed map[string]bool
	sent      map[string]time.Time
	given     map[string]session.QuestionAnswer
	hooked    map[string]string // the transcript_path of each session
	fitted    map[string]string // the transcript that fit last, for each session
	locks     map[string]*sync.Mutex
	kicks     chan string
	// db keeps the open and the dismissed questions. unsaved holds the changed documents.
	db      *store.DB
	unsaved map[document]bool
	saves   chan struct{}
	events  EventAdder
	obs     Observer
	plans   Plans
	decide  Decider
}

// Decider takes the time of your answer to a permission prompt (sessionhooks.Ingest).
type Decider interface {
	Decided(session string, at time.Time)
}

// WithDecisions tells d of each permission answer that the channel sends, from you or from the daemon.
func (c *Channel) WithDecisions(d Decider) *Channel {
	c.decide = d
	return c
}

// Observer sees each question that opens and each question that closes (keepgoing.Driver).
type Observer interface {
	Opened(s session.DaemonSession, q session.DaemonQuestion)
	Closed(s session.DaemonSession, q session.DaemonQuestion)
}

// Plans gives the Keep going plan of a question.
type Plans interface {
	Plan(id string) *session.KeepGoingPlan
}

// WithObserver tells o of each question that opens or closes.
func (c *Channel) WithObserver(o Observer) *Channel {
	c.obs = o
	return c
}

// WithPlans adds the Keep going plan to each open question.
func (c *Channel) WithPlans(p Plans) *Channel {
	c.plans = p
	return c
}

// EventAdder takes the event rows (session.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d event.Draft)
}

// WithEvents writes a question.answered row for each answer that the daemon types.
func (c *Channel) WithEvents(a EventAdder) *Channel {
	c.events = a
	return c
}

// NewChannel needs a book. screen and tr can be nil: then no question is answerable and no transcript is read.
func NewChannel(book *session.Book, screen Screen, tr Transcripts, log session.Appender, clock func() time.Time) *Channel {
	if clock == nil {
		clock = time.Now
	}
	return &Channel{book: book, screen: screen, tr: tr, log: log, clock: clock, Tries: 10, Wait: 200 * time.Millisecond, Poll: PollInterval,
		open: map[string]*record{}, closed: map[string]*record{}, sent: map[string]time.Time{}, given: map[string]session.QuestionAnswer{},
		sending: map[string]bool{}, dismissed: map[string]bool{},
		hooked: map[string]string{}, fitted: map[string]string{}, locks: map[string]*sync.Mutex{}, kicks: make(chan string, 64),
		unsaved: map[document]bool{}, saves: make(chan struct{}, 1)}
}

// Open gives the open questions, oldest first. It holds the dismissed ones too.
func (c *Channel) Open() []session.DaemonQuestion {
	c.mu.Lock()
	out := make([]session.DaemonQuestion, 0, len(c.open))
	for _, r := range c.open {
		out = append(out, r.q)
	}
	c.mu.Unlock()
	slices.SortFunc(out, byAge)
	if c.plans != nil {
		for i := range out {
			out[i].KeepGoing = c.plans.Plan(out[i].ID)
		}
	}
	return out
}

func byAge(a, b session.DaemonQuestion) int {
	return cmp.Or(a.AskedAt.Compare(b.AskedAt), cmp.Compare(a.ID, b.ID))
}

// Recent gives the open questions and the last closed ones with their state, oldest first. The closed ones are in memory only.
func (c *Channel) Recent() []session.QuestionView {
	open := c.Open()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]session.QuestionView, 0, len(open)+len(c.past))
	for _, q := range open {
		state := session.QuestionOpen
		if c.sending[q.ID] {
			state = session.QuestionSending
		}
		out = append(out, session.QuestionView{DaemonQuestion: q, State: state})
	}
	out = append(out, c.past...)
	for i := range out {
		out[i].Dismissed = c.dismissed[out[i].ID]
	}
	slices.SortFunc(out, func(a, b session.QuestionView) int { return byAge(a.DaemonQuestion, b.DaemonQuestion) })
	return out
}

// Dismiss hides an open question from the clients. The agent still waits, and Open still gives it.
// It gives false when the question is not open.
func (c *Channel) Dismiss(id string) bool {
	rec, _ := c.lookup(id)
	if rec == nil {
		return false
	}
	c.mu.Lock()
	c.dismissed[id] = true
	c.changed(dismissedKind, id)
	c.mu.Unlock()
	c.event(rec.s, "", c.clock())
	return true
}

// Lookup gives the open question with the id and its session.
func (c *Channel) Lookup(id string) (session.DaemonQuestion, session.DaemonSession, bool) {
	rec, _ := c.lookup(id)
	if rec == nil {
		return session.DaemonQuestion{}, session.DaemonSession{}, false
	}
	return rec.q, rec.s, true
}

// Touch tells the clients that the question of a session changed. They read GET /v1/questions again.
func (c *Channel) Touch(id string) {
	s, ok := c.book.Get(id)
	if !ok {
		s = session.DaemonSession{ID: id}
	}
	c.event(s, "", c.clock())
}

// hookPayload holds the fields of a Claude hook payload that the channel reads.
type hookPayload struct {
	TranscriptPath       string          `json:"transcript_path"`
	ToolName             string          `json:"tool_name"`
	ToolInput            json.RawMessage `json:"tool_input"`
	ToolUseID            string          `json:"tool_use_id"`
	ToolResponse         json.RawMessage `json:"tool_response"`
	LastAssistantMessage string          `json:"last_assistant_message"`
}

// OnHook takes the exact pauses from the hooks. It does no terminal I/O: a check for the screen goes to Run.
func (c *Channel) OnHook(ev hooks.Event) {
	var p hookPayload
	_ = json.Unmarshal(ev.Payload, &p)
	at := ev.At
	if at.IsZero() {
		at = c.clock()
	}
	if p.TranscriptPath != "" && ev.Session != "" {
		c.mu.Lock()
		c.hooked[ev.Session] = p.TranscriptPath
		c.mu.Unlock()
	}
	// A rule answered this prompt. No question opens.
	if ev.Name == "PermissionRequest" && ev.Approval.Allowed() {
		return
	}
	s, ok := c.book.Get(ev.Session)
	if !ok {
		return
	}
	if !c.hookPause(s, ev.Name, p, at) {
		c.kick(ev.Session)
	}
}

// pauseTool tells whether the tool of the call shows a form or a plan approval.
func (p hookPayload) pauseTool() bool {
	return p.ToolName == "AskUserQuestion" || p.ToolName == "ExitPlanMode"
}

// hookPause opens or closes the question that the hook call shows. It gives false when the session needs a check too.
func (c *Channel) hookPause(s session.DaemonSession, name string, p hookPayload, at time.Time) bool {
	switch name {
	case "PreToolUse":
		switch p.ToolName {
		case "AskUserQuestion":
			return c.hookForm(s, p, at)
		case "ExitPlanMode":
			c.hookPlan(s, p, at)
		}
	case "PostToolUse":
		if p.pauseTool() {
			c.closeHook(s, p)
			return true
		}
	case "PermissionRequest":
		// Claude Code also asks permission for the form and the plan. PreToolUse gave the better question.
		if !p.pauseTool() {
			c.hookPermission(s, p, at)
		}
	case "Stop":
		return c.hookTurn(s, p)
	}
	return false
}

// hookForm opens the form of an AskUserQuestion call. It gives false when the call has no items.
func (c *Channel) hookForm(s session.DaemonSession, p hookPayload, at time.Time) bool {
	var in askInput
	_ = json.Unmarshal(p.ToolInput, &in)
	items := in.items()
	if len(items) == 0 {
		return false
	}
	c.set(s, c.question(s, c.formID(s, p.ToolUseID, items[0].Text), session.ViaForm, session.SourceHook, at, items...), "")
	return true
}

func (c *Channel) hookPlan(s session.DaemonSession, p hookPayload, at time.Time) {
	var in struct {
		Plan string `json:"plan"`
	}
	_ = json.Unmarshal(p.ToolInput, &in)
	text := strings.TrimSpace(in.Plan)
	if text == "" {
		text = "Approve the plan"
	}
	item := approve(ItemPlan, "Plan", text)
	item.AllowsOther = true
	c.set(s, c.question(s, c.formID(s, p.ToolUseID, text), session.ViaPermission, session.SourceHook, at, item), "")
}

func (c *Channel) hookPermission(s session.DaemonSession, p hookPayload, at time.Time) {
	input := toolInput(p.ToolInput)
	item := approve(ItemPermission, p.ToolName, inputText(p.ToolName, input))
	c.set(s, c.question(s, c.permissionID(s, p, input), session.ViaPermission, session.SourceHook, at, item), "")
}

// permissionID is the id of a hook permission: the tool call, from the hook or the transcript, else a hash.
func (c *Channel) permissionID(s session.DaemonSession, p hookPayload, input string) string {
	if p.ToolUseID != "" {
		return "form:" + p.ToolUseID
	}
	if p.TranscriptPath != "" && c.tr != nil {
		if data, err := c.tr.Tail(p.TranscriptPath, TranscriptTail); err == nil {
			if t := OpenTool(p.ToolName, input, data); t != "" {
				return "form:" + t
			}
		}
	}
	return "form:" + s.ID + ":" + fnv(p.ToolName+"\n"+input)
}

// hookTurn opens the question at the end of a turn. It gives false when the last message asks nothing.
func (c *Channel) hookTurn(s session.DaemonSession, p hookPayload) bool {
	msg := p.LastAssistantMessage
	if msg == "" {
		msg = s.LastMessage
	}
	text, ok := TurnQuestion(msg)
	if ok {
		c.set(s, c.turn(s, text, msg), text)
	}
	return ok
}

// closeHook closes a form or a plan approval after its PostToolUse, and keeps the given answer.
func (c *Channel) closeHook(s session.DaemonSession, p hookPayload) {
	c.mu.Lock()
	cur := c.open[s.ID]
	id := ""
	if p.ToolUseID != "" {
		id = "form:" + p.ToolUseID
	} else if cur != nil && cur.q.Source == session.SourceHook {
		id = cur.q.ID
	}
	var given *session.QuestionAnswer
	if p.ToolName == "ExitPlanMode" {
		given = &session.QuestionAnswer{ID: id, Items: []session.QuestionAnswerItem{{ID: ItemPlan, Choices: []string{session.OptionAllow}}}}
	} else {
		var in askInput
		_ = json.Unmarshal(p.ToolInput, &in)
		var r askResult
		_ = json.Unmarshal(p.ToolResponse, &r)
		if r.Answers == nil {
			r.Answers = map[string]string{}
		}
		given = Ask{ID: id, Items: in.items(), Answers: r.Answers, Notes: r.notes()}.Answer(id)
	}
	if id != "" && given != nil {
		c.given[id] = *given
	}
	c.mu.Unlock()
	if cur != nil && cur.q.ID == id {
		c.set(s, nil, "")
	}
	c.kick(s.ID)
}

// Run checks a session on each change of the book and on each hook, and each Poll the sessions that wait.
// It saves the changed questions, the last ones at the stop.
func (c *Channel) Run(ctx context.Context) error {
	changes, stop := c.book.Watch()
	defer stop()
	defer c.save(context.WithoutCancel(ctx))
	c.reconcile(ctx)
	t := time.NewTicker(c.Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case id := <-changes:
			c.check(ctx, id)
		case id := <-c.kicks:
			c.check(ctx, id)
		case <-c.saves:
			c.save(context.WithoutCancel(ctx))
		case <-t.C:
			for _, id := range c.due() {
				c.check(ctx, id)
			}
		}
	}
}

// due gives the sessions that wait or have an open question, and drops old closed questions.
func (c *Channel) due() []string {
	ids := map[string]bool{}
	for _, s := range c.book.All() {
		if s.State == session.PhaseWaiting {
			ids[s.ID] = true
		}
	}
	now := c.clock()
	c.mu.Lock()
	for id := range c.open {
		ids[id] = true
	}
	for id, r := range c.closed {
		if now.Sub(r.closed) > keepClosed {
			delete(c.closed, id)
			delete(c.given, id)
		}
	}
	for id, at := range c.sent {
		if now.Sub(at) > keepClosed {
			delete(c.sent, id)
		}
	}
	for id := range c.dismissed {
		open := slices.ContainsFunc(slices.Collect(maps.Values(c.open)), func(r *record) bool { return r.q.ID == id })
		if !open && !slices.ContainsFunc(c.past, func(v session.QuestionView) bool { return v.ID == id }) {
			delete(c.dismissed, id)
			c.changed(dismissedKind, id)
		}
	}
	c.mu.Unlock()
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Check finds the pause of one session again. Run calls it.
func (c *Channel) Check(ctx context.Context, id string) { c.check(ctx, id) }

func (c *Channel) check(ctx context.Context, id string) {
	l := c.lock(id)
	// An answer holds the session. It checks the session again when it ends.
	if !l.TryLock() {
		return
	}
	defer l.Unlock()
	s, ok := c.book.Get(id)
	if !ok {
		c.set(session.DaemonSession{ID: id}, nil, "")
		return
	}
	q, key, err := c.find(ctx, s)
	if err != nil {
		return
	}
	c.set(s, q, key)
}

// find gives the pause of the session now, or nil.
func (c *Channel) find(ctx context.Context, s session.DaemonSession) (*session.DaemonQuestion, string, error) {
	cur := c.current(s.ID)
	// An ended session gets no new question.
	if cur == nil && c.book.Ended(s.ID) {
		return nil, "", nil
	}
	switch s.State {
	case session.PhaseDone:
		q, key := c.findTurn(s, cur)
		return q, key, nil
	case session.PhaseWaiting:
		return c.findWaiting(ctx, s, cur)
	}
	// Never a read for a session that works.
	return nil, "", nil
}

func (c *Channel) findTurn(s session.DaemonSession, cur *record) (*session.DaemonQuestion, string) {
	text, ok := TurnQuestion(s.LastMessage)
	if !ok {
		return nil, ""
	}
	if cur != nil && cur.q.Via == session.ViaTurn && cur.key == text {
		return &cur.q, cur.key
	}
	return c.turn(s, text, s.LastMessage), text
}

// findWaiting gives the pause of a session that waits. A hook form needs no read of the screen.
func (c *Channel) findWaiting(ctx context.Context, s session.DaemonSession, cur *record) (*session.DaemonQuestion, string, error) {
	if cur != nil && cur.q.Source == session.SourceHook && cur.q.Via == session.ViaForm {
		return &cur.q, "", nil
	}
	if !c.canType(s) {
		if cur != nil && cur.q.Source == session.SourceHook {
			return &cur.q, cur.key, nil
		}
		return c.waiting(s), "", nil
	}
	screen, err := c.screen.Read(ctx, s.Terminal, ScreenLines)
	if err != nil {
		return nil, "", err
	}
	q, key := c.findOnScreen(ctx, s, cur, screen)
	return q, key, nil
}

func (c *Channel) findOnScreen(ctx context.Context, s session.DaemonSession, cur *record, screen []string) (*session.DaemonQuestion, string) {
	tool, input := c.book.Tool(s.ID)
	if cur != nil && cur.q.Source == session.SourceHook && cur.q.Via == session.ViaPermission {
		if q, key, ok := cur.hookPrompt(screen, tool, input); ok {
			return q, key
		}
	}
	if tool != "AskUserQuestion" {
		if p, ok := ParsePrompt(screen); ok {
			return c.screenPrompt(ctx, s, cur, p, tool, input)
		}
	}
	if tool == "" || tool == "AskUserQuestion" {
		if q, ok := c.screenForm(ctx, s, screen); ok {
			return q, ""
		}
	}
	return c.waiting(s), ""
}

// hookPrompt is the permission of a hook with the choices of the screen. It gives false when the prompt left the screen.
func (r *record) hookPrompt(screen []string, tool, input string) (*session.DaemonQuestion, string, bool) {
	if p, ok := ParsePrompt(screen); ok {
		hook := r.q.Items[0]
		item := p.Item(hook.ID, tool, input)
		item.Header, item.Text = hook.Header, hook.Text
		q := r.q
		q.Items = []session.DaemonQuestionItem{item}
		return &q, p.Key(), true
	}
	// The prompt did not show yet. A prompt that showed and left was answered in the terminal.
	if r.key == "" {
		return &r.q, "", true
	}
	return nil, "", false
}

func (c *Channel) screenPrompt(ctx context.Context, s session.DaemonSession, cur *record, p Prompt,
	tool, input string) (*session.DaemonQuestion, string) {
	if cur != nil && cur.q.Via == session.ViaPermission && cur.q.Source == session.SourceScreen && cur.key == p.Key() {
		return &cur.q, cur.key
	}
	itemID := ItemPermission
	if p.Kind == PromptPlan {
		itemID = ItemPlan
	}
	id := "form:" + s.ID + ":" + fnv(p.Key())
	if tool != "" {
		words := input
		if words == "" {
			words = p.Key()
		}
		if t := c.openTool(ctx, s, tool, input, words); t != "" {
			id = "form:" + t
		}
	}
	return c.question(s, id, session.ViaPermission, session.SourceScreen, s.StateSince, p.Item(itemID, tool, input)), p.Key()
}

// screenForm gives the form on the screen: the call of the transcript that matches it, else the page of the screen.
func (c *Channel) screenForm(ctx context.Context, s session.DaemonSession, screen []string) (*session.DaemonQuestion, bool) {
	f, ok := ParseForm(screen)
	if !ok {
		return nil, false
	}
	words := f.Key()
	if len(f.Items) > 0 {
		words = f.Items[0].Text
	}
	var ask Ask
	found := false
	c.transcript(ctx, s, words, func(d []byte) bool {
		a, ok := LastAsk(d)
		ask, found = a, ok && a.Open() && a.Matches(f)
		return found
	})
	if found {
		return c.question(s, "form:"+ask.ID, session.ViaForm, session.SourceTranscript, s.StateSince, ask.Items...), true
	}
	if len(f.Items) == 0 {
		return nil, false
	}
	items := f.Items
	if f.Review {
		items = []session.DaemonQuestionItem{f.ReviewItem()}
	}
	return c.question(s, "form:"+s.ID+":"+fnv(f.Page()), session.ViaForm, session.SourceScreen, s.StateSince, items...), true
}

func (c *Channel) turn(s session.DaemonSession, text, message string) *session.DaemonQuestion {
	item := session.DaemonQuestionItem{ID: session.ItemReply, Text: text, Kind: session.QuestionFree, Options: []session.QuestionOption{}}
	if message != text {
		item.Why = message
	}
	return c.question(s, fmt.Sprintf("turn:%s:%d", s.ID, s.StateSince.UnixMilli()), session.ViaTurn, session.SourceTranscript, s.StateSince, item)
}

func (c *Channel) waiting(s session.DaemonSession) *session.DaemonQuestion {
	item := session.DaemonQuestionItem{ID: ItemWait, Text: WaitingText, Kind: session.QuestionFree, Options: []session.QuestionOption{}}
	return c.question(s, fmt.Sprintf("wait:%s:%d", s.ID, s.StateSince.UnixMilli()), session.ViaWaiting, session.SourceScreen, s.StateSince, item)
}

// question makes a question of the session. A session that the channel cannot type into tells where to answer.
func (c *Channel) question(s session.DaemonSession, id string, via session.QuestionVia, src session.QuestionSource, at time.Time,
	items ...session.DaemonQuestionItem) *session.DaemonQuestion {
	q := &session.DaemonQuestion{ID: id, Session: s.ID, Terminal: s.Terminal, Harness: s.Harness, Via: via,
		Items: append([]session.DaemonQuestionItem{}, items...), Answerable: via != session.ViaWaiting && c.canType(s), Source: src, AskedAt: at.UTC()}
	if !q.Answerable && via != session.ViaWaiting {
		for i := range q.Items {
			if q.Items[i].Why == "" {
				q.Items[i].Why = "Answer in the terminal on " + s.Machine + "."
			}
		}
	}
	return q
}

// formID is the id of a hook form: the tool call, else a hash of the session and the text.
func (c *Channel) formID(s session.DaemonSession, toolUseID, text string) string {
	if toolUseID != "" {
		return "form:" + toolUseID
	}
	return "form:" + s.ID + ":" + fnv(text)
}

// canType tells whether the channel can read and type into the terminal of the session: an Orca session on this machine.
func (c *Channel) canType(s session.DaemonSession) bool {
	return c.screen != nil && s.Runtime == agent.RuntimeOrca && s.Terminal != ""
}

func (c *Channel) current(session string) *record {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.open[session]; r != nil {
		cp := *r
		return &cp
	}
	return nil
}

// keep adds a question that closed to the past ones. c.mu is held.
func (c *Channel) keep(r *record, ended bool) {
	state := session.QuestionAnswered
	_, answered := c.given[r.q.ID]
	switch {
	case r.raced:
		state = session.QuestionRaced
	case !answered && ended:
		state = session.QuestionGone
	}
	c.past = append(c.past, session.QuestionView{DaemonQuestion: r.q, State: state})
	if n := len(c.past) - keepPast; n > 0 {
		c.past = c.past[n:]
	}
}

// set makes q the open question of the session, or closes it when q is nil. Each change appends one event.
func (c *Channel) set(s session.DaemonSession, q *session.DaemonQuestion, key string) {
	now := c.clock()
	live, _ := c.book.Get(s.ID)
	ended := c.book.Ended(s.ID) || live.State == session.PhaseFailed
	c.mu.Lock()
	before := c.open[s.ID]
	if before != nil || q != nil {
		c.changed(questionKind, s.ID)
	}
	var after *record
	if q != nil {
		if _, done := c.sent[q.ID]; !done {
			after = &record{q: *q, s: s, key: key}
		}
	}
	switch {
	case after == nil:
		c.drop(s.ID, ended, now)
	case before != nil && reflect.DeepEqual(before.q, after.q):
		before.key = key
		c.mu.Unlock()
		return
	default:
		c.put(after, ended, now)
	}
	shown := ""
	if after != nil && !c.dismissed[after.q.ID] {
		shown = after.q.ID
	}
	c.mu.Unlock()
	c.tell(before, after, shown, now)
}

// drop closes the open question of the session. c.mu is held.
func (c *Channel) drop(id string, ended bool, now time.Time) {
	cur := c.open[id]
	if cur == nil {
		return
	}
	delete(c.open, id)
	cur.closed = now
	c.closed[cur.q.ID] = cur
	c.keep(cur, ended)
}

// put makes r the open question of its session. c.mu is held.
func (c *Channel) put(r *record, ended bool, now time.Time) {
	if cur := c.open[r.s.ID]; cur != nil && cur.q.ID != r.q.ID {
		cur.closed = now
		c.closed[cur.q.ID] = cur
		// The same pause can get a new id: a form page, or a transcript that came later.
		if _, answered := c.given[cur.q.ID]; answered || cur.raced || !cur.q.AskedAt.Equal(r.q.AskedAt) {
			c.keep(cur, ended)
		}
	}
	c.open[r.s.ID] = r
	delete(c.closed, r.q.ID)
	c.past = slices.DeleteFunc(c.past, func(v session.QuestionView) bool { return v.ID == r.q.ID })
}

// tell appends the event of a change and tells the observer. before was open, after is open now; each can be nil.
func (c *Channel) tell(before, after *record, shown string, now time.Time) {
	switch {
	case after != nil:
		c.event(after.s, shown, now)
	case before != nil:
		c.event(before.s, "", now)
	}
	if c.obs == nil || before != nil && after != nil && before.q.ID == after.q.ID {
		return
	}
	if before != nil {
		c.obs.Closed(before.s, before.q)
	}
	if after != nil {
		c.obs.Opened(after.s, after.q)
	}
}

// event tells the clients that the open set changed. They read GET /v1/questions.
func (c *Channel) event(s session.DaemonSession, question string, now time.Time) {
	if c.log == nil {
		return
	}
	id := fmt.Sprintf("daemon-%s-%s-question-%d", s.Machine, s.ID, now.UnixNano())
	if question != "" {
		id = fmt.Sprintf("daemon-%s-%s-question-%s-%d", s.Machine, s.ID, question, now.UnixNano())
	}
	s.Runtime = cmp.Or(s.Runtime, agent.RuntimeCLI)
	c.log.Append(s.Event(id, s.Machine, "question", now))
}

func (c *Channel) kick(session string) {
	select {
	case c.kicks <- session:
	default:
	}
}

func (c *Channel) lock(session string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.locks[session]
	if l == nil {
		l = &sync.Mutex{}
		c.locks[session] = l
	}
	return l
}

// transcript gives the tail of the transcript of the session that fits. The order: the transcript_path of the hooks,
// the file of the last fit, then the files that Transcripts.Find gives.
func (c *Channel) transcript(ctx context.Context, s session.DaemonSession, words string, fits func([]byte) bool) []byte {
	if c.tr == nil {
		return nil
	}
	c.mu.Lock()
	first := []string{c.hooked[s.ID], c.fitted[s.ID]}
	c.mu.Unlock()
	tried := map[string]bool{"": true}
	try := func(path string) []byte {
		if tried[path] {
			return nil
		}
		tried[path] = true
		data, err := c.tr.Tail(path, TranscriptTail)
		if err != nil || !fits(data) {
			return nil
		}
		c.mu.Lock()
		c.fitted[s.ID] = path
		c.mu.Unlock()
		return data
	}
	for _, p := range first {
		if d := try(p); d != nil {
			return d
		}
	}
	if s.Cwd == "" {
		return nil
	}
	found, _ := c.tr.Find(ctx, s.Cwd, s.HarnessSession, words)
	for _, p := range found {
		if d := try(p); d != nil {
			return d
		}
	}
	return nil
}

// openTool gives the id of the open call of tool in the transcript of the session.
func (c *Channel) openTool(ctx context.Context, s session.DaemonSession, tool, input, words string) string {
	id := ""
	c.transcript(ctx, s, words, func(d []byte) bool {
		id = OpenTool(tool, input, d)
		return id != ""
	})
	return id
}

// Given gives the answer that the user gave in the terminal, from PostToolUse or the transcript, or nil.
func (c *Channel) Given(ctx context.Context, id string) (*session.QuestionAnswer, error) {
	c.mu.Lock()
	if g, ok := c.given[id]; ok {
		c.mu.Unlock()
		return &g, nil
	}
	var rec *record
	if r := c.closed[id]; r != nil {
		rec = r
	}
	for _, r := range c.open {
		if r.q.ID == id {
			rec = r
		}
	}
	var r record
	if rec != nil {
		r = *rec
	}
	c.mu.Unlock()
	tool := strings.TrimPrefix(id, "form:")
	if rec == nil || r.q.Via != session.ViaForm || !strings.HasPrefix(id, "form:") || strings.Contains(tool, ":") {
		return nil, nil
	}
	words := ""
	if len(r.q.Items) > 0 {
		words = r.q.Items[0].Text
	}
	var ask Ask
	c.transcript(ctx, r.s, words, func(d []byte) bool {
		a, ok := LastAsk(d)
		if ok && a.ID == tool {
			ask = a
			return true
		}
		return false
	})
	return ask.Answer(id), nil
}

// Answer types the answer into the terminal. One answer at a time for each session.
// The result is sent, alreadyAnswered or gone. A stopped answer gives an AnswerError result with form_changed or form_open.
func (c *Channel) Answer(ctx context.Context, id string, a session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	return c.answer(ctx, id, a, true)
}

// AnswerSystem is Answer for the daemon itself. It writes no question.answered row.
func (c *Channel) AnswerSystem(ctx context.Context, id string, a session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	return c.answer(ctx, id, a, false)
}

func (c *Channel) answer(ctx context.Context, id string, a session.QuestionAnswer, human bool) (session.DaemonAnswerResult, error) {
	rec, res := c.lookup(id)
	if rec == nil {
		return res, nil
	}
	l := c.lock(rec.s.ID)
	l.Lock()
	defer func() {
		c.mu.Lock()
		delete(c.sending, id)
		c.mu.Unlock()
		l.Unlock()
		c.kick(rec.s.ID)
	}()
	// The question can close while the lock waits.
	if rec, res = c.lookup(id); rec == nil {
		return res, nil
	}
	q := rec.q
	if !q.Answerable {
		return notAnswerable(), nil
	}
	if err := fits(q, a); err != nil {
		return session.DaemonAnswerResult{}, err
	}
	c.mu.Lock()
	c.sending[id] = true
	c.mu.Unlock()
	res, err := c.send(ctx, *rec, a)
	var ke *keyError
	if errors.As(err, &ke) {
		return session.DaemonAnswerResult{Result: session.AnswerError, Code: ke.code, Message: ke.message}, nil
	}
	if err != nil {
		return session.DaemonAnswerResult{}, err
	}
	if res.Result == session.AnswerSent {
		c.keepSent(ctx, rec.s, q, a, human)
	}
	if res.Result == session.AnswerSent || res.Result == session.AnswerAlreadyAnswered {
		c.closeAnswered(rec.s, id, res.Result == session.AnswerAlreadyAnswered)
	}
	return res, nil
}

func notAnswerable() session.DaemonAnswerResult {
	return session.DaemonAnswerResult{Result: session.AnswerError, Code: CodeNotAnswerable, Message: "Answer this question in the terminal."}
}

// send types the answer in the way of the kind of the question.
func (c *Channel) send(ctx context.Context, r record, a session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	switch r.q.Via {
	case session.ViaForm:
		return c.answerForm(ctx, r, a)
	case session.ViaPermission:
		return c.answerPrompt(ctx, r, a)
	case session.ViaTurn:
		return c.answerTurn(ctx, r, a)
	}
	return notAnswerable(), nil
}

// keepSent keeps an answer that went out, and tells the event log and the decider of it.
func (c *Channel) keepSent(ctx context.Context, s session.DaemonSession, q session.DaemonQuestion, a session.QuestionAnswer, human bool) {
	now := c.clock()
	c.mu.Lock()
	c.sent[q.ID] = now
	a.ID = q.ID
	c.given[q.ID] = a
	c.mu.Unlock()
	if human {
		c.answered(ctx, s, q, now)
	}
	if q.Via == session.ViaPermission && c.decide != nil {
		c.decide.Decided(s.ID, now)
	}
}

// closeAnswered closes the question id of the session. raced: another answer came first.
func (c *Channel) closeAnswered(s session.DaemonSession, id string, raced bool) {
	c.mu.Lock()
	cur := c.open[s.ID]
	open := cur != nil && cur.q.ID == id
	if open {
		cur.raced = raced
	}
	c.mu.Unlock()
	if open {
		c.set(s, nil, "")
	}
}

// answered writes the question.answered row of an answer from the app.
func (c *Channel) answered(ctx context.Context, s session.DaemonSession, q session.DaemonQuestion, now time.Time) {
	if c.events == nil {
		return
	}
	text := string(q.Via)
	if len(q.Items) > 0 && q.Items[0].Text != "" {
		text = q.Items[0].Text
	}
	payload, _ := json.Marshal(map[string]any{"question": text, "waitedSec": int(now.Sub(q.AskedAt).Round(time.Second) / time.Second), "channel": "app"})
	c.events.AddSession(ctx, s.ID, event.Draft{ID: "question:" + q.ID + ":answered", At: now, Kind: session.KindQuestionAnswered,
		ActorType: event.ActorHuman, Via: "app", Summary: "You answered: " + text, Payload: payload})
}

// lookup gives the open record of the question, or the result for a question that is not open.
func (c *Channel) lookup(id string) (*record, session.DaemonAnswerResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.sent[id]; ok {
		return nil, session.DaemonAnswerResult{Result: session.AnswerAlreadyAnswered}
	}
	for _, r := range c.open {
		if r.q.ID == id {
			cp := *r
			return &cp, session.DaemonAnswerResult{}
		}
	}
	if _, ok := c.closed[id]; ok {
		return nil, session.DaemonAnswerResult{Result: session.AnswerAlreadyAnswered}
	}
	return nil, session.DaemonAnswerResult{Result: session.AnswerGone}
}

// fits checks the answer: known items, known labels, and a text where a text is needed.
func fits(q session.DaemonQuestion, a session.QuestionAnswer) error {
	if len(a.Items) == 0 {
		return fmt.Errorf("%w: no items", ErrBadAnswer)
	}
	for _, g := range a.Items {
		var item *session.DaemonQuestionItem
		for i := range q.Items {
			if q.Items[i].ID == g.ID {
				item = &q.Items[i]
			}
		}
		if item == nil {
			return fmt.Errorf("%w: no item %q", ErrBadAnswer, g.ID)
		}
		for _, c := range g.Choices {
			if labelIndex(*item, c) == 0 {
				return fmt.Errorf("%w: no option %q in %q", ErrBadAnswer, c, g.ID)
			}
		}
		if strings.TrimSpace(g.Other) != "" && !item.AllowsOther && item.Kind != session.QuestionFree {
			return fmt.Errorf("%w: the item %q takes no text", ErrBadAnswer, g.ID)
		}
		if len(g.Choices) == 0 && strings.TrimSpace(g.Other) == "" {
			return fmt.Errorf("%w: the item %q has no answer", ErrBadAnswer, g.ID)
		}
	}
	return nil
}

// keyPress is one key and the check of the screen before it. holds: the screen is at the step. present: the pause is on the screen.
type keyPress struct {
	keys  string
	check func(screen []string) (holds, present bool)
}

// press sends each key when its check holds. It stops when the pause left the screen (alreadyAnswered)
// or when the screen is at another step (form_changed). After the last key the pause must leave the screen.
func (c *Channel) press(ctx context.Context, terminal string, steps []keyPress) (session.DaemonAnswerResult, error) {
	if len(steps) == 0 {
		return session.DaemonAnswerResult{Result: session.AnswerGone}, nil
	}
	for _, st := range steps {
		for i := 0; ; i++ {
			screen, err := c.screen.Read(ctx, terminal, ScreenLines)
			if err != nil {
				return session.DaemonAnswerResult{}, err
			}
			holds, present := st.check(screen)
			if !present {
				return session.DaemonAnswerResult{Result: session.AnswerAlreadyAnswered}, nil
			}
			if holds {
				break
			}
			if i >= c.Tries-1 {
				return session.DaemonAnswerResult{}, &keyError{session.CodeFormChanged, "The question in Orca changed. Answer it in Orca."}
			}
			if err := c.sleep(ctx); err != nil {
				return session.DaemonAnswerResult{}, err
			}
		}
		if err := c.screen.Send(ctx, terminal, st.keys, false); err != nil {
			return session.DaemonAnswerResult{}, err
		}
	}
	for i := 0; ; i++ {
		screen, err := c.screen.Read(ctx, terminal, ScreenLines)
		if err != nil {
			return session.DaemonAnswerResult{}, err
		}
		if _, present := steps[0].check(screen); !present {
			return session.DaemonAnswerResult{Result: session.AnswerSent}, nil
		}
		if i >= c.Tries*5-1 {
			return session.DaemonAnswerResult{}, &keyError{CodeFormOpen, "The question is still open in Orca."}
		}
		if err := c.sleep(ctx); err != nil {
			return session.DaemonAnswerResult{}, err
		}
	}
}

func (c *Channel) sleep(ctx context.Context) error {
	if c.Wait <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(c.Wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// answerForm types the FormKeys steps. A form from the screen has the hash of its page at the end of the id:
// another page on the screen is an answered page.
func (c *Channel) answerForm(ctx context.Context, r record, a session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	rest := strings.TrimPrefix(r.q.ID, "form:")
	page := strings.HasPrefix(rest, r.s.ID+":")
	hash := strings.TrimPrefix(rest, r.s.ID+":")
	var steps []keyPress
	for _, st := range FormKeys(r.q, a, page) {
		st := st
		steps = append(steps, keyPress{keys: st.Keys, check: func(screen []string) (bool, bool) {
			f, ok := ParseForm(screen)
			if !ok || page && fnv(f.Page()) != hash {
				return false, false
			}
			return st.Holds(f), true
		}})
	}
	return c.press(ctx, r.s.Terminal, steps)
}

// answerPrompt presses the choice number, or the text after Tab, as the app does.
// The prompt on the screen must have the choices of the question.
func (c *Channel) answerPrompt(ctx context.Context, r record, a session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	item := r.q.Items[0]
	var given *session.QuestionAnswerItem
	for i := range a.Items {
		if a.Items[i].ID == item.ID {
			given = &a.Items[i]
		}
	}
	if given == nil {
		return session.DaemonAnswerResult{}, fmt.Errorf("%w: no answer for %q", ErrBadAnswer, item.ID)
	}
	screen, err := c.screen.Read(ctx, r.s.Terminal, ScreenLines)
	if err != nil {
		return session.DaemonAnswerResult{}, err
	}
	p, ok := ParsePrompt(screen)
	if !ok {
		return session.DaemonAnswerResult{Result: session.AnswerAlreadyAnswered}, nil
	}
	var steps []PromptStep
	if item.Kind == session.QuestionApprove {
		steps = approveKeys(p, *given)
	} else {
		labels := make([]string, len(item.Options))
		for i, o := range item.Options {
			labels[i] = o.Label
		}
		if p.Question != item.Why || !reflect.DeepEqual(p.Labels(), labels) {
			return session.DaemonAnswerResult{Result: session.AnswerAlreadyAnswered}, nil
		}
		steps = PromptKeys(p, *given)
	}
	key := p.Key()
	var presses []keyPress
	for _, st := range steps {
		st := st
		presses = append(presses, keyPress{keys: st.Keys, check: func(screen []string) (bool, bool) {
			now, ok := ParsePrompt(screen)
			if !ok || now.Key() != key {
				return false, false
			}
			return st.Holds(now), true
		}})
	}
	return c.press(ctx, r.s.Terminal, presses)
}

// approveKeys answers an Allow or Deny item from a hook with the choices on the screen.
// Allow: the first choice of a permission, the last "Yes" choice of a plan (it keeps the context and asks for each edit).
// Deny: the text choice with the text, or with no text the "No" choice of a permission and Esc for a plan.
func approveKeys(p Prompt, g session.QuestionAnswerItem) []PromptStep {
	choice := ""
	if len(g.Choices) > 0 {
		choice = g.Choices[0]
	}
	if choice == session.OptionAllow || choice == "" && strings.TrimSpace(g.Other) == "" {
		label := p.Options[0].Label
		if p.Kind == PromptPlan {
			for _, o := range p.Options {
				if strings.HasPrefix(o.Label, "Yes") {
					label = o.Label
				}
			}
		}
		return PromptKeys(p, session.QuestionAnswerItem{Choices: []string{label}})
	}
	if strings.TrimSpace(g.Other) != "" && p.Typed != 0 {
		return PromptKeys(p, session.QuestionAnswerItem{Other: g.Other})
	}
	if p.Kind == PromptPlan {
		return []PromptStep{{Keys: KeyEsc}}
	}
	last := p.Options[len(p.Options)-1]
	return PromptKeys(p, session.QuestionAnswerItem{Choices: []string{last.Label}})
}

// answerTurn sends the text as a prompt. The session must still be done in the same turn.
func (c *Channel) answerTurn(ctx context.Context, r record, a session.QuestionAnswer) (session.DaemonAnswerResult, error) {
	s, ok := c.book.Get(r.s.ID)
	text, _ := TurnQuestion(s.LastMessage)
	if !ok || s.State != session.PhaseDone || text != r.key || s.LastMessage != r.s.LastMessage {
		return session.DaemonAnswerResult{Result: session.AnswerAlreadyAnswered}, nil
	}
	g := a.Items[0]
	msg := strings.TrimSpace(g.Other)
	if msg == "" {
		msg = strings.Join(g.Choices, ", ")
	}
	if err := c.screen.Send(ctx, s.Terminal, msg, true); err != nil {
		return session.DaemonAnswerResult{}, err
	}
	return session.DaemonAnswerResult{Result: session.AnswerSent}, nil
}

func approve(id, header, text string) session.DaemonQuestionItem {
	return session.DaemonQuestionItem{ID: id, Header: header, Text: text, Kind: session.QuestionApprove,
		Options: []session.QuestionOption{{Label: session.OptionAllow}, {Label: session.OptionDeny}}}
}

// toolInput gives the main string of a tool input: the command, the file or the URL. Else the compact JSON.
func toolInput(raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "notebook_path", "url", "pattern", "path", "query", "prompt"} {
		if s, ok := in[k].(string); ok && s != "" {
			return s
		}
	}
	data, _ := json.Marshal(in)
	return string(data)
}

// fnv is a short stable hash (FNV-1a, 64 bit) for an id. The same as OrcaRuntime.fnv in the app.
func fnv(s string) string {
	h := uint64(0xcbf29ce484222325)
	for i := 0; i < len(s); i++ {
		h = (h ^ uint64(s[i])) * 0x100000001b3
	}
	return strconv.FormatUint(h, 16)
}
