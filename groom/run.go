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

	"github.com/oversire/cli/enhance"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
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
	timeout  = time.Hour
	interval = 30 * time.Second
	replyMax = 8000
	orderTTL = 30 * time.Minute
	keep     = 50
)

var errTooLong = errors.New("The result is too long. Use a smaller scope.") //nolint:staticcheck // a person reads the text

const noResult = "The agent gave no result."

// Launcher starts, stops and writes to a session on a runtime of this machine (orders.Runner).
type Launcher interface {
	enhance.Launcher
	Send(ctx context.Context, rt string, o runtime.Order, p session.SendPayload) error
}

// RunOptions are the parts of Runs. All fields are necessary.
type RunOptions struct {
	Writes    *Groom // groom.show reads the Groom to undo
	Board     *work.Board
	Settings  *settings.Book
	Launch    Launcher
	Runtimes  enhance.Runtimes
	Agents    *agents.Catalog // the env of the agent
	Sessions  *session.Book
	Questions enhance.Questions
	Reviews   *ai.Outputs
	Files     string                             // the folder of POST /v1/files
	Busy      func(context.Context, string) bool // the item has a live session or waits in a lane
	Owns      func() bool                        // this daemon owns the automatic work
	Now       func() time.Time
	Log       *slog.Logger
}

// Runs starts the Groom sessions and saves their reviews.
type Runs struct {
	o     RunOptions
	turns *enhance.Turns
	mu    sync.Mutex // one start or one check at a time
}

func NewRuns(o RunOptions) *Runs {
	return &Runs{o: o, turns: enhance.NewTurns(o.Sessions, o.Questions, o.Runtimes, o.Now, o.Log)}
}

// Scope is what a run reads.
type Scope struct {
	IntakeOnly bool
	Label      string // only the backlog items with this label
	StaleDays  int    // 0: no stale check
	Note       string // more text for the prompt
}

// Started is a started run.
type Started struct {
	Session session.SessionRef `json:"session"`
	Items   int                `json:"items"`
	Skipped []string           `json:"skipped"`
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
	pending []source.IntakeItem
	backlog []source.Item
	skipped []string // the busy items
	triager source.IntakeTriager
	numbers map[string]int // of the intake keys, by work item id
}

// Actions gives groom.start, groom.askAgain and groom.show.
func (r *Runs) Actions() []app.Action {
	project := app.ActionArg{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE.", Required: true}
	arg := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help}
	}
	return []app.Action{
		{ID: "groom.start", Title: "Groom", Kind: app.ActionChange, Command: "groom start", Run: r.start,
			Help: "Starts an agent that reads the open items of a project and proposes a cleanup. It changes nothing: " +
				"the user selects the lines on the Groom page.",
			Args: []app.ActionArg{project,
				arg("intakeOnly", app.ArgBool, "Read the intake only."),
				arg("label", app.ArgString, "Read only the backlog items with this label."),
				arg("staleDays", app.ArgInt, "Check the code for items older than this. 0 stops the check. Default 14."),
				arg("note", app.ArgString, "More text for the prompt.")}},
		{ID: "groom.askAgain", Title: "Ask Groom again", Kind: app.ActionChange, Command: "groom ask-again", Run: r.again,
			Help: "The Groom session of a project checks its lines again and asks about each line that it is not sure about.",
			Args: []app.ActionArg{project}},
		{ID: "groom.show", Title: "Show Groom", Kind: app.ActionRead, Command: "groom show", Run: r.show,
			Help: "Gives the projects. With a project, it also gives its review, what a run reads and the Groom to undo.",
			Args: []app.ActionArg{{Name: "project", Type: app.ArgString, Help: project.Help},
				arg("intakeOnly", app.ArgBool, "Count the intake only."),
				arg("label", app.ArgString, "Count only the backlog items with this label.")}},
	}
}

func (r *Runs) start(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project    string `json:"project"`
		IntakeOnly bool   `json:"intakeOnly"`
		Label      string `json:"label"`
		StaleDays  *int   `json:"staleDays"`
		Note       string `json:"note"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s := Scope{IntakeOnly: in.IntakeOnly, Label: in.Label, StaleDays: staleDays, Note: in.Note}
	if in.StaleDays != nil {
		s.StaleDays = max(*in.StaleDays, 0)
	}
	// The reads of the tracker can take more than a call waits.
	return r.o.Board.Finish(ctx, "", func(ctx context.Context) (app.Answer, error) {
		out, err := r.Start(vendors.WithUser(ctx), in.Project, s)
		if err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: fmt.Sprintf("Groom starts for %s. It reads %d items.", strings.ToUpper(in.Project), out.Items), Data: out}, nil
	})
}

func (r *Runs) again(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	if err := r.AskAgain(ctx, in.Project); err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: "Groom of " + strings.ToUpper(in.Project) + " checks its lines again."}, nil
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
	root := settings.Expand(set.Root(p.Summary.Ref.SettingsProject(ident)))
	if root == "" {
		return none, app.NotAllowed("Choose an Orca workspace for %s first: start any item of the project once.", ident)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := startKey(ident)
	if !enhance.Free(ctx, r.o.Sessions, r.o.Launch, func() runtime.Order { return r.order("stop") }, r.o.Log, key) {
		return none, app.NotAllowed("Groom runs for %s already.", ident)
	}
	in, err := r.read(ctx, p, s)
	if err != nil {
		return none, err
	}
	path, err := r.file(ident, in.lines)
	if err != nil {
		return none, err
	}
	rec := r.running(s, in)
	prompt, err := r.prompt(p, s, set.Agents.GroomPrompt, path, in)
	if err != nil {
		return none, err
	}
	req := session.LaunchRequest{Repo: root, Agent: agent, InPlace: true, Title: "Groom " + ident, Key: key, Prompt: prompt}
	vals, err := r.o.Agents.Prepare(agent, ident, req.Title)
	if err != nil {
		return none, err
	}
	req.Env, req.EnvSecrets, req.DefinedAccount, req.Mode = vals.Env, vals.Secrets, vals.Account, vals.Mode
	rt, err := r.o.Runtimes.Pick(ctx, "")
	if err != nil {
		return none, err
	}
	// The record goes first: a run with a scope too large does not start.
	store := p.Summary.Ref.StoreKey()
	if err := r.put(store, &rec); err != nil {
		return none, err
	}
	st, err := r.o.Launch.Launch(ctx, rt, r.order("start"), req)
	if err != nil {
		return none, errors.Join(err, r.o.Reviews.Delete(reviewKind, store))
	}
	return Started{Session: st.Session, Items: len(in.lines), Skipped: in.skipped}, nil
}

// running is the record of a run that starts now.
func (r *Runs) running(s Scope, in input) wire.GroomReview {
	rec := wire.GroomReview{Keys: []string{}, Intake: in.intake, Open: len(in.lines), Scope: "all", Skipped: in.skipped,
		Rounds: 1, At: r.now(), State: wire.GroomRunning}
	if s.IntakeOnly {
		rec.Scope = "intake"
	}
	for _, l := range in.lines {
		rec.Keys = append(rec.Keys, strings.ToUpper(l.Key))
	}
	return rec
}

// prompt fills the Groom template for the input file.
func (r *Runs) prompt(p work.Snap, s Scope, template, path string, in input) (string, error) {
	ident := p.Summary.Identifier
	words := "the intake and the backlog"
	if s.IntakeOnly {
		words = "the intake"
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
		return "", err
	}
	if vision != "" {
		values["vision"] = vision
	}
	return strings.TrimSpace(ai.Fill("groom", strings.TrimSpace(template), ai.AIInput{Text: strings.Join(note, " "), Context: values})), nil
}

// pick selects the pending intake items and the items of the category todo that are not busy.
func (r *Runs) pick(ctx context.Context, p work.Snap, s Scope) (picked, error) {
	ident := p.Summary.Identifier
	out := picked{skipped: []string{}, numbers: map[string]int{}}
	if !s.IntakeOnly {
		r.pickBacklog(ctx, p, s.Label, &out)
	}
	out.pending = slices.DeleteFunc(slices.Clone(p.Intake), func(i source.IntakeItem) bool {
		return i.Status != "" && i.Status != source.IntakePending
	})
	if len(out.pending) > 0 {
		t, err := r.o.Board.Tracker(ctx, p.Summary.Ref.Account)
		if err != nil {
			return out, err
		}
		if out.triager, err = work.Need[source.IntakeTriager](r.o.Board, t, "intake"); err != nil {
			return out, err
		}
		if out.numbers, err = out.triager.IntakeNumbers(ctx, p.Summary.Ref); err != nil {
			return out, err
		}
	}
	out.pending = slices.DeleteFunc(out.pending, func(i source.IntakeItem) bool {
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

// pickBacklog selects the items of the category todo that have the label and are not busy.
func (r *Runs) pickBacklog(ctx context.Context, p work.Snap, label string, out *picked) {
	for _, i := range p.Items {
		if slices.ContainsFunc(p.Intake, func(n source.IntakeItem) bool { return n.WorkItemID == i.ID }) {
			continue
		}
		c := r.o.Board.Category(work.Item{Project: p.ProjectSnapshot, Item: i})
		if c == source.StatusDone || label != "" && !slices.ContainsFunc(i.Labels, func(l string) bool { return strings.EqualFold(l, label) }) {
			continue
		}
		if c != source.StatusTodo || r.o.Busy(ctx, i.Key) {
			out.skipped = append(out.skipped, i.Key)
			continue
		}
		out.backlog = append(out.backlog, i)
	}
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
		return in, app.NotAllowed("One Groom run holds at most %d items. The scope has %d. Select Intake only or a label to stay under %d items.",
			itemsMax, n, itemsMax)
	}
	if len(pending) > 0 {
		// One listing, else one call for each item.
		details, err := triager.IntakeDetails(ctx, p.Summary.Ref)
		if err != nil {
			r.o.Log.Debug("groom: no intake listing", "project", ident, "err", err) //nolint:sloglint // the line stays as it was
		}
		for _, i := range pending {
			d, ok := details[i.WorkItemID]
			if !ok {
				if d, err = triager.IntakeDetail(ctx, p.Summary.Ref, i); err != nil {
					r.o.Log.Warn("groom: no intake detail", "item", i.ID, "err", err) //nolint:sloglint // the line stays as it was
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
		if o := slices.IndexFunc(p.StatusOptions, func(o source.StatusOption) bool { return o.ID == i.StatusOptionID }); o >= 0 {
			state = p.StatusOptions[o].Name
		}
		in.lines = append(in.lines, inputLine{Key: i.Key, Title: i.Title, Body: clip(i.Body), State: state, Labels: i.Labels,
			Areas: areas[strings.ToUpper(i.Key)], Updated: stamp(i.UpdatedAt), Comments: n})
	}
	return in, nil
}

// comments counts the comments of the items with activity that the list does not cover, the newest first.
func (r *Runs) comments(ctx context.Context, p work.Snap, t source.Tracker, items []source.Item) map[string]int {
	due := slices.DeleteFunc(slices.Clone(items), func(i source.Item) bool {
		return i.CommentsAt.IsZero() || !i.CommentsAt.Before(i.ActivityAt)
	})
	slices.SortStableFunc(due, func(a, b source.Item) int { return b.ActivityAt.Compare(a.ActivityAt) })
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
	for _, m := range blocks() {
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
	dir := filepath.Join(r.o.Files, app.RandomHex(8))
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
		return app.NotAllowed("%s has no Groom review.", ident)
	case rec.State == wire.GroomRunning:
		return app.NotAllowed("Groom runs for %s already.", ident)
	}
	s, ok := r.turns.Session(startKey(ident), rec.At)
	if !ok || r.o.Sessions.Ended(s.ID) {
		return app.NotAllowed("No Groom session of %s runs. Start a new Groom.", ident)
	}
	ref := s.Ref()
	ref.ID = cmp.Or(s.Terminal, s.ID)
	at := r.now()
	err = r.o.Launch.Send(ctx, s.Runtime, r.order("send"), session.SendPayload{Session: ref,
		Text: "Check your proposals again. Ask me with AskUserQuestion about each line that you are not sure about. " +
			"Then end with a new oversire-result block that holds all lines."})
	if err != nil {
		return err
	}
	rec.Result, rec.Error, rec.Reply = nil, "", ""
	rec.State, rec.At, rec.Rounds = wire.GroomRunning, at, rec.Rounds+1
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
		r.o.Log.Debug("groom: no projects", "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	for _, p := range projects {
		key := p.Summary.Ref.StoreKey()
		rec, ok := r.review(key)
		if !ok || rec.State != wire.GroomRunning {
			continue
		}
		if err := r.follow(ctx, p.Summary.Identifier, key, rec); err != nil {
			r.o.Log.Warn("groom: save the review", "project", p.Summary.Identifier, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
}

func (r *Runs) review(key string) (wire.GroomReview, bool) {
	var rec wire.GroomReview
	_, ok := r.o.Reviews.Body(reviewKind, key, &rec)
	return rec, ok
}

func startKey(ident string) string { return keyPrefix + strings.ToUpper(ident) }

// follow ends the run of rec when its turn ends.
func (r *Runs) follow(ctx context.Context, ident, key string, rec wire.GroomReview) error {
	turn, done := r.turns.Ended(ctx, startKey(ident), rec.At, time.Duration(rec.Worked*float64(time.Second)), timeout)
	if !done {
		return nil
	}
	rec.Worked += turn.Worked.Seconds()
	if turn.Failure != "" {
		return r.end(key, rec, nil, turn.Failure, "")
	}
	for _, t := range []string{turn.Text, turn.Last} {
		if result, ok := parseResult(t); ok {
			return r.end(key, rec, &result, "", "")
		}
	}
	return r.end(key, rec, nil, noResult, cmp.Or(turn.Text, turn.Last))
}

// end saves the result or the failure of a run.
func (r *Runs) end(key string, rec wire.GroomReview, result *wire.GroomResult, failure, reply string) error {
	// The read of a session takes time: the user can discard the run, and the home can move.
	if cur, ok := r.review(key); !ok || !cur.At.Equal(rec.At) || cur.State != wire.GroomRunning || !r.o.Owns() {
		return nil
	}
	rec.At, rec.Result, rec.State = r.now(), result, ""
	if result != nil {
		err := r.put(key, &rec)
		if !errors.Is(err, errTooLong) {
			return err
		}
		rec.Result, failure = nil, err.Error()
	}
	rec.State, rec.Error, rec.Reply = wire.GroomFailed, failure, app.Clip(reply, replyMax)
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
		var invalid *fleet.InvalidError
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
	return runtime.Order{ID: "groom-" + kind + "-" + app.RandomHex(8), ExpiresAt: r.o.Now().Add(orderTTL)}
}
