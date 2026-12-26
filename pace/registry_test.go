package pace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/worker"
)

// fakeModel is the model of the pace: the states that it gives and a channel that the test signals.
type fakeModel struct {
	mu       sync.Mutex
	states   map[string]wire.PaceState
	settings wire.PaceSettings
	changes  chan struct{}
}

func newModel() *fakeModel {
	return &fakeModel{states: map[string]wire.PaceState{}, settings: wire.DefaultPaceSettings(), changes: make(chan struct{}, 1)}
}

func (m *fakeModel) State(id string) (wire.PaceState, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.states[id]
	return st, ok
}

func (m *fakeModel) Settings() wire.PaceSettings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

func (m *fakeModel) Watch() (<-chan struct{}, func()) { return m.changes, func() {} }

// set puts the account glm at a use of its window and signals the watch.
func (m *fakeModel) set(used float64) wire.PaceState {
	st := Account(acct(glm, limits(false, win(300, used, 193))), m.Settings(), "", nil, t0)
	m.mu.Lock()
	m.states[st.Account] = st
	m.mu.Unlock()
	select {
	case m.changes <- struct{}{}:
	default:
	}
	return st
}

type fakeWorkers []worker.Record

func (w fakeWorkers) List() ([]worker.Record, error) { return w, nil }

type fakeRuns map[string]wire.RunbookRun

func (r fakeRuns) Get(id string) (wire.RunbookRun, bool) { run, ok := r[id]; return run, ok }

// stopSpy keeps the sessions that the keeper interrupted.
type stopSpy struct {
	mu  sync.Mutex
	got []wire.DaemonSession
}

func (s *stopSpy) Interrupt(_ context.Context, d wire.DaemonSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, d)
	return nil
}

func (s *stopSpy) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

// gateRig is a registry and a keeper on the fake model, the real session book and a temporary data folder.
type gateRig struct {
	model *fakeModel
	book  *session.Book
	stop  *stopSpy
	reg   *Registry
	keep  *Keeper
	path  string
	data  string
	now   time.Time // the clock of the registry and of the keeper
}

func newGateRig(t *testing.T, workers fakeWorkers, runs fakeRuns) *gateRig {
	t.Helper()
	r := &gateRig{model: newModel(), stop: &stopSpy{}, data: t.TempDir(), now: t0}
	r.path = GatePath(r.data)
	clock := func() time.Time { return r.now }
	r.book = session.NewBook("mbp", "", nil, clock)
	r.reg = NewRegistry(r.model, r.data, r.book, workers, runs, clock)
	r.keep = NewKeeper(r.model, r.reg, r.path, r.stop, clock)
	return r
}

// session puts a session in the book with the harness session id hs, and its account when known.
func (r *gateRig) session(id, hs, harness, runtime, key, account string) {
	r.book.Apply(session.Patch{ID: id, Harness: &harness, Runtime: &runtime, Key: &key, HarnessSession: &hs})
	if account != "" {
		r.book.SetAccount(id, account)
	}
}

var gateInput = json.RawMessage(`{"command":"oversire pace gate"}`)

func paceCall(harness, session, agent, book string, redirect string, at time.Time) hooks.PaceCall {
	return hooks.PaceCall{Harness: harness, Session: session, Agent: agent, Book: book, Tool: "Bash", Input: gateInput, Redirect: redirect, At: at}
}

func entryIDs(entries []Assessed) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func TestRegistryBindsClaudeAgentID(t *testing.T) {
	req := wire.PaceGateRequest{Harness: "claude", Session: "s1", Key: "oversire-1068"}
	// The PreToolUse of `oversire pace gate` comes before the Register.
	r := newGateRig(t, nil, nil)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", t0))
	e, first, err := r.reg.Register(req)
	if err != nil || !first || e.ID != "a1" || e.Kind != KindSubagent || e.Parent != "s1" || e.Key != "OVERSIRE-1068" || e.Group != "oversire-1068" {
		t.Fatalf("entry %+v first %v %v", e, first, err)
	}
	if got := entryIDs(r.reg.Entries(t0)); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("entries %v", got)
	}
	// Each call of the command has its own PreToolUse, as the hook sends it before the command runs.
	r.now = t0.Add(time.Minute)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", r.now))
	if _, first, err := r.reg.Register(req); err != nil || first {
		t.Fatalf("a second call is not the first: %v %v", first, err)
	}
	// The PreToolUse comes after the Register: the entry of the session becomes the entry of the subagent.
	r = newGateRig(t, nil, nil)
	if e, first, err := r.reg.Register(req); err != nil || !first || e.ID != "cli:s1" || e.Kind != KindSession {
		t.Fatalf("entry %+v first %v %v", e, first, err)
	}
	r.now = t0.Add(time.Second)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", r.now))
	entries := r.reg.Entries(r.now)
	if len(entries) != 1 || entries[0].ID != "a1" || entries[0].Kind != KindSubagent || entries[0].Parent != "s1" || entries[0].Key != "OVERSIRE-1068" {
		t.Fatalf("entries %+v", entries)
	}
	// The same order at the second call: the new entry of the session goes, the entry of the subagent stays.
	r.now = t0.Add(time.Minute)
	if _, first, err := r.reg.Register(req); err != nil || !first {
		t.Fatalf("the session entry of a second call %+v %v %v", e, first, err)
	}
	r.now = t0.Add(time.Minute + time.Second)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", r.now))
	if entries = r.reg.Entries(r.now); len(entries) != 1 || entries[0].ID != "a1" || !entries[0].Seen.Equal(r.now) {
		t.Fatalf("entries %+v", entries)
	}
	// A call that is older than 30 s binds nothing.
	r = newGateRig(t, nil, nil)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", t0))
	r.now = t0.Add(bindWithin + time.Second)
	if e, _, err := r.reg.Register(req); err != nil || e.ID != "cli:s1" || e.Kind != KindSession {
		t.Fatalf("an old call: %+v %v", e, err)
	}
}

func TestRegistryLearnsOpenCodeParent(t *testing.T) {
	r := newGateRig(t, nil, nil)
	r.session("cli:ses_root", "ses_root", "opencode", wire.RuntimeCLI, "", glm)
	e, first, err := r.reg.Register(wire.PaceGateRequest{Harness: "opencode", Session: "ses_child"})
	if err != nil || !first || e.Kind != KindSubagent || e.Session != "ses_child" || e.Parent != "" {
		t.Fatalf("entry %+v first %v %v", e, first, err)
	}
	call := hooks.PaceCall{Harness: "opencode", Session: "ses_root", Agent: "ses_child", Book: "cli:ses_root", Tool: "Edit", At: t0}
	r.reg.PreTool(call)
	a, ses, ok := r.reg.Lookup(call)
	if !ok || a.Parent != "ses_root" || a.Account != glm || a.Runtime != wire.RuntimeCLI || ses.ID != "cli:ses_root" || !slices.Contains(a.IDs, "ses_child") {
		t.Fatalf("assessed %+v session %+v %v", a.Entry, ses.ID, ok)
	}
	if _, first, err := r.reg.Register(wire.PaceGateRequest{Harness: "opencode", Session: "ses_child"}); err != nil || first {
		t.Fatalf("a second call is not the first: %v %v", first, err)
	}
	if _, _, ok := r.reg.Lookup(hooks.PaceCall{Harness: "opencode", Session: "ses_none", Tool: "Edit"}); ok {
		t.Fatal("a call that no entry paces")
	}
}

func TestRegistryListsAutomaticWork(t *testing.T) {
	runs := fakeRuns{
		"rb_1": {ID: "rb_1", Item: wire.ItemRef{Key: "OVERSIRE-5"}, Origin: wire.RunOriginAutopilot},
		"rb_2": {ID: "rb_2", Item: wire.ItemRef{Key: "OVERSIRE-6"}},
	}
	workers := fakeWorkers{
		{Session: "w1", Key: "work:OVERSIRE-1", Harness: "claude", State: worker.StateWorking, UpdatedAt: t0},
		{Session: "w2", Key: "work:OVERSIRE-2", Harness: "claude", State: worker.StateAwaitingCheck, UpdatedAt: t0},
	}
	r := newGateRig(t, workers, runs)
	for _, s := range []struct{ id, key string }{
		{"w1", "work:OVERSIRE-1"}, {"s-rb1", "runbook:rb_1.implement.1"}, {"s-rb2", "runbook:rb_2.implement.1"}, {"s-own", "work:OVERSIRE-9"},
	} {
		r.session(s.id, "", "claude", wire.RuntimeOversire, s.key, glm)
	}
	entries := r.reg.Entries(t0)
	if got := entryIDs(entries); !slices.Equal(got, []string{"s-rb1", "w1"}) {
		t.Fatalf("entries %v", got)
	}
	if a := entries[0]; a.Kind != KindSession || a.Key != "OVERSIRE-5" || a.Account != glm || a.Known {
		t.Fatalf("the autopilot step: %+v", a)
	}
	if a := entries[1]; a.Kind != KindSession || a.Key != "OVERSIRE-1" || a.Account != glm || a.Runtime != wire.RuntimeOversire {
		t.Fatalf("the worker: %+v", a)
	}
}

func TestRegistryDropsOldEntries(t *testing.T) {
	r := newGateRig(t, nil, nil)
	if _, _, err := r.reg.Register(wire.PaceGateRequest{Harness: "claude", Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	// A restart keeps the registry, and a call touches the entry.
	again := NewRegistry(r.model, r.data, r.book, nil, nil, func() time.Time { return t0 })
	if got := entryIDs(again.Entries(t0)); !slices.Equal(got, []string{"cli:s1"}) {
		t.Fatalf("after the restart %v", got)
	}
	again.PreTool(hooks.PaceCall{Harness: "claude", Session: "s1", Book: "cli:s1", Tool: "Edit", At: t0.Add(time.Hour)})
	if got := entryIDs(again.Entries(t0.Add(time.Hour + EntryTTL))); !slices.Equal(got, []string{"cli:s1"}) {
		t.Fatalf("an entry that a call touched stays: %v", got)
	}
	if got := again.Entries(t0.Add(time.Hour + EntryTTL + time.Second)); len(got) != 0 {
		t.Fatalf("an entry with no call for EntryTTL stays: %v", got)
	}
	if _, err := os.Stat(filepath.Join(r.data, "pace", "registry.json")); err != nil {
		t.Fatalf("the registry file: %v", err)
	}
}

// OVERSIRE-1156: the hook of the binds fires when the agent id of a Claude subagent binds, in both orders, and
// only at the first call of an entry with a key.
func TestOnBindFiresOnRegisterAndOnAgentBind(t *testing.T) {
	req := wire.PaceGateRequest{Harness: "claude", Session: "s1", Key: "oversire-1068"}
	var got []Bound
	r := newGateRig(t, nil, nil)
	r.reg.OnBind(func(b Bound) { got = append(got, b) })
	// The PreToolUse of the command comes first: the hook fires when Register makes the entry of the subagent.
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", t0))
	if _, first, err := r.reg.Register(req); err != nil || !first {
		t.Fatalf("%v %v", first, err)
	}
	if len(got) != 1 || got[0].ID != "a1" || got[0].Kind != KindSubagent || got[0].Agent != "a1" || got[0].Parent != "s1" || got[0].Key != "OVERSIRE-1068" ||
		got[0].Verdict != "" || got[0].Until != nil {
		t.Fatalf("binds %+v", got)
	}
	// Register comes first: the hook fires for the session entry, then again when the agent id binds.
	got = nil
	r = newGateRig(t, nil, nil)
	r.reg.OnBind(func(b Bound) { got = append(got, b) })
	if _, first, err := r.reg.Register(req); err != nil || !first {
		t.Fatalf("%v %v", first, err)
	}
	r.now = t0.Add(time.Second)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", r.now))
	if len(got) != 2 || got[0].ID != "cli:s1" || got[0].Kind != KindSession || got[1].ID != "a1" || got[1].Kind != KindSubagent || got[1].Key != "OVERSIRE-1068" {
		t.Fatalf("binds %+v", got)
	}
	// A second call of the subagent fires nothing. An entry with no key fires nothing. nil turns the hook off.
	got = nil
	r.now = t0.Add(time.Minute)
	r.reg.PreTool(paceCall("claude", "s1", "a1", "cli:s1", "", r.now))
	if _, first, err := r.reg.Register(req); err != nil || first || len(got) != 0 {
		t.Fatalf("a second call: %v %v, binds %+v", first, err, got)
	}
	if _, _, err := r.reg.Register(wire.PaceGateRequest{Harness: "claude", Session: "s2"}); err != nil || len(got) != 0 {
		t.Fatalf("an entry with no key: %v, binds %+v", err, got)
	}
	r.reg.OnBind(nil)
	if _, first, err := r.reg.Register(wire.PaceGateRequest{Harness: "claude", Session: "s3", Key: "oversire-1"}); err != nil || !first || len(got) != 0 {
		t.Fatalf("the hook is off: %v %v, binds %+v", first, err, got)
	}
}
