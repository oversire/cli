package conduct

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/oversire/cli/wire"
)

// SpecRepos gives the repos that the spec of a ticket names: the first path part of each #### <repo>/<path>
// heading of its Changes sections. A part that known does not have is dropped. The order is that of known.
func SpecRepos(markdown string, known []string) []string {
	found := map[string]bool{}
	level, fenced := 0, false
	for _, line := range strings.Split(markdown, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") {
			fenced = !fenced
			continue
		}
		if fenced || !strings.HasPrefix(t, "#") {
			continue
		}
		depth := len(t) - len(strings.TrimLeft(t, "#"))
		title := strings.TrimSpace(t[depth:])
		if level == 0 {
			if strings.HasPrefix(title, "Changes") {
				level = depth
			}
			continue
		}
		if depth <= level {
			level = 0
		} else if repo, _, ok := strings.Cut(title, "/"); ok {
			found[repo] = true
		}
	}
	var out []string
	for _, r := range known {
		if found[r] {
			out = append(out, r)
		}
	}
	return out
}

// GroupName gives the branch and the folder name of the group of a ticket: the key in lower case.
func GroupName(key string) string { return strings.ToLower(key) }

// RunBranch gives the run branch of a scope: epic-<short id>, or the key in lower case. The short id is in lower
// case too, so that RunID matches the RunID pattern of the contract.
func RunBranch(s wire.ConductScope) string {
	if s.Kind == wire.ConductEpic {
		return "epic-" + scopeName(s)
	}
	return scopeName(s)
}

// RunID gives the id of the run of a scope: r- and the same text as the branch of a parent, without "epic-".
func RunID(s wire.ConductScope) string { return "r-" + scopeName(s) }

// scopeName gives the lower-case name of a scope: the short id of the epic, or its key, or its id; the key of a parent.
func scopeName(s wire.ConductScope) string {
	if s.Kind == wire.ConductEpic {
		return GroupName(cmp.Or(s.ShortID, s.Key, s.Epic))
	}
	return GroupName(s.Key)
}

// ScopeLabel names the scope of a run: epic 4a44bd "Title", or parent OVERSIRE-1097 "Title".
func ScopeLabel(s wire.ConductScope) string {
	kind, name := "parent", s.Key
	if s.Kind == wire.ConductEpic {
		kind, name = "epic", cmp.Or(s.ShortID, s.Epic)
	}
	return kind + " " + name + " " + fmt.Sprintf("%q", s.Title)
}

// ScopeLine names what a run covers: "3 leaf tickets in 3 parents · oversire, cli, cloud" for an epic, and
// "3 tickets · oversire" for a parent.
func ScopeLine(r wire.ConductRun) string {
	scope := count(len(r.Tickets), "ticket")
	if r.Scope.Kind == wire.ConductEpic {
		parents := map[string]bool{}
		for _, t := range r.Tickets {
			if t.Parent != "" {
				parents[t.Parent] = true
			}
		}
		scope = count(len(r.Tickets), "leaf ticket") + " in " + count(len(parents), "parent")
	}
	return scope + " · " + strings.Join(r.Repos, ", ")
}
