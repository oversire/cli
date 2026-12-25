package groom

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/enhance"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

const (
	keyPrefix = "groom:"
	agent     = "claude"
	// itemsMax is the most items of one run, commentsMax the most comment counts that a start reads.
	itemsMax    = 200
	commentsMax = 30
	bodyMax     = 600
	staleDays   = 14
	// timeout is the most work time of one run. The time that a question waits does not count.
	timeout = time.Hour
	// showTime is the time in which the daemon lists a started session.
	showTime = 3 * time.Minute
	interval = 30 * time.Second
	// historyChars holds a result block of itemsMax lines. The runtime routes give less.
	historyChars = 200_000
	replyMax     = 8000
	orderTTL     = 30 * time.Minute
	keep         = 50
)

var errTooLong = errors.New("The result is too long. Use a smaller scope.")

const noResult = "The agent gave no result."

// Launcher starts, stops and writes to a session on a runtime of this machine (orders.Runner).
type Launcher interface {
	enhance.Launcher
	Send(ctx context.Context, rt string, o runtime.Order, p wire.SendPayload) error
}

// Runtimes gives the runtime of a launch and the runtime of a session (runtime.Registry).
type Runtimes interface {
	Pick(ctx context.Context, id string) (string, error)
	Get(id string) (runtime.Runtime, bool)
}

// Questions gives the open questions (questions.Channel).
type Questions interface{ Open() []wire.DaemonQuestion }

// RunOptions are the parts of Runs. All fields are necessary.
type RunOptions struct {
	Writes    *Groom // groom.show reads the Groom to undo
	Board     *work.Board
	Settings  *settings.Book
	Launch    Launcher
	Runtimes  Runtimes
	Agents    *agents.Catalog // the env of the agent
	Sessions  *sessions.Book
	Questions Questions
	Reviews   *ai.Outputs
	Files     string                             // the folder of POST /v1/files
	Busy      func(context.Context, string) bool // the item has a live session or waits in a lane
	Owns      func() bool                        // this daemon owns the automatic work
	Now       func() time.Time
	Log       *slog.Logger
}

// Runs starts the Groom sessions and saves their reviews.
type Runs struct {
	o      RunOptions
	born   time.Time
	mu     sync.Mutex        // one start or one check at a time
	clocks map[string]*clock // by project store key
}

// clock counts the work time of one turn. It is not on the disk: after a restart, the count starts again.
type clock struct {
	at, since, asked time.Time
	waited           time.Duration
}

func (c *clock) worked(now time.Time) time.Duration {
	d := now.Sub(c.since) - c.waited
	if !c.asked.IsZero() {
		d -= now.Sub(c.asked)
	}
	return d
}

func NewRuns(o RunOptions) *Runs { return &Runs{o: o, born: o.Now(), clocks: map[string]*clock{}} }

// Scope is what a run reads.
type Scope struct {
	IntakeOnly bool
	Label      string // only the backlog items with this label
	StaleDays  int    // 0: no stale check
	Note       string // more text for the prompt
}

// Started is a started run.
type Started struct {
	Session wire.SessionRef `json:"session"`
	Items   int             `json:"items"`
	Skipped []string        `json:"skipped"`
}

// inputLine is one line of the input file. The fields are in the order of their names.
type inputLine struct {
	Areas    []string `json:"areas"`
	Body     string   `json:"body"`
	Comments int      `json:"comments"`
	Created  string   `json:"created,omitempty"`
	Intake   bool     `json:"intake"`
	Key      string   `json:"key"`
	Labels   []string `json:"labels"`
	State    string   `json:"state"`
	Title    string   `json:"title"`
	Updated  string   `json:"updated"`
}

// input is what a start reads.
type input struct {
	lines   []inputLine
	intake  map[string]json.RawMessage
	skipped []string
}

// picked are the items of a scope.
type picked struct {
	pending []provider.IntakeItem
	backlog []provider.Item
	skipped []string // the busy items
	triager provider.IntakeTriager
	numbers map[string]int // of the intake keys, by work item id
}

// Actions gives groom.start, groom.askAgain and groom.show.
func (r *Runs) Actions() []action.Spec {
	project := action.Arg{Name: "project", Type: action.String, Help: "The project identifier, for example OVERSIRE.", Required: true}
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	return []action.Spec{
		{ID: "groom.start", Title: "Groom", Kind: action.Change, Command: "groom start", Run: r.start,
			Help: "Starts an agent that reads the open items of a project and proposes a cleanup. It changes nothing: " +
				"the user selects the lines on the Groom page.",
			Args: []action.Arg{project,
				arg("intakeOnly", action.Bool, "Read the intake only."),
				arg("label", action.String, "Read only the backlog items with this label."),
				arg("staleDays", action.Int, "Check the code for items older than this. 0 stops the check. Default 14."),
				arg("note", action.String, "More text for the prompt.")}},
		{ID: "groom.askAgain", Title: "Ask Groom again", Kind: action.Change, Command: "groom ask-again", Run: r.again,
			Help: "The Groom session of a project checks its lines again and asks about each line that it is not sure about.",
			Args: []action.Arg{project}},
		{ID: "groom.show", Title: "Show Groom", Kind: action.Read, Command: "groom show", Run: r.show,
			Help: "Gives the projects. With a project, it also gives its review, what a run reads and the Groom to undo.",
			Args: []action.Arg{{Name: "project", Type: action.String, Help: project.Help},
				arg("intakeOnly", action.Bool, "Count the intake only."),
				arg("label", action.String, "Count only the backlog items with this label.")}},
	}
}

func (r *Runs) start(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project    string `json:"project"`
		IntakeOnly bool   `json:"intakeOnly"`
		Label      string `json:"label"`
		StaleDays  *int   `json:"staleDays"`
		Note       string `json:"note"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	s := Scope{IntakeOnly: in.IntakeOnly, Label: in.Label, StaleDays: staleDays, Note: in.Note}
	if in.StaleDays != nil {
		s.StaleDays = max(*in.StaleDays, 0)
	}
	// The reads of the tracker can take more than a call waits.
	return r.o.Board.Finish(ctx, "", func(ctx context.Context) (action.Answer, error) {
		out, err := r.Start(provider.WithUser(ctx), in.Project, s)
		if err != nil {
			return action.Answer{}, err
		}
		return action.Answer{Summary: fmt.Sprintf("Groom starts for %s. It reads %d items.", strings.ToUpper(in.Project), out.Items), Data: out}, nil
	})
}

func (r *Runs) again(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if err := r.AskAgain(ctx, in.Project); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "Groom of " + strings.ToUpper(in.Project) + " checks its lines again."}, nil
}

// Start starts the run of a project. It replaces the review of the project.
func (r *Runs) Start(ctx context.Context, project string, s Scope) (Started, error) {
	var none Started
	p, err := r.o.Board.Project(project)
	if err != nil {
		return none, err
	}
	ident := p.Summary.Identifier
	set := r.o.Settings.Now()
	root := settings.Expand(set.Root(p.Summary.Ref, ident))
	if root == "" {
		return none, action.NotAllowed("Choose an Orca workspace for %s first: start any item of the project once.", ident)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := keyPrefix + strings.ToUpper(ident)
	if !enhance.Free(ctx, r.o.Sessions, r.o.Launch, func() runtime.Order { return r.order("stop") }, r.o.Log, key) {
		return none, action.NotAllowed("Groom runs for %s already.", ident)
	}
	in, err := r.read(ctx, p, s)
	if err != nil {
		return none, err
	}
	path, err := r.file(ident, in.lines)
	if err != nil {
		return none, err
	}
	rec := wire.GroomReview{Keys: []string{}, Intake: in.intake, Open: len(in.lines), Scope: "all", Skipped: in.skipped,
		Rounds: 1, At: r.now(), State: wire.GroomRunning}
	words := "the intake and the backlog"
	if s.IntakeOnly {
		rec.Scope, words = "intake", "the intake"
	}
	for _, l := range in.lines {
		rec.Keys = append(rec.Keys, strings.ToUpper(l.Key))
	}
	note := []string{fmt.Sprintf("The file has %d items.", len(in.lines))}
	if len(in.skipped) > 0 {
		note = append(note, "These items are not in the file: they have a live session, wait in the queue, or are in a started state: "+
			strings.Join(in.skipped, ", ")+".")
	}
	if s.StaleDays == 0 {
		note = append(note, "Do not do step 2: the user turned off the stale check.")
	}
	if s.Note != "" {
		note = append(note, s.Note)
	}
	values := map[string]string{"project": ident, "file": path, "scope": words, "staleDays": strconv.Itoa(cmp.Or(s.StaleDays, staleDays))}
	vision, err := r.o.Board.Vision(p.Summary.Ref)
	if err != nil {
		return none, err
	}
	if vision != "" {
		values["vision"] = vision
	}
	prompt := ai.Fill("groom", strings.TrimSpace(set.Agents.GroomPrompt), wire.AIInput{Text: strings.Join(note, " "), Context: values})
	req := wire.LaunchRequest{Repo: root, Agent: agent, InPlace: true, Title: "Groom " + ident, Key: key, Prompt: strings.TrimSpace(prompt)}
	if err := r.o.Agents.Apply(&req, agent, ident, req.Title); err != nil {
		return none, err
	}
	rt, err := r.o.Runtimes.Pick(ctx, "")
	if err != nil {
		return none, err
	}
	// The record goes first: a run with a scope too large does not start.
	store := p.Summary.Ref.StoreKey()
	if err := r.put(store, &rec); err != nil {
		return none, err
	}
	delete(r.clocks, store)
	st, err := r.o.Launch.Launch(ctx, rt, r.order("start"), req)
	if err != nil {
		return none, errors.Join(err, r.o.Reviews.Delete(reviewKind, store))
	}
	return Started{Session: st.Session, Items: len(in.lines), Skipped: in.skipped}, nil
}

// pick selects the pending intake items and the items of the category todo that are not busy.
func (r *Runs) pick(ctx context.Context, p work.Snap, s Scope) (picked, error) {
	ident := p.Summary.Identifier
	out := picked{skipped: []string{}, numbers: map[string]int{}}
	if !s.IntakeOnly {
		for _, i := range p.Items {
			if slices.ContainsFunc(p.Intake, func(n provider.IntakeItem) bool { return n.WorkItemID == i.ID }) {
				continue
			}
			c := r.o.Board.Category(work.Item{Project: p.ProjectSnapshot, Item: i})
			if c == provider.StatusDone || s.Label != "" && !slices.ContainsFunc(i.Labels, func(l string) bool { return strings.EqualFold(l, s.Label) }) {
				continue
			}
			if c != provider.StatusTodo || r.o.Busy(ctx, i.Key) {
				out.skipped = append(out.skipped, i.Key)
				continue
			}
			out.backlog = append(out.backlog, i)
		}
	}
	out.pending = slices.DeleteFunc(slices.Clone(p.Intake), func(i provider.IntakeItem) bool {
		return i.Status != "" && i.Status != provider.IntakePending
	})
	if len(out.pending) > 0 {
		t, err := r.o.Board.Tracker(ctx, p.Summary.Ref.Account)
		if err != nil {
			return out, err
		}
		if out.triager, err = work.Need[provider.IntakeTriager](r.o.Board, t, "intake"); err != nil {
			return out, err
		}
		if out.numbers, err = out.triager.IntakeNumbers(ctx, p.Summary.Ref); err != nil {
			return out, err
		}
	}
	out.pending = slices.DeleteFunc(out.pending, func(i provider.IntakeItem) bool {
		key := fmt.Sprintf("%s-%d", ident, out.numbers[i.WorkItemID])
		if out.numbers[i.WorkItemID] == 0 || !r.o.Busy(ctx, key) {
			return false
		}
		out.skipped = append(out.skipped, key)
		return true
	})
	slices.Sort(out.skipped)
	return out, nil
}

// read gives the input of a run.
func (r *Runs) read(ctx context.Context, p work.Snap, s Scope) (input, error) {
	ident := p.Summary.Identifier
	in := input{intake: map[string]json.RawMessage{}}
	areas, err := r.o.Board.Areas()
	if err != nil {
		return in, err
	}
	t, err := r.o.Board.Tracker(ctx, p.Summary.Ref.Account)
	if err != nil {
		return in, err
	}
	found, err := r.pick(ctx, p, s)
	if err != nil {
		return in, err
	}
	in.skipped = found.skipped
	pending, backlog, triager, numbers := found.pending, found.backlog, found.triager, found.numbers
	if n := len(pending) + len(backlog); n > itemsMax {
		return in, action.NotAllowed("One Groom run holds at most %d items. The scope has %d. Select Intake only or a label to stay under %d items.",
			itemsMax, n, itemsMax)
	}
	if len(pending) > 0 {
		// One listing, else one call for each item.
		details, err := triager.IntakeDetails(ctx, p.Summary.Ref)
		if err != nil {
			r.o.Log.Debug("groom: no intake listing", "project", ident, "err", err)
		}
		for _, i := range pending {
			d, ok := details[i.WorkItemID]
			if !ok {
				if d, err = triager.IntakeDetail(ctx, p.Summary.Ref, i); err != nil {
					r.o.Log.Warn("groom: no intake detail", "item", i.ID, "err", err)
				}
			}
			n := cmp.Or(numbers[i.WorkItemID], d.Sequence)
			if n == 0 {
				continue // an intake item with no number has no key
			}
			key := fmt.Sprintf("%s-%d", ident, n)
			raw, err := json.Marshal(i)
			if err != nil {
				return in, err
			}
			in.intake[strings.ToUpper(key)] = raw
			in.lines = append(in.lines, inputLine{Key: key, Title: i.Name, Body: clip(d.Body), State: "Intake", Labels: d.Labels,
				Areas: areas[strings.ToUpper(key)], Created: stamp(i.CreatedAt), Updated: stamp(i.CreatedAt), Intake: true})
		}
	}
	counts := r.comments(ctx, p, t, backlog)
	for _, i := range backlog {
		n, ok := counts[i.ID]
		if !ok {
			n = i.CommentCount
		}
		state := ""
		if o := slices.IndexFunc(p.StatusOptions, func(o provider.StatusOption) bool { return o.ID == i.StatusOptionID }); o >= 0 {
			state = p.StatusOptions[o].Name
		}
		in.lines = append(in.lines, inputLine{Key: i.Key, Title: i.Title, Body: clip(i.Body), State: state, Labels: i.Labels,
			Areas: areas[strings.ToUpper(i.Key)], Updated: stamp(i.UpdatedAt), Comments: n})
	}
	return in, nil
}

// comments counts the comments of the items with activity that the list does not cover, the newest first.
func (r *Runs) comments(ctx context.Context, p work.Snap, t provider.Tracker, items []provider.Item) map[string]int {
	due := slices.DeleteFunc(slices.Clone(items), func(i provider.Item) bool {
		return i.CommentsAt.IsZero() || !i.CommentsAt.Before(i.ActivityAt)
	})
	slices.SortStableFunc(due, func(a, b provider.Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
	out := map[string]int{}
	for _, i := range due[:min(len(due), commentsMax)] {
		if list, err := t.Comments(ctx, i.Ref(p.Summary.Ref)); err == nil {
			out[i.ID] = len(list)
		}
	}
	return out
}

// clip removes the OverSire block and cuts the text.
func clip(body string) string {
	for _, m := range blocks {
		start := strings.Index(body, m[0])
		if start < 0 {
			continue
		}
		end := len(body)
		if n := strings.Index(body[start+len(m[0]):], m[1]); n >= 0 {
			end = start + len(m[0]) + n + len(m[1])
		}
		body = body[:start] + body[end:]
	}
	text := []rune(strings.TrimSpace(body))
	if len(text) > bodyMax {
		return string(text[:bodyMax]) + "…"
	}
	return string(text)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// file writes the input file into a new folder of the files.
func (r *Runs) file(ident string, lines []inputLine) (string, error) {
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	for _, l := range lines {
		l.Areas, l.Labels = append([]string{}, l.Areas...), append([]string{}, l.Labels...)
		if err := enc.Encode(l); err != nil {
			return "", err
		}
	}
	dir := filepath.Join(r.o.Files, wire.RandomHex(8))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "groom-"+strings.ToLower(ident)+".jsonl")
	return path, os.WriteFile(path, []byte(out.String()), 0o600)
}

// AskAgain starts a new turn in the session of a review. The agent checks its lines and sends a new block.
func (r *Runs) AskAgain(ctx context.Context, project string) error {
	p, err := r.o.Board.Project(project)
	if err != nil {
		return err
	}
	ident, key := p.Summary.Identifier, p.Summary.Ref.StoreKey()
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.review(key)
	switch {
	case !ok:
		return action.NotAllowed("%s has no Groom review.", ident)
	case rec.State == wire.GroomRunning:
		return action.NotAllowed("Groom runs for %s already.", ident)
	}
	s, ok := r.session(ident, rec.At)
	if !ok || r.o.Sessions.Ended(s.ID) {
		return action.NotAllowed("No Groom session of %s runs. Start a new Groom.", ident)
	}
	ref := s.Ref()
	ref.ID = cmp.Or(s.Terminal, s.ID)
	at := r.now()
	err = r.o.Launch.Send(ctx, s.Runtime, r.order("send"), wire.SendPayload{Session: ref,
		Text: "Check your proposals again. Ask me with AskUserQuestion about each line that you are not sure about. " +
			"Then end with a new oversire-result block that holds all lines."})
	if err != nil {
		return err
	}
	rec.Result, rec.Error, rec.Reply = nil, "", ""
	rec.State, rec.At, rec.Rounds = wire.GroomRunning, at, rec.Rounds+1
	delete(r.clocks, key)
	return r.put(key, &rec)
}

// Run follows the runs until ctx ends.
func (r *Runs) Run(ctx context.Context) error {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		r.Check(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// Check looks at each run one time. It saves the review of a run that ends.
func (r *Runs) Check(ctx context.Context) {
	if !r.o.Owns() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	projects, err := r.o.Board.Projects()
	if err != nil {
		r.o.Log.Debug("groom: no projects", "err", err)
		return
	}
	for _, p := range projects {
		key := p.Summary.Ref.StoreKey()
		rec, ok := r.review(key)
		if !ok || rec.State != wire.GroomRunning {
			delete(r.clocks, key)
			continue
		}
		if err := r.follow(ctx, p.Summary.Identifier, key, rec); err != nil {
			r.o.Log.Warn("groom: save the review", "project", p.Summary.Identifier, "err", err)
		}
	}
}

func (r *Runs) review(key string) (wire.GroomReview, bool) {
	var rec wire.GroomReview
	_, ok := r.o.Reviews.Body(reviewKind, key, &rec)
	return rec, ok
}

// session gives the session of the run of a project: the live one, else one that ended in this turn.
func (r *Runs) session(ident string, turn time.Time) (wire.DaemonSession, bool) {
	var ended *wire.DaemonSession
	for _, s := range r.o.Sessions.All() {
		if s.Key != keyPrefix+strings.ToUpper(ident) {
			continue
		}
		if !r.o.Sessions.Ended(s.ID) {
			return s, true
		}
		if ended == nil && !s.UpdatedAt.Before(turn) {
			ended = &s
		}
	}
	if ended != nil {
		return *ended, true
	}
	return wire.DaemonSession{}, false
}

// follow ends the run of rec when its turn ends, the agent stops or the time is over.
func (r *Runs) follow(ctx context.Context, ident, key string, rec wire.GroomReview) error {
	now := r.o.Now()
	c := r.clocks[key]
	if c == nil || !c.at.Equal(rec.At) {
		c = &clock{at: rec.At, since: rec.At}
		if rec.At.Before(r.born.Truncate(time.Second)) {
			c.since = now
		}
		r.clocks[key] = c
	}
	s, ok := r.session(ident, rec.At)
	if !ok {
		// The sources report a session some time after the daemon start and after the launch.
		if now.Sub(rec.At) <= showTime || now.Sub(r.born) <= showTime {
			return nil
		}
		return r.end(key, rec, c, nil, noResult, "")
	}
	asking := s.State == wire.PhaseWaiting || s.Reason == wire.ReasonQuestion || slices.ContainsFunc(r.o.Questions.Open(), func(q wire.DaemonQuestion) bool {
		return q.Session == s.ID || s.Terminal != "" && q.Terminal == s.Terminal
	})
	switch {
	case r.o.Sessions.Ended(s.ID):
		return r.collect(ctx, key, rec, c, s)
	case s.State == wire.PhaseFailed:
		return r.end(key, rec, c, nil, cmp.Or(s.LastMessage, "The session did not start."), "")
	case s.State == wire.PhaseLimited:
		text := "Usage limit"
		if s.Limit != nil && s.Limit.ResetsAt != nil {
			text += " until " + s.Limit.ResetsAt.Local().Format("15:04")
		}
		return r.end(key, rec, c, nil, text, "")
	case asking:
		if c.asked.IsZero() {
			c.asked = now
		}
		return nil
	}
	if !c.asked.IsZero() {
		c.waited, c.asked = c.waited+now.Sub(c.asked), time.Time{}
	}
	// A done state from before the turn is the old result. An Orca session is done before its first prompt, and
	// between two tool calls for a short time.
	if s.State == wire.PhaseDone && !s.StateSince.Before(rec.At) &&
		(s.Runtime == wire.RuntimeOversire || s.Prompt != "" && now.Sub(s.StateSince) >= runbook.EndWait) {
		return r.collect(ctx, key, rec, c, s)
	}
	if rec.Worked+c.worked(now).Seconds() > timeout.Seconds() {
		return r.end(key, rec, c, nil, "No result after 60 minutes of work. Open the session to look.", "")
	}
	return nil
}

// collect reads the result of the last turn. The last message of the session list is clipped.
func (r *Runs) collect(ctx context.Context, key string, rec wire.GroomReview, c *clock, s wire.DaemonSession) error {
	text := ""
	if rt, ok := r.o.Runtimes.Get(s.Runtime); ok {
		ref := s.Ref()
		ref.ID = cmp.Or(s.Terminal, s.ID)
		d, err := rt.History(ctx, ref, wire.NewHistoryBudget(0, 1, historyChars))
		if err != nil {
			r.o.Log.Warn("groom: read the session", "session", s.ID, "err", err)
		} else if len(d.Last) > 0 {
			text = d.Last[len(d.Last)-1].Text
		}
	}
	for _, t := range []string{text, s.LastMessage} {
		if result, ok := parseResult(t); ok {
			return r.end(key, rec, c, &result, "", "")
		}
	}
	return r.end(key, rec, c, nil, noResult, cmp.Or(text, s.LastMessage))
}

// end saves the result or the failure of a run.
func (r *Runs) end(key string, rec wire.GroomReview, c *clock, result *wire.GroomResult, failure, reply string) error {
	// The read of a session takes time: the user can discard the run, and the home can move.
	if cur, ok := r.review(key); !ok || !cur.At.Equal(rec.At) || cur.State != wire.GroomRunning || !r.o.Owns() {
		return nil
	}
	now := r.o.Now()
	rec.Worked += c.worked(now).Seconds()
	rec.At, rec.Result, rec.State = r.now(), result, ""
	delete(r.clocks, key)
	if result != nil {
		err := r.put(key, &rec)
		if !errors.Is(err, errTooLong) {
			return err
		}
		rec.Result, failure = nil, err.Error()
	}
	rec.State, rec.Error, rec.Reply = wire.GroomFailed, failure, wire.Clip(reply, replyMax)
	return r.put(key, &rec)
}

// put writes the review. A record that is too long loses its optional parts, one group at a time.
func (r *Runs) put(key string, rec *wire.GroomReview) error {
	cuts := []func(){
		func() {
			rec.Reply = ""
			if rec.Result != nil {
				for n := range rec.Result.Proposals {
					rec.Result.Proposals[n].Evidence = nil
				}
			}
		},
		func() {
			for k, raw := range rec.Intake {
				var i map[string]any
				if json.Unmarshal(raw, &i) != nil {
					continue
				}
				delete(i, "author")
				delete(i, "source")
				rec.Intake[k], _ = json.Marshal(i) // a decoded value
			}
		},
	}
	for {
		err := r.o.Reviews.Put(reviewKind, key, "", rec, keep)
		var invalid *store.InvalidError
		if !errors.As(err, &invalid) {
			return err
		}
		if len(cuts) == 0 {
			return errTooLong
		}
		cuts[0]()
		cuts = cuts[1:]
	}
}

// now is the time of a record. The app keeps it to the second.
func (r *Runs) now() time.Time { return r.o.Now().UTC().Truncate(time.Second) }

func (r *Runs) order(kind string) runtime.Order {
	return runtime.Order{ID: "groom-" + kind + "-" + wire.RandomHex(8), ExpiresAt: r.o.Now().Add(orderTTL)}
}
