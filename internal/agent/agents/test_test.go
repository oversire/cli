package agents

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"slices"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
)

// fakeRun starts one session with the state of its script and keeps the sessions of the test.
type fakeRun struct {
	state    agent.Session
	err      error
	reused   bool
	mu       sync.Mutex
	sessions map[string]agent.Session
	changes  chan string
	trials   []Trial
	stopped  []string
	dirSeen  bool
}

func newFakeRun(state agent.Session) *fakeRun {
	return &fakeRun{state: state, sessions: map[string]agent.Session{}, changes: make(chan string, 8)}
}

func (r *fakeRun) Start(_ context.Context, t Trial) (Started, error) {
	r.mu.Lock()
	r.trials = append(r.trials, t)
	r.mu.Unlock()
	if fi, err := os.Stat(t.Dir); err == nil && fi.IsDir() {
		r.dirSeen = true
	}
	if r.err != nil {
		return Started{}, r.err
	}
	s := r.state
	s.ID = "s-1"
	r.put(s)
	return Started{ID: "s-1", Reused: r.reused, Stop: func(context.Context) error {
		r.mu.Lock()
		r.stopped = append(r.stopped, "s-1")
		r.mu.Unlock()
		return nil
	}}, nil
}

func (r *fakeRun) Session(id string) (agent.Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	return s, ok
}

func (r *fakeRun) Watch() (<-chan string, func()) { return r.changes, func() {} }

func (r *fakeRun) put(s agent.Session) {
	r.mu.Lock()
	r.sessions[s.ID] = s
	r.mu.Unlock()
	select {
	case r.changes <- s.ID:
	default:
	}
}

type testFixture struct {
	*fixture
	run *fakeRun
}

func newTestFixture(t *testing.T, state agent.Session) *testFixture {
	t.Helper()
	f := &testFixture{fixture: newFixture(t), run: newFakeRun(state)}
	f.catalog.WithTests(f.run, nil, nil, nil)
	f.catalog.testWait = 200 * time.Millisecond
	str := func(s string) *string { return &s }
	_, err := f.catalog.Put(context.Background(), agent.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai", Model: "glm-5.3", Mode: agent.ModeSkip,
		Env: []agent.AgentEnvVar{{Key: "ITEM", Value: str("{name}")}, {Key: "AGENT_KEY", Secret: true}}}, person)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

var turnEnd = agent.Session{Turn: agent.TurnEnded, LastMessage: " OK\n", Model: "glm-5.3", Account: "claude-zai-0001"}

func TestAgentTestOneTurn(t *testing.T) {
	f := newTestFixture(t, turnEnd)
	res, err := f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp")
	if err != nil {
		t.Fatal(err)
	}
	want := agent.AgentTestResult{Agent: "glm", Account: "claude:zai", Machine: "mbp", OK: true, Model: "glm-5.3", Observed: "claude-zai-0001", Text: "OK"}
	res.MS = 0
	if res != want {
		t.Fatalf("result = %+v", res)
	}
	if len(f.run.trials) != 1 || !slices.Equal(f.run.stopped, []string{"s-1"}) {
		t.Fatalf("trials = %d, stopped = %v", len(f.run.trials), f.run.stopped)
	}
	req := f.run.trials[0]
	if req.Key != "test:glm" || req.Name != "test-glm" || req.Title != "test · glm" || req.Mode != "plan" || req.Account != "claude:zai" ||
		req.Prompt != "Reply with the word OK." || req.CLI != "claude" || req.Model != "glm-5.3" || req.Profile != "glm" || req.Env["ITEM"] != "test-glm" ||
		req.Secrets["AGENT_KEY"] != (agent.AgentSecretRef{Agent: "glm", Scope: agent.AgentSecretShared}) {
		t.Fatalf("trial = %+v", req)
	}
	if !f.run.dirSeen {
		t.Fatal("the folder was not there at the start")
	}
	if _, err := os.Stat(req.Dir); !os.IsNotExist(err) {
		t.Fatalf("the temp folder stays: %v", err)
	}
}

func TestAgentTestTimeout(t *testing.T) {
	f := newTestFixture(t, agent.Session{})
	f.catalog.testWait = 50 * time.Millisecond
	res, err := f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp")
	if err != nil || res.OK || !strings.Contains(res.Error, "did not end a turn") || len(f.run.stopped) != 1 {
		t.Fatalf("result = %+v, err = %v, stopped = %v", res, err, f.run.stopped)
	}
}

func TestAgentTestFailures(t *testing.T) {
	f := newTestFixture(t, agent.Session{Turn: agent.TurnFailed, LastMessage: "bad key"})
	res, _ := f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp")
	if res.OK || !strings.HasPrefix(res.Error, "The session failed. bad key") {
		t.Fatalf("failed session = %+v", res)
	}
	f.run.err = errors.New("claude:zai cannot run on mbp. Its machines are mba.")
	res, err := f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp")
	if err != nil || res.OK || res.Error != f.run.err.Error() {
		t.Fatalf("start error = %+v, %v", res, err)
	}
	f.run.err, f.run.reused = nil, true
	before := len(f.run.stopped)
	if res, _ = f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp"); res.OK || !strings.Contains(res.Error, "runs now") || len(f.run.stopped) != before {
		t.Fatalf("reused = %+v, stopped = %v", res, f.run.stopped)
	}
	if _, err := f.catalog.Test(context.Background(), "none", agent.AgentTestRequest{Machine: "mbp"}, "mbp"); !app.NotFound.Of(err) {
		t.Fatalf("missing agent: %v", err)
	}
	if _, err := f.catalog.Put(context.Background(), agent.AgentDef{Name: "far", CLI: "claude", RunsOn: []string{"mba"}}, person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.Test(context.Background(), "far", agent.AgentTestRequest{Machine: "mbp"}, "mbp"); !app.Invalid.Of(err) {
		t.Fatalf("runs on: %v", err)
	}
	if _, err := f.catalog.Put(context.Background(), agent.AgentDef{Name: "shell"}, person); err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.Test(context.Background(), "shell", agent.AgentTestRequest{Machine: "mbp"}, "mbp"); !app.Invalid.Of(err) {
		t.Fatalf("no cli: %v", err)
	}
}

func TestAgentTestLimitedFails(t *testing.T) {
	resets := time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)
	f := newTestFixture(t, agent.Session{Turn: agent.TurnLimited, ResetsAt: &resets})
	res, err := f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp")
	if err != nil || res.OK || res.Error != "Usage limit; resets at 2026-12-20T17:44:03Z" || len(f.run.stopped) != 1 {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

func TestAgentTestKicksTheLink(t *testing.T) {
	state := turnEnd
	state.Account = ""
	f := newTestFixture(t, state)
	f.catalog.WithTests(f.run, nil, nil, func() {
		s, _ := f.run.Session("s-1")
		s.Account = "claude-zai-0001"
		f.run.put(s)
	})
	res, err := f.catalog.Test(context.Background(), "glm", agent.AgentTestRequest{Machine: "mbp"}, "mbp")
	if err != nil || !res.OK || res.Observed != "claude-zai-0001" {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}
