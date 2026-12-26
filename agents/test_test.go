package agents

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/wire"
)

type fakeBook struct {
	mu       sync.Mutex
	sessions map[string]wire.DaemonSession
	changes  chan string
}

func (b *fakeBook) Get(id string) (wire.DaemonSession, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.sessions[id]
	return s, ok
}

func (b *fakeBook) Watch() (<-chan string, func()) { return b.changes, func() {} }

func (b *fakeBook) put(s wire.DaemonSession) {
	b.mu.Lock()
	b.sessions[s.ID] = s
	b.mu.Unlock()
	select {
	case b.changes <- s.ID:
	default:
	}
}

// fakeRun starts one session in the fake book with the state of its script.
type fakeRun struct {
	book    *fakeBook
	state   wire.DaemonSession
	err     error
	reused  bool
	mu      sync.Mutex
	reqs    []wire.LaunchRequest
	stopped []wire.SessionRef
	dirSeen bool
}

func (r *fakeRun) Launch(_ context.Context, rt string, _ runtime.Order, req wire.LaunchRequest) (runtime.Started, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	if rt != wire.RuntimeOversire {
		return runtime.Started{}, errors.New("runtime " + rt)
	}
	if fi, err := os.Stat(req.Repo); err == nil && fi.IsDir() {
		r.dirSeen = true
	}
	if r.err != nil {
		return runtime.Started{}, r.err
	}
	s := r.state
	s.ID = "s-1"
	r.book.put(s)
	return runtime.Started{Session: wire.SessionRef{ID: "s-1"}, PaneKey: "s-1", Reused: r.reused}, nil
}

func (r *fakeRun) Stop(_ context.Context, _ string, _ runtime.Order, s wire.SessionRef) error {
	r.mu.Lock()
	r.stopped = append(r.stopped, s)
	r.mu.Unlock()
	return nil
}

type testFixture struct {
	*fixture
	run  *fakeRun
	book *fakeBook
}

func newTestFixture(t *testing.T, state wire.DaemonSession) *testFixture {
	t.Helper()
	f := &testFixture{fixture: newFixture(t)}
	f.book = &fakeBook{sessions: map[string]wire.DaemonSession{}, changes: make(chan string, 8)}
	f.run = &fakeRun{book: f.book, state: state}
	f.catalog.WithTests(f.run, f.book, nil, nil)
	f.catalog.testWait = 200 * time.Millisecond
	str := func(s string) *string { return &s }
	_, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai", Model: "glm-5.3", Mode: wire.ModeSkip,
		Env: []wire.AgentEnvVar{{Key: "ITEM", Value: str("{name}")}, {Key: "AGENT_KEY", Secret: true}}}, person)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

var turnEnd = wire.DaemonSession{State: wire.PhaseWaiting, Reason: wire.ReasonTurnEnd, LastMessage: " OK\n", Model: "glm-5.3", Account: "claude-zai-0001"}

func TestAgentTestOneTurn(t *testing.T) {
	f := newTestFixture(t, turnEnd)
	res, err := f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run)
	if err != nil {
		t.Fatal(err)
	}
	want := wire.AgentTestResult{Agent: "glm", Account: "claude:zai", Machine: "mbp", OK: true, Model: "glm-5.3", Observed: "claude-zai-0001", Text: "OK"}
	res.MS = 0
	if res != want {
		t.Fatalf("result = %+v", res)
	}
	if len(f.run.reqs) != 1 || len(f.run.stopped) != 1 || f.run.stopped[0].ID != "s-1" {
		t.Fatalf("reqs = %d, stopped = %v", len(f.run.reqs), f.run.stopped)
	}
	req := f.run.reqs[0]
	if req.Key != "test:glm" || req.Mode != "plan" || req.DefinedAccount != "claude:zai" || req.Prompt != "Reply with the word OK." || !req.InPlace ||
		req.Agent != "claude" || req.Model != "glm-5.3" || req.Profile != "glm" || req.Env["ITEM"] != "test-glm" ||
		req.EnvSecrets["AGENT_KEY"] != (wire.AgentSecretRef{Agent: "glm", Scope: wire.AgentSecretShared}) {
		t.Fatalf("request = %+v", req)
	}
	if !f.run.dirSeen {
		t.Fatal("the folder was not there at the start")
	}
	if _, err := os.Stat(req.Repo); !os.IsNotExist(err) {
		t.Fatalf("the temp folder stays: %v", err)
	}
}

func TestAgentTestTimeout(t *testing.T) {
	f := newTestFixture(t, wire.DaemonSession{State: wire.PhaseWorking})
	f.catalog.testWait = 50 * time.Millisecond
	res, err := f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run)
	if err != nil || res.OK || !strings.Contains(res.Error, "did not end a turn") || len(f.run.stopped) != 1 {
		t.Fatalf("result = %+v, err = %v, stopped = %v", res, err, f.run.stopped)
	}
}

func TestAgentTestFailures(t *testing.T) {
	f := newTestFixture(t, wire.DaemonSession{State: wire.PhaseFailed, LastMessage: "bad key"})
	res, _ := f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run)
	if res.OK || !strings.HasPrefix(res.Error, "The session failed. bad key") {
		t.Fatalf("failed session = %+v", res)
	}
	f.run.err = errors.New("claude:zai cannot run on mbp. Its machines are mba.")
	res, err := f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run)
	if err != nil || res.OK || res.Error != f.run.err.Error() {
		t.Fatalf("start error = %+v, %v", res, err)
	}
	f.run.err, f.run.reused = nil, true
	before := len(f.run.stopped)
	if res, _ = f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run); res.OK || !strings.Contains(res.Error, "runs now") || len(f.run.stopped) != before {
		t.Fatalf("reused = %+v, stopped = %v", res, f.run.stopped)
	}
	if _, err := f.catalog.Test(context.Background(), "none", wire.AgentTestRequest{Machine: "mbp"}, f.run); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing agent: %v", err)
	}
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "far", CLI: "claude", RunsOn: []string{"mba"}}, person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.Test(context.Background(), "far", wire.AgentTestRequest{Machine: "mbp"}, f.run); !errors.Is(err, ErrInvalid) {
		t.Fatalf("runs on: %v", err)
	}
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "shell"}, person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.Test(context.Background(), "shell", wire.AgentTestRequest{Machine: "mbp"}, f.run); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no cli: %v", err)
	}
}

func TestAgentTestLimitedFails(t *testing.T) {
	resets := time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)
	f := newTestFixture(t, wire.DaemonSession{State: wire.PhaseLimited, Limit: &wire.SessionLimit{Provider: "zai-coding-plan", ResetsAt: &resets, Resume: wire.LimitPlanned, Cap: 3}})
	res, err := f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run)
	if err != nil || res.OK || res.Error != "Usage limit; resets at 2026-12-20T17:44:03Z" || len(f.run.stopped) != 1 {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

func TestAgentTestOtherMachine(t *testing.T) {
	f := newTestFixture(t, turnEnd)
	srv := serve(t, f.catalog, nil, loopback)
	code, body := send(t, srv.URL, "POST", "/v1/agents/glm/test", `{"machine":"mba"}`)
	if code != 400 || !strings.Contains(body, "Run the test on that machine") || len(f.run.reqs) != 0 {
		t.Fatalf("other machine = %d %s", code, body)
	}
	code, body = send(t, srv.URL, "POST", "/v1/agents/glm/test", ``)
	if code != 200 || !strings.Contains(body, `"ok":true`) || !strings.Contains(body, `"machine":"mbp"`) {
		t.Fatalf("own machine = %d %s", code, body)
	}
	if code, _ := send(t, srv.URL, "POST", "/v1/agents/none/test", `{}`); code != 404 {
		t.Fatalf("missing agent = %d", code)
	}
	if code, _ := send(t, serve(t, f.catalog, nil, mbaD).URL, "POST", "/v1/agents/glm/test", `{}`); code != 403 {
		t.Fatalf("a daemon = %d", code)
	}
}

type fakeFinder struct{ base string }

func (f fakeFinder) MirrorHome() (string, string, bool) { return f.base, "token", false }

func TestAgentTestReadsFromHome(t *testing.T) {
	home := newTestFixture(t, turnEnd)
	srv := serve(t, home.catalog, nil, mbaD)
	member := newFixture(t)
	book := &fakeBook{sessions: map[string]wire.DaemonSession{}, changes: make(chan string, 8)}
	run := &fakeRun{book: book, state: turnEnd}
	member.catalog.WithTests(run, book, fakeFinder{srv.URL}, nil)
	res, err := member.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mba"}, run)
	if err != nil || !res.OK || len(run.reqs) != 1 || run.reqs[0].DefinedAccount != "claude:zai" {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
	if _, err := member.catalog.Test(context.Background(), "none", wire.AgentTestRequest{Machine: "mba"}, run); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing agent: %v", err)
	}
}

func TestAgentTestKicksTheLink(t *testing.T) {
	state := turnEnd
	state.Account = ""
	f := newTestFixture(t, state)
	f.catalog.WithTests(f.run, f.book, nil, func() {
		s, _ := f.book.Get("s-1")
		s.Account = "claude-zai-0001"
		f.book.put(s)
	})
	res, err := f.catalog.Test(context.Background(), "glm", wire.AgentTestRequest{Machine: "mbp"}, f.run)
	if err != nil || !res.OK || res.Observed != "claude-zai-0001" {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}
