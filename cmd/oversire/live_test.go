//go:build !windows

package main

// The live tests run the daemon and the hook program with their real start code. Each path, port and
// program that they use is in a temporary folder. They read the results from /v1 only.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/wire"
)

// liveEnv are the prefixes of the env variables that could lead a test to the agents, the daemon or
// the repositories of the user.
var liveEnv = []string{"ORCA_", "OVERSIRE_", "AGENT_VISOR", "AGENTWIRE_", "CLAUDE", "CODEX", "ANTHROPIC_", "OPENAI_",
	"XDG_", "GIT_", "PI_", "OMP_", "OPENCODE", "XPC_"}

// liveMachine is one test home: the config, the data, the user home, one repository with one worktree
// group, and one port.
type liveMachine struct {
	root, conf, home, repo, ws, url string
	log                             *liveLog
}

type liveLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *liveLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func newLiveMachine(t *testing.T) *liveMachine {
	t.Helper()
	// A short folder: a socket path has a limit of 103 bytes.
	root, err := os.MkdirTemp("", "ov")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	m := &liveMachine{root: root, conf: filepath.Join(root, "c"), home: filepath.Join(root, "home"),
		repo: filepath.Join(root, "app"), log: &liveLog{}}
	m.ws = filepath.Join(m.repo, ".wt", "t-1")
	t.Cleanup(func() {
		if t.Failed() {
			m.log.mu.Lock()
			defer m.log.mu.Unlock()
			t.Logf("daemon log:\n%s", m.log.buf.String())
		}
	})
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{bin, m.conf, m.home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The daemon finds only these programs.
	for _, name := range []string{"git", "sh"} {
		exe, err := exec.LookPath(name)
		if err != nil {
			t.Skip("no " + name)
		}
		if err := os.Symlink(exe, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(liveEnv, func(p string) bool { return strings.HasPrefix(k, p) }) {
			t.Setenv(k, "") // the cleanup gives the value back
			os.Unsetenv(k)
		}
	}
	for k, v := range map[string]string{
		"OVERSIRE_DAEMON_HOME": m.conf, "HOME": m.home, "PATH": bin, "PWD": m.ws,
		"SHELL":             filepath.Join(root, "no-shell"), // no PATH from a login shell
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
	} {
		t.Setenv(k, v)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", m.repo},
		{"-C", m.repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", m.repo, "worktree", "add", "-q", "-b", "t-1", m.ws},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	port := freePort(t)
	off := false
	cfg := config.Config{Name: "test", Roles: []string{config.RoleServe}, DataDir: filepath.Join(root, "d"),
		Serve: &config.ServeConfig{Port: port, Tailscale: &off}}
	if err := (config.Paths{Dir: m.conf}).SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	m.url = "http://127.0.0.1:" + strconv.Itoa(port)
	return m
}

// cli makes one oversire process of the machine.
func (m *liveMachine) cli(t *testing.T, stdin string) (*cli, *bytes.Buffer) {
	c, out, _ := testCLI(t, stdin)
	c.paths = config.Paths{Dir: m.conf}
	c.home = m.home
	c.exe = os.Args[0]
	return c, out
}

// start runs the daemon as `oversire daemon run` does. The returned function stops it.
func (m *liveMachine) start(t *testing.T) (stop func()) {
	t.Helper()
	c, _ := m.cli(t, "")
	c.log = slog.New(slog.NewTextHandler(m.log, nil))
	c.cmds = proc.NewLogged(c.log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("daemon: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the daemon did not stop")
		}
	})
	t.Cleanup(stop)
	waitFor(t, "the daemon", func() error { return m.call(http.MethodGet, "/v1/whoami", nil, nil) })
	return stop
}

// waitFor runs check until it gives nil.
func waitFor(t *testing.T, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s: %v", what, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (m *liveMachine) call(method, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(method, m.url+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (m *liveMachine) get(t *testing.T, path string, out any) {
	t.Helper()
	if err := m.call(http.MethodGet, path, nil, out); err != nil {
		t.Fatal(err)
	}
}

func (m *liveMachine) sessions(t *testing.T) []wire.DaemonSession {
	var page wire.DaemonSessionsPage
	m.get(t, "/v1/sessions", &page)
	return page.Sessions
}

// questions gives the open questions by session.
func (m *liveMachine) questions(t *testing.T) map[string]wire.DaemonQuestion {
	var page wire.DaemonQuestionsPage
	m.get(t, "/v1/questions", &page)
	out := map[string]wire.DaemonQuestion{}
	for _, q := range page.Questions {
		out[q.Session] = q
	}
	return out
}

// hook runs `oversire hooks` for one Claude Code event, as the agent does, and gives the reply.
func (m *liveMachine) hook(t *testing.T, session, event string, fields map[string]any) string {
	t.Helper()
	payload := map[string]any{"session_id": session, "cwd": m.ws, "hook_event_name": event, "permission_mode": "default",
		"transcript_path": filepath.Join(m.home, ".claude", "projects", "p", session+".jsonl")}
	maps.Copy(payload, fields)
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	c, out := m.cli(t, string(b))
	if err := c.hook(context.Background(), []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

// liveState is what /v1 tells about one session.
type liveState struct {
	state  wire.SessionPhase
	reason wire.SessionReason
	via    wire.QuestionVia // empty: no open question
	ask    string           // the text of the first item of the question
}

// session gives the state of the session of one harness session. ok is false when the daemon has none.
func (m *liveMachine) session(t *testing.T, harnessSession string) (wire.DaemonSession, liveState, bool) {
	t.Helper()
	var page wire.DaemonSessionsPage
	var asked wire.DaemonQuestionsPage
	m.get(t, "/v1/sessions", &page)
	m.get(t, "/v1/questions", &asked)
	i := slices.IndexFunc(page.Sessions, func(s wire.DaemonSession) bool { return s.HarnessSession == harnessSession })
	if i < 0 {
		return wire.DaemonSession{}, liveState{}, false
	}
	s := page.Sessions[i]
	got := liveState{state: s.State, reason: s.Reason}
	for _, q := range asked.Questions {
		if q.Session == s.ID && len(q.Items) > 0 {
			got.via, got.ask = q.Via, q.Items[0].Text
		}
	}
	return s, got, true
}

// waitState waits for the state of one session. again, if not nil, sends the last hook call again when
// the general question took the place of the question of the hook. This is a known race of the daemon:
// the questions channel can read the session before the hook call gets to it.
func (m *liveMachine) waitState(t *testing.T, harnessSession string, want liveState, again func()) wire.DaemonSession {
	t.Helper()
	var s wire.DaemonSession
	waitFor(t, "state of "+harnessSession, func() error {
		session, got, ok := m.session(t, harnessSession)
		s = session
		if again != nil && got.via == wire.ViaWaiting && want.via != wire.ViaWaiting {
			again()
		}
		if !ok || got != want {
			return fmt.Errorf("got %+v (found %t), want %+v", got, ok, want)
		}
		return nil
	})
	return s
}

// waitRestored waits for the state of a session after a restart. A session that waits must ask again: the
// text and the source of the question can change. A finished turn that asked gets no question again.
func (m *liveMachine) waitRestored(t *testing.T, harnessSession string, want liveState) {
	t.Helper()
	waitFor(t, "session "+harnessSession+" after the restart", func() error {
		_, got, ok := m.session(t, harnessSession)
		if !ok || got.state != want.state || got.reason != want.reason || (want.state == wire.PhaseWaiting && got.via == "") {
			return fmt.Errorf("got %+v (found %t), want %+v", got, ok, want)
		}
		return nil
	})
}

// waitKinds waits until the events of one session have these kinds in this order. Other rows can be
// between them.
func (m *liveMachine) waitKinds(t *testing.T, session string, kinds ...string) {
	t.Helper()
	waitFor(t, "events of "+session, func() error {
		var page wire.EventPage
		m.get(t, "/v1/events/rows?limit=200", &page)
		var got []string
		n := 0
		for _, e := range page.Events {
			if e.Session != session {
				continue
			}
			got = append(got, e.Kind)
			if n < len(kinds) && e.Kind == kinds[n] {
				n++
			}
		}
		if n < len(kinds) {
			return fmt.Errorf("no %s after %v in %v", kinds[n], kinds[:n], got)
		}
		return nil
	})
}

func bashCall(command string) map[string]any {
	return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}}
}

// TestLiveHookSessions follows a Claude Code session of the user from the hook program to /v1. Then a new
// daemon reads the same data.
func TestLiveHookSessions(t *testing.T) {
	m := newLiveMachine(t)
	stop := m.start(t)

	var settings wire.ApprovalSettings
	m.get(t, "/v1/approvals/settings", &settings)
	settings.AutoApprove = true
	settings.KeepGoing.On, settings.KeepGoing.AfterSec = true, 600
	if err := m.call(http.MethodPut, "/v1/approvals/settings", settings, nil); err != nil {
		t.Fatal(err)
	}

	const done = "Done. Should I open the pull request?"
	const allow = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}`
	ask := map[string]any{"tool_name": "AskUserQuestion", "tool_input": map[string]any{"questions": []any{map[string]any{
		"question": "Which color?", "options": []any{map[string]any{"label": "Red"}, map[string]any{"label": "Blue"}}}}}}
	working := liveState{state: wire.PhaseWorking}

	var s wire.DaemonSession
	for _, step := range []struct {
		name, event string
		fields      map[string]any
		reply       string
		want        liveState
	}{
		{"start", "SessionStart", map[string]any{"source": "startup"}, "{}",
			liveState{state: wire.PhaseDone, reason: wire.ReasonTurnEnd}},
		{"prompt", "UserPromptSubmit", map[string]any{"prompt": "fix the bug"}, "{}", working},
		{"tool", "PreToolUse", bashCall("ls"), "{}", working},
		{"allowed", "PermissionRequest", bashCall("ls"), allow, working},
		{"tool end", "PostToolUse", bashCall("ls"), "{}", working},
		{"held", "PermissionRequest", bashCall("git push"), "{}",
			liveState{wire.PhaseWaiting, wire.ReasonPermission, wire.ViaPermission, "git push"}},
		{"approved in the terminal", "PostToolUse", bashCall("git push"), "{}", working},
		{"form", "PreToolUse", ask, "{}", liveState{wire.PhaseWaiting, wire.ReasonQuestion, wire.ViaForm, "Which color?"}},
		{"form answered", "PostToolUse", ask, "{}", working},
		{"turn question", "Stop", map[string]any{"last_assistant_message": done}, "{}",
			liveState{wire.PhaseDone, wire.ReasonQuestion, wire.ViaTurn, done}},
	} {
		call := func() {
			if reply := m.hook(t, "s-live", step.event, step.fields); reply != step.reply {
				t.Errorf("%s: reply %s, want %s", step.name, reply, step.reply)
			}
		}
		call()
		s = m.waitState(t, "s-live", step.want, call)
	}
	if s.Cwd != m.ws || s.Harness != "claude" || s.Auto == nil || s.Auto.Allowed != 1 {
		t.Errorf("session %+v, auto %+v", s, s.Auto)
	}
	var asked wire.DaemonQuestionsPage
	m.get(t, "/v1/questions", &asked)
	if len(asked.Questions) != 1 || asked.Questions[0].KeepGoing == nil {
		t.Errorf("no Keep going plan: %+v", asked.Questions)
	}
	m.waitKinds(t, s.ID, "session.started", "prompt.submitted", "turn.started", "approval.allowed", "approval.held",
		"wait.started", "wait.ended", "wait.started", "wait.ended", "turn.ended")

	// A second session stays on a permission question.
	held := liveState{wire.PhaseWaiting, wire.ReasonPermission, wire.ViaPermission, "git push"}
	m.hook(t, "s-held", "SessionStart", map[string]any{"source": "startup"})
	m.hook(t, "s-held", "UserPromptSubmit", map[string]any{"prompt": "ship it"})
	push := func() { m.hook(t, "s-held", "PermissionRequest", bashCall("git push")) }
	push()
	m.waitState(t, "s-held", held, push)

	before := map[string]liveState{}
	for _, id := range []string{"s-live", "s-held"} {
		_, before[id], _ = m.session(t, id)
	}
	stop()
	// No daemon takes these calls. The hook program keeps them for the next one.
	m.hook(t, "s-away", "SessionStart", map[string]any{"source": "startup"})
	m.hook(t, "s-away", "UserPromptSubmit", map[string]any{"prompt": "while you were away"})
	m.start(t)

	for id, want := range before {
		m.waitRestored(t, id, want)
	}
	m.waitState(t, "s-away", working, nil)
}
