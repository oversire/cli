package pace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
)

var wake = time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)

func gateCall(session, agent, tool, command string) sessionhooks.GateCall {
	c := sessionhooks.GateCall{Harness: "claude", Session: session, Agent: agent, Tool: tool}
	if command != "" {
		c.Input, _ = json.Marshal(map[string]string{"command": command})
	}
	return c
}

// gateFileOf writes a gate file now for the session cli:s1 at the stage.
func gateFileOf(t *testing.T, stage Stage) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pace", "gate.json")
	if err := WriteGateFile(path, GateFile{At: t0, Entries: []GateEntry{{Kind: KindSession, IDs: []string{"cli:s1"}, Label: "glm", Stage: stage, Until: &wake}}}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGateFileMatch(t *testing.T) {
	f := GateFile{Entries: []GateEntry{
		{Kind: KindSession, IDs: []string{"cli:worker", "worker-hs", "cli:worker-hs"}},
		{Kind: KindSession, IDs: []string{"os1"}},
		{Kind: KindSession, IDs: []string{"pane1"}},
		{Kind: KindSubagent, IDs: []string{"agent-1"}},
		{Kind: KindSubagent, IDs: []string{"ses_child"}},
	}}
	for _, c := range []struct {
		name   string
		call   sessionhooks.GateCall
		wantID string
	}{
		{"a Claude subagent by its agent id", gateCall("worker", "agent-1", "Bash", "ls"), "agent-1"},
		{"the conductor of that subagent by its session: the subagent entry does not match", gateCall("worker", "", "Bash", "ls"), "cli:worker"},
		{"the harness session of a pane", sessionhooks.GateCall{Harness: "claude", Session: "worker-hs", Tool: "Edit"}, "cli:worker"},
		{"an oversire session by OVERSIRE_SESSION", sessionhooks.GateCall{Harness: "claude", Tool: "Edit", Env: session.HookEnv{OversireSession: "os1"}}, "os1"},
		{"an Orca pane by its pane key", sessionhooks.GateCall{Harness: "claude", Tool: "Edit", Env: session.HookEnv{PaneKey: "pane1"}}, "pane1"},
		{"an OpenCode child by its agent id", sessionhooks.GateCall{Harness: "opencode", Session: "ses_root", Agent: "ses_child", Tool: "Edit"}, "ses_child"},
		{"an OpenCode session by its session id", sessionhooks.GateCall{Harness: "opencode2", Session: "ses_child", Tool: "Edit"}, "ses_child"},
		{"your own session", gateCall("you", "", "Bash", "ls"), ""},
		{"a call with no identity", sessionhooks.GateCall{Harness: "claude", Tool: "Edit"}, ""},
	} {
		e, ok := f.Match(c.call)
		if ok != (c.wantID != "") || ok && !slices.Contains(e.IDs, c.wantID) {
			t.Errorf("%s: %+v %v, want %q", c.name, e.IDs, ok, c.wantID)
		}
	}
	// OpenCode does not match the pane: its shared service names the pane that started the service.
	if _, ok := f.Match(sessionhooks.GateCall{Harness: "opencode", Tool: "Edit", Env: session.HookEnv{PaneKey: "pane1"}}); ok {
		t.Error("an OpenCode call matched a pane")
	}
}

func TestGateStaleFileRefusesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pace", "gate.json")
	call := gateCall("s1", "", "Edit", "")
	fresh := GateFile{At: t0, Entries: []GateEntry{{Kind: KindSession, IDs: []string{"cli:s1"}, Stage: StagePark, Until: &wake}}}
	if _, ok := LoadGateFile(path, t0); ok {
		t.Fatal("a missing file loads")
	}
	if reason, refused := NewGate(path, func() time.Time { return t0 }).RefuseCall(call); refused {
		t.Fatalf("a missing file refused: %q", reason)
	}
	if err := WriteGateFile(path, GateFile{At: t0.Add(-MaxGateAge - time.Second), Entries: fresh.Entries}); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadGateFile(path, t0); ok {
		t.Fatal("an old file loads")
	}
	if reason, refused := NewGate(path, func() time.Time { return t0 }).RefuseCall(call); refused {
		t.Fatalf("an old file refused: %q", reason)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadGateFile(path, t0); ok {
		t.Fatal("a bad file loads")
	}
	if reason, refused := NewGate(path, func() time.Time { return t0 }).RefuseCall(call); refused {
		t.Fatalf("a bad file refused: %q", reason)
	}
	// A fresh file parks, and a file from the future is not trusted.
	if err := WriteGateFile(path, fresh); err != nil {
		t.Fatal(err)
	}
	if reason, refused := NewGate(path, func() time.Time { return t0 }).RefuseCall(call); !refused || reason != ParkReason(&wake, time.Local) {
		t.Fatalf("a fresh file: %q %v", reason, refused)
	}
	if _, ok := LoadGateFile(path, t0.Add(-2*time.Minute)); ok {
		t.Fatal("a file from the future loads")
	}
	if st, err := os.Stat(path); runtime.GOOS != "windows" && (err != nil || st.Mode().Perm() != 0o600) {
		t.Fatalf("mode %v %v", st.Mode().Perm(), err)
	}
}

func TestGateSlowRefusesTestsAndSubagents(t *testing.T) {
	g := NewGate(gateFileOf(t, StageSlow), func() time.Time { return t0 })
	for _, c := range []struct {
		tool, command string
		refused       bool
	}{
		{"Bash", "oversire verify -- go test ./...", true},
		{"Bash", "cd x && swift build", true},
		{"Task", "", true},
		{"Edit", "", false},
		{"Bash", "git commit -m x", false},
		{"Bash", "go mod tidy", false},
	} {
		reason, refused := g.RefuseCall(gateCall("s1", "", c.tool, c.command))
		if refused != c.refused || refused && !strings.HasPrefix(reason, "Slowed by pace: glm is near your reserve.") {
			t.Errorf("%s %q: %q %v", c.tool, c.command, reason, refused)
		}
	}
	// The gate without the identity of the call never refuses.
	if reason, refused := g.Refuse("/tmp", "Task", nil); refused {
		t.Fatalf("Refuse: %q", reason)
	}
}

func TestGateParkAllowsCommitAndReports(t *testing.T) {
	g := NewGate(gateFileOf(t, StagePark), func() time.Time { return t0 })
	for _, command := range []string{"git status", "cd x && git commit -m y", "oversire pace gate", "oversire pace wait --timeout 8m", "oversire worker done --verdict done", "oversire step done --run rb_1 --step implement --verdict done",
		"git -C x commit -m y", "/usr/local/bin/oversire pace gate --json"} {
		if reason, refused := g.RefuseCall(gateCall("s1", "", "Bash", command)); refused {
			t.Errorf("%q: %q", command, reason)
		}
	}
}

func TestGateParkRefusesOtherTools(t *testing.T) {
	g := NewGate(gateFileOf(t, StagePark), func() time.Time { return t0 })
	want := ParkReason(&wake, time.Local)
	for _, c := range []struct {
		tool, command string
	}{
		{"Edit", ""}, {"Read", ""}, {"Bash", "git push"}, {"Bash", "git status && make"}, {"Bash", "oversire ci wait 9"}, {"Bash", "echo 'open"},
	} {
		if reason, refused := g.RefuseCall(gateCall("s1", "", c.tool, c.command)); !refused || reason != want {
			t.Errorf("%s %q: %q %v", c.tool, c.command, reason, refused)
		}
	}
}
