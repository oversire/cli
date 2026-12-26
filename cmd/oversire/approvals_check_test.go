package main

import (
	"context"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
)

func TestApprovalsCheck(t *testing.T) {
	cl, out, _ := testCLI(t, "")
	dir := cl.paths.Dir
	s := session.DefaultApprovalSettings()
	s.AutoApprove = true
	if err := config.WriteJSON(config.Paths{Dir: dir}.Approvals(), s); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"approvals", "check", "--cwd", "/x/.wt/t1/cli", "--", "go test ./..."}, "allowed: Bash commands in worktree groups"},
		{[]string{"approvals", "check", "--cwd", "/x/.wt/t1/cli", "--", "git push origin main"}, "held: Push and release"},
		{[]string{"approvals", "check", "--cwd", "/x/.wt/t1/cli", "--", "rm -f $D/*.png"}, "no decision: not sure: variable $D"},
		{[]string{"approvals", "check", "--cwd", "/x/.wt/t1/cli", "--tool", "Edit", "--", "/x/.wt/t1/cli/a.go"}, "allowed: File edits in worktree groups"},
		{[]string{"approvals", "check", "--cwd", "/y", "--", "ls"}, "no decision: no rule matches"},
		{[]string{"approvals", "check", "--json", "--cwd", "/x/.wt/t1", "--", "ls"}, `"verdict": "allowed"`},
	}
	for _, c := range cases {
		out.Reset()
		err := cl.approvals(context.Background(), c.args[1:])
		if err != nil || !strings.Contains(out.String(), c.want) {
			t.Errorf("%v: %q %v", c.args, out.String(), err)
		}
	}
	if err := cl.approvals(context.Background(), []string{"check"}); err == nil {
		t.Error("no command is a usage error")
	}
}
