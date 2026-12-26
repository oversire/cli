package gitwatch

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

// repo is the common git folder of one repository and its worktrees.
type repo struct {
	gitdir    string
	worktrees []worktree
}

type worktree struct {
	Path   string `json:"path"`
	Branch string `json:"branch,omitempty"`
	at     time.Time
}

// openRepo finds the common git folder of a checkout or a worktree. ok is false when path is not a git checkout.
func openRepo(path string) (repo, bool) {
	dot := filepath.Join(path, ".git")
	fi, err := os.Stat(dot)
	if err != nil {
		return repo{}, false
	}
	gitdir := dot
	if !fi.IsDir() {
		b, err := os.ReadFile(dot)
		if err != nil {
			return repo{}, false
		}
		dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
		if !ok {
			return repo{}, false
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(path, dir)
		}
		gitdir = dir
		if c, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
			common := strings.TrimSpace(string(c))
			if !filepath.IsAbs(common) {
				common = filepath.Join(dir, common)
			}
			gitdir = filepath.Clean(common)
		}
	}
	r := repo{gitdir: gitdir}
	r.read()
	return r, true
}

// read lists the main worktree and the linked worktrees with the branch of each.
func (r *repo) read() {
	r.worktrees = r.worktrees[:0]
	if b := headBranch(filepath.Join(r.gitdir, "HEAD")); filepath.Base(r.gitdir) == ".git" {
		r.worktrees = append(r.worktrees, worktree{Path: filepath.Dir(r.gitdir), Branch: b})
	}
	entries, _ := os.ReadDir(filepath.Join(r.gitdir, "worktrees"))
	for _, e := range entries {
		dir := filepath.Join(r.gitdir, "worktrees", e.Name())
		b, err := os.ReadFile(filepath.Join(dir, "gitdir"))
		if err != nil {
			continue
		}
		w := worktree{Path: filepath.Dir(strings.TrimSpace(string(b))), Branch: headBranch(filepath.Join(dir, "HEAD"))}
		if fi, err := os.Stat(filepath.Join(dir, "gitdir")); err == nil {
			w.at = fi.ModTime()
		}
		r.worktrees = append(r.worktrees, w)
	}
}

// worktreeOf gives the worktree that has the branch, else "".
func (r repo) worktreeOf(branch string) string {
	for _, w := range r.worktrees {
		if w.Branch == branch {
			return w.Path
		}
	}
	return ""
}

func headBranch(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
	if !ok {
		return ""
	}
	return ref
}

// logs gives the reflog files of the local and the remote branches: ref name → file.
func (r repo) logs() map[string]string {
	out := map[string]string{}
	for _, top := range []string{"refs/heads", "refs/remotes"} {
		base := filepath.Join(r.gitdir, "logs")
		filepath.WalkDir(filepath.Join(base, top), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if rel, err := filepath.Rel(base, p); err == nil {
					out[filepath.ToSlash(rel)] = p
				}
			}
			return nil
		})
	}
	return out
}

// dirs gives the folders whose entries change when a ref or a worktree changes. Git writes a ref through a lock file
// and a rename in the folder of the ref.
func (r repo) dirs() []string {
	out := []string{r.gitdir, filepath.Join(r.gitdir, "worktrees")}
	for _, top := range []string{"refs/heads", "refs/remotes"} {
		filepath.WalkDir(filepath.Join(r.gitdir, top), func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				out = append(out, p)
			}
			return nil
		})
	}
	return out
}

// entry is one line of a reflog: "<old> <new> <name> <<email>> <unix> <tz>\t<message>".
type entry struct {
	old, new string
	email    string
	at       time.Time
	message  string
}

func parseEntry(line []byte) (entry, bool) {
	head, msg, ok := bytes.Cut(line, []byte("\t"))
	if !ok {
		return entry{}, false
	}
	f := strings.Fields(string(head))
	if len(f) < 4 {
		return entry{}, false
	}
	e := entry{old: f[0], new: f[1], message: string(msg)}
	if i, j := bytes.IndexByte(head, '<'), bytes.IndexByte(head, '>'); i >= 0 && j > i {
		e.email = string(head[i+1 : j])
	}
	if sec, err := strconv.ParseInt(f[len(f)-2], 10, 64); err == nil {
		e.at = time.Unix(sec, 0).UTC()
	}
	return e, true
}

// zero tells if a sha is the null sha of a new ref.
func zero(sha string) bool { return strings.Trim(sha, "0") == "" }

// change is what one reflog line of a branch says. A summary that is empty comes from the commit.
type change struct {
	kind, summary, branch, remote string
	payload                       map[string]any
}

// change reads the line of the reflog of ref. ok is false for a line that gives no row.
func (e entry) change(ref string) (change, bool) {
	var c change
	if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		c.branch = b
	} else if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
		c.remote, c.branch, _ = strings.Cut(rest, "/")
	}
	if c.branch == "" || c.branch == "HEAD" || zero(e.new) {
		return c, false
	}
	c.payload = map[string]any{"sha": e.new, "ref": ref}
	if c.remote != "" {
		return c, c.push(e.message)
	}
	return c, c.local(e.message)
}

// push reads the message of a line of a remote branch. Only a push gives a row.
func (c *change) push(msg string) bool {
	if !strings.HasPrefix(msg, "update by push") {
		return false
	}
	c.kind, c.summary = wire.KindGitPush, fmt.Sprintf("Pushed %s to %s", c.branch, c.remote)
	c.payload["remote"] = c.remote
	return true
}

// local reads the message of a line of a local branch.
func (c *change) local(msg string) bool {
	switch {
	case strings.HasPrefix(msg, "commit (merge)"):
		c.kind = wire.KindGitMerge
		c.payload["mode"] = "merge"
	case strings.HasPrefix(msg, "commit") || strings.HasPrefix(msg, "cherry-pick") || strings.HasPrefix(msg, "revert"):
		c.kind = wire.KindGitCommit
	case strings.HasPrefix(msg, "rebase") && strings.Contains(msg, "(finish)"):
		c.kind, c.summary = wire.KindGitRebase, "Rebased "+c.branch
		if _, onto, ok := strings.Cut(msg, " onto "); ok {
			c.payload["onto"] = strings.TrimSpace(onto)
			c.summary += " onto " + short(strings.TrimSpace(onto))
		}
	case strings.HasPrefix(msg, "merge ") || strings.HasPrefix(msg, "pull"):
		c.merge(pulled(msg))
	case fetchFF(msg, c.branch) != "":
		c.merge(fetchFF(msg, c.branch), "fastForward")
	case strings.HasPrefix(msg, "reset: moving to "):
		to := strings.TrimPrefix(msg, "reset: moving to ")
		c.kind, c.summary = wire.KindGitReset, fmt.Sprintf("Reset %s to %s", c.branch, short(to))
		c.payload["to"] = to
	default:
		return false
	}
	return true
}

func (c *change) merge(from, mode string) {
	c.kind, c.summary = wire.KindGitMerge, fmt.Sprintf("Merged %s into %s", from, c.branch)
	c.payload["branch"], c.payload["mode"] = from, mode
}

// pulled reads the message of a merge or a pull: the merged branch ("pull" for a pull) and how git did it.
func pulled(msg string) (from, mode string) {
	from, mode = "pull", "merge"
	if f, _, ok := strings.Cut(strings.TrimPrefix(msg, "merge "), ":"); ok && strings.HasPrefix(msg, "merge ") {
		from = f
	}
	if strings.Contains(msg, "Fast-forward") {
		mode = "fastForward"
	} else if strings.Contains(msg, "rebase") {
		mode = "rebase"
	}
	return from, mode
}

// fetchFF reads the reflog message of a fast-forward by git fetch <remote> <src>:<branch>. It gives <remote>/<src>,
// or "" for any other message. Git writes the whole command line, so options such as --quiet come first.
func fetchFF(msg, branch string) string {
	rest, ok := strings.CutPrefix(msg, "fetch ")
	if !ok {
		return ""
	}
	rest, ok = strings.CutSuffix(rest, ": fast-forward")
	if !ok {
		return ""
	}
	var words []string
	for _, w := range strings.Fields(rest) {
		if !strings.HasPrefix(w, "-") {
			words = append(words, w)
		}
	}
	if len(words) < 2 {
		return ""
	}
	for _, spec := range words[1:] {
		src, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		if ok && src != "" && strings.TrimPrefix(dst, "refs/heads/") == branch {
			return words[0] + "/" + strings.TrimPrefix(src, "refs/heads/")
		}
	}
	return ""
}

func short(sha string) string {
	if len(sha) > 7 && strings.Trim(sha, "0123456789abcdef") == "" {
		return sha[:7]
	}
	return sha
}
