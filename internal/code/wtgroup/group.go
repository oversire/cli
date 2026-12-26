// Package wtgroup makes the worktree groups of a root: <root>/.wt/<name>. A git root gets a git worktree,
// a folder root gets a folder with a link to each entry of the root. A mixed group gets a git worktree for each
// repo of a list, and a link for each other entry.
package wtgroup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Git runs git. proc.Local has the same shape.
type Git interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// ErrOutside is the error of a folder that is not <root>/.wt/<name>.
var ErrOutside = errors.New("not a group folder")

// Maker makes the worktree groups of the daemon.
type Maker struct{ git Git }

func New(git Git) *Maker { return &Maker{git: git} }

// Ensure gives the group folder dir of root. made is false when dir is there.
// A git root gets a git worktree on branch from base: base empty is the current branch of the root, and
// branch empty is the lower-case name of the group. A branch that exists is used with no new branch.
// A folder root gets dir with a relative link to each entry of root.
func (m *Maker) Ensure(ctx context.Context, root, dir, branch, base string) (bool, error) {
	if _, err := os.Stat(dir); err == nil {
		return false, nil
	}
	name, err := group(root, dir)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		if branch == "" {
			branch = strings.ToLower(name)
		}
		werr := m.worktree(ctx, root, dir, branch, base)
		return werr == nil, werr
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	return true, Links(root, dir, nil, "")
}

// EnsureMixed gives the mixed group folder dir of the folder root root: a git worktree for each repo of trees
// (the name of the repo to its base ref), on branch, in the git repo root/<repo>; and a link for each other entry
// of root: a repo that linkTo has (a run worktree) links there, each other entry links to root/<entry>. A branch
// that exists is used with no new branch. made is false when dir is there. A failure leaves no folder.
// Errors: ErrOutside for a folder that is not <root>/.wt/<name>, the git failure text.
func (m *Maker) EnsureMixed(ctx context.Context, root, dir string, trees map[string]string, branch, linkTo string) (bool, error) {
	if _, err := os.Stat(dir); err == nil {
		return false, nil
	}
	if _, err := group(root, dir); err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	skip := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(trees)) {
		skip[repo] = true
		// A folder that a user removed by hand stays registered until a prune.
		_, _, _ = m.git.Run(ctx, "git", []string{"-C", filepath.Join(root, repo), "worktree", "prune"}, nil)
		if err := m.worktree(ctx, filepath.Join(root, repo), filepath.Join(dir, repo), branch, trees[repo]); err != nil {
			m.undo(ctx, root, dir, skip)
			return false, err
		}
	}
	return true, Links(root, dir, skip, linkTo)
}

// undo removes the worktrees of repos that a failed EnsureMixed made in dir, then the folder. A group that is
// half made must not stay: the next call would use it.
func (m *Maker) undo(ctx context.Context, root, dir string, repos map[string]bool) {
	for _, repo := range slices.Sorted(maps.Keys(repos)) {
		if _, err := os.Lstat(filepath.Join(dir, repo)); err == nil {
			_ = m.gitIn(ctx, filepath.Join(root, repo), "worktree", "remove", "--force", filepath.Join(dir, repo))
		}
	}
	_ = os.Remove(dir)
}

// RemoveMixed removes the mixed group dir of root, as rmgroup.sh does: the worktree of each repo of repos, the
// branch in a repo only when into holds it (the branch is merged), the links and the empty folder; then it prunes
// the worktrees. It gives the repos whose branch stays. Errors: the git failure text.
func (m *Maker) RemoveMixed(ctx context.Context, root, dir string, repos []string, branch, into string) ([]string, error) {
	var stay []string
	prune := func(repo string) {
		_, _, _ = m.git.Run(ctx, "git", []string{"-C", filepath.Join(root, repo), "worktree", "prune"}, nil)
	}
	for _, repo := range repos {
		gitRoot := filepath.Join(root, repo)
		if _, err := os.Lstat(filepath.Join(dir, repo)); err == nil {
			if err := m.gitIn(ctx, gitRoot, "worktree", "remove", "--force", filepath.Join(dir, repo)); err != nil {
				return nil, err
			}
		}
		switch merged := m.gitIn(ctx, gitRoot, "merge-base", "--is-ancestor", branch, into); {
		case !m.hasBranch(ctx, gitRoot, branch):
		case merged != nil:
			stay = append(stay, repo)
		default:
			if err := m.gitIn(ctx, gitRoot, "branch", "-D", branch); err != nil {
				return nil, err
			}
		}
		prune(repo)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return stay, nil
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return stay, err
			}
		}
	}
	if err := os.Remove(dir); err != nil {
		return stay, fmt.Errorf("The group %s stays: %w", dir, err) //nolint:staticcheck // a person reads the text
	}
	return stay, nil
}

// gitIn runs git with the args in the repo dir. A failure gives the git failure text.
func (m *Maker) gitIn(ctx context.Context, dir string, args ...string) error {
	_, stderr, err := m.git.Run(ctx, "git", append([]string{"-C", dir}, args...), nil)
	if err != nil {
		return fmt.Errorf("git %s: %s", args[0], failure(stderr, err))
	}
	return nil
}

// group gives the name of the group folder dir in root, else ErrOutside with the text for the user.
func group(root, dir string) (string, error) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(dir))
	if err == nil {
		if name, err := filepath.Rel(".wt", rel); err == nil && name != "." && name != ".." && !strings.ContainsAny(name, `/\`) {
			return name, nil
		}
	}
	return "", fmt.Errorf("%w: The folder %s is missing, and it is not in %s/.wt.", ErrOutside, dir, root) //nolint:staticcheck // a person reads the text
}

// worktree runs git worktree add in root.
func (m *Maker) worktree(ctx context.Context, root, dir, branch, base string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	args := []string{"-C", root, "worktree", "add", dir}
	if m.hasBranch(ctx, root, branch) {
		args = append(args, branch)
	} else {
		args = append(args, "-b", branch)
		if base == "" {
			base = m.headBranch(ctx, root)
		}
		if base != "" {
			args = append(args, base)
		}
	}
	if _, stderr, err := m.git.Run(ctx, "git", args, nil); err != nil {
		return fmt.Errorf("git worktree add: %s", failure(stderr, err))
	}
	return nil
}

// hasBranch tells if root has the branch.
func (m *Maker) hasBranch(ctx context.Context, root, branch string) bool {
	_, _, err := m.git.Run(ctx, "git", []string{"-C", root, "rev-parse", "--verify", "--quiet", "refs/heads/" + branch}, nil)
	return err == nil
}

// headBranch gives the current branch of root, or "" when git does not give it.
func (m *Maker) headBranch(ctx context.Context, root string) string {
	if out, _, err := m.git.Run(ctx, "git", []string{"-C", root, "rev-parse", "--abbrev-ref", "HEAD"}, nil); err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}

// Links makes a link in dir for each entry of root, but those of skip. An entry that linkTo has (a run worktree)
// links there; each other entry links to the root.
func Links(root, dir string, skip map[string]bool, linkTo string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if unlinked(e.Name()) || skip[e.Name()] {
			continue
		}
		target := filepath.Join("..", "..", e.Name())
		// A repo that the run worktree has links there. Each other entry links to the root.
		if linkTo != "" && isRepo(filepath.Join(root, e.Name())) && isDir(filepath.Join(linkTo, e.Name())) {
			if target, err = filepath.Rel(dir, filepath.Join(linkTo, e.Name())); err != nil {
				return err
			}
		}
		if err := os.Symlink(target, filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

// unlinked tells if a group folder does not link the entry name of its root.
func unlinked(name string) bool { return name == ".wt" || name == ".git" || name == ".DS_Store" }

// isRepo tells if dir is a git repo or a worktree of one.
func isRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// isDir tells if dir is a folder and not a link.
func isDir(dir string) bool {
	st, err := os.Lstat(dir)
	return err == nil && st.IsDir()
}

// failure gives the stderr of git, or the error when git wrote nothing.
func failure(stderr []byte, err error) string {
	if text := strings.TrimSpace(string(stderr)); text != "" {
		return text
	}
	return err.Error()
}
