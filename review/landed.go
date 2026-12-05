package review

import (
	"context"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// landedRef gives the hidden ref that keeps the new head of a merge: refs/oversire/landed/<key in lower case>/<repo>.
// It gives false when git refuses the name, for example for a folder name with a space.
func landedRef(key, repo string) (string, bool) {
	ref := "refs/oversire/landed/" + strings.ToLower(key) + "/" + repo
	return ref, validRef(ref)
}

// validRef applies the rules of git check-ref-format.
func validRef(ref string) bool {
	if ref == "" || ref == "@" || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return false
	}
	for _, c := range ref {
		if c < 0x20 || c == 0x7f || strings.ContainsRune(" ~^:?*[\\", c) {
			return false
		}
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// short7 is the first 7 characters of a commit id.
func short7(sha string) string { return sha[:min(7, len(sha))] }

// keep points the hidden ref at sha, so that git never prunes the commits of a merge.
func (gt Git) keep(ctx context.Context, path, ref, sha string) error {
	_, err := gt.Run(ctx, path, "update-ref", ref, sha)
	return err
}

// rangeOf gives the commits of the range of l. to comes from l.To, else from the hidden ref.
func (gt Git) rangeOf(ctx context.Context, l wire.LandedRepo) (from, to string, err error) {
	if !dirExists(l.Path) {
		return "", "", server.Refuse(server.NotFound, "The repo %s is not on this machine.", l.Path)
	}
	if l.From == "" {
		return "", "", server.Refuse(server.NotFound, "The range of the merge in %s is not known.", l.Path)
	}
	commit := func(rev string) string {
		out, err := gt.Run(ctx, l.Path, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
		if err != nil {
			return ""
		}
		return out
	}
	to = commit(l.To)
	if to == "" && l.Ref != "" {
		to = commit(l.Ref)
	}
	from = commit(l.From)
	if to == "" || from == "" {
		return "", "", server.Refuse(server.NotFound, "The commits %s..%s are gone from %s.", short7(l.From), short7(l.To), l.Path)
	}
	return from, to, nil
}

// landedFiles gives the files that the range of l changed.
func (gt Git) landedFiles(ctx context.Context, l wire.LandedRepo) ([]wire.ReviewFile, error) {
	from, to, err := gt.rangeOf(ctx, l)
	if err != nil {
		return nil, err
	}
	status, err := gt.Run(ctx, l.Path, "diff", "-z", "--name-status", "-M", from, to)
	if err != nil {
		return nil, err
	}
	stat, err := gt.Run(ctx, l.Path, "diff", "-z", "--numstat", "-M", from, to)
	if err != nil {
		return nil, err
	}
	out := parseNameStatus(l.Name, status)
	byPath := numstat(stat)
	for i := range out {
		c := byPath[out[i].Path]
		out[i].Added, out[i].Removed, out[i].Binary = c.add, c.del, c.binary
	}
	return out, nil
}

// landedDiff gives the diff of the file f for the range of l.
func (gt Git) landedDiff(ctx context.Context, l wire.LandedRepo, f wire.ReviewFile, full bool) (wire.FileDiff, error) {
	from, to, err := gt.rangeOf(ctx, l)
	if err != nil {
		return wire.FileDiff{}, err
	}
	d, err := gt.rangeDiff(ctx, l.Path, []string{from, to}, f, full)
	d.Repo = l.Name
	return d, err
}

// onOrigin tells if the new head of l is on origin/<base>. It does no fetch: it reads the last known origin.
func (gt Git) onOrigin(ctx context.Context, l wire.LandedRepo) bool {
	_, err := gt.Run(ctx, l.Path, "merge-base", "--is-ancestor", l.To, "refs/remotes/origin/"+l.Base)
	return err == nil
}

var githubRemote = regexp.MustCompile(`^(?:git@github\.com:|ssh://(?:[^@/]+@)?github\.com(?::\d+)?/|https?://(?:[^@/]+@)?github\.com/)([^/\s]+)/([^/\s]+?)(?:\.git)?/?$`)

// webOf gives the https URL of the GitHub origin of the repo at path. Another host gives "".
func (gt Git) webOf(ctx context.Context, path string) string {
	url, err := gt.Run(ctx, path, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	m := githubRemote.FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return ""
	}
	return "https://github.com/" + m[1] + "/" + m[2]
}

// stat gives the file, add and delete counts of the range from..to in path.
func (gt Git) stat(ctx context.Context, path, from, to string) (files, added, removed int) {
	out, err := gt.Run(ctx, path, "diff", "-z", "--numstat", "-M", from, to)
	if err != nil {
		return 0, 0, 0
	}
	for _, c := range numstat(out) {
		files++
		added += c.add
		removed += c.del
	}
	return files, added, removed
}

// landed gives the landed entry of repo for the merged code review of key. The entry needs a known range.
func (e *Engine) landed(key, repo string) (wire.LandedRepo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil || r.MergedAt == nil {
		return wire.LandedRepo{}, false
	}
	for _, l := range r.Landed {
		if l.Name == repo && l.From != "" {
			return l, true
		}
	}
	return wire.LandedRepo{}, false
}

// Merged gives the summary of each merged code review of this machine, newest first. It runs no git.
func (e *Engine) Merged(ctx context.Context) []wire.ReviewSummary {
	e.mu.Lock()
	var keys []string
	for _, r := range e.recs {
		if r.Kind == wire.ReviewCode && r.MergedAt != nil {
			keys = append(keys, r.Key)
		}
	}
	e.mu.Unlock()
	out := []wire.ReviewSummary{}
	for _, k := range keys {
		if s, ok := e.goneSummary(k); ok {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.Key < b.Key
	})
	return out
}

// refreshPushed sets Pushed for each entry of key that origin now has. It saves the record when a value changes.
func (e *Engine) refreshPushed(ctx context.Context, key string) {
	e.mu.Lock()
	var open []wire.LandedRepo
	if r := e.recs[id(wire.ReviewCode, key)]; r != nil {
		for _, l := range r.Landed {
			if !l.Pushed {
				open = append(open, l)
			}
		}
	}
	e.mu.Unlock()
	var pushed []string
	for _, l := range open {
		if e.d.Git.onOrigin(ctx, l) {
			pushed = append(pushed, l.Name)
		}
	}
	if len(pushed) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if r := e.recs[id(wire.ReviewCode, key)]; r != nil {
		for i := range r.Landed {
			for _, n := range pushed {
				if r.Landed[i].Name == n {
					r.Landed[i].Pushed = true
				}
			}
		}
		e.save(r)
	}
}
