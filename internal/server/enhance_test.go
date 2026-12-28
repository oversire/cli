package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/enhance"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

var enhanceActor = event.Actor{Type: event.ActorHuman}

func enhanceDevice() string { return "mbp" }

type enhanceVendors struct{ p vendors.Adapter }

func (v enhanceVendors) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.p, nil
}
func (enhanceVendors) Name(string) string          { return "Fake" }
func (enhanceVendors) Emitted(string, string) bool { return false }

type enhanceNoRows struct{}

func (enhanceNoRows) Add(context.Context, event.Draft) {}

// enhanceDesk is the fake tracker that also edits an intake item.
type enhanceDesk struct {
	*adaptertest.FakeTracker
	edits *[]source.IntakeAction
}

func (d enhanceDesk) Triage(ctx context.Context, p session.ProjectRef, i source.IntakeItem, a source.IntakeAction) error {
	if a.Kind == "update" {
		*d.edits = append(*d.edits, a)
		return nil
	}
	return d.FakeTracker.Triage(ctx, p, i, a)
}

// enhanceLaunches is the runtime of a test.
type enhanceLaunches struct {
	mu      sync.Mutex
	started []session.LaunchRequest
	stopped []string
	refuse  error
	runs    func(key string) // the runner puts a started session in the book
	text    string           // the last turn of each session
}

// enhanceHistory is the runtime of a started session.
type enhanceHistory struct {
	runtime.Runtime
	text string
}

func (h enhanceHistory) History(context.Context, session.SessionRef, session.HistoryBudget) (session.SessionDigest, error) {
	return session.SessionDigest{Last: []session.LastTurn{{Text: h.text}}}, nil
}

func (l *enhanceLaunches) Get(string) (runtime.Runtime, bool) {
	return enhanceHistory{text: l.text}, true
}

type enhanceNoQuestions struct{}

func (enhanceNoQuestions) Open() []session.DaemonQuestion { return nil }

func (l *enhanceLaunches) Pick(context.Context, string) (string, error) {
	return agentdef.RuntimeOversire, nil
}

func (l *enhanceLaunches) Launch(_ context.Context, _ string, _ runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.started = append(l.started, r)
	if l.refuse == nil {
		l.runs(r.Key)
	}
	return runtime.Started{Session: session.SessionRef{Workspace: session.WorkspaceRef{ID: "w1"}, ID: "t1"}, PaneKey: "p1"}, l.refuse
}

func (l *enhanceLaunches) Stop(_ context.Context, _ string, _ runtime.Order, s session.SessionRef) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = append(l.stopped, s.ID)
	return nil
}

// enhanceRig is the fake project FAKE: the items FAKE-1 and FAKE-2, and no intake item.
type enhanceRig struct {
	t        *testing.T
	f        *adaptertest.FakeTracker
	p        source.Project
	docs     *poll.Book
	board    *work.Board
	settings *settings.Book
	store    *fleet.Records
	sessions *session.Book
	run      *enhanceLaunches
	root     string
	db       *corestore.DB // core.db
	now      time.Time
	owns     bool
	made     map[string]time.Time // the creation time of each intake item
	reads    int
	intake   bool // false: the project has no intake

	relations *work.Relations
	writes    *webserver.ActionBook // the writes that Apply runs
	reviews   *ai.Outputs
	edits     []source.IntakeAction // of intake items
}

func newEnhanceRig(t *testing.T) *enhanceRig {
	t.Helper()
	dir := t.TempDir()
	r := &enhanceRig{t: t, f: adaptertest.NewFakeTracker(), run: &enhanceLaunches{}, root: filepath.Join(dir, "work"),
		now: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), owns: true, made: map[string]time.Time{}, intake: true}
	clock := func() time.Time { return r.now }
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	r.must(err)
	t.Cleanup(func() { m.Close() })
	r.db = fleettest.DB(t, dir)
	r.store = fleet.NewRecords(r.db, webserver.RecordShapes(), clock)
	r.settings, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: enhanceNoRows{}})
	r.must(err)
	projects, err := r.f.Projects(t.Context())
	r.must(err)
	r.p = projects[0]
	r.sessions = session.NewBook("mbp", nil, clock)
	r.run.runs = func(key string) { r.session("new-"+key, key, session.PhaseWorking) }
	r.docs = poll.NewBook(poll.BookConfig{DB: m, Now: clock})
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: enhanceVendors{enhanceDesk{r.f, &r.edits}}, Settings: r.settings, Store: r.store, Machine: enhanceDevice, Now: clock,
		Refresh: func(context.Context, vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			return vendors.VendorRefreshAnswer{}, nil
		}})
	r.relations = work.NewRelations(r.board, filepath.Join(dir, "relations.json"))
	r.writes = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	binder := binding.NewBinder(binding.Options{Index: binding.NewIndex("mbp", nil), Settings: r.settings, Now: clock,
		Records: fleet.NewCollection[binding.WorktreeBinding](r.store, binding.CollectionWorktreeBindings, enhanceDevice),
		Rows:    func(context.Context, event.Actor, event.Draft) error { return nil }})
	r.writes.Add(work.NewIntakeWrites(r.board, binder).Actions()...)
	r.writes.Add(work.NewItemWrites(r.board, r.relations).Actions()...)
	r.reviews = ai.NewOutputs(fleet.NewCollection[ai.AIOutput](r.store, "ai-outputs", enhanceDevice), clock)
	r.setRoot(r.root)
	r.publish()
	return r
}

func (r *enhanceRig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *enhanceRig) setRoot(root string) {
	r.t.Helper()
	r.must(r.settings.EditProject(r.t.Context(), enhanceActor, "FAKE", func(project, _ map[string]any) ([]string, error) {
		project["orcaRoot"] = root
		return []string{"orcaRoot"}, nil
	}))
}

func (r *enhanceRig) set(section settings.Section, key string, v any) {
	r.t.Helper()
	_, err := r.settings.Edit(r.t.Context(), enhanceActor, section, func(m map[string]any) error {
		m[key] = v
		return nil
	})
	r.must(err)
}

// publish writes the snapshot of the project, as a poll does.
func (r *enhanceRig) publish() {
	r.t.Helper()
	ctx := r.t.Context()
	items, err := r.f.Items(ctx, r.p.Ref, time.Time{}, 100)
	r.must(err)
	var pending []source.IntakeItem
	if r.intake {
		found, err := r.f.Intake(ctx, r.p.Ref)
		r.must(err)
		pending = []source.IntakeItem{}
		for _, i := range found {
			i.CreatedAt = r.made[i.ID]
			pending = append(pending, i)
		}
	}
	r.reads++
	r.must(r.docs.PutProject(ctx, source.TrackerRead{Summary: r.p, Items: items, Intake: pending,
		FetchedAt: r.now.Add(time.Duration(r.reads) * time.Millisecond)}, nil))
	r.board.Changed()
}

// add makes a pending intake item of now.
func (r *enhanceRig) add(body string) source.IntakeItem {
	r.t.Helper()
	_, i, err := r.f.CreateIntake(r.t.Context(), r.p.Ref, source.ItemDraft{Title: "Intake " + strconv.Itoa(len(r.made)+1), BodyMarkdown: body})
	r.must(err)
	r.made[i.ID] = r.now
	r.publish()
	return i
}

// session puts a session with the start key in the book.
func (r *enhanceRig) session(id, key string, state session.SessionPhase) {
	rt := agentdef.RuntimeOversire
	r.sessions.Apply(session.Patch{ID: id, Source: session.FromWire, At: r.now, Runtime: &rt, Key: &key, State: &state})
}

// daemon makes the Enhance of a daemon that starts now.
func (r *enhanceRig) daemon(polled <-chan struct{}) *enhance.Enhance {
	return enhance.New(enhance.Options{Board: r.board, Settings: r.settings, Launch: r.run, Runtimes: r.run,
		Agents: agents.NewCatalog(r.store, nil, nil, enhanceDevice, nil), Sessions: r.sessions, Owns: func() bool { return r.owns },
		Questions: enhanceNoQuestions{}, Relations: r.relations, Actions: r.writes, Reviews: r.reviews,
		Polled: polled, DB: r.db, Now: func() time.Time { return r.now }, Log: slog.New(slog.DiscardHandler)})
}

// poll runs a daemon for one look at the intake.
func (r *enhanceRig) poll() {
	r.t.Helper()
	closed := make(chan struct{})
	close(closed)
	r.must(r.daemon(closed).Run(r.t.Context()))
}

func TestEnhanceAutoStart(t *testing.T) {
	const short = "It is broken."
	long := strings.Repeat("word ", 25)
	add := func(bodies ...string) func(*enhanceRig) {
		return func(r *enhanceRig) {
			for _, b := range bodies {
				r.add(b)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		before func(*enhanceRig) // before the first start of the daemon
		change func(*enhanceRig) // after it
		want   int               // launches after two more starts of the daemon
	}{
		{name: "a new vague item starts one time", change: add(short), want: 1},
		{name: "a clear text", change: add(long)},
		{name: "an old item", change: func(r *enhanceRig) {
			r.now = r.now.Add(48 * time.Hour)
			i := r.add(short)
			r.made[i.ID] = r.now.Add(-25 * time.Hour)
			r.publish()
		}},
		{name: "the switch is off", change: func(r *enhanceRig) { r.set(settings.Agents, "enhanceVague", false); r.add(short) }},
		{name: "the agent is off", change: func(r *enhanceRig) { r.set(settings.AIJobs, "intakeAgent", false); r.add(short) }},
		{name: "no ownership", change: func(r *enhanceRig) { r.owns = false; r.add(short) }},
		{name: "two sessions run", change: func(r *enhanceRig) {
			r.session("s1", "enhance:FAKE-8", session.PhaseWorking)
			r.session("s2", "enhance:FAKE-9", session.PhaseWaiting)
			r.add(short)
		}},
		{name: "one session runs", change: func(r *enhanceRig) {
			r.session("s1", "enhance:FAKE-8", session.PhaseWorking)
			r.session("s2", "enhance:FAKE-9", session.PhaseDone)
			add(short, short)(r)
		}, want: 1},
		{name: "at most two sessions", change: add(short, short, short), want: 2},
		{name: "an item from before the first start", before: add(short), change: func(r *enhanceRig) { r.now = r.now.Add(time.Hour) }},
		{name: "the user started it", change: func(r *enhanceRig) {
			i := r.add(short)
			_, err := r.daemon(nil).Start(r.t.Context(), "FAKE", i.ID)
			r.must(err)
		}, want: 1},
		{name: "a refusal gets no second try", change: func(r *enhanceRig) { r.run.refuse = errors.New("no"); r.add(short) }, want: 1},
		{name: "the memory does not write", change: func(r *enhanceRig) {
			_, err := r.db.ExecContext(r.t.Context(), `CREATE TRIGGER stop BEFORE INSERT ON docs
				WHEN NEW.kind = 'tracker.enhance' BEGIN SELECT RAISE(ABORT, 'stop'); END`)
			r.must(err)
			r.add(short)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnhanceRig(t)
			if tc.before != nil {
				tc.before(r)
				r.now = r.now.Add(time.Minute)
			}
			r.poll()
			r.now = r.now.Add(time.Minute)
			tc.change(r)
			r.poll()
			r.poll()
			if len(r.run.started) != tc.want {
				t.Errorf("%d launches, want %d", len(r.run.started), tc.want)
			}
		})
	}
}

func TestEnhanceMoveState(t *testing.T) {
	r := newEnhanceRig(t)
	tried := r.add("It is broken.")
	data := t.TempDir()
	old := func(tried string) {
		r.must(os.WriteFile(filepath.Join(data, "enhance.json"), []byte(`{"since":"2026-10-01T11:00:00Z","tried":{`+tried+`}}`), 0o600))
		r.must(enhance.MoveState(t.Context(), data, r.db))
	}
	old(`"` + tried.ID + `":"2026-10-01T12:00:00Z"`)
	r.poll()
	if len(r.run.started) != 0 {
		t.Fatalf("a tried item starts again: %+v", r.run.started)
	}
	// The daemon reads the copy: an item that the old file does not name starts.
	r.add("It is slow.")
	r.poll()
	if len(r.run.started) != 1 {
		t.Fatalf("%d launches", len(r.run.started))
	}
	// A second start copies nothing: a change of the old file has no effect.
	old("")
	r.poll()
	if len(r.run.started) != 1 {
		t.Fatalf("after a second start: %d launches", len(r.run.started))
	}
}

// An old file that the daemon cannot use does not stop the start.
func TestEnhanceMoveStateBadFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(path string) error
		want  int // launches for a new item
	}{
		{"damaged: no automatic start, as before", func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) }, 0},
		{"it does not read: an empty memory", func(path string) error { return os.Mkdir(path, 0o700) }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnhanceRig(t)
			data := t.TempDir()
			r.must(tc.write(filepath.Join(data, "enhance.json")))
			r.must(enhance.MoveState(t.Context(), data, r.db))
			r.poll()
			r.now = r.now.Add(time.Minute)
			r.add("It is broken.")
			r.poll()
			if len(r.run.started) != tc.want {
				t.Errorf("%d launches, want %d", len(r.run.started), tc.want)
			}
		})
	}
}

func TestEnhanceStart(t *testing.T) {
	const body = "The window sticks."
	for _, tc := range []struct {
		name          string
		setup         func(*enhanceRig)
		project, item string // {id}: the id of the intake item FAKE-3
		refused       string
		key           string
		prompt        []string
		stopped       []string
		dir           string // below the root
	}{
		{name: "an intake item by id", project: "FAKE", item: "{id}", key: "enhance:FAKE-3",
			prompt: []string{"You enhance a new intake item.", "Item FAKE-3: Intake 1\nhttps://tracker.fake/FAKE/intake", body}},
		{name: "an intake item by key, with no project", item: "FAKE-3", key: "enhance:FAKE-3"},
		{name: "an item", item: "FAKE-1", key: "enhance:FAKE-1", prompt: []string{"You enhance a tracker item.", "(no description)"}},
		{name: "a scratch folder", setup: func(r *enhanceRig) { r.set(settings.Agents, "intakeScratch", true) }, item: "FAKE-3",
			key: "enhance:FAKE-3", dir: ".wt/enhance-fake-3"},
		{name: "the template of the user", setup: func(r *enhanceRig) { r.set(settings.Agents, "intakePrompt", "Look at {{key}}: {{text}}") },
			item: "FAKE-3", key: "enhance:FAKE-3", prompt: []string{"Look at FAKE-3: " + body}},
		{name: "a template of version 1", setup: func(r *enhanceRig) { r.set(settings.Agents, "intakePrompt", "You enhance a new intake item. Go.") },
			item: "FAKE-1", key: "enhance:FAKE-1", prompt: []string{"You enhance a tracker item. Go."}},
		{name: "a template of a command", setup: func(r *enhanceRig) { r.set(settings.Agents, "intakePrompt", "enhance {KEY}") },
			item: "FAKE-3", key: "enhance:FAKE-3", prompt: []string{"oversire-result"}},
		{name: "the vision of the project", setup: func(r *enhanceRig) {
			r.must(fleet.NewCollection[map[string]any](r.store, "memory", enhanceDevice).Put("vision-fake/p1", map[string]any{
				"id": "vision-fake/p1", "scope": "project", "text": "Small and calm.", "kind": "vision", "source": "user",
				"updatedAt": "2026-10-01T08:00:00Z", "scopeRef": map[string]any{"kind": "project", "ref": r.p.Ref}}))
		}, item: "FAKE-3", key: "enhance:FAKE-3", prompt: []string{"Small and calm."}},
		{name: "no workspace folder", setup: func(r *enhanceRig) { r.setRoot("") }, item: "FAKE-3",
			refused: "Choose an Orca workspace for FAKE first: start any item of the project once."},
		{name: "a session that works", setup: func(r *enhanceRig) { r.session("s1", "enhance:FAKE-3", session.PhaseWorking) }, item: "FAKE-3",
			refused: "Enhance runs for FAKE-3 already."},
		{name: "a session that waits", setup: func(r *enhanceRig) { r.session("s1", "enhance:FAKE-3", session.PhaseWaiting) }, item: "FAKE-3",
			refused: "Enhance runs for FAKE-3 already."},
		{name: "a session that is done", setup: func(r *enhanceRig) { r.session("s1", "enhance:FAKE-3", session.PhaseDone) }, item: "FAKE-3",
			key: "enhance:FAKE-3", stopped: []string{"s1"}},
		{name: "a session that failed", setup: func(r *enhanceRig) { r.session("s1", "enhance:FAKE-3", session.PhaseFailed) }, item: "FAKE-3",
			key: "enhance:FAKE-3", stopped: []string{"s1"}},
		{name: "no such item", project: "FAKE", item: "nope", refused: "OverSire has no item nope in FAKE."},
		{name: "an id with no project", item: "{id}", refused: "Give the project of the intake item"},
		{name: "no such project", item: "ACME-1", refused: "OverSire has no loaded project ACME."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnhanceRig(t)
			id := r.add(body).ID
			if tc.setup != nil {
				tc.setup(r)
			}
			book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
			book.Add(r.daemon(nil).Actions()...)
			args, err := json.Marshal(map[string]string{"project": tc.project, "item": strings.ReplaceAll(tc.item, "{id}", id)})
			r.must(err)
			got, err := book.Run(t.Context(), "enhance.start", webserver.Call{Args: args})
			if tc.refused != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.refused) || len(r.run.started) != 0 {
					t.Fatalf("%v, %d launches", err, len(r.run.started))
				}
				return
			}
			r.must(err)
			req := r.run.started[0]
			want := enhance.Session{Key: tc.key, PaneKey: "p1", Session: session.SessionRef{Workspace: session.WorkspaceRef{ID: "w1"}, ID: "t1"}}
			title := "Enhance " + strings.TrimPrefix(tc.key, "enhance:")
			if got.Data != want || req.Key != tc.key || req.Title != title || req.Agent != "claude" || !req.InPlace || req.Repo != filepath.Join(r.root, tc.dir) {
				t.Errorf("answer %+v, request %+v", got.Data, req)
			}
			for _, part := range tc.prompt {
				if !strings.Contains(req.Prompt, part) {
					t.Errorf("no %q in the prompt:\n%s", part, req.Prompt)
				}
			}
			if !slices.Equal(r.run.stopped, tc.stopped) {
				t.Errorf("stopped %v", r.run.stopped)
			}
			if _, err := os.Stat(req.Repo); tc.dir != "" && err != nil {
				t.Error(err)
			}
		})
	}
}

func TestEnhanceStartEnv(t *testing.T) {
	r := newEnhanceRig(t)
	defs := fleet.NewCollection[agentdef.AgentDef](r.store, agentdef.CollectionAgents, enhanceDevice)
	v := func(s string) *string { return &s }
	r.must(defs.Put(agentdef.AllAgents, agentdef.AgentDef{Name: agentdef.AllAgents,
		Env: []agentdef.AgentEnvVar{{Key: "REGION", Value: v("eu")}, {Key: "MODEL", Value: v("small")}, {Key: "TOKEN", Secret: true}}}))
	r.must(defs.Put("claude", agentdef.AgentDef{Name: "claude", Account: "claude:work", Mode: agentdef.ModePlan,
		Env: []agentdef.AgentEnvVar{{Key: "MODEL", Value: v("big")}, {Key: "LOG", Value: v("{key}: {title}")}}}))
	_, err := r.daemon(nil).Start(t.Context(), "", "FAKE-2")
	r.must(err)
	req := r.run.started[0]
	got, err := json.Marshal([]any{req.Env, req.EnvSecrets, req.DefinedAccount, req.Mode})
	r.must(err)
	const want = `[{"LOG":"fake-2: Add the fake","MODEL":"big","REGION":"eu"},{"TOKEN":{"agent":"*","scope":"shared"}},"claude:work","plan"]`
	if string(got) != want {
		t.Errorf("got %s", got)
	}
}

func TestEnhanceStartAll(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(*enhanceRig)
		want    string // the summary or the refusal
		started int
	}{
		{name: "three items", setup: func(r *enhanceRig) { r.add("a"); r.add("b"); r.add("c") }, want: "Enhance starts for 3 intake items.", started: 3},
		{name: "an empty intake", want: "The intake of FAKE is empty."},
		{name: "no intake", setup: func(r *enhanceRig) { r.intake = false; r.publish() }, want: "FAKE has no intake."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnhanceRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
			book.Add(r.daemon(nil).Actions()...)
			got, err := book.Run(t.Context(), "intake.triageAll", webserver.Call{Args: []byte(`{"project":"fake"}`)})
			summary := got.Summary
			if err != nil {
				summary = err.Error()
			}
			if summary != tc.want || len(r.run.started) != tc.started {
				t.Errorf("%q, %d launches", summary, len(r.run.started))
			}
		})
	}
}

// enhanceBlock is the last message of an agent with a result.
func enhanceBlock(result string) string {
	return "I read the code.\n\n```oversire-result\n" + result + "\n```"
}

// finish ends the turn of the session of a subject with a text, and lets the daemon look one time.
func (r *enhanceRig) finish(e *enhance.Enhance, subject, text string) {
	r.t.Helper()
	r.run.text = text
	r.now = r.now.Add(time.Minute)
	r.session("new-enhance:"+subject, "enhance:"+subject, session.PhaseDone)
	e.Check(r.t.Context())
}

func TestEnhanceFollow(t *testing.T) {
	const result = `{"verdict":"vague","description":"New.","labels":["bug"],"findings":["The door has no test."]}`
	const none = "The agent sent no result that OverSire can read."
	for _, tc := range []struct {
		name    string
		text    string
		restart bool // a new daemon looks
		away    bool // the daemon owns no automations
		state   string
		reply   string
	}{
		{name: "a result", text: enhanceBlock(result), state: "ready"},
		{name: "a result with no fence", text: "Here: " + result, state: "ready"},
		{name: "no result", text: "I cannot say.", state: "failed", reply: "I cannot say."},
		{name: "a bad result", text: enhanceBlock(`{"verdict":"maybe"}`), state: "failed", reply: enhanceBlock(`{"verdict":"maybe"}`)},
		{name: "a restart", text: enhanceBlock(result), restart: true, state: "ready"},
		{name: "no ownership", text: enhanceBlock(result), away: true, state: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnhanceRig(t)
			e := r.daemon(nil)
			_, err := e.Start(t.Context(), "", "FAKE-2")
			r.must(err)
			if tc.restart {
				r.now = r.now.Add(time.Second)
				e = r.daemon(nil)
			}
			r.owns = !tc.away
			r.finish(e, "FAKE-2", tc.text)
			v, err := e.Changes(t.Context(), "fake-2")
			r.must(err)
			if v.State != tc.state || v.Reply != tc.reply || (v.Error == none) != (tc.state == "failed") {
				t.Fatalf("%+v", v)
			}
			if tc.state == "ready" && (v.Result.Verdict != "vague" || v.Result.Findings[0] != "The door has no test.") {
				t.Errorf("result %+v", v.Result)
			}
		})
	}
}

func TestEnhanceApply(t *testing.T) {
	const full = `{"verdict":"clear","description":"New.","priority":"high","labels":["bug","ghost"],` +
		`"relations":[{"kind":"blocked_by","key":"FAKE-1"},{"kind":"blocks","key":"NOPE-9"}]}`
	const duplicate = `{"verdict":"duplicate","description":"New.","relations":[{"kind":"duplicate","key":"FAKE-1"}]}`
	const all = "description priority label:bug relation:FAKE-1"
	written := func(subject string) string { return "OverSire wrote the changes of " + subject + "." }
	for _, tc := range []struct {
		name    string
		ticket  bool // FAKE-2, else the intake item FAKE-3
		setup   func(*enhanceRig)
		result  string
		apply   enhance.ApplyEnhance
		changes string // the ids of the changes of the view
		want    string // the summary or the refusal
		check   func(*enhanceRig, *testing.T)
	}{
		{name: "a ticket, with an unknown label and key", ticket: true, result: full, changes: all, want: written("FAKE-2"),
			check: func(r *enhanceRig, t *testing.T) {
				it := r.item("i2")
				if it.Fields[source.FieldPriority] != "high" || len(it.Labels) != 1 || !strings.HasPrefix(it.Body, "New.\n\n## Original note") {
					t.Errorf("%+v", it)
				}
			}},
		{name: "a skipped change stays out", ticket: true, result: full, apply: enhance.ApplyEnhance{Skip: []string{"priority"}},
			changes: all, want: written("FAKE-2"), check: func(r *enhanceRig, t *testing.T) {
				if it := r.item("i2"); it.Fields[source.FieldPriority] == "high" || len(it.Labels) != 1 {
					t.Errorf("%+v", it)
				}
			}},
		{name: "a relation that makes a cycle", ticket: true, result: full, setup: func(r *enhanceRig) {
			one, two := r.item("i1"), r.item("i2")
			r.must(r.f.Relate(r.t.Context(), one.Ref(r.p.Ref), source.RelationPatch{Add: []source.ItemRelation{{Kind: source.RelBlockedBy, Item: two.Ref(r.p.Ref)}}}))
			r.must(r.relations.Load(r.t.Context(), []string{"FAKE-1"}))
		}, changes: "description priority label:bug", want: written("FAKE-2")},
		{name: "a duplicate of a ticket is a relation", ticket: true, result: duplicate, changes: "description relation:FAKE-1",
			want: written("FAKE-2")},
		{name: "a duplicate in the intake", result: duplicate, apply: enhance.ApplyEnhance{Accept: true},
			changes: "description relation:FAKE-1", want: "OverSire wrote the changes of FAKE-3 and accepted it.",
			check: func(r *enhanceRig, t *testing.T) { r.status(t, source.IntakeDuplicate) }},
		{name: "accept and queue", result: full, setup: func(r *enhanceRig) { r.set(settings.Agents, "startLabel", "queue") },
			apply: enhance.ApplyEnhance{Queue: true}, changes: all, want: "OverSire wrote the changes of FAKE-3 and accepted it.",
			check: func(r *enhanceRig, t *testing.T) { r.status(t, source.IntakeAccepted) }},
		{name: "the intake item stays with no accept", result: full, changes: all, want: written("FAKE-3"),
			check: func(r *enhanceRig, t *testing.T) {
				r.status(t, source.IntakePending)
				if len(r.edits) != 1 || *r.edits[0].Patch.Priority != "high" || len(r.edits[0].Patch.Labels) != 1 ||
					!strings.HasPrefix(*r.edits[0].Patch.BodyMarkdown, "New.\n\n## Original note\n\nThe window sticks.") || len(r.edits[0].Relations) != 1 {
					t.Errorf("edits %+v", r.edits)
				}
			}},
		{name: "a ticket has no accept step", ticket: true, result: full, apply: enhance.ApplyEnhance{Accept: true}, changes: all,
			want: "FAKE-2 is not in the intake. It has no accept step."},
		{name: "no change and no accept discards", ticket: true, result: full,
			apply:   enhance.ApplyEnhance{Skip: []string{"description", "priority", "label:bug", "relation:FAKE-1"}},
			changes: all, want: "The Enhance result of FAKE-2 is discarded.", check: func(r *enhanceRig, t *testing.T) {
				if _, err := r.daemon(nil).Changes(t.Context(), "FAKE-2"); err == nil {
					t.Error("the result stays")
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newEnhanceRig(t)
			subject, project, item := "FAKE-2", "", "FAKE-2"
			if !tc.ticket {
				subject, project, item = "FAKE-3", "FAKE", r.add("The window sticks.").ID
			}
			// The label is after the intake item: it takes an id of the fake.
			_, err := r.f.CreateLabel(t.Context(), r.p.Ref, "bug", "#ff0000")
			r.must(err)
			if tc.setup != nil {
				tc.setup(r)
			}
			e := r.daemon(nil)
			_, err = e.Start(t.Context(), project, item)
			r.must(err)
			r.finish(e, subject, enhanceBlock(tc.result))
			if _, err := e.Apply(t.Context(), enhanceActor, enhance.ApplyEnhance{Target: " "}); err == nil || err.Error() != "Enhance has no result for an empty target." {
				t.Fatalf("an empty target: %v", err)
			}
			v, err := e.Changes(t.Context(), subject)
			r.must(err)
			var ids []string
			for _, c := range v.Changes {
				ids = append(ids, c.ID)
			}
			if got := strings.Join(ids, " "); got != tc.changes {
				t.Errorf("changes %q, want %q", got, tc.changes)
			}
			tc.apply.Target = subject
			got, err := e.Apply(t.Context(), enhanceActor, tc.apply)
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
			if tc.check != nil {
				tc.check(r, t)
			}
			if !strings.HasPrefix(got, "OverSire wrote") {
				return
			}
			if _, err := e.Apply(t.Context(), enhanceActor, tc.apply); err == nil || err.Error() != "The result of "+subject+" is written already." {
				t.Errorf("a second apply: %v", err)
			}
		})
	}
}

// item reads an item of the fake tracker.
func (r *enhanceRig) item(id string) source.Item {
	r.t.Helper()
	it, err := r.f.Item(r.t.Context(), session.ItemRef{Project: r.p.Ref, ID: id})
	r.must(err)
	return it
}

// status checks the intake status of the one intake item.
func (r *enhanceRig) status(t *testing.T, want source.IntakeStatus) {
	t.Helper()
	all, err := r.f.Intake(t.Context(), r.p.Ref, source.IntakePending, source.IntakeAccepted, source.IntakeDuplicate)
	r.must(err)
	if len(all) != 1 || all[0].Status != want {
		t.Errorf("intake %+v", all)
	}
}
