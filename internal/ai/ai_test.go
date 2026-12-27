package ai_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/adapter/aiapi"
	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/settings"
)

var (
	person = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
	agent  = event.Actor{Type: event.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
)

type noRows struct{}

func (noRows) Add(context.Context, event.Draft) {}

// fakeCLI is the agent-wire seam: each turn answers reply.
type fakeCLI struct {
	mu    sync.Mutex
	reqs  []agentwire.StartRequest
	steps []string // prompt, permission allow or deny, close
	fail  int      // the next starts that fail
}

func (f *fakeCLI) Start(_ context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	fail := f.fail > 0
	f.fail = max(0, f.fail-1)
	f.mu.Unlock()
	if fail {
		return nil, errors.New("exit status 1")
	}
	return &fakeSession{cli: f, events: make(chan agentwire.Event, 8)}, nil
}

func (f *fakeCLI) Detect(_ context.Context, h agentwire.Harness) (agentwire.Detection, error) {
	return agentwire.Detection{Harness: h, Version: "2.1.0", Supported: true, Ready: true, Auth: agentwire.AuthOK}, nil
}

func (f *fakeCLI) InvalidateDetect(agentwire.Harness) {}

func (f *fakeCLI) step(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, s)
}

func (f *fakeCLI) started() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

type fakeSession struct {
	agentwire.Session
	cli    *fakeCLI
	events chan agentwire.Event
}

func (s *fakeSession) Prompt(context.Context, agentwire.Prompt) error {
	s.cli.step("prompt")
	s.events <- agentwire.Event{Type: agentwire.EventPermission, Permission: &agentwire.Permission{ID: "p1"}}
	result := &agentwire.Result{Text: "from the CLI"}
	result.Usage.Input, result.Usage.Output = 7, 2
	s.events <- agentwire.Event{Type: agentwire.EventResult, Result: result}
	return nil
}

func (s *fakeSession) AnswerPermission(_ context.Context, _ string, d agentwire.Decision) error {
	s.cli.step(map[bool]string{true: "allow", false: "deny"}[d.Allow])
	return nil
}

func (s *fakeSession) Events() <-chan agentwire.Event { return s.events }

func (s *fakeSession) Close(context.Context) error {
	s.cli.step("close")
	return nil
}

// spends keeps the costs of the calls with the key.
type spends []ai.Spend

func (s *spends) AddSpend(_ context.Context, in ai.Spend) error {
	*s = append(*s, in)
	return nil
}

type limits agentdef.AgentAccountsPage

func (l *limits) Page() agentdef.AgentAccountsPage { return agentdef.AgentAccountsPage(*l) }

// env is a client on real settings, a real secret file and a real usage table. The AI service is a local server.
type env struct {
	t     *testing.T
	o     ai.Options
	c     *ai.Client
	book  *settings.Book
	cli   *fakeCLI
	spend *spends
	log   *bytes.Buffer
	url   string
	clock time.Time
	slept []time.Duration

	mu     sync.Mutex
	calls  []string // the bodies of the calls of the AI service
	status int
	reply  string
}

const openAIReply = `{"id":"r1","model":"m-1","choices":[{"message":{"content":"from the API"}}],
	"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}`

const anthropicReply = `{"id":"r2","model":"m-2","content":[{"type":"text","text":"from the API"}],
	"usage":{"input_tokens":6,"output_tokens":3,"cache_read_input_tokens":4}}`

// openCore opens the core.db of the folder dir.
func openCore(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// newEnv sets engine over the values of a set up key engine, as a person does, and keeps a key.
func newEnv(t *testing.T, engine map[string]any) *env {
	t.Helper()
	e := &env{t: t, cli: &fakeCLI{}, log: &bytes.Buffer{}, clock: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), status: 200, reply: openAIReply}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		defer e.mu.Unlock()
		e.calls = append(e.calls, string(b))
		w.WriteHeader(e.status)
		_, _ = io.WriteString(w, e.reply)
	}))
	t.Cleanup(hs.Close)
	e.url = hs.URL + "/v1"
	dir := t.TempDir()
	var err error
	if e.book, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}}); err != nil {
		t.Fatal(err)
	}
	values := map[string]any{"enabled": true, "engine": "apiKey", "format": "openai", "baseURL": e.url, "model": "m"}
	maps.Copy(values, engine)
	e.set(person, values)
	e.spend = &spends{}
	e.o = ai.Options{DB: openCore(t, dir), Settings: e.book, Vault: secret.NewKeychain(nil, "", "oversire.ai", filepath.Join(dir, "secrets"), nil),
		Key: aiapi.New(hs.Client()), Start: e.cli, Limits: &limits{}, Usage: e.spend, Machine: func() string { return "mbp" },
		Now:   func() time.Time { return e.clock },
		Sleep: func(_ context.Context, d time.Duration) error { e.slept = append(e.slept, d); return nil },
		Log:   slog.New(slog.NewTextHandler(e.log, nil))}
	e.c = ai.New(t.Context(), e.o)
	if err := e.c.SetKey(context.Background(), ai.AIKeySet{Key: "test-key-0001"}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) set(who event.Actor, values map[string]any) {
	e.t.Helper()
	if _, err := e.book.Edit(context.Background(), who, settings.Engine, func(m map[string]any) error {
		maps.Copy(m, values)
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) requests() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

func (e *env) answer(status int, reply string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status, e.reply = status, reply
}

func task(id, text string) ai.AITask {
	return ai.AITask{Schema: 1, ID: id, Kind: "tidy", Input: ai.AIInput{Text: text}}
}

func (e *env) run(auto bool) (ai.AIResult, error) {
	run := e.c.Run
	if auto {
		run = e.c.RunAuto
	}
	return run(context.Background(), task("tidy:1", "text"))
}

var cliFirst = map[string]any{"engine": "localCLI", "cliHarness": "claude"}

func with(base map[string]any, more ...any) map[string]any {
	out := maps.Clone(base)
	for i := 0; i < len(more); i += 2 {
		out[more[i].(string)] = more[i+1]
	}
	return out
}

func TestRun(t *testing.T) {
	full := &limits{Accounts: []agentdef.AgentAccount{{Harness: "claude",
		Origins: []agentdef.AgentAccountOrigin{{Kind: agentdef.OriginLogin, Home: agentdef.OriginHomeUser, Machine: "mbp"}},
		Limits:  &agentdef.AgentLimits{Windows: []agentdef.AgentLimitWindow{{UsedPercent: 95}}}}}}
	for _, tc := range []struct {
		name   string
		engine map[string]any
		set    func(e *env)
		by     string // the engine of the answer; "" is an error
		err    string
		calls  int // to the AI service
		starts int // of the CLI
		text   string
		waits  int // second tries
	}{
		{name: "OpenAI format", by: "api-key", calls: 2},
		{name: "Anthropic format", engine: map[string]any{"format": "anthropic"}, set: func(e *env) { e.answer(200, anthropicReply) }, by: "api-key", calls: 2},
		{name: "CLI first", engine: cliFirst, by: "local-cli", starts: 2},
		{name: "CLI cannot run, then the key", engine: cliFirst, set: func(e *env) { e.cli.fail = 9 }, by: "api-key", calls: 2, starts: 1},
		{name: "CLI cannot run, then wait and one more try", engine: with(cliFirst, "fallback", "wait"), set: func(e *env) {
			if _, err := e.run(false); err != nil {
				e.t.Fatal(err)
			}
			e.cli.fail = 1
		}, by: "local-cli", starts: 4, waits: 1},
		{name: "a CLI that is not permitted, then the key", engine: with(cliFirst, "cliHarness", "codex"), by: "api-key", calls: 2},
		{name: "a CLI that is not permitted, with wait", engine: with(cliFirst, "cliHarness", "codex", "fallback", "wait"),
			err: "codex cannot run with its tools off. Choose claude, or set an API key."},
		{name: "plan window at the limit", engine: with(cliFirst, "fallback", "wait"), set: func(e *env) {
			e.o.Limits = full
			e.c = ai.New(t.Context(), e.o)
		}, err: "plan window is at 95%. Jobs pause above 90%.", waits: 1},
		{name: "AI off", engine: map[string]any{"enabled": false}, err: "Set up AI in Settings → AI."},
		{name: "no model", engine: map[string]any{"model": ""}, err: "The AI service needs an address and a model."},
		{name: "too long", text: strings.Repeat("a", 200_001), err: "The AI task is too long"},
		{name: "a failed Test waits", set: func(e *env) {
			e.answer(401, `{"error":{"message":"bad key"}}`)
			if _, err := e.run(false); err == nil {
				e.t.Fatal("the Test passed")
			}
			e.answer(200, openAIReply)
		}, err: "HTTP 401: bad key", calls: 1},
		{name: "a failed Test goes on after one hour", set: func(e *env) {
			e.answer(401, `{}`)
			_, _ = e.run(false)
			e.answer(200, openAIReply)
			e.clock = e.clock.Add(time.Hour)
		}, by: "api-key", calls: 3},
		{name: "new values have no Test", set: func(e *env) {
			if _, err := e.run(false); err != nil {
				e.t.Fatal(err)
			}
			e.set(person, map[string]any{"model": "other"})
		}, by: "api-key", calls: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.engine)
			if tc.set != nil {
				tc.set(e)
			}
			e.slept = nil
			res, err := e.c.Run(context.Background(), task("tidy:1", cmp.Or(tc.text, "text")))
			if tc.by != "" && (err != nil || res.Engine != tc.by || res.Task != "tidy:1" || res.Text == "" || res.Usage == nil) {
				t.Fatalf("%+v %v", res, err)
			}
			if tc.by == "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("%+v %v", res, err)
			}
			if n, m := len(e.requests()), e.cli.started(); n != tc.calls || m != tc.starts {
				t.Fatalf("%d calls of the service, %d starts", n, m)
			}
			if !slices.Equal(e.slept, slices.Repeat([]time.Duration{2 * time.Minute}, tc.waits)) {
				t.Fatal(e.slept)
			}
		})
	}
}

// Only claude starts, with its tools off and with a small environment.
func TestLocalJob(t *testing.T) {
	for name, v := range map[string]string{"AWS_SECRET_ACCESS_KEY": "aws", "GH_TOKEN": "gh", "ANTHROPIC_API_KEY": "sk", "PI_CONFIG": "pi", "LC_ALL": "C"} {
		t.Setenv(name, v)
	}
	args := map[agentwire.Harness]string{
		agentwire.Claude: "--tools  --setting-sources  --strict-mcp-config --disable-slash-commands",
	}
	logins := map[agentwire.Harness]string{agentwire.Claude: "ANTHROPIC_API_KEY"}
	for _, h := range agentwire.Harnesses() {
		t.Run(string(h), func(t *testing.T) {
			e := newEnv(t, with(cliFirst, "cliHarness", string(h), "fallback", "wait", "cliModel", "small"))
			res, err := e.run(false)
			want, permitted := args[h]
			if !permitted {
				if err == nil || e.cli.started() != 0 {
					t.Fatalf("%+v %v %d", res, err, e.cli.started())
				}
				return
			}
			req := e.cli.reqs[1]
			if err != nil || res.Text != "from the CLI" || strings.Join(req.ExtraArgs, " ") != want || req.OneShot || req.Model != "small" ||
				req.Permissions.Mode != agentwire.PermissionAsk || !strings.HasSuffix(req.Instructions, "Answer in text only. You have no tools.") {
				t.Fatalf("%+v %v %q %+v", res, err, req.ExtraArgs, req)
			}
			if _, err := os.Stat(req.WorkingDir); !os.IsNotExist(err) {
				t.Fatal("the folder of the job stayed")
			}
			if steps := []string{"prompt", "deny", "close"}; !slices.Equal(e.cli.steps, append(slices.Clone(steps), steps...)) {
				t.Fatal(e.cli.steps)
			}
			for _, name := range []string{"AWS_SECRET_ACCESS_KEY", "GH_TOKEN", "ANTHROPIC_API_KEY", "PI_CONFIG"} {
				emptied, set := req.Env[name]
				if kept := name == logins[h]; kept == set || emptied != "" {
					t.Fatal(name, emptied, set)
				}
			}
			for _, name := range []string{"PATH", "HOME", "LC_ALL"} {
				if _, set := req.Env[name]; set {
					t.Fatal(name)
				}
			}
			if req.Env["OVERSIRE_SESSION"] != ai.AIJobSession {
				t.Fatal(req.Env["OVERSIRE_SESSION"])
			}
		})
	}
}

// The key goes only to an address that a person set or tested.
func TestAddress(t *testing.T) {
	const changed = "The address of the AI service changed. A person must run: oversire ai test"
	for _, tc := range []struct {
		name string
		do   func(e *env, other string)
		err  string
		sent int // to the other address
	}{
		{name: "a pair of a person", do: func(e *env, other string) { e.set(person, map[string]any{"baseURL": other}) }, sent: 2},
		{name: "a pair of an agent", do: func(e *env, other string) { e.set(agent, map[string]any{"baseURL": other}) }, err: changed},
		{name: "a pair of an agent that a person tested", do: func(e *env, other string) {
			e.set(agent, map[string]any{"baseURL": other})
			if _, err := e.c.Test(context.Background(), ""); err != nil {
				e.t.Fatal(err)
			}
		}, sent: 2},
		{name: "a pair that came with a key", do: func(e *env, other string) {
			e.set(agent, map[string]any{"baseURL": other})
			if err := e.c.SetKey(context.Background(), ai.AIKeySet{Key: "test-key-0001", Format: "openai", BaseURL: other}); err != nil {
				e.t.Fatal(err)
			}
		}, sent: 2},
		{name: "the pair back", do: func(e *env, other string) {
			e.set(agent, map[string]any{"baseURL": other})
			e.set(agent, map[string]any{"baseURL": e.url})
		}},
		{name: "a new model of an agent", do: func(e *env, _ string) { e.set(agent, map[string]any{"model": "other"}) }},
		{name: "the agent CLI goes on", do: func(e *env, other string) {
			e.set(agent, map[string]any{"baseURL": other, "engine": "localCLI", "cliHarness": "claude"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent int
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sent++
				_, _ = io.WriteString(w, openAIReply)
			}))
			defer other.Close()
			e := newEnv(t, nil)
			tc.do(e, other.URL+"/v1")
			_, err := e.run(false)
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || err.Error() != tc.err) || sent != tc.sent {
				t.Fatalf("%v, %d calls of the other address", err, sent)
			}
		})
	}
}

func TestDayLimit(t *testing.T) {
	e := newEnv(t, nil)
	auto := func(kind string, n int) (failed int) {
		t.Helper()
		for range n {
			if _, err := e.c.RunAuto(context.Background(), ai.AITask{ID: kind, Kind: kind}); err != nil {
				if !errors.As(err, new(ai.UnavailableError)) {
					t.Fatal(err)
				}
				failed++
			}
		}
		return failed
	}
	if n := auto("status", 201); n != 1 {
		t.Fatalf("status: %d refused", n)
	}
	if n := auto("tidy", 100); n != 0 {
		t.Fatalf("tidy: %d refused", n)
	}
	e.c = ai.New(t.Context(), e.o) // the count survives a restart
	if n := auto("tidy", 1); n != 1 {
		t.Fatal("call 301 ran")
	}
	if _, err := e.run(false); err != nil {
		t.Fatal("a task of a person counts to no limit: ", err)
	}
	if d := e.c.State(context.Background()).Today; d.Automatic != 300 || d.Calls != 301 || d.Limit != 300 || d.Input != 302*10 {
		t.Fatalf("%+v", d)
	}
	e.clock = e.clock.Add(24 * time.Hour)
	if n := auto("status", 1); n != 0 {
		t.Fatal("the next day has no room")
	}
	// A count that is not saved gives no automatic call.
	if err := e.o.DB.Close(); err != nil {
		t.Fatal(err)
	}
	e.c = ai.New(t.Context(), e.o)
	before := len(e.requests())
	if n := auto("tidy", 1); n != 1 || len(e.requests()) != before {
		t.Fatal("a call ran with no saved count")
	}
}

func TestMoveStateCopiesTheOldFileOneTime(t *testing.T) {
	e := newEnv(t, nil)
	data := t.TempDir()
	file := filepath.Join(data, "ai.json")
	e.o.DB = openCore(t, data)
	start := func(body string) ai.Day {
		t.Helper()
		if body != "" {
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := ai.MoveState(t.Context(), data, e.o.DB); err != nil {
			t.Fatal(err)
		}
		return ai.New(t.Context(), e.o).State(t.Context()).Today
	}
	if d := start(""); d.Calls != 0 {
		t.Fatalf("no file: %+v", d)
	}
	old := func(calls int) string {
		return fmt.Sprintf(`{"date":%q,"today":{"calls":%d,"input":40}}`, e.clock.Format(time.DateOnly), calls)
	}
	if d := start(old(7)); d.Calls != 7 || d.Input != 40 {
		t.Fatalf("copy: %+v", d)
	}
	if d := start(old(9)); d.Calls != 7 {
		t.Fatalf("second start: %+v", d)
	}
	// A bad file and a file that does not read do not stop the start.
	data = t.TempDir()
	file = filepath.Join(data, "ai.json")
	e.o.DB = openCore(t, data)
	if d := start("{not json"); d.Calls != 0 || !strings.Contains(e.log.String(), "cannot read the state") {
		t.Fatalf("bad file: %+v", d)
	}
	data = t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "ai.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if d := start(""); d.Calls != 0 {
		t.Fatalf("unreadable file: %+v", d)
	}
}

func TestRunHidesSecrets(t *testing.T) {
	e := newEnv(t, nil)
	e.o.Secrets = func() []string { return []string{"vendor-value-42", "short"} }
	e.c = ai.New(t.Context(), e.o)
	shaped := "ghp_abcdefghij0123456789"
	_, err := e.c.Run(context.Background(), task("tidy:1", "key test-key-0001 and vendor-value-42 and "+shaped+" and password: hunter22 and a short line"))
	if err != nil {
		t.Fatal(err)
	}
	e.answer(500, `{"error":"the key test-key-0001 is wrong"}`)
	_, err = e.c.Run(context.Background(), task("tidy:2", "text"))
	if err == nil {
		t.Fatal("no error")
	}
	body := e.requests()[1]
	for _, secret := range []string{"test-key-0001", "vendor-value-42", shaped, "hunter22"} {
		if strings.Contains(body, secret) || strings.Contains(e.log.String(), secret) || strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: %s\n%s\n%v", secret, body, e.log, err)
		}
	}
	if !strings.Contains(body, "[secret]") || !strings.Contains(body, "a short line") {
		t.Fatal(body)
	}
}

// A call with the key gives the cost of its reply. The id of the reply makes the row. A call of a CLI gives none.
func TestKeySpend(t *testing.T) {
	e := newEnv(t, nil)
	if _, err := e.c.Test(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	e.answer(200, strings.Replace(openAIReply, "r1", "r9", 1))
	in := task("tidy:1", "text")
	in.Subject = &event.SubjectRef{Kind: "item", Ref: json.RawMessage(`{"key":"ACME-1"}`)}
	for range 2 {
		if _, err := e.c.Run(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	e.set(person, cliFirst)
	if _, err := e.run(false); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range *e.spend {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{"api-key:r1", "api-key:r9", "api-key:r9"}) {
		t.Fatal(ids)
	}
	want := ai.Spend{ID: "api-key:r9", Harness: "api-key", Session: "ai-jobs", Model: "m-1", Item: "ACME-1", At: e.clock,
		Input: 6, Output: 3, CacheRead: 4}
	if got := (*e.spend)[1]; got != want {
		t.Fatalf("%+v", got)
	}
}
