package ai_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

var (
	person = server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}
	agent  = server.Who{Type: wire.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
)

type noRows struct{}

func (noRows) AddFor(wire.DaemonSession, wire.EventDraft) {}

// fakeCLI is the agent-wire seam: each turn answers reply.
type fakeCLI struct {
	mu      sync.Mutex
	reqs    []agentwire.StartRequest
	steps   []string // prompt, permission allow or deny, close
	fail    int      // the next starts that fail
	release chan struct{}
}

func (f *fakeCLI) Start(_ context.Context, req agentwire.StartRequest) (agentwire.Session, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	fail, release := f.fail > 0, f.release
	f.fail = max(0, f.fail-1)
	f.mu.Unlock()
	if release != nil {
		<-release
	}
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

type limits wire.AgentAccountsPage

func (l *limits) Page() wire.AgentAccountsPage { return wire.AgentAccountsPage(*l) }

type call struct {
	path, auth, body string
}

// env is a client on real settings, a real secret file and a real usage table. The AI service is a local server.
type env struct {
	t     *testing.T
	o     ai.Options
	c     *ai.Client
	book  *settings.Book
	cli   *fakeCLI
	rows  *events.Store
	log   *bytes.Buffer
	url   string
	clock time.Time
	slept []time.Duration

	mu     sync.Mutex
	calls  []call
	status int
	reply  string
}

const openAIReply = `{"id":"r1","model":"m-1","choices":[{"message":{"content":"from the API"}}],
	"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}`

const anthropicReply = `{"id":"r2","model":"m-2","content":[{"type":"text","text":"from the API"}],
	"usage":{"input_tokens":6,"output_tokens":3,"cache_read_input_tokens":4}}`

// newEnv sets engine over the values of a set up key engine, as a person does, and keeps a key.
func newEnv(t *testing.T, engine map[string]any) *env {
	t.Helper()
	e := &env{t: t, cli: &fakeCLI{}, log: &bytes.Buffer{}, clock: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), status: 200, reply: openAIReply}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		defer e.mu.Unlock()
		e.calls = append(e.calls, call{r.URL.Path, r.Header.Get("Authorization") + r.Header.Get("x-api-key"), string(b)})
		w.WriteHeader(e.status)
		io.WriteString(w, e.reply)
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
	if e.rows, err = events.Open(filepath.Join(dir, "events.db"), time.Now); err != nil {
		t.Fatal(err)
	}
	e.o = ai.Options{Path: filepath.Join(dir, "ai.json"), Settings: e.book, Vault: agentsecret.NewKeychain(nil, "", "oversire.ai", filepath.Join(dir, "secrets"), nil),
		HTTP: hs.Client(), Start: e.cli, Limits: &limits{}, Usage: e.rows, Machine: func() string { return "mbp" },
		Now:   func() time.Time { return e.clock },
		Sleep: func(_ context.Context, d time.Duration) error { e.slept = append(e.slept, d); return nil },
		Log:   slog.New(slog.NewTextHandler(e.log, nil))}
	e.c = ai.New(e.o)
	if err := e.c.SetKey(context.Background(), wire.AIKeySet{Key: "test-key-0001"}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) set(who server.Who, values map[string]any) {
	e.t.Helper()
	if _, err := e.book.Edit(context.Background(), who, settings.Engine, func(m map[string]any) error {
		maps.Copy(m, values)
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) requests() []call {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.calls)
}

func (e *env) answer(status int, reply string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status, e.reply = status, reply
}

func task(id, text string) wire.AITask {
	return wire.AITask{Schema: 1, ID: id, Kind: "tidy", Input: wire.AIInput{Text: text}}
}

func (e *env) run(auto bool) (wire.AIResult, error) {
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
	full := &limits{Accounts: []wire.AgentAccount{{Harness: "claude",
		Origins: []wire.AgentAccountOrigin{{Kind: wire.OriginLogin, Home: wire.OriginHomeUser, Machine: "mbp"}},
		Limits:  &wire.AgentLimits{Windows: []wire.AgentLimitWindow{{UsedPercent: 95}}}}}}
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
			err: "codex cannot run with its tools off. Choose claude or pi, or set an API key."},
		{name: "plan window at the limit", engine: with(cliFirst, "fallback", "wait"), set: func(e *env) {
			e.o.Limits = full
			e.c = ai.New(e.o)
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

// The request of each format has the path, the key and the limit of the format.
func TestKeyRequest(t *testing.T) {
	for _, tc := range []struct{ format, reply, path, auth, want string }{
		{"openai", openAIReply, "/v1/chat/completions", "Bearer test-key-0001", `"reasoning_effort":"low"`},
		{"anthropic", anthropicReply, "/v1/messages", "test-key-0001", `"max_tokens":`},
	} {
		t.Run(tc.format, func(t *testing.T) {
			e := newEnv(t, map[string]any{"format": tc.format})
			e.answer(200, tc.reply)
			res, err := e.run(false)
			if err != nil || res.Text != "from the API" || res.Usage.Input != 10 || res.Usage.Output != 3 || *res.Usage.Cached != 4 {
				t.Fatalf("%+v %v", res, err)
			}
			got := e.requests()[1]
			if got.path != tc.path || got.auth != tc.auth || !strings.Contains(got.body, tc.want) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// Only claude and pi start, each with its tools off and with a small environment.
func TestLocalJob(t *testing.T) {
	for name, v := range map[string]string{"AWS_SECRET_ACCESS_KEY": "aws", "GH_TOKEN": "gh", "ANTHROPIC_API_KEY": "sk", "PI_CONFIG": "pi", "LC_ALL": "C"} {
		t.Setenv(name, v)
	}
	args := map[agentwire.Harness]string{
		agentwire.Claude: "--tools  --setting-sources  --strict-mcp-config --disable-slash-commands",
		agentwire.Pi:     "--no-tools --no-extensions --no-mcp --no-skills --no-context-files",
	}
	logins := map[agentwire.Harness]string{agentwire.Claude: "ANTHROPIC_API_KEY", agentwire.Pi: "PI_CONFIG"}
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
			if req.Env["OVERSIRE_SESSION"] != wire.AIJobSession {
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
			if err := e.c.SetKey(context.Background(), wire.AIKeySet{Key: "test-key-0001", Format: "openai", BaseURL: other}); err != nil {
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
				io.WriteString(w, openAIReply)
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
			if _, err := e.c.RunAuto(context.Background(), wire.AITask{ID: kind, Kind: kind}); err != nil {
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
	e.c = ai.New(e.o) // the count survives a restart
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
	e.o.Path = filepath.Join(e.o.Path, "no", "ai.json")
	e.c = ai.New(e.o)
	before := len(e.requests())
	if n := auto("tidy", 1); n != 1 || len(e.requests()) != before {
		t.Fatal("a call ran with no saved count")
	}
}

func (e *env) spec(id string) action.Spec {
	e.t.Helper()
	for _, s := range e.c.Actions() {
		if s.ID == id {
			return s
		}
	}
	e.t.Fatal("no action " + id)
	return action.Spec{}
}

func TestTaskAgain(t *testing.T) {
	e := newEnv(t, with(cliFirst, "fallback", "wait"))
	ask := func(ctx context.Context, id string) (action.Answer, error) {
		b, _ := json.Marshal(task(id, "text"))
		return e.spec("ai.task").Run(ctx, action.Call{Args: b})
	}
	if _, err := ask(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	// The call ends before the task. The task goes on.
	short := func(id string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, err := ask(ctx, id); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	release := make(chan struct{})
	e.cli.release = release
	short("b")
	joined := make(chan action.Answer)
	go func() {
		res, err := ask(context.Background(), "b")
		if err != nil {
			t.Error(err)
		}
		joined <- res
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	first := <-joined
	again, err := ask(context.Background(), "b")
	if err != nil || first.Summary != "from the CLI" || again.Summary != first.Summary || e.cli.started() != 3 {
		t.Fatalf("%q %q %v, %d starts", first.Summary, again.Summary, err, e.cli.started())
	}
	if _, err := ask(context.Background(), "c"); err != nil || e.cli.started() != 4 {
		t.Fatal(err, e.cli.started())
	}
	// Nobody waits: the failed task has no second try.
	held := make(chan struct{})
	e.cli.release, e.cli.fail = held, 1
	short("d")
	close(held)
	time.Sleep(100 * time.Millisecond)
	if _, err := ask(context.Background(), "d"); err == nil || e.cli.started() != 5 {
		t.Fatal(err, e.cli.started())
	}
}

func TestRunHidesSecrets(t *testing.T) {
	e := newEnv(t, nil)
	e.o.Secrets = func() []string { return []string{"vendor-value-42", "short"} }
	e.c = ai.New(e.o)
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
	body := e.requests()[1].body
	for _, secret := range []string{"test-key-0001", "vendor-value-42", shaped, "hunter22"} {
		if strings.Contains(body, secret) || strings.Contains(e.log.String(), secret) || strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: %s\n%s\n%v", secret, body, e.log, err)
		}
	}
	if !strings.Contains(body, "[secret]") || !strings.Contains(body, "a short line") {
		t.Fatal(body)
	}
}

// A call with the key gives one usage row for a reply. A call of a CLI gives none.
func TestKeyUsageRow(t *testing.T) {
	e := newEnv(t, nil)
	if _, err := e.c.Test(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	e.answer(200, strings.Replace(openAIReply, "r1", "r9", 1))
	in := task("tidy:1", "text")
	in.Subject = &wire.SubjectRef{Kind: "item", Ref: json.RawMessage(`{"key":"ACME-1"}`)}
	for range 2 {
		if _, err := e.c.Run(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	e.set(person, cliFirst)
	if _, err := e.run(false); err != nil {
		t.Fatal(err)
	}
	page, err := e.rows.UsageTail(context.Background(), 0, 10)
	// One row for the Test and one for the two calls with the same reply id.
	if err != nil || len(page.Rows) != 2 {
		t.Fatalf("%+v %v", page, err)
	}
	r := page.Rows[1]
	if r.ID != "api-key:r9" || r.Harness != "api-key" || r.Session != "ai-jobs" || r.Phase != wire.UsageOther || r.Model != "m-1" || r.Item != "ACME-1" ||
		r.Machine != "mbp" || r.Tokens != (wire.TokenCounts{Input: 6, Output: 3, CacheRead: 4}) {
		t.Fatalf("%+v", r)
	}
}

func TestAIActions(t *testing.T) {
	e := newEnv(t, nil)
	book := action.NewBook(action.Options{Machine: "mbp", Log: slog.New(slog.DiscardHandler), AppHere: func() bool { return false }})
	book.Add(e.c.Actions()...)
	mux := http.NewServeMux()
	for _, r := range append(book.Routes(), e.c.Routes()...) {
		if r.Pattern == "PUT /v1/ai/key" && r.Access != server.HostOnly {
			t.Fatal("the key route is open to other machines")
		}
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), server.Caller{Loopback: true})))
	}))
	defer hs.Close()
	for _, tc := range []struct {
		name, method, path, body string
		agent                    bool
		code                     int
		want                     string
	}{
		{name: "status", method: "POST", path: "/v1/actions/ai.status", body: `{}`, code: 200, want: `"keyPrint"`},
		{name: "clis", method: "POST", path: "/v1/actions/ai.clis", body: `{}`, code: 200,
			want: `"harness":"codex","name":"Codex","version":"2.1.0","supported":true,"ready":true,"login":"ok","detail":"codex cannot run with its tools off.`},
		{name: "test", method: "POST", path: "/v1/actions/ai.test", body: `{}`, code: 200, want: "The Test passed in"},
		{name: "test of an agent", method: "POST", path: "/v1/actions/ai.test", body: `{"agent":"claude s1"}`, code: 200, want: `"status":"notAllowed"`},
		{name: "task of a CLI", method: "POST", path: "/v1/actions/ai.task", body: `{}`, code: 200, want: `"status":"notAllowed"`},
		{name: "half a pair", method: "PUT", path: "/v1/ai/key", body: `{"key":"new-key-0002","format":"openai"}`, code: 400, want: "not valid"},
		{name: "key of an agent", method: "PUT", path: "/v1/ai/key", body: `{"key":"new-key-0002"}`, agent: true, code: 403, want: "An agent cannot set the AI key."},
		{name: "new key", method: "PUT", path: "/v1/ai/key", body: `{"key":"new-key-0002"}`, code: 204},
		{name: "delete the key", method: "PUT", path: "/v1/ai/key", body: `{"key":""}`, code: 204},
		{name: "status with no key", method: "POST", path: "/v1/actions/ai.status", body: `{}`, code: 200, want: "No API key is set."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, hs.URL+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.agent {
				req.Header.Set(server.AgentHeader, "claude s1")
			}
			before := len(e.requests())
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.code || !strings.Contains(string(b), tc.want) || strings.Contains(string(b), "-key-000") {
				t.Fatalf("%d %s", resp.StatusCode, b)
			}
			if strings.Contains(tc.name, "of an agent") && len(e.requests()) != before {
				t.Fatal("an agent sent the key")
			}
		})
	}
}
