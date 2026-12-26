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
	"github.com/oversire/cli/internal/fleet"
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

func TestAgentTestOtherMachine(t *testing.T) {
	f := newTestFixture(t, turnEnd)
	srv := serve(t, f.catalog, nil, loopback)
	code, body := send(t, srv.URL, "POST", "/v1/agents/glm/test", `{"machine":"mba"}`)
	if code != 400 || !strings.Contains(body, "Run the test on that machine") || len(f.run.trials) != 0 {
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

// fakeHome answers the read of an agent from home with one result.
type fakeHome struct {
	err   error
	asked []string
}

func (h *fakeHome) Do(_ context.Context, method, url, token string, _, out any) error {
	h.asked = append(h.asked, method+" "+url+" "+token)
	if h.err == nil {
		*out.(*agent.AgentView) = agent.AgentView{Def: agent.AgentDef{Name: "a b", CLI: "claude", Account: "claude:zai"}}
	}
	return h.err
}

func TestAgentTestReadsFromHome(t *testing.T) {
	for _, c := range []struct {
		name, base string
		err        error
		want       string // the error; empty: the test runs
	}{
		{name: "home gives the agent", base: "http://home"},
		{name: "no address", want: "This daemon cannot reach home to read the agent."},
		{name: "no answer", base: "http://home", err: fleet.ErrDown, want: "This daemon cannot reach home to read the agent."},
		{name: "not there", base: "http://home", err: &fleet.RemoteError{Code: 404}, want: "No agent a b."},
		{name: "refused", base: "http://home", err: &fleet.RemoteError{Code: 500, Text: "disk"}, want: "Home refused to give the agent a b: 500."},
		{name: "a bad answer", base: "http://home", err: fleet.ErrBadAnswer, want: "Home gave an answer that is not valid."},
	} {
		t.Run(c.name, func(t *testing.T) {
			member, run, home := newFixture(t), newFakeRun(turnEnd), &fakeHome{err: c.err}
			member.catalog.WithTests(run, fakeFinder{c.base}, home, nil)
			res, err := member.catalog.Test(context.Background(), "a b", agent.AgentTestRequest{Machine: "mba"}, "mba")
			if c.want != "" {
				if err == nil || err.Error() != c.want || app.NotFound.Of(err) != (c.name == "not there") || len(run.trials) != 0 {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || !res.OK || len(run.trials) != 1 || run.trials[0].Account != "claude:zai" ||
				!slices.Equal(home.asked, []string{"GET http://home/v1/agents/a%20b token"}) {
				t.Fatalf("result = %+v, err = %v, asked = %v", res, err, home.asked)
			}
		})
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
