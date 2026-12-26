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

// match is the rule that covers a call, with the always-ask groups of the call.
type match struct {
	rule   session.ApprovalRule
	groups []session.AskGroup
}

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
	var m match
	var none string // why no rule covers the call
	if field, isEdit := editField(r.Tool); isEdit {
		m, none = editMatch(s.Rules, r, field, root, inGroup)
	} else if r.Tool == "Bash" {
		m, none = bashMatch(s.Rules, r.Input, env, inGroup)
	} else {
		none = "the rules do not cover this tool"
	}
	if none != "" {
		return Decision{Reason: none}
	}
	for _, g := range session.AskGroupList {
		if s.AlwaysAsk.On(g) && has(m.groups, g) {
			return Decision{Verdict: session.VerdictHeld, Rule: m.rule, Group: g, Reason: g.Title()}
		}
	}
	return Decision{Verdict: session.VerdictAllowed, Rule: m.rule, Reason: m.rule.Title()}
}

// editField gives the field of the input of an edit tool that names the file.
func editField(tool string) (field string, isEdit bool) {
	switch tool {
	case "Edit", "Write", "MultiEdit":
		return "file_path", true
	case "NotebookEdit":
		return "notebook_path", true
	}
	return "", false
}

func editMatch(rules session.ApprovalRules, r Request, field, root string, inGroup bool) (m match, none string) {
	if !rules.WorktreeEdits || !inGroup {
		return match{}, "the edit is not in a worktree group"
	}
	file := editPath(r.Input, field, r.Cwd)
	if file == "" || !strictlyUnder(file, root) {
		return match{}, "the file is outside the worktree group"
	}
	m.rule = session.RuleWorktreeEdits
	if SecretPath(file) {
		m.groups = append(m.groups, session.GroupSecrets)
	}
	return m, ""
}

func bashMatch(rules session.ApprovalRules, input json.RawMessage, env Env, inGroup bool) (m match, none string) {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.Command) == "" {
		return match{}, "no command"
	}
	a := Analyze(in.Command, env)
	if a.Unsure != "" {
		return match{}, "not sure: " + a.Unsure
	}
	switch {
	case rules.WorktreeBash && inGroup:
		m.rule = session.RuleWorktreeBash
	case rules.TestsBuilds && a.TestsOnly:
		m.rule = session.RuleTestsBuilds
	case rules.AllBash:
		m.rule = session.RuleAllBash
	default:
		return match{}, "no rule matches"
	}
	m.groups = a.Groups
	return m, ""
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
