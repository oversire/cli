package code

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/settings"
)

// Worktree is one checkout of an item.
type Worktree struct{ Repo, Branch, Head, Item string }

// LinkedRun holds what the link rules read of a CI run.
type LinkedRun struct{ Branch, HeadSHA, Title string }

// Links holds what is necessary to name the item of a run or a pull request.
type Links struct {
	Rules     settings.LinkRules
	Worktrees []Worktree
	Changes   map[string][]ChangeRequest // by repo
	Projects  []string                   // the identifiers of the tracked projects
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

// keyOfPull gives the key in the title or the body of the first pull request of a branch.
func (l Links) keyOfPull(repo, branch string) string {
	list := l.Changes[repo]
	i := slices.IndexFunc(list, func(c ChangeRequest) bool { return c.HeadRefName == branch })
	if i < 0 {
		return ""
	}
	return cmp.Or(l.key(list[i].Title), l.key(list[i].Body))
}

// OfRun gives the item of a run, or "". The first rule wins.
func (l Links) OfRun(repo string, r LinkedRun) string {
	if l.Rules.Head {
		if k, ok := l.worktree(repo, func(w Worktree) bool { return w.Head != "" && w.Head == r.HeadSHA }); ok {
			return k
		}
	}
	if l.Rules.Branch && r.Branch != "main" && r.Branch != "develop" {
		if k, ok := l.worktree(repo, func(w Worktree) bool { return w.Branch != "" && w.Branch == r.Branch }); ok {
			return k
		}
	}
	if l.Rules.Prefix {
		if k := l.keyOfBranch(r.Branch); k != "" {
			return k
		}
	}
	if l.Rules.PR {
		if k := l.keyOfPull(repo, r.Branch); k != "" {
			return k
		}
	}
	if l.Rules.Trailer {
		return l.key(r.Title)
	}
	return ""
}

// OfChange gives the item of a pull request, or "".
func (l Links) OfChange(repo string, c ChangeRequest) string {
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
