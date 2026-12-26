package approve

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

func approverFor(t *testing.T, s *wire.ApprovalSettings, off ...string) *Approver {
	t.Helper()
	dir := t.TempDir()
	p := config.Paths{Dir: dir}
	if s != nil {
		if err := config.WriteJSON(p.Approvals(), *s); err != nil {
			t.Fatal(err)
		}
	}
	if len(off) > 0 {
		if err := config.WriteJSON(p.ApprovalSwitches(), switchFile{Off: off}); err != nil {
			t.Fatal(err)
		}
	}
	return NewApprover(p, func(string) string { return "" })
}

func ls() session.ApprovalRequest {
	in, _ := json.Marshal(map[string]string{"command": "ls"})
	return session.ApprovalRequest{Session: "cli:s1", Cwd: groupCwd, ToolName: "Bash", ToolInput: in, AgentType: "Explore"}
}

func TestApproverAllows(t *testing.T) {
	s := on()
	got := approverFor(t, &s).Approve(ls())
	if got == nil || got.Verdict != wire.VerdictAllowed || got.Rule != wire.RuleWorktreeBash || got.AgentType != "Explore" {
		t.Errorf("got %+v", got)
	}
}

func TestSessionSwitchOffGivesNil(t *testing.T) {
	s := on()
	if got := approverFor(t, &s, "cli:s1").Approve(ls()); got != nil {
		t.Errorf("got %+v", got)
	}
}

func TestMissingSettingsGivesNil(t *testing.T) {
	if got := approverFor(t, nil).Approve(ls()); got != nil {
		t.Errorf("got %+v", got)
	}
}

func TestBadSettingsGivesNil(t *testing.T) {
	a := approverFor(t, nil)
	if err := os.WriteFile(a.Paths.Approvals(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := a.Approve(ls()); got != nil {
		t.Errorf("got %+v", got)
	}
}
