package arbor

import (
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/oversire/cli/wire"
)

// Link is one Arbor address with the title of the group that it opens.
type Link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Changes gives the changes addresses of all parts of a review, or of one part. Empty for a plan or a merged review.
// The rules are the same as ArborLinks.changes in the app (OVERSIRE-1063).
func Changes(base string, s wire.ReviewSummary, part string) []Link {
	if s.Kind == wire.ReviewPlan || s.State == wire.ReviewMerged {
		return nil
	}
	var order []groupKey
	groups := map[groupKey]*changeGroup{}
	add := func(root, group, baseQuery string) {
		folder, partValue := location(root, group)
		key := groupKey{folder: folder, baseQuery: baseQuery}
		g := groups[key]
		if g == nil {
			g = &changeGroup{folder: folder, baseQuery: baseQuery}
			groups[key] = g
			order = append(order, key)
		}
		if partValue != "" && !contains(g.parts, partValue) {
			g.parts = append(g.parts, partValue)
		}
	}
	if len(s.Parts) > 0 {
		for _, p := range s.Parts {
			if part != "" && p.Key != part {
				continue
			}
			root := p.Root
			if root == "" {
				root = s.Root
			}
			add(root, p.Group, changesBase(s, p.Key))
		}
	} else {
		if part != "" && part != s.Key {
			return nil
		}
		add(s.Root, s.Group, changesBase(s, ""))
	}
	out := make([]Link, 0, len(order))
	for _, key := range order {
		g := groups[key]
		query := [][2]string{{"base", g.baseQuery}}
		for _, p := range g.parts {
			query = append(query, [2]string{"part", p})
		}
		out = append(out, Link{Title: title(g.folder, s.Machine), URL: joinAddress(base, g.folder, "changes", query, "")})
	}
	return out
}

// File gives the diff view of a file in its worktree, or the compare view in a merged local review.
// A deleted file uses the old side of the hash, and a binary file has no hash.
func File(base string, s wire.ReviewSummary, f wire.ReviewFile, line int, old bool) (string, bool) {
	if s.Kind == wire.ReviewPlan {
		return "", false
	}
	if s.State == wire.ReviewMerged {
		if s.Mode == wire.ReviewModePR {
			return "", false
		}
		var landed *wire.LandedRepo
		for i := range s.Landed {
			if s.Landed[i].Name == f.Repo {
				landed = &s.Landed[i]
				break
			}
		}
		if landed == nil || landed.From == "" {
			return "", false
		}
		view := "compare/" + landed.From + "..." + landed.To + "/" + f.Path
		return joinAddress(base, landed.Path, view, nil, ""), true
	}
	wt := worktree(f, s)
	fragment := ""
	if line > 0 && !f.Binary {
		if old || f.Status == wire.FileDeleted {
			fragment = "#O" + strconv.Itoa(line)
		} else {
			fragment = "#L" + strconv.Itoa(line)
		}
	}
	query := [][2]string{{"base", fileBase(s, f.Repo)}}
	return joinAddress(base, wt, "diff/"+f.Path, query, fragment), true
}

// Landed gives the compare view of the landed range of a merged local review.
func Landed(base string, l wire.LandedRepo) (string, bool) {
	if l.From == "" {
		return "", false
	}
	return joinAddress(base, l.Path, "compare/"+l.From+"..."+l.To, nil, ""), true
}

type groupKey struct {
	folder    string
	baseQuery string
}

type changeGroup struct {
	folder    string
	baseQuery string
	parts     []string
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func title(folder, machine string) string {
	name := path.Base(strings.TrimRight(folder, "/"))
	if name == "." {
		name = folder
	}
	if machine == "" {
		return name
	}
	return name + " on " + machine
}

func location(root, group string) (folder, part string) {
	if group == "" {
		return root, ""
	}
	if strings.HasPrefix(group, "/") {
		return group, ""
	}
	return root, group
}

func changesBase(s wire.ReviewSummary, item string) string {
	if s.Mode != wire.ReviewModePR {
		return "checkout"
	}
	var repos []wire.ReviewRepo
	if len(s.Parts) > 0 {
		for _, r := range s.Repos {
			if r.Item == item {
				repos = append(repos, r)
			}
		}
	} else {
		repos = s.Repos
	}
	if len(repos) == 0 {
		return "checkout"
	}
	branch := ""
	for _, r := range repos {
		pr, ok := pullRequest(s, r.Name)
		if !ok || pr.Base == "" {
			return "checkout"
		}
		if branch != "" && branch != pr.Base {
			return "checkout"
		}
		branch = pr.Base
	}
	if branch == "" {
		return "checkout"
	}
	return "origin/" + branch
}

func fileBase(s wire.ReviewSummary, repo string) string {
	if s.Mode != wire.ReviewModePR {
		return "checkout"
	}
	pr, ok := pullRequest(s, repo)
	if !ok || pr.Base == "" {
		return "checkout"
	}
	return "origin/" + pr.Base
}

func pullRequest(s wire.ReviewSummary, repo string) (wire.ReviewPR, bool) {
	for _, pr := range s.PRs {
		folder := pr.Folder
		if folder == "" {
			parts := strings.Split(pr.Repo, "/")
			folder = parts[len(parts)-1]
		}
		if folder == repo {
			return pr, true
		}
	}
	return wire.ReviewPR{}, false
}

func worktree(f wire.ReviewFile, s wire.ReviewSummary) string {
	for _, r := range s.Repos {
		if r.Name == f.Repo && r.Item == f.Item && r.Path != "" {
			return r.Path
		}
	}
	root := s.Root
	var group string
	if f.Item != "" && len(s.Parts) > 0 {
		for _, p := range s.Parts {
			if p.Key != f.Item {
				continue
			}
			if p.Root != "" {
				root = p.Root
			}
			group = p.Group
			return joinPathPath(groupFolder(root, group), f.Repo)
		}
	}
	group = s.Group
	return joinPathPath(groupFolder(root, group), f.Repo)
}

func groupFolder(root, group string) string {
	if group == "" {
		return root
	}
	if strings.HasPrefix(group, "/") {
		return group
	}
	return joinPathPath(root, group)
}

func joinPathPath(base, comp string) string {
	if comp == "" {
		return base
	}
	if base == "" {
		return comp
	}
	if strings.HasSuffix(base, "/") {
		return base + comp
	}
	return base + "/" + comp
}

func slashSegments(p string) []string {
	var out []string
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." {
			continue
		}
		out = append(out, escapeSeg(part))
	}
	return out
}

func escapeSeg(s string) string {
	if s == "-" {
		return "%2D"
	}
	return url.PathEscape(s)
}

func joinAddress(base, folder, view string, query [][2]string, fragment string) string {
	segs := slashSegments(folder)
	if view != "" {
		segs = append(segs, "-")
		segs = append(segs, slashSegments(view)...)
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(base, "/"))
	b.WriteString("/")
	b.WriteString(strings.Join(segs, "/"))
	if len(query) > 0 {
		b.WriteString("?")
		for i, kv := range query {
			if i > 0 {
				b.WriteString("&")
			}
			b.WriteString(url.QueryEscape(kv[0]))
			b.WriteString("=")
			b.WriteString(url.QueryEscape(kv[1]))
		}
	}
	b.WriteString(fragment)
	return b.String()
}
