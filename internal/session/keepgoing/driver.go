package keepgoing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
	"github.com/oversire/cli/internal/session/hooks"
)

var (
	// ErrNoPlan: the question has no plan that waits.
	ErrNoPlan = errors.New("Keep going has no plan for this question.") //nolint:staticcheck // a person reads the text
	// ErrNoSession: the session is not known.
	ErrNoSession = errors.New("There is no such session.") //nolint:staticcheck // a person reads the text
)

const maxQuestionText = 2000

// Settings gives the approval settings (approve.Store).
type Settings interface {
	Get() session.ApprovalSettings
}

// Questions is the question channel (questions.Channel).
type Questions interface {
	Lookup(id string) (session.DaemonQuestion, session.DaemonSession, bool)
	AnswerSystem(ctx context.Context, id string, a session.QuestionAnswer) (session.DaemonAnswerResult, error)
	Touch(sid string)
}

// Sessions is the session book (session.Book).
type Sessions interface {
	Get(id string) (session.DaemonSession, bool)
	UpdateAuto(id string, f func(*session.SessionAuto)) bool
}

// EventAdder writes event rows (session.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, sid string, d event.Draft)
}

type plan struct {
	session  string
	question string
	asked    time.Time
	at       time.Time
	session.KeepGoingPlan
}

// snapshot gives a copy of the wire plan. The caller holds the lock.
func (p *plan) snapshot() session.KeepGoingPlan {
	out := p.KeepGoingPlan
	if p.AnswerAt != nil {
		at := *p.AnswerAt
		out.AnswerAt = &at
	}
	return out
}

// Driver plans and sends the answers of Keep going.
type Driver struct {
	settings  Settings
	questions Questions
	sessions  Sessions
	events    EventAdder
	switches  *approve.Switches
	clock     func() time.Time
	resumer   *Resumer

	// Every is the time between two checks of the plans.
	Every time.Duration

	mu      sync.Mutex
	plans   map[string]*plan  // by question id
	inRow   map[string]int    // answers in a row, by session
	sent    map[string]string // the reply of the daemon that is not seen as a prompt yet, by session
	inquiry map[string]bool   // the last human prompt was a question, by session
}

func NewDriver(s Settings, q Questions, b Sessions, ev EventAdder, sw *approve.Switches, clock func() time.Time) *Driver {
	if clock == nil {
		clock = time.Now
	}
	return &Driver{settings: s, questions: q, sessions: b, events: ev, switches: sw, clock: clock, Every: time.Second,
		plans: map[string]*plan{}, inRow: map[string]int{}, sent: map[string]string{}, inquiry: map[string]bool{}}
}

// WithResumer sets the resumer that gets the switch changes of the sessions. nil turns it off.
func (d *Driver) WithResumer(r *Resumer) *Driver {
	d.resumer = r
	return d
}

// typesInto tells if Keep going types into the harness. Its typing is not tested with the terminal UI of OpenCode.
func typesInto(harness string) bool { return harness != "opencode" && harness != "opencode2" }

// on tells if Keep going is on for the session: the global setting and the switch of the session.
func (d *Driver) on(sid string) bool {
	return d.settings.Get().KeepGoing.On && !d.switches.Off(sid)
}

// count gives the answers in a row of the session. It starts from the book after a restart.
func (d *Driver) count(sid string) int {
	d.mu.Lock()
	n, ok := d.inRow[sid]
	d.mu.Unlock()
	if ok {
		return n
	}
	if s, found := d.sessions.Get(sid); found && s.Auto != nil {
		return s.Auto.InRow
	}
	return 0
}

func (d *Driver) setCount(sid string, n int) {
	d.mu.Lock()
	d.inRow[sid] = n
	d.mu.Unlock()
	d.sessions.UpdateAuto(sid, func(a *session.SessionAuto) { a.InRow = n })
}

// asksBack tells if the last human prompt of the session was a question. It uses the hook, then the book.
func (d *Driver) asksBack(s session.DaemonSession) bool {
	d.mu.Lock()
	v, ok := d.inquiry[s.ID]
	d.mu.Unlock()
	if ok {
		return v
	}
	return Inquiry(s.Prompt)
}

// Opened plans the answer of a question that opened. A question of another kind is not a go on question.
func (d *Driver) Opened(s session.DaemonSession, q session.DaemonQuestion) {
	if q.Via != session.ViaTurn || !d.on(s.ID) {
		return
	}
	d.mu.Lock()
	_, known := d.plans[q.ID]
	d.mu.Unlock()
	if known {
		return
	}
	k := d.settings.Get().KeepGoing
	text, message := "", ""
	if len(q.Items) > 0 {
		text = q.Items[0].Text
		message = text
		if q.Items[0].Why != "" {
			message = q.Items[0].Why
		}
	}
	n := d.count(s.ID)
	p := &plan{session: s.ID, question: text, asked: q.AskedAt, KeepGoingPlan: session.KeepGoingPlan{InRow: n, Limit: k.Limit}}
	var skip session.KeepGoingReason
	switch ok, reason := GoOn(text, message); {
	case !q.Answerable || !typesInto(s.Harness):
		skip = session.KeepReasonNotAnswerable
	case !ok:
		skip = reason
	case d.asksBack(s):
		skip = session.KeepReasonInquiry
	case k.Limit > 0 && n >= k.Limit:
		skip = session.KeepReasonLimit
	}
	switch skip {
	case "":
		at := q.AskedAt.Add(time.Duration(k.AfterSec) * time.Second)
		p.at = at
		p.State, p.AnswerAt, p.Reply = session.KeepGoingPlanned, &at, k.Reply
	case session.KeepReasonLimit:
		p.State, p.Reason = session.KeepGoingStopped, skip
	default:
		p.State, p.Reason = session.KeepGoingSkipped, skip
	}
	d.mu.Lock()
	d.plans[q.ID] = p
	d.mu.Unlock()
	if skip != "" {
		d.skipped(context.Background(), s.ID, q.ID, *p)
	}
	d.questions.Touch(s.ID)
}

// Closed drops the plan of a question that closed. A human answer or a new prompt cancels the timer.
func (d *Driver) Closed(_ session.DaemonSession, q session.DaemonQuestion) {
	d.mu.Lock()
	delete(d.plans, q.ID)
	d.mu.Unlock()
}

// Plan gives a copy of the plan of the question, or nil.
func (d *Driver) Plan(id string) *session.KeepGoingPlan {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := d.plans[id]
	if p == nil {
		return nil
	}
	out := p.snapshot()
	return &out
}

// Run sends the answers that are due, each Every, until ctx is done.
func (d *Driver) Run(ctx context.Context) error {
	t := time.NewTicker(d.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			d.Due(ctx)
		}
	}
}

// Due sends the answer of each plan whose time is up.
func (d *Driver) Due(ctx context.Context) {
	now := d.clock()
	d.mu.Lock()
	var due []string
	for id, p := range d.plans {
		if p.State == session.KeepGoingPlanned && !p.at.After(now) {
			due = append(due, id)
		}
	}
	d.mu.Unlock()
	slices.Sort(due)
	for _, id := range due {
		d.answer(ctx, id)
	}
}

func (d *Driver) answer(ctx context.Context, id string) {
	d.mu.Lock()
	p := d.plans[id]
	if p == nil || p.State != session.KeepGoingPlanned {
		d.mu.Unlock()
		return
	}
	cp := *p
	d.mu.Unlock()
	if !d.on(cp.session) {
		d.drop(id)
		return
	}
	if q, _, open := d.questions.Lookup(id); !open || q.ID != id {
		d.drop(id)
		return
	}
	d.mu.Lock()
	d.sent[cp.session] = cp.Reply
	d.mu.Unlock()
	res, err := d.questions.AnswerSystem(ctx, id, session.QuestionAnswer{ID: id, Items: []session.QuestionAnswerItem{{ID: session.ItemReply, Other: cp.Reply}}})
	switch {
	case err == nil && res.Result == session.AnswerSent:
		n := d.count(cp.session) + 1
		d.mu.Lock()
		d.inRow[cp.session] = n
		d.mu.Unlock()
		d.sessions.UpdateAuto(cp.session, func(a *session.SessionAuto) { a.Answered++; a.InRow = n })
		d.answered(ctx, cp, id, n)
		d.drop(id)
	case err == nil && (res.Result == session.AnswerAlreadyAnswered || res.Result == session.AnswerGone):
		d.forgetSent(cp.session)
		d.drop(id)
	default:
		d.forgetSent(cp.session)
		d.mu.Lock()
		if cur := d.plans[id]; cur != nil {
			cur.State, cur.Reason, cur.AnswerAt = session.KeepGoingSkipped, session.KeepReasonFailed, nil
			cp = *cur
		}
		d.mu.Unlock()
		d.skipped(ctx, cp.session, id, cp)
		d.questions.Touch(cp.session)
	}
}

func (d *Driver) drop(id string) {
	d.mu.Lock()
	delete(d.plans, id)
	d.mu.Unlock()
}

func (d *Driver) forgetSent(sid string) {
	d.mu.Lock()
	delete(d.sent, sid)
	d.mu.Unlock()
}

// Hold stops Keep going for one question. The question waits for the user.
func (d *Driver) Hold(ctx context.Context, id string) (session.KeepGoingPlan, error) {
	d.mu.Lock()
	p := d.plans[id]
	if p == nil {
		d.mu.Unlock()
		return session.KeepGoingPlan{}, ErrNoPlan
	}
	if p.State == session.KeepGoingHeld {
		defer d.mu.Unlock()
		return p.snapshot(), nil
	}
	if p.State != session.KeepGoingPlanned {
		d.mu.Unlock()
		return session.KeepGoingPlan{}, ErrNoPlan
	}
	p.State, p.Reason, p.AnswerAt = session.KeepGoingHeld, session.KeepReasonHeld, nil
	cp := *p
	out := p.snapshot()
	d.mu.Unlock()
	if d.on(cp.session) {
		d.skipped(ctx, cp.session, id, cp)
	}
	d.questions.Touch(cp.session)
	return out, nil
}

// SetSession turns Keep going on or off for one session. Off drops the plans of the session.
func (d *Driver) SetSession(ctx context.Context, id string, on bool) (session.SessionAuto, error) {
	if _, ok := d.sessions.Get(id); !ok {
		return session.SessionAuto{}, ErrNoSession
	}
	if err := d.switches.Set(id, on); err != nil {
		return session.SessionAuto{}, err
	}
	d.sessions.UpdateAuto(id, func(a *session.SessionAuto) { a.KeepGoing = on })
	if !on {
		d.mu.Lock()
		for q, p := range d.plans {
			if p.session == id {
				delete(d.plans, q)
			}
		}
		d.mu.Unlock()
		d.questions.Touch(id)
	}
	if d.resumer != nil {
		d.resumer.Switched(ctx, id, on)
	}
	if s, ok := d.sessions.Get(id); ok && s.Auto != nil {
		return *s.Auto, nil
	}
	return session.SessionAuto{KeepGoing: on}, nil
}

// FromKeepGoing tells if the prompt is the reply that the daemon typed. It does not consume the mark.
func (d *Driver) FromKeepGoing(sid, prompt string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	want, ok := d.sent[sid]
	return ok && want == strings.TrimSpace(prompt)
}

// OnHook reads the prompts and the ends of the sessions (hooks.QuestionSink).
func (d *Driver) OnHook(ev hooks.Event) {
	switch ev.Name {
	case "UserPromptSubmit":
		var p struct {
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		asks := Inquiry(p.Prompt)
		d.mu.Lock()
		want, own := d.sent[ev.Session]
		own = own && want == strings.TrimSpace(p.Prompt)
		if own {
			delete(d.sent, ev.Session)
		}
		d.inquiry[ev.Session] = !own && asks
		d.mu.Unlock()
		if !own && d.count(ev.Session) > 0 {
			d.setCount(ev.Session, 0)
		}
	case "SessionEnd":
		d.mu.Lock()
		delete(d.inRow, ev.Session)
		delete(d.sent, ev.Session)
		delete(d.inquiry, ev.Session)
		for q, p := range d.plans {
			if p.session == ev.Session {
				delete(d.plans, q)
			}
		}
		d.mu.Unlock()
		_ = d.switches.Forget(ev.Session)
	}
}

// skipped writes the keepgoing.skipped row of a question.
func (d *Driver) skipped(ctx context.Context, sid, id string, p plan) {
	if d.events == nil {
		return
	}
	words := map[session.KeepGoingReason]string{
		session.KeepReasonNotGoOn:       "not a go on question",
		session.KeepReasonChoice:        "a choice",
		session.KeepReasonOptions:       "options",
		session.KeepReasonInquiry:       "a reply to your question",
		session.KeepReasonNotAnswerable: "cannot send",
		session.KeepReasonHeld:          "held by you",
		session.KeepReasonLimit:         "limit reached",
		session.KeepReasonFailed:        "send failed",
	}
	payload, _ := json.Marshal(map[string]any{"reason": p.Reason, "question": app.ClipWithEllipsis(strings.TrimSpace(p.question), maxQuestionText), "inRow": p.InRow})
	d.events.AddSession(ctx, sid, event.Draft{ID: "keepgoing:" + id + ":skipped", At: d.clock(), Kind: session.KindKeepGoingSkipped,
		ActorType: event.ActorSystem, Actor: "oversire", Via: "daemon", Summary: "Keep going did not answer: " + words[p.Reason], Payload: payload})
}

// answered writes the keepgoing.answered row of a question.
func (d *Driver) answered(ctx context.Context, p plan, id string, inRow int) {
	if d.events == nil {
		return
	}
	now := d.clock()
	payload, _ := json.Marshal(map[string]any{"question": app.ClipWithEllipsis(strings.TrimSpace(p.question), maxQuestionText), "reply": p.Reply, "inRow": inRow, "limit": p.Limit,
		"waitedSec": max(0, int(now.Sub(p.asked).Seconds()))})
	summary := fmt.Sprintf("Keep going answered, %d in a row", inRow)
	if p.Limit > 0 {
		summary = fmt.Sprintf("Keep going answered, %d of %d in a row", inRow, p.Limit)
	}
	d.events.AddSession(ctx, p.session, event.Draft{ID: "keepgoing:" + id + ":answered", At: now, Kind: session.KindKeepGoingAnswered,
		ActorType: event.ActorSystem, Actor: "oversire", Via: "daemon", Summary: summary, Payload: payload})
}
