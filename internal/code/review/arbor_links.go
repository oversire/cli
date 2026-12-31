package review

import (
	"context"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/core/app"
)

// ArborLink is one Arbor address with the title of the group that it opens.
type ArborLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Links gives the Arbor addresses of a review. A page adds #L<n> or #O<n> to a file address. hub gives the Arbor
// hub of this machine, or nil. A local caller gets the loopback addresses, each other caller the tailnet ones.
func (e *Engine) Links(ctx context.Context, key string, kind ReviewKind, f Fold, local bool, hub func() *arbor.ArborInfo) (ReviewLinks, error) {
	d, err := e.Get(ctx, key, kind, f)
	if err != nil {
		return ReviewLinks{}, err
	}
	out := ReviewLinks{Changes: []ReviewChangesLink{}, Files: []ReviewFileLink{}, Landed: []ReviewLandedLink{}}
	base, refusal := arborBase(hub(), local, e.Machine())
	if refusal != "" {
		out.Refusal = refusal
		return out, nil
	}
	changes := func(part string) {
		for _, l := range arborChanges(base, d.Summary, part) {
			out.Changes = append(out.Changes, ReviewChangesLink{Title: l.Title, URL: l.URL, Part: part})
		}
	}
	files := func(d ReviewDetail, item string) {
		for _, f := range d.Files {
			if address, ok := arborFile(base, d.Summary, f, 0, false); ok {
				out.Files = append(out.Files, ReviewFileLink{Repo: f.Repo, Path: f.Path, URL: address, Item: item})
			}
		}
		for _, l := range d.Summary.Landed {
			if address, ok := arborLanded(base, l); ok {
				out.Landed = append(out.Landed, ReviewLandedLink{Repo: l.Name, URL: address, Item: item})
			}
		}
	}
	changes("")
	if len(d.Summary.Parts) == 0 {
		files(d, "")
	}
	// Each part has its own detail: two parts can have the same repo, and one can be merged.
	for _, p := range d.Summary.Parts {
		changes(p.Key)
		part, err := e.Get(ctx, p.Key, ReviewCode, Fold{})
		if app.NotFound.Of(err) {
			continue
		}
		if err != nil {
			return ReviewLinks{}, err
		}
		files(part, p.Key)
	}
	return out, nil
}

// arborBase gives the address of the Arbor hub of this machine: loopback for a local caller, else the tailnet. With
// no address it gives why. The texts are the same as ArborBase.refusal in the app.
func arborBase(info *arbor.ArborInfo, local bool, machine string) (base, refusal string) {
	if info == nil {
		return "", "Update oversire on " + machine + " to use Arbor."
	}
	switch info.State {
	case arbor.ArborRunning, arbor.ArborStarting:
		if local && info.Loopback != "" {
			return strings.TrimRight(info.Loopback, "/"), ""
		}
		if !local && info.Tailnet != "" {
			return strings.TrimRight(info.Tailnet, "/"), ""
		}
		if !local {
			return "", "Arbor on " + machine + " does not serve the tailnet."
		}
	case arbor.ArborOff:
		return "", "Arbor is off on " + machine + "."
	case arbor.ArborOld:
		return "", "Arbor on " + machine + " is too old. Run arbor server restart there."
	case arbor.ArborUnsupported:
		return "", "Arbor is not supported on " + machine + "."
	}
	return "", "Arbor does not run on " + machine + "."
}

// arborChanges gives the changes addresses of all parts of a review, or of one part. Empty for a plan or a merged review.
// The rules are the same as ArborLinks.changes in the app (OVERSIRE-1063).
func arborChanges(base string, s ReviewSummary, part string) []ArborLink {
	if s.Kind == ReviewPlan || s.State == ReviewMerged {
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
		if partValue != "" && !slices.Contains(g.parts, partValue) {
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
	out := make([]ArborLink, 0, len(order))
	for _, key := range order {
		g := groups[key]
		query := [][2]string{{"base", g.baseQuery}}
		for _, p := range g.parts {
			query = append(query, [2]string{"part", p})
		}
		out = append(out, ArborLink{Title: title(g.folder, s.Machine), URL: joinAddress(base, g.folder, "changes", query, "")})
	}
	return out
}

// arborFile gives the diff view of a file in its worktree. The files of a review with landed ranges come from these
// ranges, so they get the compare view.
// A deleted file uses the old side of the hash, and a binary file has no hash.
func arborFile(base string, s ReviewSummary, f ReviewFile, line int, old bool) (string, bool) {
	if s.Kind == ReviewPlan {
		return "", false
	}
	if s.State == ReviewMerged && s.Mode == ReviewModePR {
		return "", false
	}
	if s.State == ReviewMerged || len(s.Landed) > 0 {
		var landed *LandedRepo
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
	wt := arborWorktree(f, s)
	fragment := ""
	if line > 0 && !f.Binary {
		if old || f.Status == code.FileDeleted {
			fragment = "#O" + strconv.Itoa(line)
		} else {
			fragment = "#L" + strconv.Itoa(line)
		}
	}
	query := [][2]string{{"base", fileBase(s, f.Repo)}}
	return joinAddress(base, wt, "diff/"+f.Path, query, fragment), true
}

// arborLanded gives the compare view of the landed range of a merged local review.
func arborLanded(base string, l LandedRepo) (string, bool) {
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

func changesBase(s ReviewSummary, item string) string {
	if s.Mode != ReviewModePR {
		return "checkout"
	}
	var repos []ReviewRepo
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

func fileBase(s ReviewSummary, repo string) string {
	if s.Mode != ReviewModePR {
		return "checkout"
	}
	pr, ok := pullRequest(s, repo)
	if !ok || pr.Base == "" {
		return "checkout"
	}
	return "origin/" + pr.Base
}

func pullRequest(s ReviewSummary, repo string) (ReviewPR, bool) {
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
	return ReviewPR{}, false
}

func arborWorktree(f ReviewFile, s ReviewSummary) string {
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
