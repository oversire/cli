package keepgoing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
	"github.com/oversire/cli/internal/session/hooks"
)

// MaxAhead is the farthest reset or resume time that the daemon plans.
const MaxAhead = 7 * 24 * time.Hour

// HolderGrace is the time an OpenCode plugin instance may be silent before another instance takes over.
const HolderGrace = 15 * time.Minute

var (
	// ErrNotLimited: the session is not in the limited phase.
	ErrNotLimited = errors.New("The session is not limited.") //nolint:staticcheck // a person reads the text
	// ErrBadTime: the resume time is more than MaxAhead ahead.
	ErrBadTime = errors.New("The resume time is more than 7 days ahead.") //nolint:staticcheck // a person reads the text
)

// LimitBook is the session book part that the Resumer reads and writes.
type LimitBook interface {
	Get(id string) (session.DaemonSession, bool)
	All() []session.DaemonSession
	UpdateLimit(id string, f func(*session.SessionLimit)) bool
	ClearLimit(id string) bool
}

// Resumer plans the resume of a session after a usage limit and answers the OpenCode plugin.
type Resumer struct {
	settings Settings
	book     LimitBook
	switches *approve.Switches
	events   EventAdder
	clock    func() time.Time

	mu      sync.Mutex
	holders map[string]holder // by plan id
	sent    map[string]string // the resume text that the plugin sends, by session
	resumed map[string]string // the resume text that the plugin reported as sent, by session
}

type holder struct {
	instance string
	session  string
	resetsAt *time.Time
	planned  bool
	seen     time.Time
	sent     bool
	text     string
}

// NewResumer makes a Resumer. clock nil is time.Now.
func NewResumer(s Settings, b LimitBook, sw *approve.Switches, ev EventAdder, clock func() time.Time) *Resumer {
	if clock == nil {
		clock = time.Now
	}
	return &Resumer{settings: s, book: b, switches: sw, events: ev, clock: clock,
		holders: map[string]holder{}, sent: map[string]string{}, resumed: map[string]string{}}
}

// limitPayload is the payload of the OpenCode limit hooks.
type limitPayload struct {
	HookEventName string `json:"hook_event_name"`
	SessionID     string `json:"session_id"`
	Instance      string `json:"instance"`
	Directory     string `json:"directory"`
	ResumeID      string `json:"resume_id"`
	OK            bool   `json:"ok"`
	Error         string `json:"error"`
	Prompt        string `json:"prompt"`
}

func decodeLimitPayload(raw json.RawMessage) limitPayload {
	var p limitPayload
	_ = json.Unmarshal(raw, &p)
	return p
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

func cloneLimit(l *session.SessionLimit) *session.SessionLimit {
	if l == nil {
		return nil
	}
	c := *l
	c.ResetsAt = copyTimePtr(l.ResetsAt)
	c.ResumeAt = copyTimePtr(l.ResumeAt)
	return &c
}

func resetsKey(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return strconv.FormatInt(t.Unix(), 10)
}

// planID is the id of one limit plan: the session, the reset time and the resumes in a row.
func planID(sid string, l *session.SessionLimit) string {
	inRow := 0
	var resetsAt *time.Time
	if l != nil {
		inRow, resetsAt = l.InRow, l.ResetsAt
	}
	return fmt.Sprintf("limit:%s:%s:limited:%d", sid, resetsKey(resetsAt), inRow)
}

func (r *Resumer) switchOff(sid string) bool {
	return r.switches != nil && r.switches.Off(sid)
}

// planResume gives the state of the resume plan of a limited session at now.
func (r *Resumer) planResume(sid string, l *session.SessionLimit, now time.Time, switchOn bool) (session.LimitResume, *time.Time) {
	st := r.settings.Get().LimitResume()
	switch {
	case l.ResetsAt == nil:
		return session.LimitUnknownReset, nil
	case !l.ResetsAt.After(now) || l.ResetsAt.After(now.Add(MaxAhead)):
		return session.LimitOutOfRange, nil
	case !st.On || !switchOn:
		return session.LimitOff, nil
	case l.InRow >= st.Cap:
		return session.LimitStopped, nil
	}
	at := l.ResetsAt.Add(time.Duration(st.WaitSec) * time.Second)
	return session.LimitPlanned, &at
}

// OnHook reads the hook events of the limit of a session (hooks.QuestionSink).
func (r *Resumer) OnHook(ev hooks.Event) {
	p := decodeLimitPayload(ev.Payload)
	name := ev.Name
	if name == "" {
		name = p.HookEventName
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	switch name {
	case "StopFailure":
		r.onStopFailure(ev.Session, p, now)
	case "UserPromptSubmit":
		r.onPrompt(ev, p, now)
	case "Stop":
		r.onStop(ev.Session)
	case "LimitResumed":
		r.onResumed(ev.Session, p, now)
	case "SessionEnd":
		r.onSessionEnd(ev.Session, now)
	}
}

func (r *Resumer) onStopFailure(sid string, p limitPayload, now time.Time) {
	s, ok := r.book.Get(sid)
	if !ok || s.State != session.PhaseLimited || s.Limit == nil {
		return
	}
	l := cloneLimit(s.Limit)
	resume, at := r.planResume(sid, l, now, !r.switchOff(sid))
	settings := r.settings.Get().LimitResume()
	r.book.UpdateLimit(sid, func(x *session.SessionLimit) {
		x.Cap = settings.Cap
		x.Resume = resume
		x.ResumeAt = copyTimePtr(at)
	})
	l.Cap = settings.Cap
	l.Resume = resume
	l.ResumeAt = copyTimePtr(at)
	r.dropHolders(sid)
	delete(r.sent, sid)
	delete(r.resumed, sid)
	pid := planID(sid, l)
	h := holder{session: sid, resetsAt: copyTimePtr(l.ResetsAt), planned: resume == session.LimitPlanned, seen: now, instance: p.Instance}
	r.holders[pid] = h
	r.limitedRow(context.Background(), sid, l, now)
}

func (r *Resumer) onPrompt(ev hooks.Event, p limitPayload, now time.Time) {
	sid := ev.Session
	s, ok := r.book.Get(sid)
	if !ok {
		return
	}
	want, sent := r.sent[sid]
	own := ev.Own || (sent && want == strings.TrimSpace(p.Prompt))
	if own {
		text := want
		if text == "" {
			text = strings.TrimSpace(p.Prompt)
		}
		delete(r.sent, sid)
		r.resumed[sid] = text
		r.dropHolders(sid)
		r.book.UpdateLimit(sid, func(l *session.SessionLimit) {
			l.InRow++
			l.Resume = session.LimitSent
			l.ResumeAt = nil
		})
		return
	}
	if s.Limit != nil {
		if s.Limit.Resume == session.LimitPlanned {
			r.canceledRow(context.Background(), sid, "prompt", s.Limit.ResetsAt, now)
		}
		r.book.ClearLimit(sid)
	}
	r.dropSession(sid)
}

func (r *Resumer) onStop(sid string) {
	s, ok := r.book.Get(sid)
	if !ok || s.Limit == nil || s.Limit.Resume != session.LimitSent {
		return
	}
	if s.Reason != session.ReasonTurnEnd {
		return
	}
	r.book.ClearLimit(sid)
	r.dropSession(sid)
}

// onResumed reports the resume of the plugin. A pace session writes no row: the Waker writes pace.woke.
func (r *Resumer) onResumed(sid string, p limitPayload, now time.Time) {
	s, ok := r.book.Get(sid)
	if !ok {
		return
	}
	if p.OK {
		text := r.resumed[sid]
		if text == "" {
			text = r.sent[sid]
		}
		if text == "" {
			text = r.settings.Get().LimitResume().Text
		}
		if s.Limit == nil || s.Limit.Provider != session.LimitProviderPace {
			r.resumedRow(context.Background(), sid, s.Limit, text, now)
		}
		delete(r.sent, sid)
		return
	}
	if s.Limit != nil {
		resetsAt := copyTimePtr(s.Limit.ResetsAt)
		pid := planID(sid, s.Limit)
		r.book.UpdateLimit(sid, func(l *session.SessionLimit) {
			l.Resume = session.LimitFailed
			l.ResumeAt = nil
		})
		if h, ok := r.holders[pid]; ok {
			h.planned, h.sent = false, false
			r.holders[pid] = h
		}
		r.canceledRow(context.Background(), sid, "failed", resetsAt, now)
	}
	delete(r.sent, sid)
	delete(r.resumed, sid)
}

func (r *Resumer) onSessionEnd(sid string, now time.Time) {
	for _, h := range r.holders {
		if h.session == sid && h.planned {
			r.canceledRow(context.Background(), sid, "sessionEnd", h.resetsAt, now)
			break
		}
	}
	r.dropSession(sid)
}

func (r *Resumer) dropHolders(sid string) {
	for pid, h := range r.holders {
		if h.session == sid {
			delete(r.holders, pid)
		}
	}
}

func (r *Resumer) dropSession(sid string) {
	r.dropHolders(sid)
	delete(r.sent, sid)
	delete(r.resumed, sid)
}

// Answer gives the answer of a hook call to the OpenCode plugin (hooks.Answerer).
func (r *Resumer) Answer(ev hooks.Event) session.HookAnswer {
	p := decodeLimitPayload(ev.Payload)
	name := ev.Name
	if name == "" {
		name = p.HookEventName
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	switch name {
	case "StopFailure":
		s, ok := r.book.Get(ev.Session)
		if ok && s.State == session.PhaseLimited && s.Limit != nil {
			return session.HookAnswer{Limited: true}
		}
		return session.HookAnswer{}
	case "LimitResume":
		return r.answerResume(ev.Session, p, now)
	case "LimitPending":
		return r.answerPending(ev.Harness, p, now)
	}
	return session.HookAnswer{}
}

func (r *Resumer) answerResume(sid string, p limitPayload, now time.Time) session.HookAnswer {
	s, ok := r.book.Get(sid)
	if !ok || s.State != session.PhaseLimited || s.Limit == nil {
		return session.HookAnswer{Resume: &session.ResumeOrder{SessionID: p.SessionID, Drop: true}}
	}
	l := s.Limit
	pid := planID(sid, l)
	h, allowed := r.claim(pid, sid, l, p.Instance, now)
	order := &session.ResumeOrder{ID: pid, SessionID: p.SessionID}
	st := r.settings.Get().LimitResume()
	due := l.Resume == session.LimitPlanned && l.ResumeAt != nil && !now.Before(*l.ResumeAt)
	// A park of the pace needs neither the After limit switch nor the Keep going switch, and sends its kept text.
	allowedBySwitch := l.Provider == session.LimitProviderPace || st.On && !r.switchOff(sid)
	if allowed && due && allowedBySwitch && !h.sent {
		text := cmpOr(r.sent[sid], st.Text)
		h.sent, h.text = true, text
		r.holders[pid] = h
		r.sent[sid] = text
		order.Text, order.Go = text, true
	}
	return session.HookAnswer{Resume: order}
}

// claim records the call of a plugin instance on the plan pid. It tells if that instance holds the plan.
func (r *Resumer) claim(pid, sid string, l *session.SessionLimit, instance string, now time.Time) (holder, bool) {
	h, known := r.holders[pid]
	if !known {
		h = holder{session: sid, resetsAt: copyTimePtr(l.ResetsAt), planned: l.Resume == session.LimitPlanned}
	}
	allowed := instance == "" || h.instance == "" || h.instance == instance || staleAfterResume(h, l, now)
	if allowed {
		if instance != "" && h.instance != instance {
			h.instance = instance
		}
		h.seen = now
	}
	h.session = sid
	if l.ResetsAt != nil && h.resetsAt == nil {
		h.resetsAt = copyTimePtr(l.ResetsAt)
	}
	h.planned = l.Resume == session.LimitPlanned
	r.holders[pid] = h
	return h, allowed
}

func staleAfterResume(h holder, l *session.SessionLimit, now time.Time) bool {
	if l.ResumeAt == nil || now.Before(l.ResumeAt.Add(HolderGrace)) {
		return false
	}
	return h.seen.IsZero() || !now.Before(h.seen.Add(HolderGrace))
}

func staleHolder(h holder, now time.Time) bool {
	return h.seen.IsZero() || !now.Before(h.seen.Add(HolderGrace))
}

func sameHarness(a, b string) bool {
	if a == b {
		return true
	}
	oc := func(s string) bool { return s == "opencode" || s == "opencode2" }
	return oc(a) && oc(b)
}

func inDir(cwd, dir string) bool {
	if cwd == "" || dir == "" {
		return false
	}
	if cwd == dir {
		return true
	}
	return strings.HasPrefix(cwd, strings.TrimRight(dir, "/")+"/")
}

func (r *Resumer) answerPending(harness string, p limitPayload, now time.Time) session.HookAnswer {
	var out []string
	for _, s := range r.book.All() {
		if s.State != session.PhaseLimited || s.Limit == nil || !sameHarness(s.Harness, harness) {
			continue
		}
		pid := planID(s.ID, s.Limit)
		h, known := r.holders[pid]
		match := false
		switch {
		case known && h.instance != "" && p.Instance != "" && h.instance == p.Instance:
			h.seen = now
			r.holders[pid] = h
			match = true
		case (!known || h.instance == "" || staleHolder(h, now)) && inDir(s.Cwd, p.Directory):
			match = true
			if p.Instance != "" {
				h.instance, h.session, h.seen = p.Instance, s.ID, now
				h.resetsAt = copyTimePtr(s.Limit.ResetsAt)
				h.planned = s.Limit.Resume == session.LimitPlanned
				r.holders[pid] = h
			}
		}
		if match {
			out = append(out, strings.TrimPrefix(cmpOr(s.HarnessSession, s.ID), "cli:"))
		}
	}
	sort.Strings(out)
	return session.HookAnswer{Sessions: out}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Switched handles the Keep going switch of a session. Off cancels the planned resume. On plans again when the reset is ahead.
func (r *Resumer) Switched(ctx context.Context, sid string, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.book.Get(sid)
	if !ok || s.Limit == nil {
		return
	}
	now := r.clock()
	pid := planID(sid, s.Limit)
	if !on {
		wasPlanned := s.Limit.Resume == session.LimitPlanned
		resetsAt := copyTimePtr(s.Limit.ResetsAt)
		r.book.UpdateLimit(sid, func(l *session.SessionLimit) {
			l.Resume = session.LimitOff
			l.ResumeAt = nil
		})
		if wasPlanned {
			r.canceledRow(ctx, sid, "off", resetsAt, now)
		}
		if h, ok := r.holders[pid]; ok {
			h.planned, h.sent = false, false
			r.holders[pid] = h
		}
		delete(r.sent, sid)
		return
	}
	resume, at := r.planResume(sid, s.Limit, now, true)
	st := r.settings.Get().LimitResume()
	r.book.UpdateLimit(sid, func(l *session.SessionLimit) {
		l.Cap = st.Cap
		l.Resume = resume
		l.ResumeAt = copyTimePtr(at)
	})
	h := r.holders[pid]
	h.session, h.resetsAt, h.planned, h.seen, h.sent = sid, copyTimePtr(s.Limit.ResetsAt), resume == session.LimitPlanned, now, false
	r.holders[pid] = h
}

// FromResume tells if the prompt is the resume text that the daemon sends. It does not consume the mark.
func (r *Resumer) FromResume(sid, prompt string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	want, ok := r.sent[sid]
	return ok && want == strings.TrimSpace(prompt)
}

// ResumeAt plans a resume of a limited session at at. by is "now" or "at".
func (r *Resumer) ResumeAt(ctx context.Context, id string, at time.Time, by string) (session.DaemonSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.book.Get(id)
	if !ok {
		return session.DaemonSession{}, ErrNoSession
	}
	if s.State != session.PhaseLimited || s.Limit == nil {
		return session.DaemonSession{}, ErrNotLimited
	}
	now := r.clock()
	if at.IsZero() {
		at = now
	}
	if at.After(now.Add(MaxAhead)) {
		return session.DaemonSession{}, ErrBadTime
	}
	r.book.UpdateLimit(id, func(l *session.SessionLimit) {
		l.Resume = session.LimitPlanned
		l.ResumeAt = copyTimePtr(&at)
	})
	s2, ok := r.book.Get(id)
	if !ok || s2.Limit == nil {
		return session.DaemonSession{}, ErrNoSession
	}
	oldPID := planID(id, s.Limit)
	pid := planID(id, s2.Limit)
	h := r.holders[oldPID]
	if oldPID != pid {
		delete(r.holders, oldPID)
	}
	h.session, h.resetsAt, h.planned, h.seen, h.sent = id, copyTimePtr(s2.Limit.ResetsAt), true, now, false
	r.holders[pid] = h
	delete(r.sent, id)
	delete(r.resumed, id)
	r.plannedRow(ctx, id, s2.Limit, at, by, now)
	return s2, nil
}

// PlanPace plans the resume of a session that the pace parked: at wake, with the continue prompt that the plugin
// sends. The pace needs neither the After limit switch nor the Keep going switch. It writes no row: the Waker
// writes the pace rows.
func (r *Resumer) PlanPace(id string, wake time.Time, text string) (session.DaemonSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.book.Get(id)
	if !ok {
		return session.DaemonSession{}, ErrNoSession
	}
	if s.State != session.PhaseLimited || s.Limit == nil {
		return session.DaemonSession{}, ErrNotLimited
	}
	now := r.clock()
	if wake.IsZero() {
		wake = now
	}
	if wake.After(now.Add(MaxAhead)) {
		return session.DaemonSession{}, ErrBadTime
	}
	cap := r.settings.Get().LimitResume().Cap
	r.book.UpdateLimit(id, func(l *session.SessionLimit) { l.Resume, l.ResumeAt, l.Cap = session.LimitPlanned, &wake, cap })
	if s, ok = r.book.Get(id); !ok || s.Limit == nil {
		return session.DaemonSession{}, ErrNoSession
	}
	delete(r.resumed, id)
	r.sent[id] = text
	return s, nil
}

// Expect keeps text as the resume text of the session, as the order of the plugin does. The UserPromptSubmit of that
// text is then the resume: onPrompt sets the plan to sent, and onStop clears the limit at the turn end.
func (r *Resumer) Expect(id, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent[id] = text
}

func (r *Resumer) limitedRow(ctx context.Context, sid string, l *session.SessionLimit, now time.Time) {
	if r.events == nil {
		return
	}
	pl := map[string]any{"resume": string(l.Resume), "inRow": l.InRow, "cap": l.Cap}
	if l.Provider != "" {
		pl["provider"] = l.Provider
	}
	if l.Code != "" {
		pl["code"] = l.Code
	}
	if l.ResetsAt != nil {
		pl["resetsAt"] = l.ResetsAt.UTC()
	}
	base := "Usage limit"
	if l.Provider != "" {
		base += " of " + l.Provider
	}
	summary := base
	switch l.Resume {
	case session.LimitPlanned:
		if l.ResumeAt != nil {
			pl["resumeAt"] = l.ResumeAt.UTC()
			summary = fmt.Sprintf("%s, resume planned at %s", base, l.ResumeAt.UTC().Format(time.RFC3339))
		}
	case session.LimitUnknownReset:
		summary = "Usage limit, reset time unknown"
	case session.LimitOutOfRange:
		summary = base + ", reset time out of range"
	case session.LimitOff:
		summary = base + ", auto-resume off"
	case session.LimitStopped:
		summary = fmt.Sprintf("%s, stopped after %d in a row", base, l.Cap)
	}
	payload, _ := json.Marshal(pl)
	id := fmt.Sprintf("limit:%s:%s:limited:%d", sid, resetsKey(l.ResetsAt), l.InRow)
	r.events.AddSession(ctx, sid, event.Draft{ID: id, At: now, Kind: session.KindSessionLimited, ActorType: event.ActorSystem,
		Actor: "auto-resume", Via: "hook", Summary: app.Clip(summary, event.MaxSummary), Payload: payload})
}

func (r *Resumer) resumedRow(ctx context.Context, sid string, l *session.SessionLimit, text string, now time.Time) {
	if r.events == nil {
		return
	}
	inRow, cap := 0, 0
	var resetsAt *time.Time
	if l != nil {
		inRow, cap, resetsAt = l.InRow, l.Cap, l.ResetsAt
	}
	waited := 0
	if resetsAt != nil {
		waited = max(0, int(now.Sub(*resetsAt).Seconds()))
	}
	pl := map[string]any{"inRow": inRow, "waitedSec": waited}
	if resetsAt != nil {
		pl["resetsAt"] = resetsAt.UTC()
	}
	if cap > 0 {
		pl["cap"] = cap
	}
	if text != "" {
		pl["text"] = app.Clip(text, session.MaxKeepGoingReply)
	}
	summary := "Usage limit, resumed"
	if resetsAt != nil {
		summary = fmt.Sprintf("Usage limit, resumed after %d s", waited)
	}
	payload, _ := json.Marshal(pl)
	id := fmt.Sprintf("limit:%s:%s:resumed:%d", sid, resetsKey(resetsAt), inRow)
	r.events.AddSession(ctx, sid, event.Draft{ID: id, At: now, Kind: session.KindSessionResumed, ActorType: event.ActorSystem,
		Actor: "auto-resume", Via: "hook", Summary: summary, Payload: payload})
}

func (r *Resumer) plannedRow(ctx context.Context, sid string, l *session.SessionLimit, at time.Time, by string, now time.Time) {
	if r.events == nil {
		return
	}
	pl := map[string]any{"resumeAt": at.UTC()}
	if by != "" {
		pl["by"] = by
	}
	payload, _ := json.Marshal(pl)
	id := fmt.Sprintf("limit:%s:%s:planned:%d", sid, resetsKey(l.ResetsAt), at.Unix())
	summary := "Resume planned at " + at.UTC().Format(time.RFC3339)
	r.events.AddSession(ctx, sid, event.Draft{ID: id, At: now, Kind: session.KindSessionResumePlanned, ActorType: event.ActorHuman,
		Via: "app", Summary: summary, Payload: payload})
}

func (r *Resumer) canceledRow(ctx context.Context, sid, reason string, resetsAt *time.Time, now time.Time) {
	if r.events == nil {
		return
	}
	pl := map[string]any{"reason": reason}
	if resetsAt != nil {
		pl["resetsAt"] = resetsAt.UTC()
	}
	payload, _ := json.Marshal(pl)
	id := fmt.Sprintf("limit:%s:%s:canceled", sid, resetsKey(resetsAt))
	summary := "Resume canceled"
	switch reason {
	case "prompt":
		summary = "Resume canceled: you sent a prompt"
	case "off":
		summary = "Resume canceled: auto-resume is off"
	case "sessionEnd":
		summary = "Resume canceled: the session ended"
	case "failed":
		summary = "Resume canceled: the resume did not go through"
	}
	r.events.AddSession(ctx, sid, event.Draft{ID: id, At: now, Kind: session.KindSessionResumeCanceled, ActorType: event.ActorSystem,
		Actor: "auto-resume", Via: "daemon", Summary: summary, Payload: payload})
}
