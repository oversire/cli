package pace

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// ContinueFacts are the facts of the continue prompt of a parked worker. A part with no fact is left out.
type ContinueFacts struct {
	Key    string // the item key
	Commit string // the last commit of each repo of the worktree group
	Tool   string // the call that the gate refused before the park
	Input  string
}

// ContinuePrompt is the text that wakes a parked worker: the pace is back, its ticket, its last commit and the call
// that OverSire refused.
func ContinuePrompt(f ContinueFacts) string {
	var b strings.Builder
	b.WriteString("continue: the pace is back.")
	if key := strings.TrimSpace(f.Key); key != "" {
		b.WriteString(" Ticket " + key + ".")
	}
	if c := strings.TrimSpace(f.Commit); c != "" {
		b.WriteString(" Go on from commit " + c + ".")
	}
	if tool := strings.TrimSpace(f.Tool); tool != "" {
		b.WriteString(" Before the park, OverSire refused this call: " + tool + " `" + strings.TrimSpace(f.Input) + "`.")
		b.WriteString(" Run it again if you still need it.")
	}
	b.WriteString(" Run `oversire pace gate` at your next safe point.")
	return b.String()
}

// Call names the refused call: the tool and its shell line, or its input.
func (r *Refused) Call() string {
	if r == nil {
		return ""
	}
	return r.Tool + " `" + r.line() + "`"
}

// line gives the shell line of a shell tool, else the input of the call.
func (r *Refused) line() string {
	if cmd, ok := command(r.Tool, json.RawMessage(r.Input)); ok {
		return cmd
	}
	return r.Input
}

// commitText names the heads of the repos of a group: one short SHA, or "repo sha" for each repo in name order.
// A repo with no commit ahead of its base is left out.
func commitText(heads map[string]string) string {
	var parts []string
	for _, repo := range slices.Sorted(maps.Keys(heads)) {
		if heads[repo] != "" {
			if len(heads) == 1 {
				return heads[repo]
			}
			parts = append(parts, repo+" "+heads[repo])
		}
	}
	return strings.Join(parts, ", ")
}
