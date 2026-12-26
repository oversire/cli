package orca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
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
	st, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Note: "https://x/ENG-4", Agent: "claude", Prompt: "go",
		Environment: "mbp", BaseBranch: "release/1"})
	if err != nil {
		t.Fatal(err)
	}
	want := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "orca", ID: "local"}, ID: "c1"}, ID: "h1"}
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
	st, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"})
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
	_, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"})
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
	_, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go"})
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
	if _, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go", Command: custom}); err != nil {
		t.Fatal(err)
	}
	if sends := r.args("terminal send"); len(sends) != 2 || sends[0][5] != custom {
		t.Fatalf("sends %q", sends)
	}

	calls := len(r.calls)
	_, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go", Command: "claude; rm -rf ~"})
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

	item := &session.ItemRef{Key: "eng-4", URL: "https://x/ENG-4"}
	st, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/Users/ada/Projects/app", Item: item, Agent: "codex", Prompt: "go"})
	ref := st.Session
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

	st, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ignored", Agent: "claude", Prompt: "fix it",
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
	if _, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Agent: "claude", Prompt: "x", InPlace: true}); err == nil {
		t.Fatal("an in-place launch needs a title")
	}
}

func TestStartFailures(t *testing.T) {
	o, r := setup()
	ctx := context.Background()
	if _, err := o.Launch(ctx, runtime.Order{}, session.LaunchRequest{Repo: "/w", Agent: "claude", Prompt: "go"}); err == nil {
		t.Fatal("no name passed")
	}
	if _, err := o.Launch(ctx, runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "A-1", Agent: "codex; rm -rf ~", Prompt: "go"}); err == nil {
		t.Fatal("a bad agent name passed")
	}
	if len(r.calls) != 0 {
		t.Fatal("a refused launch called the CLI")
	}
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":false,"error":{"code":"repo_not_found","message":"no repo"}}`)
	_, err := o.Launch(ctx, runtime.Order{}, session.LaunchRequest{Repo: "/nope", Name: "A-1", Agent: "claude", Prompt: "go"})
	var e *Error
	if !errors.As(err, &e) || e.Code != "repo_not_found" || e.Message != "Orca has no workspace at /nope" {
		t.Fatalf("got %v", err)
	}

	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"c1"}}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h1"}]}}`)
	r.on("terminal send", `{"ok":true,"result":{}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":false}}}`)
	_, err = o.Launch(ctx, runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "A-1", Agent: "claude", Prompt: "go"})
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
	s := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "orca", ID: "local"}, ID: "c1"}, ID: "h1"}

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
	if err := o.Send(ctx, session.SendPayload{Session: s, Text: "continue"}); err != nil {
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
	s := session.SessionRef{ID: "h1"}

	r.on("terminal close", `{"ok":false,"error":{"code":"terminal_not_found","message":"no terminal h1"}}`)
	var e *Error
	if err := o.Stop(ctx, s); !errors.As(err, &e) || e.Code != "terminal_not_found" || e.Message != "no terminal h1" {
		t.Fatalf("got %v", err)
	}
	r.on("terminal read", "boom")
	if _, err := o.Read(ctx, s, 4); err == nil || err.Error() != "orca terminal read: no JSON reply" {
		t.Fatalf("got %v", err)
	}
	if err := o.Send(ctx, session.SendPayload{Session: s, Text: "x"}); err == nil || err.Error() != "orca terminal send: unknown command terminal send" {
		t.Fatalf("got %v", err)
	}
	r.on("terminal send", `{"ok":false}`)
	if err := o.Send(ctx, session.SendPayload{Session: s, Text: "x"}); !errors.As(err, &e) || e.Message != "orca terminal send failed" {
		t.Fatalf("got %v", err)
	}
	n := len(r.calls)
	err := o.Send(ctx, session.SendPayload{Session: s, Permission: &session.PermissionAnswer{ID: "p-1", Allow: true}})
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
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: "local"}, ID: "c1"}, ID: "h1"}
	d, err := o.History(context.Background(), ref, session.NewHistoryBudget(12, 3, 4000))
	if err != nil || d.Source != session.DigestFromRunner || d.Turns == 0 {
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
	abs, err := filepath.Abs("../../internal/session/digest/testdata/codex/basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(abs)
	file := strings.Trim(string(q), `"`)
	r.on("terminal show", `{"ok":true,"result":{"terminal":{"handle":"h1","title":"✳ ENG-4","worktreePath":"/w/eng-4","agentIdentity":"codex"}}}`)
	r.on("search --query", `{"ok":true,"result":{"kind":"results","hits":[`+
		`{"agent":"codex","sessionId":"x","title":"ENG-4","source":{"presence":"present","filePath":"`+file+`"}}]}}`)
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: "local"}, ID: "c1"}, ID: "h1"}
	d, err := o.History(context.Background(), ref, session.NewHistoryBudget(12, 3, 4000))
	if err != nil || d.Harness != "codex" || d.Source != session.DigestFromRunner || d.Turns != 3 {
		t.Fatal(d, err)
	}
	want := []string{"search", "--query", "ENG-4", "--agent", "codex", "--path", "/w/eng-4", "--sort", "newest", "--limit", "100", "--json"}
	if got := r.args("search --query"); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("search args %q", got)
	}
}

func TestHistoryFailures(t *testing.T) {
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: "mbp"}, ID: "c1"}, ID: "h1"}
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
		if _, err := o.History(context.Background(), ref, session.HistoryBudget{}); err == nil || !strings.Contains(err.Error(), c.want) {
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
		// The opencode TUI has no model flag: its agent kind of Orca takes a model.
		{"opencode", "opencode", "anthropic/claude", "high", "", "opencode (Orca)"},
		{"opencode", "opencode", "opencode-go/deepseek-v4.1-flash", "", "", "cannot give a model to opencode"},
		{"opencode2", "opencode2", "m", "", "", "opencode2 (Orca)"},
		{"opencode", "opencode", "", "low", "opencode", ""},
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

	if _, err := o.Launch(context.Background(), runtime.Order{}, session.LaunchRequest{Repo: "/w", Name: "ENG-4", Agent: "claude", Prompt: "go",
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
	s := session.SessionRef{ID: "h1"}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if lines, err := o.Read(context.Background(), s, 1); err != nil || !slices.Equal(lines, []string{"b"}) {
				t.Error(lines, err)
			}
		})
	}
	wg.Wait()
	if _, err := o.Read(context.Background(), session.SessionRef{ID: "h2"}, 5); err != nil || run.calls.Load() != 2 {
		t.Fatal(err, run.calls.Load())
	}
	mu.Lock()
	at = at.Add(readShare)
	mu.Unlock()
	if lines, _ := o.Read(context.Background(), s, 5); len(lines) != 2 || run.calls.Load() != 3 {
		t.Fatal(lines, run.calls.Load())
	}
}

// The tab starts of the main workspace /Users/ada/Projects/app. main is its Orca id. The folder card
// has the same path as the main row.
const (
	appRepo = "/Users/ada/Projects/app"
	main    = "r1::" + appRepo
	appPS   = `{"ok":true,"result":{"worktrees":[` +
		`{"worktreeId":"` + main + `","path":"` + appRepo + `","displayName":"app","isMainWorktree":true},` +
		`{"worktreeId":"r1::` + appRepo + `::workspace:folder","path":"` + appRepo + `","displayName":"app folder","isMainWorktree":false}]}}`
	tabCommand = `cd '` + appRepo + `/.wt/car-146' && claude -n 'CAR-146'`
)

var appTab = session.LaunchTab{Key: "epic:e1", Title: "DIS · Discovery v0"}

// tabSetup is setup with a book of tabs and a silent log.
func tabSetup(t *testing.T) (*Orca, *replay) {
	t.Helper()
	o, r := setup()
	o.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	o.WithTabs(NewTabBook(filepath.Join(t.TempDir(), "orca-tabs.json")))
	return o, r
}

func tabRequest() session.LaunchRequest {
	return session.LaunchRequest{Repo: appRepo, Name: "CAR-146", Agent: "claude", Prompt: "go", Title: "CAR-146 · claude",
		Tab: &session.LaunchTab{Key: appTab.Key, Title: appTab.Title}, WorkDir: appRepo + "/.wt/car-146"}
}

// tabReplies answers the calls after the pane is made: the pane title, the wait and the prompt.
func tabReplies(r *replay) {
	r.on("terminal set-pane-title", `{"ok":true,"result":{}}`)
	r.on("terminal wait", `{"ok":true,"result":{"wait":{"satisfied":true}}}`)
	r.on("terminal send", `{"ok":true,"result":{"send":{"prompt":{"stages":["typed","turn_started"]}}}}`)
}

func listArgs() []string {
	return []string{"terminal", "list", "--worktree", "id:" + main, "--include-visual-layouts", "--json"}
}

func TestTabStartMakesTheTab(t *testing.T) {
	o, r := tabSetup(t)
	r.on("worktree ps", appPS)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	tabReplies(r)
	st, err := o.Launch(context.Background(), runtime.Order{}, tabRequest())
	if err != nil {
		t.Fatal(err)
	}
	want := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: account}, ID: main}, ID: "h1"}
	if st.Session != want || st.PaneKey != "t1:l1" || !st.TurnStarted {
		t.Fatalf("started %#v", st)
	}
	if got := r.args("terminal list"); len(got) != 1 || !slices.Equal(got[0], listArgs()) {
		t.Fatalf("terminal list %q", got)
	}
	tc := r.args("terminal create")[0]
	if !slices.Equal(tc, []string{"terminal", "create", "--worktree", "id:" + main, "--title", "DIS · Discovery v0", "--command", tabCommand, "--json"}) {
		t.Fatalf("terminal create %q", tc)
	}
	if pt := r.args("terminal set-pane-title")[0]; !slices.Equal(pt, []string{"terminal", "set-pane-title", "--terminal", "h1", "--title", "CAR-146 · claude", "--json"}) {
		t.Fatalf("set-pane-title %q", pt)
	}
	e, ok := o.tabs.get("epic:e1")
	if !ok || e != (tabEntry{Worktree: main, TabID: "t1", Title: "DIS · Discovery v0"}) {
		t.Fatalf("book entry %+v %v", e, ok)
	}
	if len(r.args("worktree create")) != 0 {
		t.Fatal("a tab start makes no workspace")
	}
	// The prompt goes to the pane of the main workspace.
	if send := r.args("terminal send")[0]; !slices.Equal(send, []string{"terminal", "send", "--terminal", "h1", "--text", "go", "--enter", "--wait-submit", "15", "--json"}) {
		t.Fatalf("prompt %q", send)
	}
	noEnvironment(t, r)
}

func TestTabStartWithoutWorkDirStartsInTheRepo(t *testing.T) {
	o, r := tabSetup(t)
	r.on("worktree ps", appPS)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	tabReplies(r)
	req := tabRequest()
	req.WorkDir = ""
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err != nil {
		t.Fatal(err)
	}
	if tc := r.args("terminal create")[0]; tc[7] != "cd '"+appRepo+"' && claude -n 'CAR-146'" {
		t.Fatalf("terminal create %q", tc)
	}
}

func TestTabStartSplitsAnOpenTab(t *testing.T) {
	o, r := tabSetup(t)
	if err := o.tabs.put("epic:e1", tabEntry{Worktree: main, TabID: "t1", Title: appTab.Title}); err != nil {
		t.Fatal(err)
	}
	r.on("worktree ps", appPS)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h9","worktreeId":"`+main+`","tabId":"t1","leafId":"l9","title":"zsh"}]}}`)
	r.on("terminal split", `{"ok":true,"result":{"split":{"handle":"h2","tabId":"t1","leafId":"l2"}}}`)
	tabReplies(r)
	req := tabRequest()
	req.Title = "Ship 2/4 · CAR-146"
	st, err := o.Launch(context.Background(), runtime.Order{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if st.Session.ID != "h2" || st.Session.Workspace.ID != main || st.PaneKey != "t1:l2" || !st.TurnStarted {
		t.Fatalf("started %#v", st)
	}
	if len(r.args("terminal create")) != 0 {
		t.Fatal("an open tab gets no new tab")
	}
	sp := r.args("terminal split")[0]
	if !slices.Equal(sp, []string{"terminal", "split", "--terminal", "h9", "--direction", "vertical", "--command", tabCommand, "--keep-open", "--json"}) {
		t.Fatalf("terminal split %q", sp)
	}
	if pt := r.args("terminal set-pane-title")[0]; !slices.Equal(pt, []string{"terminal", "set-pane-title", "--terminal", "h2", "--title", "Ship 2/4 · CAR-146", "--json"}) {
		t.Fatalf("set-pane-title %q", pt)
	}
}

func TestTabStartFindsTheTabByTitle(t *testing.T) {
	// The stored tab id is gone. A tab with the title is open: the layout is a tab, or a split of tabs.
	for name, root := range map[string]string{
		"tab":        `{"tabId":"t-new","title":"DIS · Discovery v0","activeLeafId":"l9","panes":{"type":"terminal","handle":"h9","tabId":"t-new","leafId":"l9"}}`,
		"split tabs": `{"type":"split","direction":"horizontal","first":{"tabId":"t-x","title":"Other","panes":{}},"second":{"tabId":"t-new","title":"DIS · Discovery v0","panes":{}}}`,
	} {
		o, r := tabSetup(t)
		if err := o.tabs.put("epic:e1", tabEntry{Worktree: main, TabID: "t-old", Title: appTab.Title}); err != nil {
			t.Fatal(err)
		}
		r.on("worktree ps", appPS)
		r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h9","tabId":"t-new","leafId":"l9"}],"visualLayouts":[{"worktreeId":"`+main+`","root":`+root+`}]}}`)
		r.on("terminal split", `{"ok":true,"result":{"split":{"handle":"h2","tabId":"t-new","leafId":"l2"}}}`)
		tabReplies(r)
		if _, err := o.Launch(context.Background(), runtime.Order{}, tabRequest()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sp := r.args("terminal split")[0]; sp[3] != "h9" || len(r.args("terminal create")) != 0 {
			t.Fatalf("%s: split %q", name, sp)
		}
		if e, _ := o.tabs.get("epic:e1"); e.TabID != "t-new" {
			t.Fatalf("%s: the book kept %+v", name, e)
		}
	}
}

func TestTabStartAfterTheTabClosed(t *testing.T) {
	o, r := tabSetup(t)
	if err := o.tabs.put("epic:e1", tabEntry{Worktree: main, TabID: "t1", Title: appTab.Title}); err != nil {
		t.Fatal(err)
	}
	r.on("worktree ps", appPS)
	// The tab is gone: no pane of it, and no tab with its title. Another tab of the same title is not taken before the list says so.
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h7","tabId":"t7","leafId":"l7"}],"visualLayouts":[{"worktreeId":"`+main+`","root":{"tabId":"t7","title":"CAR-140 · Add the adapter","panes":{}}}]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t8","leafId":"l1"}}}`)
	tabReplies(r)
	if _, err := o.Launch(context.Background(), runtime.Order{}, tabRequest()); err != nil {
		t.Fatal(err)
	}
	if len(r.args("terminal split")) != 0 || len(r.args("terminal create")) != 1 {
		t.Fatalf("split %q, create %q", r.args("terminal split"), r.args("terminal create"))
	}
	if e, _ := o.tabs.get("epic:e1"); e.TabID != "t8" {
		t.Fatalf("the book kept %+v", e)
	}
}

func TestTabStartIgnoresAFolderCardWithTheSamePath(t *testing.T) {
	o, r := tabSetup(t)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[`+
		`{"worktreeId":"r1::`+appRepo+`::workspace:folder","path":"`+appRepo+`","displayName":"app","isMainWorktree":false},`+
		`{"worktreeId":"`+main+`","path":"`+appRepo+`","displayName":"app","isMainWorktree":true}]}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	tabReplies(r)
	st, err := o.Launch(context.Background(), runtime.Order{}, tabRequest())
	if err != nil {
		t.Fatal(err)
	}
	if tc := r.args("terminal create")[0]; tc[3] != "id:"+main || st.Session.Workspace.ID != main {
		t.Fatalf("create %q, session %#v", tc, st.Session)
	}
	// A main row that is archived is no main workspace.
	o, r = tabSetup(t)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[{"worktreeId":"`+main+`","path":"`+appRepo+`","isMainWorktree":true,"isArchived":true}]}}`)
	_, err = o.Launch(context.Background(), runtime.Order{}, tabRequest())
	var e *Error
	if !errors.As(err, &e) || e.Code != "repo_not_found" {
		t.Fatalf("an archived main row: %v", err)
	}
}

func TestTabStartNeedsTheMainWorkspace(t *testing.T) {
	o, r := tabSetup(t)
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[{"worktreeId":"r1::`+appRepo+`::workspace:folder","path":"`+appRepo+`","displayName":"app folder","isMainWorktree":false}]}}`)
	_, err := o.Launch(context.Background(), runtime.Order{}, tabRequest())
	var e *Error
	if !errors.As(err, &e) || e.Code != "repo_not_found" || e.Message != "Orca has no main workspace at "+appRepo+". Add the folder to Orca." {
		t.Fatalf("got %v", err)
	}
	if len(r.args("terminal list"))+len(r.args("terminal create"))+len(r.args("terminal split")) != 0 {
		t.Fatalf("calls %q", r.calls)
	}
	// A driver with no book of tabs cannot open a tab.
	o, r = setup()
	_, err = o.Launch(context.Background(), runtime.Order{}, tabRequest())
	if err == nil || !strings.Contains(err.Error(), "no book of tabs") || len(r.calls) != 0 {
		t.Fatalf("no book: %v, calls %q", err, r.calls)
	}
}

func TestTabStartsOfOneTabRunOneAtATime(t *testing.T) {
	o, r := tabSetup(t)
	r.on("worktree ps", appPS)
	// The first start sees no tab and makes it. The second start sees the pane of the new tab and splits it.
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`,
		`{"ok":true,"result":{"terminals":[{"handle":"h1","tabId":"t1","leafId":"l1"}]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	r.on("terminal split", `{"ok":true,"result":{"split":{"handle":"h2","tabId":"t1","leafId":"l2"}}}`)
	tabReplies(r)
	var wg sync.WaitGroup
	started := make(chan string, 2)
	for range 2 {
		wg.Go(func() {
			st, err := o.Launch(context.Background(), runtime.Order{}, tabRequest())
			if err != nil {
				t.Error(err)
				return
			}
			started <- st.Session.ID
		})
	}
	wg.Wait()
	close(started)
	var panes []string
	for p := range started {
		panes = append(panes, p)
	}
	slices.Sort(panes)
	if !slices.Equal(panes, []string{"h1", "h2"}) || len(r.args("terminal create")) != 1 || len(r.args("terminal split")) != 1 {
		t.Fatalf("panes %q, create %d, split %d", panes, len(r.args("terminal create")), len(r.args("terminal split")))
	}
	if len(o.tabs.locks) != 0 {
		t.Fatalf("locks stay: %d", len(o.tabs.locks))
	}
}

func TestSplitRetriesAfterATimeout(t *testing.T) {
	timeout := `{"ok":false,"error":{"code":"runtime_error","message":"Timed out waiting for split pane handle: pane 1111-1111 in tab t1 may still open and run its command. Do not split again. With an orca CLI that has --retry-split, re-run the same command with --retry-split 1111-1111 to wait for this pane and get its handle.","data":{"splitId":"%s","tabId":"t1","splitMayStillComplete":true}}}`
	// The leaf id is in the data of the error, or only in its text.
	for name, leaf := range map[string]string{"data": "2222-2222", "text": ""} {
		o, r := tabSetup(t)
		r.on("terminal split", fmt.Sprintf(timeout, leaf), `{"ok":true,"result":{"split":{"handle":"h2","tabId":"t1","leafId":"l2"}}}`)
		tr, err := o.splitPane(context.Background(), "h9", "codex")
		if err != nil || tr.Handle != "h2" || tr.TabID != "t1" {
			t.Fatalf("%s: pane %+v, %v", name, tr, err)
		}
		calls := r.args("terminal split")
		want := "2222-2222"
		if leaf == "" {
			want = "1111-1111"
		}
		if len(calls) != 2 || slices.Contains(calls[0], "--retry-split") || !slices.Equal(calls[1], []string{"terminal", "split", "--terminal", "h9", "--direction", "vertical", "--command", "codex", "--keep-open", "--retry-split", want, "--json"}) {
			t.Fatalf("%s: calls %q", name, calls)
		}
	}
	// Other errors and a result with no pane fail.
	o, r := tabSetup(t)
	var e *Error
	r.on("terminal split", `{"ok":false,"error":{"code":"terminal_exited","message":"gone"}}`)
	if _, err := o.splitPane(context.Background(), "h9", ""); !errors.As(err, &e) || e.Code != "terminal_exited" || len(r.calls) != 1 {
		t.Fatalf("err %v, calls %q", err, r.calls)
	}
	r.on("terminal split", `{"ok":true,"result":{"split":{}}}`)
	if _, err := o.splitPane(context.Background(), "h9", ""); err == nil || err.Error() != "Orca made no pane." {
		t.Fatalf("no pane: %v", err)
	}
	if sp := r.calls[len(r.calls)-1]; slices.Contains(sp, "--command") {
		t.Fatalf("an empty command sends no --command: %q", sp)
	}
}

func TestPaneTitleErrorDoesNotStopTheStart(t *testing.T) {
	o, r := tabSetup(t)
	r.on("worktree ps", appPS)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	r.on("terminal set-pane-title", `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca desktop is not running"}}`)
	tabReplies(r)
	st, err := o.Launch(context.Background(), runtime.Order{}, tabRequest())
	if err != nil || st.Session.ID != "h1" || !st.TurnStarted {
		t.Fatalf("started %#v, %v", st, err)
	}
	if len(r.args("terminal close")) != 0 {
		t.Fatal("a pane title error closed the pane")
	}
}

func TestInDirQuotesTheFolder(t *testing.T) {
	dir := "/Users/ada/Projects/it's app/.wt/car-146"
	if got := inDir(dir, "claude -n x"); got != `cd '/Users/ada/Projects/it'\''s app/.wt/car-146' && claude -n x` {
		t.Fatalf("got %q", got)
	}
	if goruntime.GOOS == "windows" {
		t.Skip("The shell of Windows prints the folder in another form.")
	}
	// A real shell reads the quoted folder as it is.
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real = filepath.Join(real, "it's app")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "-c", inDir(real, "pwd")).Output()
	if err != nil || strings.TrimSpace(string(out)) != real {
		t.Fatalf("pwd %q, %v, want %q", out, err, real)
	}
}

func TestStopForgetsAnEmptyTab(t *testing.T) {
	o, r := tabSetup(t)
	for key, id := range map[string]string{"epic:e1": "t1", "epic:e2": "t2"} {
		if err := o.tabs.put(key, tabEntry{Worktree: main, TabID: id, Title: key}); err != nil {
			t.Fatal(err)
		}
	}
	r.on("terminal close", `{"ok":true,"result":{}}`)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h9","tabId":"t2","leafId":"l9"}]}}`)
	s := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: account}, ID: main}, ID: "h1"}
	if err := o.Stop(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if c := r.args("terminal close")[0]; !slices.Equal(c, []string{"terminal", "close", "--terminal", "h1", "--json"}) {
		t.Fatalf("close %q", c)
	}
	if l := r.args("terminal list")[0]; !slices.Equal(l, []string{"terminal", "list", "--worktree", "id:" + main, "--json"}) {
		t.Fatalf("list %q", l)
	}
	if _, ok := o.tabs.get("epic:e1"); ok {
		t.Fatal("the tab with no live pane stayed in the book")
	}
	if e, ok := o.tabs.get("epic:e2"); !ok || e.TabID != "t2" {
		t.Fatal("the tab with a live pane left the book")
	}
	// A pane of a tab that still has a pane keeps the tab: the close and the list of the workspace.
	n := len(r.calls)
	if err := o.Stop(context.Background(), session.SessionRef{Workspace: s.Workspace, ID: "h9"}); err != nil || len(r.calls) != n+2 {
		t.Fatalf("stop %v, calls %d", err, len(r.calls)-n)
	}
	if e, ok := o.tabs.get("epic:e2"); !ok || e.TabID != "t2" {
		t.Fatal("the tab with a live pane left the book")
	}
	// A workspace with no tab in the book lists no terminals.
	if err := o.Stop(context.Background(), session.SessionRef{Workspace: session.WorkspaceRef{ID: "r1::/other"}, ID: "hx"}); err != nil || len(r.calls) != n+3 {
		t.Fatalf("stop %v, calls %d", err, len(r.calls)-n)
	}
}

func TestHistoryInATabSearchesAgainWithoutThePath(t *testing.T) {
	o, r := tabSetup(t)
	o.digests = func(h string) (digest.Reader, error) { return digest.ForHarness(h, t.TempDir()) }
	abs, err := filepath.Abs("../../contract/fixtures/session-digest/claude/basic.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(abs)
	r.on("terminal show", `{"ok":true,"result":{"terminal":{"handle":"h1","title":"✳ CAR-146","worktreePath":"`+appRepo+`","agentIdentity":"claude"}}}`)
	// The agent works in the group folder, so the path of the main workspace finds nothing.
	r.on("search --query", `{"ok":true,"result":{"kind":"results","hits":[]}}`,
		`{"ok":true,"result":{"kind":"results","hits":[{"agent":"claude","sessionId":"y","title":"CAR-146","source":{"presence":"present","filePath":"`+strings.Trim(string(q), `"`)+`"}}]}}`)
	ref := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: main}, ID: "h1"}, ID: "h1"}
	d, err := o.History(context.Background(), ref, session.NewHistoryBudget(12, 3, 4000))
	if err != nil || d.Source != session.DigestFromRunner || d.Turns == 0 {
		t.Fatal(d, err)
	}
	got := r.args("search --query")
	want := [][]string{
		{"search", "--query", "CAR-146", "--agent", "claude", "--path", appRepo, "--sort", "newest", "--limit", "100", "--json"},
		{"search", "--query", "CAR-146", "--agent", "claude", "--sort", "newest", "--limit", "100", "--json"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("search args %q", got)
	}
}

// agentRequest is a tab start of the Orca agent kind opencode with a model and an effort: the driver cannot
// give the effort, so the kind opens in its own tab.
func agentRequest() session.LaunchRequest {
	req := tabRequest()
	req.Name, req.Title = "CAR-153", "CAR-153 · opencode"
	req.Agent, req.RuntimeAgent = opencodeID, opencodeID
	req.Model, req.Effort = "opencode-go/deepseek-v4.1-flash", "high"
	return req
}

// agentLaunchArgs are the arguments of the launch of agentRequest.
var agentLaunchArgs = []string{"agent", "launch", "--agent", "opencode", "--worktree", "id:" + main, "--surface", "terminal", "--prompt", "go",
	"--model", "opencode-go/deepseek-v4.1-flash", "--effort", "high", "--json"}

// launchHandle and launchPane are the terminal of testdata/agent-launch.json.
const (
	launchHandle = "term_5b1e0c7a-9f3d-4c26-8a14-2e6d9f0b7c53"
	launchPane   = "c407c664:2be092f9"
	launchWork   = "88171858-3683-42ea-90f2-bb9e46c8a73e::/Users/ada/Projects/app"
)

func launchReplies(t *testing.T, r *replay, launch ...string) {
	t.Helper()
	r.on("agent installed", recorded(t, "agent-installed.json"))
	r.on("worktree ps", appPS)
	r.on("agent launch", launch...)
	r.on("terminal rename", `{"ok":true,"result":{}}`)
}

func TestOrcaAgentRunsInAPaneOfTheEpicTab(t *testing.T) {
	// The open tab of the epic gets a split. Each case is a start of an Orca agent kind that the driver can
	// run in the pane: the command of the plan, in the group folder.
	cases := []struct{ id, model, command string }{
		{"omp", "pi/gpt-5.5", "omp --model pi/gpt-5.5"},
		{"opencode", "", "opencode"},
		{"openclaude", "", "openclaude"},
	}
	for _, c := range cases {
		o, r := tabSetup(t)
		if err := o.tabs.put("epic:e1", tabEntry{Worktree: main, TabID: "t1", Title: appTab.Title}); err != nil {
			t.Fatal(err)
		}
		r.on("worktree ps", appPS)
		r.on("terminal list", `{"ok":true,"result":{"terminals":[{"handle":"h9","worktreeId":"`+main+`","tabId":"t1","leafId":"l9","title":"zsh"}]}}`)
		r.on("terminal split", `{"ok":true,"result":{"split":{"handle":"h2","tabId":"t1","leafId":"l2"}}}`)
		tabReplies(r)
		req := tabRequest()
		req.Agent, req.RuntimeAgent, req.Model = c.id, c.id, c.model
		st, err := o.Launch(context.Background(), runtime.Order{}, req)
		if err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		if st.Session.ID != "h2" || st.Session.Workspace.ID != main || st.PaneKey != "t1:l2" || !st.TurnStarted || st.Note != "" {
			t.Fatalf("%s: started %#v", c.id, st)
		}
		if sp := r.args("terminal split")[0]; sp[7] != "cd '"+appRepo+"/.wt/car-146' && "+c.command {
			t.Fatalf("%s: terminal split %q", c.id, sp)
		}
		if len(r.args("terminal create")) != 0 || len(r.args("agent launch")) != 0 || len(r.args("agent installed")) != 0 {
			t.Fatalf("%s: calls %q", c.id, r.calls)
		}
		noEnvironment(t, r)
	}
}

func TestOpencodeModelGoesThroughAStartScript(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("Orca is on macOS. The paths and the file modes of Windows differ.")
	}
	o, r := tabSetup(t)
	scripts := filepath.Join(t.TempDir(), "orca-launch")
	o.WithStartScripts(scripts)
	t.Setenv(opencodeEnv, `{"mcp":{"fs":{}}}`)
	r.on("worktree ps", appPS)
	r.on("terminal list", `{"ok":true,"result":{"terminals":[]}}`)
	r.on("terminal create", `{"ok":true,"result":{"terminal":{"handle":"h1","tabId":"t1","leafId":"l1"}}}`)
	r.on("terminal set-pane-title", `{"ok":true,"result":{}}`)
	tabReplies(r)
	req := tabRequest()
	req.Agent, req.RuntimeAgent = opencodeID, opencodeID
	req.Model = "opencode-go/deepseek-v4.1-flash"
	st, err := o.Launch(context.Background(), runtime.Order{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if st.Session.ID != "h1" || st.PaneKey != "t1:l1" || !st.TurnStarted || st.Note != "" {
		t.Fatalf("started %#v", st)
	}
	// The pane runs a start script: the model is in no argument and in no terminal.
	tc := r.args("terminal create")[0]
	if !strings.HasPrefix(tc[7], "sh '"+scripts+"/start-") || !strings.HasSuffix(tc[7], ".sh'") {
		t.Fatalf("terminal create %q", tc)
	}
	script := strings.TrimSuffix(strings.TrimPrefix(tc[7], "sh '"), "'")
	if st, err := os.Stat(script); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("script %q: %v", script, err)
	}
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	want := "#!/bin/sh\nrm -f -- \"$0\"\nexport OPENCODE_CONFIG_CONTENT='{\"mcp\":{\"fs\":{}},\"model\":\"opencode-go/deepseek-v4.1-flash\"}'\n" +
		"cd '" + appRepo + "/.wt/car-146' || exit 1\nexec 'sh' '-c' 'opencode'\n"
	if string(b) != want {
		t.Fatalf("script:\n%s\nwant:\n%s", b, want)
	}
	for _, c := range r.calls {
		if slices.Contains(c, "deepseek") || c[0] == "agent" {
			t.Fatalf("the model or an agent command is in a call: %q", c)
		}
	}
	if send := r.args("terminal send")[0]; !slices.Equal(send, []string{"terminal", "send", "--terminal", "h1", "--text", "go", "--enter", "--wait-submit", "15", "--json"}) {
		t.Fatalf("prompt %q", send)
	}
	// With no folder for the scripts, the start refuses the model. It does not start the agent in another way.
	o, r = tabSetup(t)
	r.on("worktree ps", appPS)
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err == nil || !strings.Contains(err.Error(), "no folder for a start script") {
		t.Fatalf("no folder: %v", err)
	}
	if len(r.args("terminal split"))+len(r.args("terminal create"))+len(r.args("agent launch")) != 0 {
		t.Fatalf("calls %q", r.calls)
	}
}

func TestLaunchAgentRunsAgentLaunch(t *testing.T) {
	o, r := tabSetup(t)
	launchReplies(t, r, recorded(t, "agent-launch.json"))
	st, err := o.Launch(context.Background(), runtime.Order{}, agentRequest())
	if err != nil {
		t.Fatal(err)
	}
	want := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: ID, ID: account}, ID: launchWork}, ID: launchHandle}
	note := "opencode opens in its own tab: OverSire cannot give opencode the effort high."
	if st.Session != want || st.PaneKey != launchPane || !st.TurnStarted || st.Note != note {
		t.Fatalf("started %#v", st)
	}
	if got := r.args("agent launch"); len(got) != 1 || !slices.Equal(got[0], agentLaunchArgs) {
		t.Fatalf("agent launch %q", got)
	}
	if got := r.args("terminal rename"); len(got) != 1 || !slices.Equal(got[0], []string{"terminal", "rename", "--terminal", launchHandle, "--title", "CAR-153 · opencode", "--json"}) {
		t.Fatalf("terminal rename %q", got)
	}
	// The tab book does not know the tab, and the driver makes no pane and sends no text.
	if _, ok := o.tabs.get("epic:e1"); ok {
		t.Fatal("the tab of the agent is in the book")
	}
	for _, c := range []string{"terminal split", "terminal create", "terminal send", "terminal wait", "worktree create"} {
		if len(r.args(c)) != 0 {
			t.Fatalf("%s: %q", c, r.args(c))
		}
	}
	noEnvironment(t, r)

	// With no title, the tab is "<name> · <kind>". With no prompt, no --prompt and no turn.
	o, r = tabSetup(t)
	launchReplies(t, r, recorded(t, "agent-launch.json"))
	req := agentRequest()
	req.Title, req.Prompt = "", ""
	st, err = o.Launch(context.Background(), runtime.Order{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.args("terminal rename")[0]; got[5] != "CAR-153 · opencode" {
		t.Fatalf("terminal rename %q", got)
	}
	if got := r.args("agent launch")[0]; slices.Contains(got, "--prompt") || !slices.Contains(got, "--effort") || !slices.Contains(got, "--model") {
		t.Fatalf("agent launch %q", got)
	}
	// The fixture says that the prompt was handed to the terminal, but this launch sent no prompt.
	if st.TurnStarted {
		t.Fatalf("a launch with no prompt starts no turn: %#v", st)
	}
	// A title that Orca does not take is no reason to fail: the agent runs.
	o, r = tabSetup(t)
	launchReplies(t, r, recorded(t, "agent-launch.json"))
	r.on("terminal rename", `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca desktop is not running"}}`)
	if st, err := o.Launch(context.Background(), runtime.Order{}, agentRequest()); err != nil || st.Session.ID != launchHandle {
		t.Fatalf("started %#v, %v", st, err)
	}
	// Orca gives no terminal: an error, and no retry.
	o, r = tabSetup(t)
	launchReplies(t, r, `{"ok":true,"result":{"outcome":{"kind":"terminal"},"worktreeId":"`+launchWork+`"}}`)
	if _, err := o.Launch(context.Background(), runtime.Order{}, agentRequest()); err == nil || !strings.Contains(err.Error(), "Orca did not give the terminal of opencode.") {
		t.Fatalf("no terminal: %v", err)
	}
	if len(r.args("agent launch")) != 1 || len(r.args("terminal rename")) != 0 {
		t.Fatalf("calls %q", r.calls)
	}
	// The Orca error is the error of the start.
	o, r = tabSetup(t)
	launchReplies(t, r, `{"ok":false,"error":{"code":"invalid_argument","message":"Agent opencode model opencode-go/deepseek-v4.1-flash does not support effort high."}}`)
	_, err = o.Launch(context.Background(), runtime.Order{}, agentRequest())
	var e *Error
	if !errors.As(err, &e) || e.Code != "invalid_argument" || !strings.Contains(err.Error(), "does not support effort high") {
		t.Fatalf("orca error: %v", err)
	}
}

func TestLaunchAgentRetriesALostReply(t *testing.T) {
	const op = "1797817069434-5f1c2a9e7d3b4a68c0e1f2d3a4b5c697"
	lost := `{"ok":false,"error":{"code":"agent_session_operation_unknown","message":"Orca could not confirm the launch outcome; the agent may already be running and the prompt may already be submitted. Re-issue the exact same command from the same directory against the same execution host with --retry-launch ` + op + `. Keep that ID on every retry; never retry as a fresh launch.","data":{"launchOutcome":"unknown","retrySafe":true,"operationId":"` + op + `"}}}`
	lostText := `{"ok":false,"error":{"code":"agent_session_operation_unknown","message":"Orca could not confirm the launch outcome. Re-issue with --retry-launch ` + op + `."}}`
	for name, first := range map[string]string{"data": lost, "text": lostText} {
		o, r := tabSetup(t)
		launchReplies(t, r, first, recorded(t, "agent-launch.json"))
		st, err := o.Launch(context.Background(), runtime.Order{}, agentRequest())
		if err != nil || st.Session.ID != launchHandle {
			t.Fatalf("%s: started %#v, %v", name, st, err)
		}
		calls := r.args("agent launch")
		if len(calls) != 2 {
			t.Fatalf("%s: calls %d", name, len(calls))
		}
		if !slices.Equal(calls[0], agentLaunchArgs) {
			t.Fatalf("%s: first call %q", name, calls[0])
		}
		if !slices.Equal(calls[1], append(slices.Clone(agentLaunchArgs[:len(agentLaunchArgs)-1]), "--retry-launch", op, "--json")) {
			t.Fatalf("%s: retry %q", name, calls[1])
		}
		if len(r.args("terminal rename")) != 1 {
			t.Fatalf("%s: rename %q", name, r.args("terminal rename"))
		}
	}
	// Two lost replies are an error: the third call would be a new guess. So is a lost reply with no operation id.
	for name, second := range map[string]string{"again": lost, "no id": `{"ok":false,"error":{"code":"agent_session_operation_unknown","message":"Orca could not confirm the launch outcome. Inspect the workspace."}}`} {
		o, r := tabSetup(t)
		launchReplies(t, r, second)
		_, err := o.Launch(context.Background(), runtime.Order{}, agentRequest())
		var e *Error
		if !errors.As(err, &e) || e.Code != "agent_session_operation_unknown" {
			t.Fatalf("%s: err %v", name, err)
		}
		if want := map[string]int{"again": 2, "no id": 1}[name]; len(r.args("agent launch")) != want || len(r.args("terminal rename")) != 0 {
			t.Fatalf("%s: calls %q", name, r.calls)
		}
	}
	// Other errors get no retry.
	o, r := tabSetup(t)
	launchReplies(t, r, `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca is not running."}}`)
	if _, err := o.Launch(context.Background(), runtime.Order{}, agentRequest()); err == nil || len(r.args("agent launch")) != 1 {
		t.Fatalf("other error: %v, calls %q", err, r.calls)
	}
}

func TestLaunchAgentRefusesCommandEnvAndAccount(t *testing.T) {
	cases := map[string]func(*session.LaunchRequest){
		"command": func(r *session.LaunchRequest) { r.Command = "opencode" },
		"env":     func(r *session.LaunchRequest) { r.Env = map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"} },
		"envSecrets": func(r *session.LaunchRequest) {
			r.EnvSecrets = map[string]agentdef.AgentSecretRef{"K": {Agent: "opencode", Scope: agentdef.AgentSecretShared}}
		},
		"account": func(r *session.LaunchRequest) { r.DefinedAccount = "opencode:ada" },
	}
	for name, set := range cases {
		o, r := tabSetup(t)
		req := agentRequest()
		set(&req)
		if _, err := o.Launch(context.Background(), runtime.Order{}, req); err == nil || !strings.Contains(err.Error(), "starts itself, so it takes no") {
			t.Errorf("%s: err %v", name, err)
		}
		if len(r.calls) != 0 {
			t.Errorf("%s: a refused start calls Orca: %q", name, r.calls)
		}
	}
}

func TestLaunchAgentRefusesEffortWithoutModel(t *testing.T) {
	o, r := tabSetup(t)
	req := agentRequest()
	req.Model = ""
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err == nil || err.Error() != "The effort of opencode needs a model." {
		t.Fatalf("err %v", err)
	}
	req = agentRequest()
	req.Model = "m; rm -rf ~"
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err == nil || !strings.Contains(err.Error(), "is not valid") {
		t.Fatalf("err %v", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("a refused start calls Orca: %q", r.calls)
	}
}

func TestLaunchAgentNotInstalled(t *testing.T) {
	o, r := tabSetup(t)
	r.on("agent installed", `{"ok":true,"result":{"agents":[{"id":"omp","name":"OMP","default":true}]}}`)
	_, err := o.Launch(context.Background(), runtime.Order{}, agentRequest())
	var e *Error
	if !errors.As(err, &e) || e.Code != "agent_not_installed" || !strings.Contains(err.Error(), "Orca does not list the agent opencode.") {
		t.Fatalf("err %v", err)
	}
	if len(r.args("agent launch")) != 0 {
		t.Fatalf("calls %q", r.calls)
	}
	// Orca is off: the error of the list.
	o, r = tabSetup(t)
	r.on("agent installed", `{"ok":false,"error":{"code":"runtime_unavailable","message":"Orca is not running."}}`)
	if _, err := o.Launch(context.Background(), runtime.Order{}, agentRequest()); !errors.As(err, &e) || e.Code != "runtime_unavailable" {
		t.Fatalf("err %v", err)
	}
}

func TestLaunchAgentFindsTheItemWorkspace(t *testing.T) {
	// With no tab, the agent starts in the card of the item, found or made as a normal start does.
	const card = "88171858-3683-42ea-90f2-bb9e46c8a73e::/Users/ada/Projects/app::workspace:0717323b"
	o, r := setup()
	o.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	launchReplies(t, r, recorded(t, "agent-launch.json"))
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[{"worktreeId":"`+card+`","path":"`+appRepo+`","displayName":"CAR-153"}]}}`)
	req := agentRequest()
	req.Tab, req.WorkDir = nil, ""
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err != nil {
		t.Fatal(err)
	}
	if got := r.args("agent launch")[0]; got[5] != "id:"+card {
		t.Fatalf("agent launch %q", got)
	}
	if len(r.args("worktree create")) != 0 {
		t.Fatal("the card of the item exists")
	}
	// No card: the launch makes the workspace.
	r.on("worktree ps", `{"ok":true,"result":{"worktrees":[]}}`)
	r.on("worktree create", `{"ok":true,"result":{"worktree":{"id":"c9"}}}`)
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err != nil {
		t.Fatal(err)
	}
	if got := r.args("agent launch")[1]; got[5] != "id:c9" {
		t.Fatalf("agent launch %q", got)
	}
	// In place: the main workspace.
	req.InPlace = true
	r.on("worktree ps", appPS)
	if _, err := o.Launch(context.Background(), runtime.Order{}, req); err != nil {
		t.Fatal(err)
	}
	if got := r.args("agent launch")[2]; got[5] != "id:"+main {
		t.Fatalf("agent launch %q", got)
	}
}
