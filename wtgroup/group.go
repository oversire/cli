// Package wtgroup makes the worktree groups of a root: <root>/.wt/<name>. A git root gets a git worktree,
// a folder root gets a folder with a link to each entry of the root.
package wtgroup

import (
	"context"
	"errors"
	"fmt"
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

// unlinked are the entries of a root that a group folder does not link.
var unlinked = []string{".wt", ".git", ".DS_Store"}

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
	return true, m.links(root, dir)
}

// group gives the name of the group folder dir in root, else ErrOutside with the text for the user.
func group(root, dir string) (string, error) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(dir))
	if err == nil {
		if name, err := filepath.Rel(".wt", rel); err == nil && name != "." && name != ".." && !strings.ContainsAny(name, `/\`) {
			return name, nil
		}
	}
	return "", fmt.Errorf("%w: The folder %s is missing, and it is not in %s/.wt.", ErrOutside, dir, root)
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

// links makes a link to each entry of root in dir.
func (m *Maker) links(root, dir string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if slices.Contains(unlinked, e.Name()) {
			continue
		}
		if err := os.Symlink(filepath.Join("..", "..", e.Name()), filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

// failure gives the stderr of git, or the error when git wrote nothing.
func failure(stderr []byte, err error) string {
	if text := strings.TrimSpace(string(stderr)); text != "" {
		return text
	}
	return err.Error()
}
