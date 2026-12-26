package session

import (
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/vendors"
)

func TestBookReport(t *testing.T) {
	b, _ := newBook(filepath.Join(t.TempDir(), "sessions.json"))
	ref := SessionRef{Workspace: WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "app/oversire-1"}, ID: "s-1"}
	rs := RunnerSession{ID: "s-1", Runner: "mbp", Session: ref, Order: "wo-1", Agent: "claude", Repo: "/src/app", Branch: "oversire-1",
		State: SessionWaitingPermission, StartedAt: at(0), UpdatedAt: at(0),
		Permission: &PermissionPrompt{ID: "p-1", Tool: "Bash", Text: "ls", ExpiresAt: at(60e9)}}
	b.Report(rs)
	s, ok := b.Get("s-1")
	if !ok || s.Runtime != agent.RuntimeOversire || s.Harness != "claude" || s.Workspace != "app/oversire-1" || s.Branch != "oversire-1" ||
		s.State != PhaseWaiting || s.Reason != ReasonPermission || len(s.Sources) != 1 || s.Sources[0] != SessionSourceWire {
		t.Fatalf("%+v", s)
	}
	if tool, input := b.Tool("s-1"); tool != "Bash" || input != "ls" {
		t.Fatal(tool, input)
	}
	if s.View != SessionViewChat {
		t.Fatalf("view %q", s.View)
	}
	rs.View, rs.UpdatedAt = SessionViewTerminal, at(5e8)
	b.Report(rs)
	if s, _ := b.Get("s-1"); s.View != SessionViewTerminal {
		t.Fatalf("view %q", s.View)
	}
	rs.View = ""

	rs.State, rs.Permission, rs.UpdatedAt = SessionWaitingInput, nil, at(1e9)
	rs.Question = &RunnerQuestion{ID: "q-1", Round: 1, AskedAt: at(1e9)}
	b.Report(rs)
	if s, _ := b.Get("s-1"); s.State != PhaseWaiting || s.Reason != ReasonQuestion || s.Question != "q-1" {
		t.Fatalf("%+v", s)
	}

	rs.State, rs.Question, rs.Summary, rs.UpdatedAt = SessionDone, nil, "All tests pass.", at(2e9)
	b.Report(rs)
	if s, _ := b.Get("s-1"); s.State != PhaseDone || s.Reason != "" || s.Question != "" || s.LastMessage != "All tests pass." {
		t.Fatalf("%+v", s)
	}
}

func TestEndRunnerSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	b, _ := newBook(path)
	for _, id := range []string{"s-live", "s-lost"} {
		b.Report(RunnerSession{ID: id, Agent: "claude", State: SessionWorking, StartedAt: at(0), UpdatedAt: at(0)})
	}
	b.Apply(Patch{ID: "hook-1", Source: FromHook, State: ptr(PhaseWorking)})
	if err := b.Save(true); err != nil {
		t.Fatal(err)
	}
	// The daemon restarts. The runtime knows only s-live.
	b, _ = newBook(path)
	b.EndRunnerSessions(func(id string) bool { return id == "s-live" })
	if s, _ := b.Get("s-live"); s.State != PhaseWorking {
		t.Fatalf("live: %+v", s)
	}
	if s, _ := b.Get("s-lost"); s.State != PhaseFailed || s.LastMessage != "The daemon stopped during the session." {
		t.Fatalf("lost: %+v", s)
	}
	if s, _ := b.Get("hook-1"); s.State != PhaseWorking {
		t.Fatalf("hook: %+v", s)
	}
}
