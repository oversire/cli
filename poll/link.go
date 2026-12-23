package poll

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// LinkRules tells which rules link a run to an item: `linking` of the settings doc.
type LinkRules struct {
	Card    bool `json:"card"`
	Folder  bool `json:"folder"`
	Head    bool `json:"head"`
	Branch  bool `json:"branch"`
	Prefix  bool `json:"prefix"`
	PR      bool `json:"pr"`
	Trailer bool `json:"trailer"`
}

// UnmarshalJSON keeps a rule on when the doc does not name it.
func (r *LinkRules) UnmarshalJSON(b []byte) error {
	type rules LinkRules
	all := rules{true, true, true, true, true, true, true}
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	*r = LinkRules(all)
	return nil
}

// Worktree is one checkout of an item.
type Worktree struct{ Repo, Branch, Head, Item string }

// Links holds what is necessary to name the item of a run or a pull request.
type Links struct {
	Rules     LinkRules
	Worktrees []Worktree
	Changes   map[string][]provider.ChangeRequest // by repo
	Projects  []string                            // the identifiers of the tracked projects
}

var itemKey = regexp.MustCompile(`([A-Za-z0-9]+)-[0-9]+`)

// key gives the first item key of a tracked project in text, in upper case.
func (l Links) key(text string) string {
	for _, m := range itemKey.FindAllStringSubmatch(text, -1) {
		if slices.ContainsFunc(l.Projects, func(p string) bool { return strings.EqualFold(p, m[1]) }) {
			return strings.ToUpper(m[0])
		}
	}
	return ""
}

// keyOfBranch gives the key of <key>/… or <key>-… at the start of a branch.
func (l Links) keyOfBranch(branch string) string {
	k := l.key(branch)
	if k == "" || len(branch) < len(k) || !strings.EqualFold(branch[:len(k)], k) {
		return ""
	}
	if rest := branch[len(k):]; rest != "" && !strings.ContainsRune("/-_", rune(rest[0])) {
		return ""
	}
	return k
}

func (w Worktree) of(repo string) bool {
	return w.Item != "" && (w.Repo == "" || strings.EqualFold(w.Repo, repo))
}

func (l Links) worktree(repo string, match func(Worktree) bool) (string, bool) {
	i := slices.IndexFunc(l.Worktrees, func(w Worktree) bool { return w.of(repo) && match(w) })
	if i < 0 {
		return "", false
	}
	return strings.ToUpper(l.Worktrees[i].Item), true
}

// OfRun gives the item of a run, or "". The first rule wins.
func (l Links) OfRun(repo string, r wire.CIRun) string {
	if l.Rules.Head {
		if k, ok := l.worktree(repo, func(w Worktree) bool { return w.Head != "" && w.Head == r.HeadSha }); ok {
			return k
		}
	}
	if l.Rules.Branch && r.HeadBranch != "main" && r.HeadBranch != "develop" {
		if k, ok := l.worktree(repo, func(w Worktree) bool { return w.Branch != "" && w.Branch == r.HeadBranch }); ok {
			return k
		}
	}
	if l.Rules.Prefix {
		if k := l.keyOfBranch(r.HeadBranch); k != "" {
			return k
		}
	}
	if l.Rules.PR {
		list := l.Changes[repo]
		if i := slices.IndexFunc(list, func(c provider.ChangeRequest) bool { return c.HeadRefName == r.HeadBranch }); i >= 0 {
			if k := l.key(list[i].Title); k != "" {
				return k
			}
			if k := l.key(list[i].Body); k != "" {
				return k
			}
		}
	}
	if l.Rules.Trailer {
		return l.key(r.DisplayTitle)
	}
	return ""
}

// OfChange gives the item of a pull request, or "".
func (l Links) OfChange(repo string, c provider.ChangeRequest) string {
	if k, ok := l.worktree(repo, func(w Worktree) bool { return w.Branch != "" && w.Branch == c.HeadRefName }); ok {
		return k
	}
	for _, k := range []string{l.keyOfBranch(c.HeadRefName), l.key(c.Title), l.key(c.Body)} {
		if k != "" {
			return k
		}
	}
	return ""
}
