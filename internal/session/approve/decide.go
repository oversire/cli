package approve

import (
	"encoding/json"
	"path"
	"strings"

	"github.com/oversire/cli/internal/session"
)

// WorktreeRoot gives the worktree group folder (<prefix>/.wt/<key>) that holds cwd.
func WorktreeRoot(cwd string) (root string, ok bool) {
	if !path.IsAbs(cwd) {
		return "", false
	}
	parts := strings.Split(path.Clean(cwd), "/")
	for i, p := range parts {
		if p == ".wt" && i+1 < len(parts) && parts[i+1] != "" {
			return strings.Join(parts[:i+2], "/"), true
		}
	}
	return "", false
}

// Request is one tool call that waits for approval.
type Request struct {
	Tool  string
	Input json.RawMessage
	Cwd   string
}

// Decision is the result of Decide. An empty Verdict means no decision: the prompt shows as usual.
type Decision struct {
	Verdict session.ApprovalVerdict
	Rule    session.ApprovalRule
	Group   session.AskGroup
	Reason  string
}

// editTools maps the edit tools to the field of their input that names the file.
var editTools = map[string]string{"Edit": "file_path", "Write": "file_path", "MultiEdit": "file_path", "NotebookEdit": "notebook_path"}

// Decide applies the settings to one tool call. It reads no file, except package.json through env.ReadFile.
func Decide(s session.ApprovalSettings, r Request, env Env) Decision {
	if !s.AutoApprove {
		return Decision{Reason: "auto-approve is off"}
	}
	root, inGroup := WorktreeRoot(r.Cwd)
	env.Cwd, env.Root = r.Cwd, root
	if !inGroup {
		env.Root = r.Cwd
	}
	var rule session.ApprovalRule
	var groups []session.AskGroup
	if field, isEdit := editTools[r.Tool]; isEdit {
		if !s.Rules.WorktreeEdits || !inGroup {
			return Decision{Reason: "the edit is not in a worktree group"}
		}
		file := editPath(r.Input, field, r.Cwd)
		if file == "" || !strictlyUnder(file, root) {
			return Decision{Reason: "the file is outside the worktree group"}
		}
		rule = session.RuleWorktreeEdits
		if SecretPath(file) {
			groups = append(groups, session.GroupSecrets)
		}
	} else if r.Tool == "Bash" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(r.Input, &in) != nil || strings.TrimSpace(in.Command) == "" {
			return Decision{Reason: "no command"}
		}
		a := Analyze(in.Command, env)
		if a.Unsure != "" {
			return Decision{Reason: "not sure: " + a.Unsure}
		}
		switch {
		case s.Rules.WorktreeBash && inGroup:
			rule = session.RuleWorktreeBash
		case s.Rules.TestsBuilds && a.TestsOnly:
			rule = session.RuleTestsBuilds
		case s.Rules.AllBash:
			rule = session.RuleAllBash
		default:
			return Decision{Reason: "no rule matches"}
		}
		groups = a.Groups
	} else {
		return Decision{Reason: "the rules do not cover this tool"}
	}
	for _, g := range session.AskGroupList {
		if s.AlwaysAsk.On(g) && has(groups, g) {
			return Decision{Verdict: session.VerdictHeld, Rule: rule, Group: g, Reason: g.Title()}
		}
	}
	return Decision{Verdict: session.VerdictAllowed, Rule: rule, Reason: rule.Title()}
}

func has(groups []session.AskGroup, g session.AskGroup) bool {
	for _, x := range groups {
		if x == g {
			return true
		}
	}
	return false
}

// editPath gives the clean absolute path in the input, or "".
func editPath(input json.RawMessage, field, cwd string) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	p, _ := in[field].(string)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "~") || !path.IsAbs(p) && cwd == "" {
		return ""
	}
	if !path.IsAbs(p) {
		p = path.Join(cwd, p)
	}
	return path.Clean(p)
}

func strictlyUnder(p, root string) bool {
	return root != "" && strings.HasPrefix(p, root+"/")
}
