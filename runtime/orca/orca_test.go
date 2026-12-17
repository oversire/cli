package orca

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/wire"
)

// replay answers with recorded CLI output, keyed by the first two arguments. The last answer repeats.
type replay struct {
	mu      sync.Mutex
	answers map[string][]string
	calls   [][]string
}

func newReplay() *replay { return &replay{answers: map[string][]string{}} }

func (r *replay) on(command string, replies ...string) { r.answers[command] = replies }

func (r *replay) Run(_ context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, args)
	key := strings.Join(args[:2], " ")
	list := r.answers[key]
	if len(list) == 0 {
		return nil, []byte("unknown command " + key), errors.New("exit status 1")
	}
	out := list[0]
	if len(list) > 1 {
		r.answers[key] = list[1:]
	}
	return []byte(out), nil, nil
}

func (r *replay) args(command string) [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out [][]string
	for _, c := range r.calls {
		if strings.Join(c[:2], " ") == command {
			out = append(out, c)
		}
	}
	return out
}

func recorded(t *testing.T, name string) string {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func setup() (*Orca, *replay) {
	r := newReplay()
	o := New("/bin/orca", r)
	o.shellWait = 0
	o.sendWait = 0
	return o, r
}

func TestStartInANewWorkspaceUsesTheShell(t *testing.T) {
	o, r := setup()
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"c1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`,
		`{"ok":true,"result":{"terminals":[{"handle":"h1","worktreeId":"c1","title":"zsh","tabId":"t1","leafId":"l1"}]}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":false}}}`, `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal send", `{"ok":true,"result":{}}`, `{"ok":true,"result":{"send":{"prompt":{"stages":["typed","turn_started"]}}}}`)

	// The daemon ignores the environment: it talks only to its own Orca.
	st, err := o.Launch(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Note: "https://x/ENG-4", Agent: "claude", Prompt: "go",
		Environment: "mbp", BaseBranch: "release/1"})
	if err != nil {
		t.Fatal(err)
	}
	want := wire.SessionRef{Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: "orca", ID: "local"}, ID: "c1"}, ID: "h1"}
	if st.Session != want || st.PaneKey != "t1:l1" || !st.TurnStarted {
		t.Fatalf("started %#v", st)
	}
	create := r.args("worktree create")[0]
	if !slices.Equal(create, []string{"worktree", "create", "--repo", "path:/w", "--name", "ENG-4", "--comment", "https://x/ENG-4", "--base-branch", "release/1", "--json"}) {
		t.Fatalf("create %q", create)
	}
	noEnvironment(t, r)
	sends := r.args("terminal send")
	if len(sends) != 2 || sends[0][5] != "claude -n 'ENG-4'" || sends[1][5] != "go" {
		t.Fatalf("sends %q", sends)
	}
	if !slices.Contains(sends[1], "--wait-submit") {
		t.Fatal("the prompt waits for the submit")
	}
	if len(r.args("terminal wait")) != 2 {
		t.Fatal("a second wait for a cold start")
	}
}

// existing sets up a workspace with a live agent terminal, ready for the prompt.
func existing(r *replay) {
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[{"worktreeId":"c1","path":"/w","displayName":"ENG-4"}]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h2","worktreeId":"c1","tabId":"t2","leafId":"l1"}}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal close", `{"ok":true,"result":{}}`)
}

const notSent = `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca could not verify prompt-delivery support, so no input was sent."}}`

func TestPromptSendTriesAgainWhenOrcaSentNothing(t *testing.T) {
	o, r := setup()
	existing(r)
	r.on("terminal send", notSent, `{"ok":true,"result":{"send":{"prompt":{"stages":["typed","turn_started"]}}}}`)
	st, err := o.Launch(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"})
	if err != nil || !st.TurnStarted {
		t.Fatalf("started %#v, %v", st, err)
	}
	if n := len(r.args("terminal send")); n != 2 {
		t.Fatalf("sends = %d, want 2", n)
	}
	if len(r.args("terminal close")) != 0 {
		t.Fatal("a launch that worked closed its terminal")
	}
}

func TestFailedPromptClosesTheTerminal(t *testing.T) {
	o, r := setup()
	existing(r)
	r.on("terminal send", notSent)
	_, err := o.Launch(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"})
	want := "The agent started in ENG-4, but Orca did not send the prompt: Orca could not verify prompt-delivery support, so no input was sent. (runtime_unavailable) OverSire closed the new terminal."
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v", err)
	}
	if n := len(r.args("terminal send")); n != 3 {
		t.Fatalf("sends = %d, want 3", n)
	}
	if c := r.args("terminal close"); len(c) != 1 || c[0][3] != "h2" {
		t.Fatalf("close %q", c)
	}
}

func TestOtherSendErrorsFailAtOnce(t *testing.T) {
	o, r := setup()
	existing(r)
	r.on("terminal send", `{"ok":false,"error":{"code":"terminal_not_found","message":"no terminal h2"}}`)
	r.on("terminal close", `{"ok":false,"error":{"code":"terminal_not_found","message":"no terminal h2"}}`)
	_, err := o.Launch(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"})
	if err == nil || !strings.HasSuffix(err.Error(), "The new terminal is still open in Orca.") {
		t.Fatalf("err = %v", err)
	}
	if n := len(r.args("terminal send")); n != 1 {
		t.Fatalf("sends = %d, want 1", n)
	}
}

func TestCheckCommand(t *testing.T) {
	cases := []struct{ agent, cmd, err string }{
		{"claude", "claude -n ENG-4 --dangerously-skip-permissions", ""},
		{"claude", "claude -n 'Fix the retry' --model opus", ""},
		{"codex", "/opt/homebrew/bin/codex --full-auto", ""},
		{"claude", "codex --full-auto", "The command must start with claude."},
		{"claude", "claudex -n x", "The command must start with claude."},
		{"claude", "/bin/notclaude", "The command must start with claude."},
		{"claude", "  ", "The command must start with claude."},
		{"claude", "claude\nrm -rf ~", "newline"},
	}
	for _, op := range []string{";", "|", "&", "`", "$(", ">", "<"} {
		cases = append(cases, struct{ agent, cmd, err string }{"claude", "claude -n x " + op + " echo", "shell operator " + op + "."})
	}
	for _, c := range cases {
		err := checkCommand(c.agent, c.cmd)
		if c.err == "" {
			if err != nil {
				t.Errorf("%q: %v", c.cmd, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: got %v, want %q", c.cmd, err, c.err)
		}
	}
}

func TestStartUsesTheCheckedCommand(t *testing.T) {
	o, r := setup()
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"c1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h1","worktreeId":"c1"}]}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal send", `{"ok":true,"result":{}}`)

	custom := "claude -n ENG-4 --dangerously-skip-permissions"
	if _, err := o.Start(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go", Command: custom}); err != nil {
		t.Fatal(err)
	}
	if sends := r.args("terminal send"); len(sends) != 2 || sends[0][5] != custom {
		t.Fatalf("sends %q", sends)
	}

	calls := len(r.calls)
	_, err := o.Start(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go", Command: "claude; rm -rf ~"})
	if err == nil || err.Error() != "The command has the shell operator ;. The runner does not run it." {
		t.Fatalf("err %v", err)
	}
	if len(r.calls) != calls {
		t.Fatal("a refused command calls no Orca")
	}
}

func TestStartReusesTheWorkspace(t *testing.T) {
	o, r := setup()
	r.on("worktree ps", recorded(t, "worktree-ps.json"))
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h2","paneKey":"t2:l2","worktreeId":"x"}}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal send", `{"ok":true,"result":{}}`)

	item := &wire.ItemRef{Key: "eng-4", URL: "https://x/ENG-4"}
	ref, err := o.Start(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/Users/ada/Projects/app", Item: item, Agent: "codex", Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if ref.Workspace.ID != "88171858-3683-42ea-90f2-bb9e46c8a73e::/Users/ada/Projects/app::workspace:0717323b" || ref.ID != "h2" || ref.Workspace.Account.ID != "local" {
		t.Fatalf("ref %#v", ref)
	}
	if len(r.args("worktree create")) != 0 {
		t.Fatal("no new workspace")
	}
	tc := r.args("terminal create")[0]
	if !slices.Equal(tc[:8], []string{"terminal", "create", "--worktree", "id:" + ref.Workspace.ID, "--title", "eng-4", "--command", "codex"}) {
		t.Fatalf("terminal create %q", tc)
	}
	noEnvironment(t, r)
}

func noEnvironment(t *testing.T, r *replay) {
	t.Helper()
	for _, c := range r.calls {
		if slices.Contains(c, "--environment") {
			t.Fatalf("a call has --environment: %q", c)
		}
	}
}

func TestLaunchInPlace(t *testing.T) {
	o, r := setup()
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h3","worktreeId":"r1::/w","tabId":"t3","leafId":"l3"}}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal send", `{"ok":true,"result":{"send":{"prompt":{"stages":["typed"]}}}}`)

	st, err := o.Launch(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ignored", Agent: "claude", Prompt: "fix it",
		Command: "claude -n fix-it", Title: "fix-it", InPlace: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.Session.Workspace.ID != "r1::/w" || st.Session.ID != "h3" || st.PaneKey != "t3:l3" || st.TurnStarted {
		t.Fatalf("started %#v", st)
	}
	if len(r.args("worktree ps"))+len(r.args("worktree create")) != 0 {
		t.Fatal("an in-place launch makes no workspace")
	}
	tc := r.args("terminal create")[0]
	if !slices.Equal(tc, []string{"terminal", "create", "--worktree", "path:/w", "--title", "fix-it", "--command", "claude -n fix-it", "--json"}) {
		t.Fatalf("terminal create %q", tc)
	}
	if _, err := o.Launch(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Agent: "claude", Prompt: "x", InPlace: true}); err == nil {
		t.Fatal("an in-place launch needs a title")
	}
}

func TestStartFailures(t *testing.T) {
	o, r := setup()
	ctx := context.Background()
	if _, err := o.Start(ctx, runtime.Order{}, wire.LaunchRequest{Repo: "/w", Agent: "claude", Prompt: "go"}); err == nil {
		t.Fatal("no name passed")
	}
	if _, err := o.Start(ctx, runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "A-1", Agent: "codex; rm -rf ~", Prompt: "go"}); err == nil {
		t.Fatal("a bad agent name passed")
	}
	if len(r.calls) != 0 {
		t.Fatal("a refused launch called the CLI")
	}
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":false,"error":{"code":"repo_not_found","message":"no repo"}}`)
	_, err := o.Start(ctx, runtime.Order{}, wire.LaunchRequest{Repo: "/nope", Name: "A-1", Agent: "claude", Prompt: "go"})
	var e *Error
	if !errors.As(err, &e) || e.Code != "repo_not_found" || e.Message != "Orca has no workspace at /nope" {
		t.Fatalf("got %v", err)
	}

	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"c1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h1"}]}}`)
	r.on("terminal send", `{"ok":true,"result":{}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":false}}}`)
	_, err = o.Start(ctx, runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "A-1", Agent: "claude", Prompt: "go"})
	if !errors.As(err, &e) || e.Code != "not_started" {
		t.Fatalf("got %v", err)
	}
	if n := len(r.args("terminal send")); n != 1 {
		t.Fatalf("the prompt went with no idle agent: %d sends", n)
	}
}

func TestSessionIO(t *testing.T) {
	o, r := setup()
	ctx := context.Background()
	s := wire.SessionRef{Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: "orca", ID: "local"}, ID: "c1"}, ID: "h1"}

	r.on("terminal read", `{"ok":true,"result":{"terminal":{"tail":["a b","","──────","  done  ","x y"]}}}`)
	lines, err := o.Read(ctx, s, 8)
	if err != nil || !slices.Equal(lines, []string{"a b", "done", "x y"}) {
		t.Fatalf("lines %q %v", lines, err)
	}
	if !slices.Contains(r.calls[len(r.calls)-1], "--screen") {
		t.Fatal("read uses --screen")
	}
	lines, _ = o.Read(ctx, s, 1)
	if !slices.Equal(lines, []string{"x y"}) {
		t.Fatalf("last line %q", lines)
	}

	r.on("terminal send", `{"ok":true,"result":{}}`)
	if err := o.Send(ctx, wire.SendPayload{Session: s, Text: "continue"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"terminal", "send", "--terminal", "h1", "--text", "continue", "--enter", "--wait-submit", "15", "--json"}
	if got := r.calls[len(r.calls)-1]; !slices.Equal(got, want) {
		t.Fatalf("send %q", got)
	}

	r.on("terminal close", `{"ok":true,"result":{}}`)
	s.Workspace.Account.ID = "mbp"
	if err := o.Stop(ctx, s); err != nil {
		t.Fatal(err)
	}
	want = []string{"terminal", "close", "--terminal", "h1", "--json"}
	if got := r.calls[len(r.calls)-1]; !slices.Equal(got, want) {
		t.Fatalf("close %q", got)
	}

	r.on("terminal read", `{"ok":true,"result":{"terminal":{"tail":["a\u00a0b","","c"]}}}`)
	lines, err = o.ReadScrollback(ctx, s, 3)
	if err != nil || !slices.Equal(lines, []string{"a b", "", "c"}) {
		t.Fatalf("scrollback %q %v", lines, err)
	}
	if got := r.calls[len(r.calls)-1]; !slices.Equal(got, []string{"terminal", "read", "--terminal", "h1", "--limit", "3", "--json"}) {
		t.Fatalf("scrollback args %q", got)
	}
	noEnvironment(t, r)
}

func TestErrorMapping(t *testing.T) {
	o, r := setup()
	ctx := context.Background()
	s := wire.SessionRef{ID: "h1"}

	r.on("terminal close", `{"ok":false,"error":{"code":"terminal_not_found","message":"no terminal h1"}}`)
	var e *Error
	if err := o.Stop(ctx, s); !errors.As(err, &e) || e.Code != "terminal_not_found" || e.Message != "no terminal h1" {
		t.Fatalf("got %v", err)
	}
	r.on("terminal read", "boom")
	if _, err := o.Read(ctx, s, 4); err == nil || err.Error() != "orca terminal read: no JSON reply" {
		t.Fatalf("got %v", err)
	}
	if err := o.Send(ctx, wire.SendPayload{Session: s, Text: "x"}); err == nil || err.Error() != "orca terminal send: unknown command terminal send" {
		t.Fatalf("got %v", err)
	}
	r.on("terminal send", `{"ok":false}`)
	if err := o.Send(ctx, wire.SendPayload{Session: s, Text: "x"}); !errors.As(err, &e) || e.Message != "orca terminal send failed" {
		t.Fatalf("got %v", err)
	}
	n := len(r.calls)
	err := o.Send(ctx, wire.SendPayload{Session: s, Permission: &wire.PermissionAnswer{ID: "p-1", Allow: true}})
	if err == nil || !strings.Contains(err.Error(), "no permission prompts") || len(r.calls) != n {
		t.Fatalf("permission answer: %v", err)
	}
}

func TestAgentCommand(t *testing.T) {
	if got := AgentCommand("claude", "FRITZ-7"); got != "claude -n 'FRITZ-7'" {
		t.Fatal(got)
	}
	if got := AgentCommand("claude", "it's"); got != "claude -n 'its'" {
		t.Fatal(got)
	}
	if got := AgentCommand("codex", "X-1"); got != "codex" {
		t.Fatal(got)
	}
}

func TestHistory(t *testing.T) {
	o, r := setup()
	o.digests = func(h string) (digest.Reader, error) { return digest.ForHarness(h, t.TempDir()) }
	abs, err := filepath.Abs("../../contract/fixtures/session-digest/claude/basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// A Windows path has backslashes, so it must be a JSON string.
	q, _ := json.Marshal(abs)
	file := strings.Trim(string(q), `"`)
	r.on("terminal show", `{"ok":true,"result":{"terminal":{"handle":"h1","title":"✳ ENG-4","worktreePath":"/w/eng-4","agentIdentity":"claude"}}}`)
	r.on("search --query", `{"ok":true,"result":{"kind":"results","hits":[`+
		`{"agent":"claude","sessionId":"x","title":"Other","source":{"presence":"present","filePath":"/nope.jsonl"}},`+
		`{"agent":"claude","sessionId":"y","title":"ENG-4","source":{"presence":"present","filePath":"`+file+`"}}]}}`)
	ref := wire.SessionRef{Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: ID, ID: "local"}, ID: "c1"}, ID: "h1"}
	d, err := o.History(context.Background(), ref, wire.NewHistoryBudget(12, 3, 4000))
	if err != nil || d.Source != wire.DigestFromRunner || d.Turns == 0 {
		t.Fatal(d, err)
	}
	want := []string{"search", "--query", "ENG-4", "--agent", "claude", "--path", "/w/eng-4", "--sort", "newest", "--limit", "100", "--json"}
	if got := r.args("search --query"); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("search args %q", got)
	}
}

func TestHistoryCodex(t *testing.T) {
	o, r := setup()
	o.digests = func(h string) (digest.Reader, error) { return digest.ForHarness(h, t.TempDir()) }
	abs, err := filepath.Abs("../../digest/testdata/codex/basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(abs)
	file := strings.Trim(string(q), `"`)
	r.on("terminal show", `{"ok":true,"result":{"terminal":{"handle":"h1","title":"✳ ENG-4","worktreePath":"/w/eng-4","agentIdentity":"codex"}}}`)
	r.on("search --query", `{"ok":true,"result":{"kind":"results","hits":[`+
		`{"agent":"codex","sessionId":"x","title":"ENG-4","source":{"presence":"present","filePath":"`+file+`"}}]}}`)
	ref := wire.SessionRef{Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: ID, ID: "local"}, ID: "c1"}, ID: "h1"}
	d, err := o.History(context.Background(), ref, wire.NewHistoryBudget(12, 3, 4000))
	if err != nil || d.Harness != "codex" || d.Source != wire.DigestFromRunner || d.Turns != 3 {
		t.Fatal(d, err)
	}
	want := []string{"search", "--query", "ENG-4", "--agent", "codex", "--path", "/w/eng-4", "--sort", "newest", "--limit", "100", "--json"}
	if got := r.args("search --query"); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("search args %q", got)
	}
}

func TestHistoryFailures(t *testing.T) {
	ref := wire.SessionRef{Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: ID, ID: "mbp"}, ID: "c1"}, ID: "h1"}
	cases := map[string]struct{ show, search, want string }{
		"no agent": {`{"ok":true,"result":{"terminal":{"title":"ENG-4","worktreePath":"/w","agentIdentity":""}}}`, "", "knows no agent"},
		"omp":      {`{"ok":true,"result":{"terminal":{"title":"ENG-4","worktreePath":"/w","agentIdentity":"omp"}}}`, "", `harness "omp"`},
		"no match": {`{"ok":true,"result":{"terminal":{"title":"ENG-4","worktreePath":"/w","agentIdentity":"claude"}}}`, `{"ok":true,"result":{"hits":[{"title":"ENG-5","source":{"filePath":"/x"}}]}}`, "found no claude session"},
		"no path":  {`{"ok":true,"result":{"terminal":{"title":"ENG-4","worktreePath":"/w","agentIdentity":"claude"}}}`, `{"ok":true,"result":{"hits":[{"title":"ENG-4","source":{}}]}}`, "no transcript path"},
	}
	for name, c := range cases {
		o, r := setup()
		o.digests = func(h string) (digest.Reader, error) { return digest.ForHarness(h, t.TempDir()) }
		r.on("terminal show", c.show)
		r.on("search --query", c.search)
		if _, err := o.History(context.Background(), ref, wire.HistoryBudget{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		noEnvironment(t, r)
	}
}

func TestWithModel(t *testing.T) {
	cases := []struct{ agent, cmd, model, effort, want, err string }{
		{"claude", "claude -n x", "claude-opus-5-5", "max", "claude -n x --model claude-opus-5-5 --effort max", ""},
		{"claude", "claude -n x", "", "", "claude -n x", ""},
		{"claude", "claude -n x --model opus", "claude-opus-5-5", "high", "claude -n x --model opus --effort high", ""},
		{"claude", "claude --effort=low", "m", "high", "claude --effort=low --model m", ""},
		{"codex", "codex", "gpt-5.5", "max", "codex -m gpt-5.5 -c model_reasoning_effort=xhigh", ""},
		{"codex", "codex -c model_reasoning_effort=low", "", "high", "codex -c model_reasoning_effort=low", ""},
		{"codex", "codex -m o3", "gpt-5.5", "", "codex -m o3", ""},
		{"gemini", "gemini", "gemini-2.5-pro", "high", "gemini --model gemini-2.5-pro", ""},
		{"opencode", "opencode", "anthropic/claude", "high", "opencode", ""},
		{"cursor", "cursor", "claude-opus-4-8[effort=high]", "", "cursor --model 'claude-opus-4-8[effort=high]'", ""},
		{"gemini-work", "gemini-work", "m", "high", "gemini-work", ""},
		{"claude", "claude", "m; rm -rf ~", "", "", "The model"},
		{"claude", "claude", "", "high'", "", "The effort"},
	}
	for _, c := range cases {
		got, err := withModel(c.agent, c.cmd, c.model, c.effort)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q %q %q: err %v, want %q", c.cmd, c.model, c.effort, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q %q %q: got %q %v, want %q", c.cmd, c.model, c.effort, got, err, c.want)
		}
	}
}

func TestStartAddsTheModelFlags(t *testing.T) {
	o, r := setup()
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"c1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h1","worktreeId":"c1"}]}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal send", `{"ok":true,"result":{}}`)

	if _, err := o.Start(context.Background(), runtime.Order{}, wire.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go",
		Model: "claude-opus-5-5", Effort: "max", Profile: "claude-max"}); err != nil {
		t.Fatal(err)
	}
	if sends := r.args("terminal send"); len(sends) != 2 || sends[0][5] != "claude -n 'ENG-4' --model claude-opus-5-5 --effort max" {
		t.Fatalf("sends %q", sends)
	}
}

// slowRun answers each call after delay and counts the calls that run at the same time.
// When hold is set, a call other than a terminal call waits for hold to close.
type slowRun struct {
	delay     time.Duration
	hold      chan struct{}
	calls     atomic.Int64
	now, most atomic.Int64
	reply     string
}

func (s *slowRun) Run(ctx context.Context, _ string, args []string, _ []byte) ([]byte, []byte, error) {
	s.calls.Add(1)
	n := s.now.Add(1)
	defer s.now.Add(-1)
	for m := s.most.Load(); n > m && !s.most.CompareAndSwap(m, n); m = s.most.Load() {
	}
	var held chan struct{}
	var after <-chan time.Time
	if s.hold != nil && args[0] != "terminal" {
		held = s.hold
	} else {
		after = time.After(s.delay)
	}
	select {
	case <-held:
	case <-after:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	return []byte(s.reply), nil, nil
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout")
}

func TestCallsHaveALimit(t *testing.T) {
	run := &slowRun{delay: 30 * time.Millisecond, reply: `{"ok":true,"result":{"repos":[]}}`}
	o := New("/bin/orca", run)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := o.call(context.Background(), time.Second, "repo", "list"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if run.most.Load() != maxCalls || run.calls.Load() != 12 {
		t.Fatalf("most %d, calls %d", run.most.Load(), run.calls.Load())
	}
	// A queued call stops when its context ends, and it starts no process.
	// The holders keep all slots until release.
	run.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(run.hold) })
	defer release()
	for range maxCalls {
		wg.Go(func() { _, _ = o.call(context.Background(), time.Second, "repo", "list") })
	}
	waitFor(t, func() bool { return run.now.Load() == maxCalls })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if _, err := o.call(ctx, time.Second, "repo", "list"); !errors.Is(err, context.DeadlineExceeded) || run.calls.Load() != 12+maxCalls {
		t.Fatalf("err %v, calls %d", err, run.calls.Load())
	}
	// A wait for an agent takes no slot.
	if _, err := o.call(context.Background(), time.Second, "terminal", "wait"); err != nil {
		t.Fatal(err)
	}
	release()
	wg.Wait()
	if run.calls.Load() != 13+maxCalls || run.most.Load() != maxCalls+1 {
		t.Fatalf("calls %d, most %d", run.calls.Load(), run.most.Load())
	}
}

func TestReadsOfOneTerminalShareACall(t *testing.T) {
	run := &slowRun{delay: 20 * time.Millisecond, reply: `{"ok":true,"result":{"terminal":{"tail":["a","b"]}}}`}
	o := New("/bin/orca", run)
	at := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	o.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return at }
	s := wire.SessionRef{ID: "h1"}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if lines, err := o.Read(context.Background(), s, 1); err != nil || !slices.Equal(lines, []string{"b"}) {
				t.Error(lines, err)
			}
		})
	}
	wg.Wait()
	if _, err := o.Read(context.Background(), wire.SessionRef{ID: "h2"}, 5); err != nil || run.calls.Load() != 2 {
		t.Fatal(err, run.calls.Load())
	}
	mu.Lock()
	at = at.Add(readShare)
	mu.Unlock()
	if lines, _ := o.Read(context.Background(), s, 5); len(lines) != 2 || run.calls.Load() != 3 {
		t.Fatal(lines, run.calls.Load())
	}
}
