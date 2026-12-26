package approve

import (
	"os"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

// Approver is the check that the hook command runs. It reads two small files and uses no network.
type Approver struct {
	Paths    config.Paths
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
}

func NewApprover(p config.Paths, getenv func(string) string) *Approver {
	return &Approver{Paths: p, Getenv: getenv, ReadFile: os.ReadFile}
}

// Approve gives the verdict for one call, or nil when no rule decides. A file error gives nil.
func (a *Approver) Approve(r session.ApprovalRequest) *wire.HookApproval {
	s, err := Load(a.Paths.Approvals())
	if err != nil || !s.AutoApprove {
		return nil
	}
	if off, err := LoadSwitches(a.Paths.ApprovalSwitches()); err == nil && off[r.Session] {
		return nil
	}
	get := a.Getenv
	if get == nil {
		get = r.Getenv
	}
	env := Env{Home: get("HOME"), TmpDir: get("TMPDIR"), ReadFile: a.ReadFile}
	d := Decide(s, Request{Tool: r.ToolName, Input: r.ToolInput, Cwd: r.Cwd}, env)
	if d.Verdict == "" {
		return nil
	}
	return &wire.HookApproval{Verdict: d.Verdict, Rule: d.Rule, Group: d.Group, AgentType: r.AgentType}
}
