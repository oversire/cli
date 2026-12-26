package aijobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

const (
	statusKind   = "session-status"
	statusKeep   = 200
	statusReads  = 4 // the reads of one refresh that run at one time
	historyChars = 40000

	turnEnd  = "turnEnd"
	idle     = "idle"
	manual   = "manual"
	decision = "decision"
)

// World is what the status job reads.
type World struct {
	Sessions *session.Book
	// Others gives the sessions of the machine that runs the sessions, when that is another machine.
	Others  func() []session.DaemonSession
	History func(ctx context.Context, s session.DaemonSession, b session.HistoryBudget) (session.SessionDigest, error)
	Screen  func(ctx context.Context, s session.DaemonSession) ([]string, error) // the visible lines
	Board   *work.Board
	Links   func(key string) (pr, ci string) // the words of the item
	Rows    func(ctx context.Context, q event.EventQuery) (event.EventPage, error)
}

// The body of an AI output of the kind session-status: where the session of one item stands. The daemon writes it
// (OVERSIRE-1187) and the app shows it. message is the FNV-1a 64 hash, in hex, of the last message of the agent.
// screen and told come only from an app before the daemon job.
//
//contract:store SessionStatus
//contract:raw {"properties":{"screen":{"type":"string"},"told":{"$ref":"#/$defs/Date"}}}
type Record struct {
	ID    string `json:"id" contract:"minLength=1"`
	Key   string `json:"key" contract:"minLength=1"`
	Reply Reply  `json:"reply"`
	// One for each step of needsYou.
	Ticks   []bool    `json:"ticks"`
	At      time.Time `json:"at"`
	Trigger string    `json:"trigger" contract:"enum=turnEnd|idle|manual|decision"`
	ByAI    bool      `json:"byAI"`
	// The daemon writes working, needsInput, done or quiet.
	Phase   string `json:"phase" contract:"optional"`
	Message string `json:"message" contract:"optional"` // the hash of the last message of the agent
	// The screen is the same since then.
	Since time.Time `json:"since" contract:"optional"`
	// What the job read, in words.
	Read         string     `json:"read"`
	Handled      string     `json:"handled" contract:"enum=open|approved|held"`
	SnoozedUntil *time.Time `json:"snoozedUntil,omitempty"`
	// Why the job read the screen only.
	Partial string `json:"partial,omitempty"`
}

// Reads tells that the record is of the last message of the session.
func (r Record) Reads(s session.DaemonSession) bool { return r.Message == messageHash(s.LastMessage) }

// Go-only: Reply is the status that the AI gave.
type Reply struct {
	State    string   `json:"state" contract:"enum=working|done|unfinished|blocked|stuck"`
	Headline string   `json:"headline"`
	Done     []string `json:"done"`
	Next     []string `json:"next"`
	// The steps that only the developer can do.
	NeedsYou  []Step   `json:"needsYou"`
	BlockedBy []string `json:"blockedBy"`
	Nudge     string   `json:"nudge"`
}

// Go-only: Step is a step that only the developer can do.
type Step struct {
	Text string `json:"text" contract:"minLength=1"`
	// manual-check, secret, approval, login, deploy or other.
	Kind string `json:"kind"`
}

// Status writes the status of the session of each item (OVERSIRE-1187): at a turn end, after a decision of a
// person, after the quiet time with the same screen, and on request.
type Status struct {
	o     Options
	w     World
	hooks Hooks

	mu      sync.Mutex
	tried   map[string]string // key → the screen, the message and the last decision of the last call
	reading map[string]bool
	screens map[string]screen // by session id
	write   sync.Mutex
}

type screen struct {
	text                 string
	since, updated, read time.Time
}

func NewStatus(o Options, w World) *Status {
	return &Status{o: o, w: w, tried: map[string]string{}, reading: map[string]bool{}, screens: map[string]screen{}}
}

// Run reads each session that is due, on each change of a session and each minute, until ctx ends.
func (j *Status) Run(ctx context.Context) error {
	changed, cancel := j.w.Sessions.Watch()
	defer cancel()
	t := time.NewTicker(jobTick)
	defer t.Stop()
	var reads sync.WaitGroup
	defer reads.Wait()
	for {
		j.look(ctx, &reads)
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		case <-t.C:
		}
	}
}

// Actions gives status.refresh and the actions of a result.
func (j *Status) Actions() []app.Action {
	return append([]app.Action{{ID: "status.refresh", Title: "Read the status of a session again", Kind: app.ActionChange, Command: "session refresh",
		Help: "Reads the session of each item with AI and writes its status, also while the session works. Give keys or all.",
		Args: []app.ActionArg{{Name: "keys", Type: app.ArgStrings, Help: "The keys of the items."},
			{Name: "all", Type: app.ArgBool, Help: "Read the open session of each item that is not done."}},
		Run: j.refresh}}, j.resultActions()...)
}

func (j *Status) refresh(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Keys []string
		All  bool
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if in.All == (len(in.Keys) > 0) {
		return app.Answer{}, app.NotAllowed("Give the keys of items, or all.")
	}
	all := j.sessions()
	if in.All {
		for _, key := range slices.Sorted(maps.Keys(all)) {
			if j.closed(key, all[key]) == nil {
				in.Keys = append(in.Keys, key)
			}
		}
	}
	// A read that started ends also when the caller does not wait.
	ctx = context.WithoutCancel(ctx)
	records, failed := make([]Record, len(in.Keys)), make([]error, len(in.Keys))
	slots := make(chan struct{}, statusReads)
	var reads sync.WaitGroup
	for i, key := range in.Keys {
		slots <- struct{}{}
		reads.Go(func() {
			records[i], failed[i] = j.now(ctx, strings.ToUpper(key), all)
			<-slots
		})
	}
	reads.Wait()
	records = slices.DeleteFunc(records, func(r Record) bool { return r.ID == "" })
	return app.Answer{Summary: fmt.Sprintf("Read the status of %d sessions.", len(records)), Data: records}, errors.Join(failed...)
}

// Read reads the session of one item for a person, also while it works.
func (j *Status) Read(ctx context.Context, key string) (Record, error) {
	return j.now(ctx, strings.ToUpper(key), j.sessions())
}

func (j *Status) now(ctx context.Context, key string, all map[string]session.DaemonSession) (Record, error) {
	s, ok := all[key]
	switch {
	case !j.on():
		return Record{}, app.NotAllowed("The status needs AI. Set the AI mode and the agent checks in Settings.")
	case !ok:
		return Record{}, app.NotAllowed("%s has no session.", key)
	}
	if err := j.closed(key, s); err != nil {
		return Record{}, err
	}
	if !j.claim(key, "") {
		return Record{}, app.NotAllowed("A read of %s runs now.", key)
	}
	defer j.release(key)
	r, err := j.read(ctx, key, s, manual, nil)
	if err != nil {
		err = fmt.Errorf("%s: %w", key, err)
	}
	return r, err
}

func (j *Status) on() bool {
	set := j.o.Settings.Now()
	return set.Agents.AIMode != "off" && set.AIJobs.AgentChecks
}

// sessions gives the most urgent session of each item.
func (j *Status) sessions() map[string]session.DaemonSession {
	all := j.w.Sessions.All()
	if j.w.Others != nil {
		all = append(all, j.w.Others()...)
	}
	return itemSessions(all)
}

// closed tells why no read of the session can run.
func (j *Status) closed(key string, s session.DaemonSession) error {
	switch s.State {
	case session.PhaseStarting, session.PhaseFailed, session.PhaseLimited:
		return app.NotAllowed("The session of %s is %s.", key, s.State)
	}
	if item, err := j.w.Board.Item(key); err == nil && j.w.Board.Category(item) == source.StatusDone {
		return app.NotAllowed("%s is done.", key)
	}
	return nil
}

func (j *Status) look(ctx context.Context, reads *sync.WaitGroup) {
	if !j.o.Owns() || !j.on() {
		return
	}
	for key, s := range j.sessions() {
		if j.closed(key, s) != nil {
			continue
		}
		trigger, mark, lines := j.due(ctx, key, s)
		if trigger == "" || !j.o.AI.Ready() || !j.claim(key, mark) {
			continue
		}
		reads.Go(func() {
			defer j.release(key)
			if _, err := j.read(ctx, key, s, trigger, lines); err != nil && ctx.Err() == nil {
				j.o.Log.WarnContext(ctx, "ai: status", "key", key, "err", err)
			}
		})
	}
}

// due gives the trigger that holds, or "", with the mark of the try and the screen when due read it.
func (j *Status) due(ctx context.Context, key string, s session.DaemonSession) (trigger, mark string, lines []string) {
	r, raw := j.stored(key)
	have, msg := raw != nil, messageHash(s.LastMessage)
	decisions := j.decisions(ctx, key)
	last := ""
	if len(decisions) > 0 {
		last = decisions[len(decisions)-1].ID
	}
	ended := s.State == session.PhaseDone || s.State == session.PhaseWaiting
	switch {
	case ended && (!have || r.Message != msg):
		return turnEnd, "|" + msg + "|" + last, nil
	case have && last != "" && decisions[len(decisions)-1].At.After(r.At):
		return decision, "|" + msg + "|" + last, nil
	case s.State != session.PhaseWorking:
		return "", "", nil
	}
	seen, lines, ok := j.quiet(ctx, s)
	if !ok {
		return "", "", nil
	}
	mark = seen + "|" + msg + "|" + last
	j.mu.Lock()
	defer j.mu.Unlock()
	// After a restart, the record of this state is the last try.
	if _, ok := j.tried[key]; !ok && have && r.Message == msg && !r.At.Before(s.UpdatedAt) {
		j.tried[key] = mark
	}
	return idle, mark, lines
}

// quiet tells if the screen of a working session did not change for the quiet time. It reads the screen each
// minute, only of a session that sent no hook for that time.
func (j *Status) quiet(ctx context.Context, s session.DaemonSession) (string, []string, bool) {
	wait := time.Duration(j.o.Settings.Now().Agents.QuietMinutes * float64(time.Minute))
	now := j.o.Now()
	j.mu.Lock()
	old, ok := j.screens[s.ID]
	j.mu.Unlock()
	if now.Sub(s.UpdatedAt) < wait || ok && now.Sub(old.read) < jobTick {
		return "", nil, false
	}
	lines, err := j.w.Screen(ctx, s)
	if err != nil {
		j.o.Log.DebugContext(ctx, "ai: status: screen", "session", s.ID, "err", err)
		return "", nil, false
	}
	seen := screen{text: screenText(lines), since: s.UpdatedAt, updated: s.UpdatedAt, read: now}
	first := !ok || !old.updated.Equal(s.UpdatedAt)
	switch {
	case first:
	case old.text == seen.text:
		seen.since = old.since
	default:
		seen.since = now
	}
	j.mu.Lock()
	j.screens[s.ID] = seen
	j.mu.Unlock()
	// The first read cannot tell if the screen changes.
	return seen.text, lines, !first && now.Sub(seen.since) >= wait
}

// claim marks a read of key as running. A mark that had its try gives false. A read of a person has no mark.
func (j *Status) claim(key, mark string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.reading[key] || mark != "" && j.tried[key] == mark {
		return false
	}
	j.reading[key] = true
	if mark != "" {
		j.tried[key] = mark
	}
	return true
}

func (j *Status) release(key string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.reading, key)
}

// stored gives the record of key, also as the bytes of the store. No record gives no bytes.
func (j *Status) stored(key string) (r Record, raw json.RawMessage) {
	if _, ok := j.o.Out.Body(statusKind, key, &raw); ok {
		_ = json.Unmarshal(raw, &r)
	}
	return r, raw
}

// Decided tells that a person answered or reviewed after the record.
func (j *Status) Decided(ctx context.Context, r Record) bool {
	d := j.decisions(ctx, r.Key)
	return len(d) > 0 && d[len(d)-1].At.After(r.At)
}

// Active tells that the job reads the sessions with AI now.
func (j *Status) Active() bool { return j.on() && j.o.AI.Ready() }

// Records gives the kept status of each item.
func (j *Status) Records() []Record {
	bodies, err := j.o.Out.Bodies(statusKind)
	if err != nil {
		j.o.Log.Warn("ai: status: read", "err", err)
	}
	var out []Record
	for _, b := range bodies {
		var r Record
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

// decisions gives the answers and reviews of a person after the last turn of the item, oldest first.
func (j *Status) decisions(ctx context.Context, key string) []event.Record {
	q := event.EventQuery{Item: key, Kinds: []string{session.KindTurnEnded, session.KindTurnInterrupted,
		session.KindQuestionAnswered, review.KindReviewApproved, review.KindReviewUnapproved}}
	var rows []event.Record
	for {
		page, err := j.w.Rows(ctx, q)
		if err != nil {
			j.o.Log.WarnContext(ctx, "ai: status: events", "key", key, "err", err)
			return nil
		}
		rows = append(rows, page.Events...)
		if !page.More {
			break
		}
		q.After = page.Next
	}
	slices.SortStableFunc(rows, func(a, b event.Record) int { return a.At.Compare(b.At) })
	var out []event.Record
	for _, e := range rows {
		switch {
		case e.Kind == session.KindTurnEnded || e.Kind == session.KindTurnInterrupted:
			out = nil
		case e.ActorType == event.ActorHuman:
			out = append(out, e)
		}
	}
	return out
}

// read makes the AI call of one session and writes the record. lines is the screen when the caller read it.
func (j *Status) read(ctx context.Context, key string, s session.DaemonSession, trigger string, lines []string) (Record, error) {
	old, before := j.stored(key)
	msg, now := messageHash(s.LastMessage), j.o.Now()
	seen := j.see(ctx, key, s, lines)
	decisions := j.decisions(ctx, key)
	since := j.quietSince(s)
	phase, state := phaseWords(s.State, trigger, old, msg, decisions)
	pr, ci := j.w.Links(key)
	earlier, last, turns := history(seen.digest)
	input := ai.AIInput{Context: map[string]string{
		"key": key, "title": seen.title, "status": seen.status, "description": clip(seen.body, 8000, ""), "turns": turns,
		"earlier": earlier, "last": last, "screen": tail(seen.screen, 2000), "state": state,
		"idle": strconv.Itoa(int(now.Sub(since) / time.Minute)), "ci": ci, "pr": pr, "previous": old.Reply.Headline,
		"decisions": decisionLines(decisions, now),
	}}
	reply, err := j.askStatus(ctx, key, trigger, ai.AITask{Schema: 1, ID: "status:" + key, Kind: "status", Subject: seen.subject, Input: input})
	if err != nil {
		return Record{}, err
	}
	r := Record{ID: app.RandomHex(8), Key: key, Reply: reply, At: j.o.Now().UTC().Truncate(time.Millisecond), Trigger: trigger,
		ByAI: true, Phase: phase, Message: msg, Since: since.UTC().Truncate(time.Millisecond),
		Read: readText(seen.digest, seen.body != "", seen.live), Handled: "open", Partial: seen.partial}
	// With the AI mode auto, a quiet session with a done result frees its queue slot with no question (OVERSIRE-1296).
	if phase == "quiet" && reply.State == "done" && j.hooks.Release != nil && j.o.Settings.Now().Agents.AIMode == "auto" {
		approved(&r)
		j.hooks.Release(key)
	}
	return j.put(r, before)
}

// sight is what one read sees of a session and of its item.
type sight struct {
	title, body, status string
	subject             *event.SubjectRef
	digest              *session.SessionDigest
	partial             string
	live                bool // the screen is a part of the input
	screen              string
}

// see reads the item, the history and, for a session that works or has no history, the screen.
func (j *Status) see(ctx context.Context, key string, s session.DaemonSession, lines []string) sight {
	v := sight{status: "unknown"}
	if item, err := j.w.Board.Item(key); err == nil {
		v.title, v.body, v.status = item.Item.Title, item.Item.Body, categoryWords[j.w.Board.Category(item)]
		ref := session.ItemSubject(item.Ref())
		v.subject = &ref
	}
	chars := historyChars
	switch d, err := j.w.History(ctx, s, session.HistoryBudget{MaxChars: &chars}); {
	case err == nil:
		v.digest = &d
	case !errors.Is(err, runtime.ErrUnsupported):
		v.partial = "The history read failed: " + err.Error()
	}
	v.live = s.State == session.PhaseWorking || v.digest == nil
	if !v.live {
		return v
	}
	if lines == nil {
		var err error
		if lines, err = j.w.Screen(ctx, s); err != nil {
			j.o.Log.DebugContext(ctx, "ai: status: screen", "session", s.ID, "err", err)
		}
	}
	v.screen = screenText(lines)
	return v
}

// quietSince gives the time of the last change of the session: of its screen when that is newer.
func (j *Status) quietSince(s session.DaemonSession) time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seen, ok := j.screens[s.ID]; ok && seen.updated.Equal(s.UpdatedAt) {
		return seen.since
	}
	return s.UpdatedAt
}

// phaseWords gives the phase of the record and the words of the state for the prompt.
func phaseWords(at session.SessionPhase, trigger string, old Record, msg string, decisions []event.Record) (phase, state string) {
	phase, state = "working", "Working"
	switch {
	case at == session.PhaseWaiting:
		phase, state = "needsInput", "Needs input"
	case at == session.PhaseDone:
		phase, state = "done", "Session done"
	case trigger == idle:
		phase, state = "quiet", "Quiet"
	}
	if phase != "working" && old.Reply.State == "blocked" && old.Message == msg &&
		(len(decisions) == 0 || !decisions[len(decisions)-1].At.After(old.At)) {
		state = "Blocked on you"
	}
	return phase, state
}

// askStatus runs the status task of key, and only on the daemon that has the automatic work.
func (j *Status) askStatus(ctx context.Context, key, trigger string, task ai.AITask) (Reply, error) {
	if !j.o.Owns() {
		return Reply{}, errors.New("This daemon does not run the automatic work now.") //nolint:staticcheck // a person reads the text
	}
	call := j.o.AI.RunAuto
	if trigger == manual {
		call = j.o.AI.Run
	}
	res, err := call(ctx, task)
	if err != nil {
		return Reply{}, err
	}
	reply, ok := parseReply(res.Text, key)
	if !ok {
		return Reply{}, errors.New("The AI reply had no status.") //nolint:staticcheck // a person reads the text
	}
	return reply, nil
}

// put writes r. The record of the store is the source: when a person changed it during the read of the same
// message, it stays.
func (j *Status) put(r Record, before json.RawMessage) (Record, error) {
	j.write.Lock()
	defer j.write.Unlock()
	cur, raw := j.stored(r.Key)
	if cur.Message == r.Message {
		if !bytes.Equal(before, raw) {
			return cur, nil
		}
		r.SnoozedUntil = cur.SnoozedUntil
	}
	// A read of the same steps keeps their ticks.
	r.Ticks = make([]bool, len(r.Reply.NeedsYou))
	for i, step := range r.Reply.NeedsYou {
		if n := slices.Index(cur.Reply.NeedsYou, step); n >= 0 && n < len(cur.Ticks) {
			r.Ticks[i] = cur.Ticks[n]
		}
	}
	return r, j.o.Out.Put(statusKind, r.Key, r.Message, r, statusKeep)
}

// messageHash is the hash of the app: FNV-1a 64 in hex.
func messageHash(s string) string {
	h := fnv.New64a()
	h.Write([]byte(s))
	return strconv.FormatUint(h.Sum64(), 16)
}

var categoryWords = map[source.StatusCategory]string{ //nolint:gochecknoglobals // a fixed table
	source.StatusTodo: "Todo", source.StatusProgress: "In progress",
	source.StatusReview: "In review", source.StatusBlocked: "Blocked", source.StatusDone: "Done"}

func flat(s string) string { return strings.ReplaceAll(s, "\n", " ") }

func tail(s string, n int) string {
	r := []rune(s)
	return string(r[max(0, len(r)-n):])
}

// history gives the earlier turns, the last turns and the count of the prompt status.
func history(d *session.SessionDigest) (earlier, last, turns string) {
	earlier, last, turns = "(none)", "(no history: the screen only)", "0"
	if d == nil {
		return
	}
	first := d.Turns - len(d.Earlier) - len(d.Last)
	var before, full []string
	for i, t := range d.Earlier {
		stopped := ""
		if t.Interrupted {
			stopped = " (stopped)"
		}
		before = append(before, fmt.Sprintf("[turn %d] %s → %s%s", first+i+1, flat(t.Prompt), flat(t.Closing), stopped))
	}
	for _, t := range d.Last {
		stopped := ""
		if t.Interrupted {
			stopped = ", stopped by the developer"
		}
		full = append(full, fmt.Sprintf("USER: %s\nAGENT (%d tool calls%s):\n%s", t.Prompt, t.Tools, stopped, t.Text))
	}
	if len(before) > 0 {
		earlier = strings.Join(before, "\n")
	}
	if len(full) > 0 {
		last = strings.Join(full, "\n\n---\n\n")
	}
	return earlier, last, strconv.Itoa(d.Turns)
}

func decisionLines(decisions []event.Record, now time.Time) string {
	var out []string
	for _, e := range decisions[max(0, len(decisions)-6):] {
		at, layout := e.At.Local(), "Mon 15:04"
		if now.Sub(at) >= 6*24*time.Hour {
			layout = "Mon 2 Jan, 15:04"
		}
		out = append(out, "- "+clip(flat(at.Format(layout)+": "+e.Summary), 300, ""))
	}
	return strings.Join(out, "\n")
}

// readText says what the job read, for example "Read 3 turns and the description".
func readText(d *session.SessionDigest, description, screen bool) string {
	var parts []string
	count := func(n int, word string) {
		if n == 1 {
			parts = append(parts, "1 "+word)
		} else if n > 1 {
			parts = append(parts, strconv.Itoa(n)+" "+word+"s")
		}
	}
	if d != nil {
		count(len(d.Last), "turn")
		count(len(d.Earlier), "closing message")
	}
	if screen {
		parts = append(parts, "the screen")
	}
	if description {
		parts = append(parts, "the description")
	}
	switch n := len(parts); n {
	case 0:
		return "Read nothing"
	case 1:
		return "Read " + parts[0]
	default:
		return "Read " + strings.Join(parts[:n-1], ", ") + " and " + parts[n-1]
	}
}

// spinnerLine matches the spinner and the turn end line of Claude Code. Their timer changes all the time.
var spinnerLine = regexp.MustCompile(`^[✶✻✽✢·*✳] (\S+… ?(\(.*\))?$|\S+ for (\d+h )?(\d+m )?\d+s)`)

// screenText gives the lines of the agent after the last prompt, without the input box of Claude Code.
func screenText(lines []string) string {
	border := func(l string) bool {
		l = strings.TrimSpace(l)
		return strings.HasPrefix(l, "──") && strings.HasSuffix(l, "─")
	}
	// The input box starts at the second border from the bottom.
	var borders []int
	for i := max(0, len(lines)-12); i < len(lines); i++ {
		if border(lines[i]) {
			borders = append(borders, i)
		}
	}
	if n := len(borders); n >= 2 {
		lines = lines[:borders[n-2]]
	}
	var out []string
	for _, l := range lines {
		l = strings.TrimRight(strings.ReplaceAll(l, "\u00a0", " "), " ")
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "❯ "):
			out = nil
		case t == "" || t == "❯" || t == "? for shortcuts" || strings.HasPrefix(t, "⏵⏵") || border(t) || spinnerLine.MatchString(t):
		default:
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// parseReply reads the reply of the prompt status. A reply with no known state gives false.
func parseReply(text, key string) (Reply, bool) {
	raw, ok := ai.Object(text)
	var o map[string]any
	if !ok || json.Unmarshal(raw, &o) != nil {
		return Reply{}, false
	}
	str := func(v any) string { s, _ := v.(string); return s }
	values := func(name string) []any {
		a, _ := o[name].([]any)
		return a
	}
	list := func(name string, n int) []string {
		out := []string{}
		for _, v := range values(name) {
			if s := str(v); s != "" && len(out) < n {
				out = append(out, s)
			}
		}
		return out
	}
	r := Reply{State: strings.ToLower(str(o["state"])), Headline: str(o["headline"]), Done: list("done", 4), Next: list("next", 3),
		NeedsYou: []Step{}, BlockedBy: []string{}, Nudge: str(o["nudge"])}
	if !slices.Contains([]string{"working", "done", "unfinished", "blocked", "stuck"}, r.State) {
		return Reply{}, false
	}
	steps := values("needsYou")
	for _, v := range steps[:min(len(steps), 8)] {
		step := Step{Text: str(v), Kind: "other"}
		if m, ok := v.(map[string]any); ok {
			step = Step{Text: str(m["text"]), Kind: "other"}
			if k, ok := m["kind"].(string); ok {
				step.Kind = k
			}
		}
		if step.Text != "" {
			r.NeedsYou = append(r.NeedsYou, step)
		}
	}
	for _, k := range list("blockedBy", 8) {
		if k = strings.ToUpper(k); k != strings.ToUpper(key) && strings.Contains(k, "-") {
			r.BlockedBy = append(r.BlockedBy, k)
		}
	}
	return r, true
}
