package enhance_test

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

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/enhance"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

var human = server.Who{Type: wire.ActorHuman}

func device() string { return "mbp" }

type vendors struct{ p provider.Provider }

func (v vendors) Provider(context.Context, wire.AccountID) (provider.Provider, error) {
	return v.p, nil
}
func (vendors) Name(string) string { return "Fake" }

type noRows struct{}

func (noRows) AddFor(wire.DaemonSession, wire.EventDraft) {}

// launches is the runtime of a test.
type launches struct {
	mu      sync.Mutex
	started []wire.LaunchRequest
	stopped []string
	refuse  error
	runs    func(key string) // the runner puts a started session in the book
}

func (l *launches) Pick(context.Context, string) (string, error) { return wire.RuntimeOversire, nil }

func (l *launches) Launch(_ context.Context, _ string, _ runtime.Order, r wire.LaunchRequest) (runtime.Started, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.started = append(l.started, r)
	if l.refuse == nil {
		l.runs(r.Key)
	}
	return runtime.Started{Session: wire.SessionRef{Workspace: wire.WorkspaceRef{ID: "w1"}, ID: "t1"}, PaneKey: "p1"}, l.refuse
}

func (l *launches) Stop(_ context.Context, _ string, _ runtime.Order, s wire.SessionRef) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = append(l.stopped, s.ID)
	return nil
}

// rig is the fake project FAKE: the items FAKE-1 and FAKE-2, and no intake item.
type rig struct {
	t        *testing.T
	f        *providertest.FakeTracker
	p        provider.Project
	docs     *docs.Book
	board    *work.Board
	settings *settings.Book
	store    *store.OpLog
	sessions *sessions.Book
	run      *launches
	root     string
	path     string
	now      time.Time
	owns     bool
	made     map[string]time.Time // the creation time of each intake item
	reads    int
	intake   bool // false: the project has no intake
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, f: providertest.NewFakeTracker(), run: &launches{}, root: filepath.Join(dir, "work"), path: filepath.Join(dir, "enhance.json"),
		now: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), owns: true, made: map[string]time.Time{}, intake: true}
	clock := func() time.Time { return r.now }
	m, err := mirror.Open(filepath.Join(dir, "mirror.db"), clock)
	r.must(err)
	t.Cleanup(func() { m.Close() })
	r.store, err = store.Open(filepath.Join(dir, "store.db"), clock)
	r.must(err)
	t.Cleanup(func() { r.store.Close() })
	r.settings, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	r.must(err)
	projects, err := r.f.Projects(t.Context())
	r.must(err)
	r.p = projects[0]
	r.sessions = sessions.NewBook("mbp", filepath.Join(dir, "sessions.json"), nil, clock)
	r.run.runs = func(key string) { r.session("new-"+key, key, wire.PhaseWorking) }
	r.docs = docs.New(docs.Config{Store: m, Now: clock})
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: vendors{r.f}, Settings: r.settings, Store: r.store, Machine: device, Now: clock})
	r.setRoot(r.root)
	r.publish()
	return r
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setRoot(root string) {
	r.t.Helper()
	r.must(r.settings.EditProject(r.t.Context(), human, "FAKE", func(project, _ map[string]any) ([]string, error) {
		project["orcaRoot"] = root
		return []string{"orcaRoot"}, nil
	}))
}

func (r *rig) set(section settings.Section, key string, v any) {
	r.t.Helper()
	_, err := r.settings.Edit(r.t.Context(), human, section, func(m map[string]any) error {
		m[key] = v
		return nil
	})
	r.must(err)
}

// publish writes the snapshot of the project, as a poll does.
func (r *rig) publish() {
	r.t.Helper()
	ctx := r.t.Context()
	items, err := r.f.Items(ctx, r.p.Ref, time.Time{}, 100)
	r.must(err)
	var pending []provider.IntakeItem
	if r.intake {
		found, err := r.f.Intake(ctx, r.p.Ref)
		r.must(err)
		pending = []provider.IntakeItem{}
		for _, i := range found {
			i.CreatedAt = r.made[i.ID]
			pending = append(pending, i)
		}
	}
	r.reads++
	r.must(r.docs.PutProject(ctx, poll.TrackerRead{Summary: r.p, Items: items, Intake: pending,
		FetchedAt: r.now.Add(time.Duration(r.reads) * time.Millisecond)}, nil))
	r.board.Changed()
}

// add makes a pending intake item of now.
func (r *rig) add(body string) provider.IntakeItem {
	r.t.Helper()
	_, i, err := r.f.CreateIntake(r.t.Context(), r.p.Ref, provider.ItemDraft{Title: "Intake " + strconv.Itoa(len(r.made)+1), BodyMarkdown: body})
	r.must(err)
	r.made[i.ID] = r.now
	r.publish()
	return i
}

// session puts a session with the start key in the book.
func (r *rig) session(id, key string, state wire.SessionPhase) {
	rt := wire.RuntimeOversire
	r.sessions.Apply(sessions.Patch{ID: id, Source: sessions.SourceWire, At: r.now, Runtime: &rt, Key: &key, State: &state})
}

// daemon makes the Enhance of a daemon that starts now.
func (r *rig) daemon(polled <-chan struct{}) *enhance.Enhance {
	return enhance.New(enhance.Options{Board: r.board, Settings: r.settings, Launch: r.run, Runtimes: r.run,
		Agents: agents.NewCatalog(r.store, nil, nil, device, nil), Sessions: r.sessions, Owns: func() bool { return r.owns },
		Polled: polled, Path: r.path, Now: func() time.Time { return r.now }, Log: slog.New(slog.DiscardHandler)})
}

// poll runs a daemon for one look at the intake.
func (r *rig) poll() {
	r.t.Helper()
	closed := make(chan struct{})
	close(closed)
	r.must(r.daemon(closed).Run(r.t.Context()))
}

func TestAutoStart(t *testing.T) {
	const short = "It is broken."
	long := strings.Repeat("word ", 25)
	add := func(bodies ...string) func(*rig) {
		return func(r *rig) {
			for _, b := range bodies {
				r.add(b)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		before func(*rig) // before the first start of the daemon
		change func(*rig) // after it
		want   int        // launches after two more starts of the daemon
	}{
		{name: "a new vague item starts one time", change: add(short), want: 1},
		{name: "a clear text", change: add(long)},
		{name: "an old item", change: func(r *rig) {
			r.now = r.now.Add(48 * time.Hour)
			i := r.add(short)
			r.made[i.ID] = r.now.Add(-25 * time.Hour)
			r.publish()
		}},
		{name: "the switch is off", change: func(r *rig) { r.set(settings.Agents, "enhanceVague", false); r.add(short) }},
		{name: "the agent is off", change: func(r *rig) { r.set(settings.AIJobs, "intakeAgent", false); r.add(short) }},
		{name: "no ownership", change: func(r *rig) { r.owns = false; r.add(short) }},
		{name: "two sessions run", change: func(r *rig) {
			r.session("s1", "enhance:FAKE-8", wire.PhaseWorking)
			r.session("s2", "enhance:FAKE-9", wire.PhaseWaiting)
			r.add(short)
		}},
		{name: "one session runs", change: func(r *rig) {
			r.session("s1", "enhance:FAKE-8", wire.PhaseWorking)
			r.session("s2", "enhance:FAKE-9", wire.PhaseDone)
			add(short, short)(r)
		}, want: 1},
		{name: "at most two sessions", change: add(short, short, short), want: 2},
		{name: "an item from before the first start", before: add(short), change: func(r *rig) { r.now = r.now.Add(time.Hour) }},
		{name: "the user started it", change: func(r *rig) {
			i := r.add(short)
			_, err := r.daemon(nil).Start(r.t.Context(), "FAKE", i.ID)
			r.must(err)
		}, want: 1},
		{name: "a refusal gets no second try", change: func(r *rig) { r.run.refuse = errors.New("no"); r.add(short) }, want: 1},
		{name: "the file does not write", change: func(r *rig) {
			r.must(os.MkdirAll(filepath.Join(r.path+".tmp", "x"), 0o700))
			r.add(short)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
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

func TestStart(t *testing.T) {
	const body = "The window sticks."
	for _, tc := range []struct {
		name          string
		setup         func(*rig)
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
		{name: "a scratch folder", setup: func(r *rig) { r.set(settings.Agents, "intakeScratch", true) }, item: "FAKE-3",
			key: "enhance:FAKE-3", dir: ".wt/enhance-fake-3"},
		{name: "the template of the user", setup: func(r *rig) { r.set(settings.Agents, "intakePrompt", "Look at {{key}}: {{text}}") },
			item: "FAKE-3", key: "enhance:FAKE-3", prompt: []string{"Look at FAKE-3: " + body}},
		{name: "a template of version 1", setup: func(r *rig) { r.set(settings.Agents, "intakePrompt", "You enhance a new intake item. Go.") },
			item: "FAKE-1", key: "enhance:FAKE-1", prompt: []string{"You enhance a tracker item. Go."}},
		{name: "a template of a command", setup: func(r *rig) { r.set(settings.Agents, "intakePrompt", "enhance {KEY}") },
			item: "FAKE-3", key: "enhance:FAKE-3", prompt: []string{"oversire-result"}},
		{name: "the vision of the project", setup: func(r *rig) {
			r.must(store.NewCollection[map[string]any](r.store, "memory", device).Put("vision-fake/p1", map[string]any{
				"id": "vision-fake/p1", "scope": "project", "text": "Small and calm.", "kind": "vision", "source": "user",
				"updatedAt": "2026-10-01T08:00:00Z", "scopeRef": map[string]any{"kind": "project", "ref": r.p.Ref}}))
		}, item: "FAKE-3", key: "enhance:FAKE-3", prompt: []string{"Small and calm."}},
		{name: "no workspace folder", setup: func(r *rig) { r.setRoot("") }, item: "FAKE-3",
			refused: "Choose an Orca workspace for FAKE first: start any item of the project once."},
		{name: "a session that works", setup: func(r *rig) { r.session("s1", "enhance:FAKE-3", wire.PhaseWorking) }, item: "FAKE-3",
			refused: "Enhance runs for FAKE-3 already."},
		{name: "a session that waits", setup: func(r *rig) { r.session("s1", "enhance:FAKE-3", wire.PhaseWaiting) }, item: "FAKE-3",
			refused: "Enhance runs for FAKE-3 already."},
		{name: "a session that is done", setup: func(r *rig) { r.session("s1", "enhance:FAKE-3", wire.PhaseDone) }, item: "FAKE-3",
			key: "enhance:FAKE-3", stopped: []string{"s1"}},
		{name: "a session that failed", setup: func(r *rig) { r.session("s1", "enhance:FAKE-3", wire.PhaseFailed) }, item: "FAKE-3",
			key: "enhance:FAKE-3", stopped: []string{"s1"}},
		{name: "no such item", project: "FAKE", item: "nope", refused: "OverSire has no item nope in FAKE."},
		{name: "an id with no project", item: "{id}", refused: "Give the project of the intake item"},
		{name: "no such project", item: "ACME-1", refused: "OverSire has no loaded project ACME."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			id := r.add(body).ID
			if tc.setup != nil {
				tc.setup(r)
			}
			book := action.NewBook(action.Options{Machine: "mbp"})
			book.Add(r.daemon(nil).Actions()...)
			args, err := json.Marshal(map[string]string{"project": tc.project, "item": strings.ReplaceAll(tc.item, "{id}", id)})
			r.must(err)
			got, err := book.Run(t.Context(), "enhance.start", action.Call{Args: args})
			if tc.refused != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.refused) || len(r.run.started) != 0 {
					t.Fatalf("%v, %d launches", err, len(r.run.started))
				}
				return
			}
			r.must(err)
			req := r.run.started[0]
			want := enhance.Session{Key: tc.key, PaneKey: "p1", Session: wire.SessionRef{Workspace: wire.WorkspaceRef{ID: "w1"}, ID: "t1"}}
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

func TestStartEnv(t *testing.T) {
	r := newRig(t)
	defs := store.NewCollection[wire.AgentDef](r.store, wire.CollectionAgents, device)
	v := func(s string) *string { return &s }
	r.must(defs.Put(wire.AllAgents, wire.AgentDef{Name: wire.AllAgents,
		Env: []wire.AgentEnvVar{{Key: "REGION", Value: v("eu")}, {Key: "MODEL", Value: v("small")}, {Key: "TOKEN", Secret: true}}}))
	r.must(defs.Put("claude", wire.AgentDef{Name: "claude", Account: "claude:work", Mode: wire.ModePlan,
		Env: []wire.AgentEnvVar{{Key: "MODEL", Value: v("big")}, {Key: "LOG", Value: v("{key}: {title}")}}}))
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

func TestStartAll(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(*rig)
		want    string // the summary or the refusal
		started int
	}{
		{name: "three items", setup: func(r *rig) { r.add("a"); r.add("b"); r.add("c") }, want: "Enhance starts for 3 intake items.", started: 3},
		{name: "an empty intake", want: "The intake of FAKE is empty."},
		{name: "no intake", setup: func(r *rig) { r.intake = false; r.publish() }, want: "FAKE has no intake."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			book := action.NewBook(action.Options{Machine: "mbp"})
			book.Add(r.daemon(nil).Actions()...)
			got, err := book.Run(t.Context(), "intake.triageAll", action.Call{Args: []byte(`{"project":"fake"}`)})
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
