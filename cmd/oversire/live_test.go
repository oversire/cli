//go:build !windows

package main

// The live tests run the daemon and the hook program with their real start code. Each path, port and
// program that they use is in a temporary folder. They read the results from /v1 only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/server/servertest"
	sessionbook "github.com/oversire/cli/internal/session"
)

// liveEnv are the prefixes of the env variables that could lead a test to the agents, the daemon or
// the repositories of the user.
var liveEnv = []string{"ORCA_", "OVERSIRE_", "AGENT_VISOR", "AGENTWIRE_", "CLAUDE", "CODEX", "ANTHROPIC_", "OPENAI_",
	"XDG_", "GIT_", "PI_", "OMP_", "OPENCODE", "XPC_"}

// holdPrompt is the prompt that keeps a turn of the fake claude open.
const holdPrompt = "hold the turn"

// liveMachine is one test home: the config, the data, the user home, one repository with one worktree
// group, and one port.
type liveMachine struct {
	root, conf, home, repo, ws, url string
	log                             *liveLog
	orca                            string // the orca program that findOrca gives; empty: the machine has no Orca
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
	// A short folder: a socket path has a limit of 103 bytes. With a longer one, the visor puts its sockets
	// in a folder of the user in /tmp.
	root, err := os.MkdirTemp("/tmp", "ov")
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
	port := servertest.FreePort(t)
	off := false
	cfg := config.Config{Name: "test", Roles: []string{config.RoleServe}, DataDir: filepath.Join(root, "d"),
		Serve: &config.ServeConfig{Port: port, Tailscale: &off}}
	if err := (config.Paths{Dir: m.conf}).SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	m.url = "http://127.0.0.1:" + strconv.Itoa(port)
	return m
}

// options are the values of one oversire process of the machine.
func (m *liveMachine) options(t *testing.T, stdin string) (cli.Options, *bytes.Buffer) {
	o, out := testOptions(t, stdin)
	o.Paths = config.Paths{Dir: m.conf}
	o.Home = m.home
	o.Exe = os.Args[0]
	if m.orca != "" {
		o.FindOrca = func() (string, bool) { return m.orca, true }
	}
	return o, out
}

// start runs the daemon as `oversire daemon run` does. The returned function stops it.
func (m *liveMachine) start(t *testing.T) (stop func()) {
	t.Helper()
	o, _ := m.options(t, "")
	o.Log = slog.New(slog.NewTextHandler(m.log, nil))
	o.Cmds = proc.NewLogged(o.Log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- newDaemon(cli.New(o).DaemonDeps()).run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			// A stop can give context.Canceled: the task that ends first decides the error.
			if err != nil && !errors.Is(err, context.Canceled) {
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
	o, out := m.options(t, string(b))
	if err := cli.New(o).Hook(context.Background(), []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

// liveState is what /v1 tells about one session.
type liveState struct {
	state  sessionbook.SessionPhase
	reason sessionbook.SessionReason
	via    sessionbook.QuestionVia // empty: no open question
	ask    string                  // the text of the first item of the question
}

// session gives the state of the session with this id or harness session. ok is false when the daemon has none.
func (m *liveMachine) session(t *testing.T, name string) (sessionbook.DaemonSession, liveState, bool) {
	t.Helper()
	var page sessionbook.DaemonSessionsPage
	var asked sessionbook.DaemonQuestionsPage
	m.get(t, "/v1/sessions", &page)
	m.get(t, "/v1/questions", &asked)
	i := slices.IndexFunc(page.Sessions, func(s sessionbook.DaemonSession) bool { return s.ID == name || s.HarnessSession == name })
	if i < 0 {
		return sessionbook.DaemonSession{}, liveState{}, false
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
func (m *liveMachine) waitState(t *testing.T, name string, want liveState, again func()) sessionbook.DaemonSession {
	t.Helper()
	var s sessionbook.DaemonSession
	waitFor(t, "state of "+name, func() error {
		session, got, ok := m.session(t, name)
		s = session
		if again != nil && got.via == sessionbook.ViaWaiting && want.via != sessionbook.ViaWaiting {
			again()
		}
		if !ok || got != want {
			return fmt.Errorf("got %+v (found %t), want %+v", got, ok, want)
		}
		return nil
	})
	return s
}

// waitKinds waits until the events of one session have these kinds in this order. Other rows can be
// between them. A row names a session by its id or by its start key.
func (m *liveMachine) waitKinds(t *testing.T, ids []string, kinds ...string) {
	t.Helper()
	waitFor(t, "events of "+ids[0], func() error {
		var page event.EventPage
		m.get(t, "/v1/events/rows?limit=200", &page)
		var got []string
		n := 0
		for _, e := range page.Events {
			if !slices.Contains(ids, e.Session) {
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

// TestLiveSessions follows sessions of the hook program and of the built-in runtime to /v1. Then a new daemon
// reads the same data, and keeps the open questions.
func TestLiveSessions(t *testing.T) {
	m := newLiveMachine(t)
	m.fakeClaude(t)
	stop := m.start(t)
	hooksAfter := m.hookSessions(t)
	builtinAfter := m.builtinSessions(t)

	stop()
	// No daemon takes these calls. The hook program keeps them for the next one.
	m.hook(t, "s-away", "SessionStart", map[string]any{"source": "startup"})
	m.hook(t, "s-away", "UserPromptSubmit", map[string]any{"prompt": "while you were away"})
	m.start(t)
	m.waitState(t, "s-away", liveState{state: sessionbook.PhaseWorking}, nil)
	builtinAfter()
	hooksAfter()
}

// hookSessions runs Claude Code sessions of the user. The result checks them after a restart.
func (m *liveMachine) hookSessions(t *testing.T) (after func()) {
	t.Helper()
	var settings sessionbook.ApprovalSettings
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
	working := liveState{state: sessionbook.PhaseWorking}

	var s sessionbook.DaemonSession
	for _, step := range []struct {
		name, event string
		fields      map[string]any
		reply       string
		want        liveState
	}{
		{"start", "SessionStart", map[string]any{"source": "startup"}, "{}",
			liveState{state: sessionbook.PhaseDone, reason: sessionbook.ReasonTurnEnd}},
		{"prompt", "UserPromptSubmit", map[string]any{"prompt": "fix the bug"}, "{}", working},
		{"tool", "PreToolUse", bashCall("ls"), "{}", working},
		{"allowed", "PermissionRequest", bashCall("ls"), allow, working},
		{"tool end", "PostToolUse", bashCall("ls"), "{}", working},
		{"held", "PermissionRequest", bashCall("git push"), "{}",
			liveState{sessionbook.PhaseWaiting, sessionbook.ReasonPermission, sessionbook.ViaPermission, "git push"}},
		{"approved in the terminal", "PostToolUse", bashCall("git push"), "{}", working},
		{"form", "PreToolUse", ask, "{}", liveState{sessionbook.PhaseWaiting, sessionbook.ReasonQuestion, sessionbook.ViaForm, "Which color?"}},
		{"form answered", "PostToolUse", ask, "{}", working},
		{"turn question", "Stop", map[string]any{"last_assistant_message": done}, "{}",
			liveState{sessionbook.PhaseDone, sessionbook.ReasonQuestion, sessionbook.ViaTurn, done}},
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
	var asked sessionbook.DaemonQuestionsPage
	m.get(t, "/v1/questions", &asked)
	if len(asked.Questions) != 1 || asked.Questions[0].KeepGoing == nil {
		t.Errorf("no Keep going plan: %+v", asked.Questions)
	}
	m.waitKinds(t, []string{s.ID}, "session.started", "prompt.submitted", "turn.started", "approval.allowed", "approval.held",
		"wait.started", "wait.ended", "wait.started", "wait.ended", "turn.ended")

	// A second session stays on a permission question.
	held := liveState{sessionbook.PhaseWaiting, sessionbook.ReasonPermission, sessionbook.ViaPermission, "git push"}
	m.hook(t, "s-held", "SessionStart", map[string]any{"source": "startup"})
	m.hook(t, "s-held", "UserPromptSubmit", map[string]any{"prompt": "ship it"})
	push := func() { m.hook(t, "s-held", "PermissionRequest", bashCall("git push")) }
	push()
	m.waitState(t, "s-held", held, push)

	before := map[string]liveState{}
	for _, id := range []string{"s-live", "s-held"} {
		_, before[id], _ = m.session(t, id)
	}
	return func() {
		for id, want := range before {
			m.waitState(t, id, want, nil)
		}
	}
}

// fakeClaude puts a claude program on the PATH of the machine. It speaks the stream-json of Claude Code and
// gives one turn for each prompt. A prompt with holdPrompt keeps its turn open until the file release exists.
func (m *liveMachine) fakeClaude(t *testing.T) {
	t.Helper()
	const script = `#!/bin/sh
case "$*" in *--version*) echo '9.9.9 (Claude Code)'; exit 0;; esac
while read -r line; do
  case "$line" in
    *'"type":"control_request"'*) id=${line#*'"request_id":"'}
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"'"${id%%%%\"*}"'","response":{}}}';;
    *'"type":"user"'*)
      echo '{"type":"system","subtype":"init","session_id":"s-fake"}'
      text='Turn is done.'
      case "$line" in *'%[1]s'*)
        while [ -d '%[2]s' ] && [ ! -e '%[2]s/release' ]; do /bin/sleep 0.02; done
        text='Held turn is done.';;
      esac
      echo '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"'"$text"'"}]}}'
      echo '{"type":"result","subtype":"success","session_id":"s-fake"}';;
  esac
done
`
	if err := os.WriteFile(filepath.Join(m.root, "bin", "claude"), fmt.Appendf(nil, script, holdPrompt, m.root), 0o700); err != nil {
		t.Fatal(err)
	}
}

// order sends one work order to /v1 and waits for its end.
func (m *liveMachine) order(t *testing.T, runtime, id string, payload sessionbook.Payload) sessionbook.WorkOrderResult {
	t.Helper()
	now := time.Now()
	o := orders.WorkOrder{ID: id, Runner: "test", Runtime: runtime, Payload: payload, Suggestion: id,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute), State: orders.StateSent}
	if err := m.call(http.MethodPost, "/v1/orders", o, nil); err != nil {
		t.Fatal(err)
	}
	var got struct {
		State  orders.State                `json:"state"`
		Result sessionbook.WorkOrderResult `json:"result"`
	}
	waitFor(t, "end of order "+id, func() error {
		m.get(t, "/v1/orders/"+id, &got)
		if got.State != orders.StateDone && got.State != orders.StateFailed {
			return fmt.Errorf("state %s", got.State)
		}
		return nil
	})
	if got.State != orders.StateDone {
		t.Fatalf("order %s %s: %s", id, got.State, got.Result.Error)
	}
	return got.Result
}

// waitTurns waits until the turns of the session have each of the texts.
func (m *liveMachine) waitTurns(t *testing.T, session string, texts ...string) {
	t.Helper()
	waitFor(t, "turns of "+session, func() error {
		var page sessionbook.SessionTurnsPage
		m.get(t, "/v1/sessions/"+url.PathEscape(session)+"/turns", &page)
		return hasTexts(page.Turns, texts)
	})
}

func hasTexts(turns []sessionbook.SessionTurn, texts []string) error {
	var got []string
	for _, turn := range turns {
		got = append(got, turn.Text)
	}
	for _, text := range texts {
		if !slices.Contains(got, text) {
			return fmt.Errorf("no %q in %q", text, got)
		}
	}
	return nil
}

// chat attaches the chat view of the session and reads until it has each of the texts.
func (m *liveMachine) chat(t *testing.T, session string, texts ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, m.url+"/v1/sessions/"+url.PathEscape(session)+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	attach, err := sessionbook.Encode(sessionbook.StreamAttach{View: sessionbook.ViewChat})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageText, attach); err != nil {
		t.Fatal(err)
	}
	var turns []sessionbook.SessionTurn
	for attached := false; ; {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("chat of %s: %v, %v", session, err, hasTexts(turns, texts))
		}
		frame, err := sessionbook.DecodeDaemonFrame(data)
		if err != nil {
			t.Fatal(err)
		}
		switch f := frame.(type) {
		case sessionbook.StreamAttached:
			attached = f.Writable
		case sessionbook.StreamTurns:
			turns = append(turns, f.Turns...)
		}
		if attached && hasTexts(turns, texts) == nil {
			return
		}
	}
}

// builtinSessions starts agents in the built-in runtime with work orders. At the restart, one session waits
// and the turn of the other one runs in the visor. The result checks them after a restart.
func (m *liveMachine) builtinSessions(t *testing.T) (after func()) {
	t.Helper()
	launch := func(name, prompt string) (string, sessionbook.SessionRef) {
		res := m.order(t, "oversire", "o-"+name, sessionbook.LaunchRequest{Repo: m.repo, Name: name, Agent: "claude", Prompt: prompt, Key: "work:" + name})
		if res.Session == nil || res.PaneKey == "" {
			t.Fatalf("result %+v", res)
		}
		return res.PaneKey, *res.Session
	}
	idle, idleRef := launch("t-2", "hello")
	// A finished turn of this runtime gives the general question, not a question of the turn text.
	waiting := liveState{sessionbook.PhaseWaiting, sessionbook.ReasonTurnEnd, sessionbook.ViaWaiting, "The session waits for you. OverSire cannot read the prompt."}
	s := m.waitState(t, idle, waiting, nil)
	if s.Runtime != "oversire" || s.Harness != "claude" || s.Key != "work:t-2" || s.Branch != "t-2" || s.LastMessage != "Turn is done." {
		t.Errorf("session %+v", s)
	}
	m.waitTurns(t, idle, "hello", "Turn is done.")
	m.chat(t, idle, "hello", "Turn is done.")
	busy, _ := launch("t-3", holdPrompt)
	m.waitState(t, busy, liveState{state: sessionbook.PhaseWorking}, nil)

	return func() {
		m.waitState(t, idle, waiting, nil)
		m.waitTurns(t, idle, "hello", "Turn is done.")
		m.waitState(t, busy, liveState{state: sessionbook.PhaseWorking}, nil)
		if err := os.WriteFile(filepath.Join(m.root, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		m.waitState(t, busy, waiting, nil)
		m.waitTurns(t, busy, holdPrompt, "Held turn is done.")
		m.chat(t, busy, "Held turn is done.")

		// The next prompt of the waiting session starts its agent again.
		m.order(t, "oversire", "o-send", sessionbook.SendPayload{Session: idleRef, Text: "go on"})
		m.waitTurns(t, idle, "go on")
		m.waitState(t, idle, waiting, nil)
		m.order(t, "oversire", "o-stop", sessionbook.StopPayload{Session: idleRef})
		m.waitState(t, idle, liveState{state: sessionbook.PhaseDone}, nil)
		// The rows of this runtime have no turn kinds now.
		m.waitKinds(t, []string{idle, "work:t-2"}, "session.started")
		m.waitKinds(t, []string{busy, "work:t-3"}, "session.started", "wait.started")
	}
}

// TestLiveNoticeAfterRestart writes rows while no daemon runs. The next daemon gives a notice for the row that is
// not older than 10 minutes. The daemon after it does not give that notice again.
func TestLiveNoticeAfterRestart(t *testing.T) {
	m := newLiveMachine(t)
	limit := func(account string, age time.Duration) event.Draft {
		return event.Draft{ID: "daemon:limit:" + account, At: time.Now().Add(-age), Kind: "limits.reached",
			ActorType: event.ActorSystem, Actor: "daemon", Via: "poll", Payload: json.RawMessage(`{"account":"` + account + `"}`)}
	}
	// after writes a row to the daemon that runs, waits for its notice, and gives all limit notices.
	after := func(account string) (ids []string) {
		t.Helper()
		if err := m.call(http.MethodPost, "/v1/events", event.EventAppend{Events: []event.Draft{limit(account, 0)}}, nil); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the notice of "+account, func() error {
			var page notices.NoticesPage
			m.get(t, "/v1/notices", &page)
			ids = nil
			for _, n := range page.Notices {
				if strings.HasPrefix(n.ID, "limit:") {
					ids = append(ids, n.ID)
				}
			}
			if !slices.Contains(ids, "limit:"+account) {
				return fmt.Errorf("got %v", ids)
			}
			return nil
		})
		slices.Sort(ids)
		return ids
	}
	stop := m.start(t)
	after("first")
	stop()

	spool := event.NewSpool(event.SpoolPath(filepath.Join(m.root, "d")))
	if err := spool.Write([]event.Draft{limit("away", time.Minute), limit("old", 11*time.Minute)}); err != nil {
		t.Fatal(err)
	}
	stop = m.start(t)
	if got := after("second"); !slices.Equal(got, []string{"limit:away", "limit:second"}) {
		t.Errorf("after the first restart: %v", got)
	}
	stop()

	m.start(t)
	if got := after("third"); !slices.Equal(got, []string{"limit:third"}) {
		t.Errorf("after the second restart: %v", got)
	}
}

// A task of the serve role that ends stops the daemon, with the error of that task.
func TestLiveTaskEnds(t *testing.T) {
	m := newLiveMachine(t)
	// The port of the daemon is taken: the server task ends.
	ln, err := net.Listen("tcp", strings.TrimPrefix(m.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	o, _ := m.options(t, "")
	o.Log = slog.New(slog.NewTextHandler(m.log, nil))
	o.Cmds = proc.NewLogged(o.Log)
	done := make(chan error, 1)
	go func() { done <- newDaemon(cli.New(o).DaemonDeps()).run(t.Context()) }()
	select {
	case err := <-done:
		if err == nil || !strings.HasPrefix(err.Error(), "listen ") {
			t.Errorf("daemon: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the daemon did not stop")
	}
}
