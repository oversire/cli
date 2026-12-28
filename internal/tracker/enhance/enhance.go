// Package enhance starts the agent sessions that write a better text for an intake item or an item (OVERSIRE-1287).
package enhance

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

const (
	keyPrefix = "enhance:"
	harness   = "claude"
	// The automatic start takes a vague item of the last day, with at most autoMax sessions at a time.
	autoMax    = 2
	autoAge    = 24 * time.Hour
	vagueWords = 25
	bodyMax    = 6000
	orderTTL   = 30 * time.Minute
)

// The document of the automatic start in core.db. Its id is the name of the old file.
const memoryKind, memoryID = "tracker.enhance", "enhance"

// Launcher starts and stops a session on a runtime of this machine (orders.Runner).
type Launcher interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r session.LaunchRequest) (runtime.Started, error)
	Stop(ctx context.Context, rt string, o runtime.Order, s session.SessionRef) error
}

// Options are the parts of Enhance. All fields are necessary.
type Options struct {
	Board     *work.Board
	Settings  *settings.Book
	Launch    Launcher
	Runtimes  Runtimes
	Agents    *agents.Catalog // the env of the agent
	Sessions  *session.Book
	Questions Questions
	Relations *work.Relations
	Actions   Runner // the writes of Apply
	Reviews   *ai.Outputs
	Owns      func() bool     // this daemon owns the automatic work
	Polled    <-chan struct{} // a signal after each poll
	DB        *store.DB       // core.db
	Now       func() time.Time
	Log       *slog.Logger
}

// Enhance starts the sessions, on request and for each new vague intake item, keeps their results and writes them.
type Enhance struct {
	o        Options
	turns    *Turns
	docs     *store.Docs
	mu       sync.Mutex // one read and write of the memory at a time
	applying sync.Mutex // one Apply at a time
}

func New(o Options) *Enhance {
	return &Enhance{o: o, turns: NewTurns(o.Sessions, o.Questions, o.Runtimes, o.Now, o.Log), docs: o.DB.Docs(memoryKind)}
}

// MoveState copies <data>/enhance.json into core.db, one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	err := db.Docs(memoryKind).Copy(ctx, data, "enhance.json", nil)
	// A file that does not read is an empty memory. It does not stop the start.
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		slog.WarnContext(ctx, "enhance: copy of the old file", "err", err)
		return nil
	}
	return err
}

// Session is a started session.
type Session struct {
	Key     string             `json:"key"` // the start key
	Session session.SessionRef `json:"session"`
	PaneKey string             `json:"paneKey,omitempty"`
}

// subject is what a session enhances.
type subject struct {
	key              string // of the item; the project identifier for an intake item with no number
	id               string // the part of the start key
	kind             string
	title, url, body string
	intake           *source.IntakeItem // nil for an item
}

// Start starts the session of an intake item (id or key) or of an item (key). With no project, the key gives it.
func (e *Enhance) Start(ctx context.Context, project, item string) (Session, error) {
	if project == "" {
		key, err := session.NormalKey(item)
		if err != nil {
			return Session{}, app.NotAllowed("Give the project of the intake item %s.", item)
		}
		project, _, _ = strings.Cut(key, "-")
	}
	p, err := e.o.Board.Project(project)
	if err != nil {
		return Session{}, err
	}
	s, err := e.find(ctx, p, item)
	if err != nil {
		return Session{}, err
	}
	// The automatic start does not start the item a second time.
	if s.intake != nil {
		if err := e.tried(ctx, *s.intake); err != nil {
			e.o.Log.Warn("enhance: mark the item", "item", s.key, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
	return e.launch(ctx, p, s)
}

// StartAll starts one session for each pending intake item of the project. It gives the count of the sessions.
func (e *Enhance) StartAll(ctx context.Context, project string) (int, error) {
	p, err := e.o.Board.Project(project)
	if err != nil {
		return 0, err
	}
	if p.Intake == nil {
		return 0, app.NotAllowed("%s has no intake.", p.Summary.Identifier)
	}
	errs := make([]error, len(p.Intake))
	var wg sync.WaitGroup
	for n, i := range p.Intake {
		wg.Go(func() { _, errs[n] = e.Start(ctx, p.Summary.Identifier, i.ID) })
	}
	wg.Wait()
	started := 0
	for _, err := range errs {
		if err == nil {
			started++
		} else {
			e.o.Log.Warn("enhance: start", "project", p.Summary.Identifier, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
	if started == 0 && len(errs) > 0 {
		return 0, errs[0]
	}
	return started, nil
}

// Run starts Enhance for the new vague intake items, at its start and after each poll. It ends with ctx, or when
// Options.Polled closes.
func (e *Enhance) Run(ctx context.Context) error {
	for {
		if err := e.auto(ctx); err != nil && ctx.Err() == nil {
			e.o.Log.Warn("enhance: automatic start", "err", err) //nolint:sloglint // the line stays as it was
		}
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-e.o.Polled:
			if !ok {
				return nil
			}
		}
	}
}

// Actions gives enhance.start, enhance.show, enhance.apply and intake.triageAll.
func (e *Enhance) Actions() []app.Action {
	project := app.ActionArg{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE."}
	required := project
	required.Required = true
	target := app.ActionArg{Name: "target", Type: app.ArgString, Required: true, Help: "An item key or an intake item id."}
	return []app.Action{
		{ID: "enhance.start", Title: "Enhance", Kind: app.ActionChange, Command: "intake enhance",
			Help: "Starts an agent that writes a better description for an intake item or an item. The agent changes no file " +
				"and no tracker data. It refuses while a session of the item works or waits.",
			Args: []app.ActionArg{project, {Name: "item", Type: app.ArgString, Required: true,
				Help: "The id or the key of an intake item, or the key of an item. An id needs the project."}},
			Run: e.runStart},
		{ID: "enhance.show", Title: "Show Enhance", Kind: app.ActionRead, Command: "intake enhance",
			Help: "Gives the result of the Enhance of an item and the changes that enhance.apply can write.",
			Args: []app.ActionArg{target}, Run: e.show},
		{ID: "enhance.apply", Title: "Apply Enhance", Kind: app.ActionChange, Command: "intake apply", HumanOnly: true,
			Help: "Writes the result of an Enhance to the tracker. With nothing to write and no accept, it discards the result.",
			Args: []app.ActionArg{target,
				{Name: "skip", Type: app.ArgStrings, Help: "The ids of the changes of enhance.show that stay out."},
				{Name: "accept", Type: app.ArgBool, Help: "True also accepts an intake item."},
				{Name: "queue", Type: app.ArgBool, Help: "True accepts an intake item and sets the start label."}},
			Run: e.apply},
		{ID: "intake.triageAll", Title: "Triage all with AI", Kind: app.ActionChange, Command: "intake triage-all",
			Help: "Starts an Enhance session for each pending intake item of a project.",
			Args: []app.ActionArg{required}, Run: e.runAll},
	}
}

func (e *Enhance) runStart(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
		Item    string `json:"item"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	s, err := e.Start(ctx, in.Project, in.Item)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: "Enhance starts for " + in.Item + ".", Data: s}, nil
}

func (e *Enhance) runAll(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	n, err := e.StartAll(ctx, in.Project)
	switch {
	case err != nil:
		return app.Answer{}, err
	case n == 0:
		return app.Answer{Summary: "The intake of " + strings.ToUpper(in.Project) + " is empty."}, nil
	case n == 1:
		return app.Answer{Summary: "Enhance starts for 1 intake item."}, nil
	}
	return app.Answer{Summary: fmt.Sprintf("Enhance starts for %d intake items.", n)}, nil
}

// find reads the text of an intake item of the project, else of a loaded item.
func (e *Enhance) find(ctx context.Context, p work.Snap, item string) (subject, error) {
	hit, err := e.o.Board.FindIntake(ctx, p, item)
	if err != nil {
		it, missing := e.o.Board.Item(item)
		switch {
		case missing == nil && it.Project.Summary.Ref == p.Summary.Ref:
			i := it.Item
			return subject{key: i.Key, id: i.Key, kind: "a tracker item", title: i.Title, url: i.URL, body: i.Body}, nil
		case errors.Is(err, vendors.ErrNotFound):
			return subject{}, app.NotAllowed("OverSire has no item %s in %s.", item, p.Summary.Identifier)
		}
		return subject{}, err
	}
	d, url, err := e.o.Board.IntakeText(ctx, p, hit.Item)
	if err != nil {
		return subject{}, err
	}
	s := subject{key: hit.Key, id: hit.Key, kind: "a new intake item", title: hit.Item.Name, url: url, body: d.Body, intake: &hit.Item}
	if s.key == "" && d.Sequence > 0 {
		s.key = fmt.Sprintf("%s-%d", p.Summary.Identifier, d.Sequence)
		s.id = s.key
	}
	if s.key == "" {
		s.key, s.id = p.Summary.Identifier, hit.Item.ID
	}
	return s, nil
}

// launch starts the session of s in the workspace folder of the project.
func (e *Enhance) launch(ctx context.Context, p work.Snap, s subject) (Session, error) {
	set := e.o.Settings.Now()
	root := settings.Expand(set.Root(p.Summary.Ref.SettingsProject(p.Summary.Identifier)))
	if root == "" {
		return Session{}, app.NotAllowed("Choose an Orca workspace for %s first: start any item of the project once.", p.Summary.Identifier)
	}
	key := keyPrefix + s.id
	if !Free(ctx, e.o.Sessions, e.o.Launch, func() runtime.Order { return e.order("stop") }, e.o.Log, key) {
		return Session{}, app.NotAllowed("Enhance runs for %s already.", s.key)
	}
	rt, err := e.o.Runtimes.Pick(ctx, "")
	if err != nil {
		return Session{}, err
	}
	dir := root
	if set.Agents.IntakeScratch {
		dir = filepath.Join(root, ".wt", "enhance-"+strings.ToLower(s.key))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Session{}, err
		}
	}
	vision, err := e.o.Board.Vision(p.Summary.Ref)
	if err != nil {
		return Session{}, err
	}
	req := session.LaunchRequest{Repo: dir, Agent: harness, InPlace: true, Title: "Enhance " + s.key, Key: key,
		Prompt: s.prompt(set.Agents.IntakePrompt, vision)}
	vals, err := e.o.Agents.Prepare(harness, s.key, s.title)
	if err != nil {
		return Session{}, err
	}
	req.Env, req.EnvSecrets, req.DefinedAccount, req.Mode = vals.Env, vals.Secrets, vals.Account, vals.Mode
	rec := review{Subject: s.id, Project: p.Summary.Identifier, Title: s.title, State: stateRunning, Original: s.body, At: e.now()}
	if s.intake != nil {
		rec.Intake = s.intake.ID
	}
	// The record goes first: the turn starts after its time.
	if err := e.put(rec); err != nil {
		return Session{}, err
	}
	st, err := e.o.Launch.Launch(ctx, rt, e.order("start"), req)
	if err != nil {
		return Session{}, errors.Join(err, e.o.Reviews.Delete(reviewKind, s.id))
	}
	return Session{Key: key, Session: st.Session, PaneKey: st.PaneKey}, nil
}

// prompt fills the template of the user. A template of an old version gets the built-in text.
func (s subject) prompt(template, vision string) string {
	if strings.Contains(template, "{KEY}") || strings.Contains(template, "worker_done") {
		template = ""
	}
	template = strings.ReplaceAll(strings.TrimSpace(template), "You enhance a new intake item.", "You enhance {{kind}}.")
	context := map[string]string{"kind": s.kind, "key": s.key, "title": s.title, "url": s.url}
	if vision != "" {
		context["vision"] = vision
	}
	return ai.Fill("enhance", template, ai.AIInput{Text: cmp.Or(app.Clip(s.body, bodyMax), "(no description)"), Context: context})
}

// Free ends the old sessions of a start key. A session that works or waits keeps its key: Free then gives false.
func Free(ctx context.Context, book *session.Book, launch Launcher, order func() runtime.Order, log *slog.Logger, key string) bool {
	for _, s := range book.All() {
		if s.Key != key || book.Ended(s.ID) {
			continue
		}
		if busy(s.State) {
			return false
		}
		ref := s.Ref()
		ref.ID = cmp.Or(s.Terminal, s.ID)
		// A session that is gone does not stop. Its key becomes free all the same.
		if err := launch.Stop(ctx, s.Runtime, order(), ref); err != nil {
			log.Debug("start key: stop the old session", "session", s.ID, "err", err) //nolint:sloglint // the line stays as it was
		}
		book.Unkey(ref.ID)
	}
	return true
}

func busy(p session.SessionPhase) bool {
	return p == session.PhaseStarting || p == session.PhaseWorking || p == session.PhaseWaiting
}

func (e *Enhance) order(kind string) runtime.Order {
	return runtime.Order{ID: "enhance-" + kind + "-" + app.RandomHex(8), ExpiresAt: e.o.Now().Add(orderTTL)}
}

// auto starts the new vague intake items.
func (e *Enhance) auto(ctx context.Context) error {
	if !e.o.Owns() {
		return nil
	}
	// The first pass saves the time of the first start, also when the switch is off.
	m, err := e.memory(ctx, nil)
	if err != nil {
		return err
	}
	set := e.o.Settings.Now()
	if !set.Agents.EnhanceVague || !set.AIJobs.IntakeAgent {
		return nil
	}
	projects, err := e.o.Board.Projects()
	if err != nil {
		return err
	}
	room := autoMax - e.working()
	for _, p := range projects {
		for _, i := range p.Intake {
			if room <= 0 || !m.takes(i, e.o.Now()) {
				continue
			}
			s, err := e.find(ctx, p, i.ID)
			if err != nil {
				e.o.Log.Warn("enhance: read the intake item", "item", i.ID, "err", err) //nolint:sloglint // the line stays as it was
				continue
			}
			if !e.o.Owns() {
				return nil
			}
			// The mark goes first: a restart does not pay a second time.
			if err := e.tried(ctx, i); err != nil {
				return err
			}
			if len(strings.Fields(s.body)) >= vagueWords {
				continue
			}
			room--
			if _, err := e.launch(ctx, p, s); err != nil {
				e.o.Log.Warn("enhance: automatic start", "item", s.key, "err", err) //nolint:sloglint // the line stays as it was
			}
		}
	}
	return nil
}

// working counts the Enhance sessions that start, work or wait.
func (e *Enhance) working() int {
	n := 0
	for _, s := range e.o.Sessions.All() {
		if strings.HasPrefix(s.Key, keyPrefix) && busy(s.State) && !e.o.Sessions.Ended(s.ID) {
			n++
		}
	}
	return n
}

// takes tells that the automatic start can take the intake item: it is new, and nothing tried it.
func (m memory) takes(i source.IntakeItem, now time.Time) bool {
	// The app tried some items before the first start of the daemon.
	_, tried := m.Tried[i.ID]
	return !tried && now.Sub(i.CreatedAt) < autoAge && !i.CreatedAt.Before(m.Since)
}

// memory is the document of the automatic start.
type memory struct {
	Since time.Time            `json:"since"` // the first start
	Tried map[string]time.Time `json:"tried"` // by intake id: when the item was made
}

func (e *Enhance) tried(ctx context.Context, i source.IntakeItem) error {
	_, err := e.memory(ctx, func(m *memory) { m.Tried[i.ID] = i.CreatedAt })
	return err
}

// memory reads the document. It writes a new document, and the document after a change.
func (e *Enhance) memory(ctx context.Context, change func(*memory)) (memory, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// A mark must be saved also when the caller stops: the item does not start two times.
	ctx = context.WithoutCancel(ctx)
	m := memory{Tried: map[string]time.Time{}}
	found, err := e.docs.Get(ctx, memoryID, &m)
	switch {
	case err != nil:
		return m, err
	case !found:
		m.Since = e.o.Now()
	case change == nil:
		return m, nil
	}
	if change != nil {
		change(&m)
	}
	maps.DeleteFunc(m.Tried, func(_ string, made time.Time) bool { return e.o.Now().Sub(made) >= autoAge })
	return m, e.docs.Put(ctx, memoryID, m)
}
