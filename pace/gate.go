package pace

import (
	"encoding/json"
	"path"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/shellcmd"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/session/spankind"
)

// Gate is the pace gate of the pre-tool hook. It reads the gate file that the daemon writes and makes no network
// call. A missing, bad or old file refuses nothing. It implements hook.Gate and sessionhooks.CallGate.
type Gate struct {
	path  string
	clock func() time.Time
}

func NewGate(path string, clock func() time.Time) *Gate {
	if clock == nil {
		clock = time.Now
	}
	return &Gate{path: path, clock: clock}
}

// Refuse is the gate without the identity of the call. A call with no identity is never refused.
func (g *Gate) Refuse(_, _ string, _ json.RawMessage) (string, bool) { return "", false }

// RefuseCall gives the reason of a refused call. A call with no identity, or of a session that OverSire did not
// start, is never refused. slow refuses a test or build command and a subagent tool. park refuses each tool but
// a commit, a folder change and the report commands.
func (g *Gate) RefuseCall(c sessionhooks.GateCall) (string, bool) {
	if c.Session == "" && c.Agent == "" && c.Env.OversireSession == "" && c.Env.PaneKey == "" {
		return "", false
	}
	f, ok := LoadGateFile(g.path, g.clock())
	if !ok {
		return "", false
	}
	e, ok := f.Match(c)
	if !ok {
		return "", false
	}
	switch e.Stage {
	case StagePark:
		if parkAllows(c.Tool, c.Input) {
			return "", false
		}
		return ParkReason(e.Until, time.Local), true
	case StageSlow:
		if slowRefuses(c.Tool, c.Input) {
			return SlowReason(e.Label), true
		}
	}
	return "", false
}

var shellTools = []string{"Bash", "bash", "shell", "command"}

// command gives the shell line of a tool input. ok is false for a tool that is not a shell tool.
func command(tool string, input json.RawMessage) (string, bool) {
	if !slices.Contains(shellTools, tool) {
		return "", false
	}
	var in struct {
		Command string `json:"command"`
	}
	return in.Command, json.Unmarshal(input, &in) == nil
}

// argv gives the words of a simple command after the assignments, the wrappers and the redirections.
func argv(c []shellcmd.Word) []string {
	prog, _ := shellcmd.Program(shellcmd.WithoutRedirects(c), "")
	out := make([]string, len(prog))
	for i, w := range prog {
		out[i] = w.Text
	}
	return out
}

func slowRefuses(tool string, input json.RawMessage) bool {
	if spankind.IsSubagentTool(tool) {
		return true
	}
	cmd, ok := command(tool, input)
	if !ok {
		return false
	}
	cmds, ok := shellcmd.Split(cmd)
	if !ok {
		return false
	}
	for _, c := range cmds {
		if a := argv(c); shellcmd.IsTestOrBuild(a) {
			return true
		}
	}
	return false
}

// parkAllows tells if a shell line keeps only a folder change, a git status, a git commit, and the commands of
// OverSire that park needs: the pace gate, the pace wait and the report commands. Each other tool, and each other
// command, is refused.
func parkAllows(tool string, input json.RawMessage) bool {
	cmd, ok := command(tool, input)
	if !ok {
		return false
	}
	cmds, ok := shellcmd.Split(cmd)
	if !ok {
		return false
	}
	for _, c := range cmds {
		if !parkCommand(argv(c)) {
			return false
		}
	}
	return true
}

// parkCommand tells if one simple command is allowed in park. No program (a redirection only) is allowed.
func parkCommand(a []string) bool {
	if len(a) == 0 {
		return true
	}
	name := path.Base(a[0])
	switch name {
	case "cd":
		return true
	case "git":
		if len(a) > 2 && a[1] == "-C" {
			a = a[2:]
		}
		return len(a) > 1 && (a[1] == "status" || a[1] == "commit")
	case "oversire":
		if len(a) < 3 {
			return false
		}
		return a[1] == "pace" && (a[2] == "gate" || a[2] == "wait") || (a[1] == "worker" || a[1] == "step") && a[2] == "done"
	}
	return false
}
