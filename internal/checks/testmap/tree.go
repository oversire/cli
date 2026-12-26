package testmap

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

// Git runs git in a folder. proc.Git is the real one. The output has no last line end.
type Git interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

const hashBatch = 200

// Tree is the files of a checkout with their blob hashes: HEAD plus the changes of the work tree.
// Paths are from the repo root. Ignored files are not in the tree.
type Tree struct {
	git   Git
	root  string
	blobs map[string]string
	files []string            // sorted
	dirs  map[string][]string // folder -> its files, not deep
}

// ReadTree reads the tree of the checkout at root.
func ReadTree(ctx context.Context, git Git, root string) (*Tree, error) {
	t := &Tree{git: git, root: root, blobs: map[string]string{}}
	out, err := git.Run(ctx, root, "ls-tree", "-r", "-z", "HEAD")
	if err != nil && !strings.Contains(err.Error(), "Not a valid object name") {
		return nil, err
	}
	t.addHead(out)
	st, err := git.Run(ctx, root, "status", "--porcelain=v2", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, err
	}
	present, err := t.addLinks(statusPaths(st))
	if err != nil {
		return nil, err
	}
	if err := t.hashFiles(ctx, present); err != nil {
		return nil, err
	}
	t.index()
	return t, nil
}

// addHead takes the blobs of the ls-tree output.
func (t *Tree) addHead(out string) {
	for _, e := range strings.Split(out, "\x00") {
		meta, p, ok := strings.Cut(e, "\t")
		if !ok {
			continue
		}
		if f := strings.Fields(meta); len(f) == 3 {
			t.blobs[p] = f[2]
		}
	}
}

// statusPaths gives the paths of the porcelain v2 output.
func statusPaths(st string) []string {
	var changed []string
	for _, e := range strings.Split(st, "\x00") {
		if len(e) < 2 {
			continue
		}
		switch e[0] {
		case '1':
			if f := strings.SplitN(e, " ", 9); len(f) == 9 {
				changed = append(changed, f[8])
			}
		case 'u':
			if f := strings.SplitN(e, " ", 11); len(f) == 11 {
				changed = append(changed, f[10])
			}
		case '?':
			changed = append(changed, e[2:])
		}
	}
	return changed
}

// addLinks drops the changed paths that are gone and sets the blobs of the links. It gives the other files.
func (t *Tree) addLinks(changed []string) (present []string, err error) {
	for _, p := range changed {
		info, err := os.Lstat(filepath.Join(t.root, filepath.FromSlash(p)))
		if err != nil || info.IsDir() {
			delete(t.blobs, p)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// git hash-object follows the link. The blob of a link is its target text, with "/" on Windows too.
			target, err := os.Readlink(filepath.Join(t.root, filepath.FromSlash(p)))
			if err != nil {
				return nil, err
			}
			target = filepath.ToSlash(target)
			t.blobs[p] = fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(target), target)))
			continue
		}
		present = append(present, p)
	}
	return present, nil
}

// hashFiles sets the blobs of the files in the work tree.
func (t *Tree) hashFiles(ctx context.Context, present []string) error {
	for i := 0; i < len(present); i += hashBatch {
		part := present[i:min(i+hashBatch, len(present))]
		out, err := t.git.Run(ctx, t.root, append([]string{"hash-object", "--"}, part...)...)
		if err != nil {
			return err
		}
		sums := strings.Split(out, "\n")
		if len(sums) != len(part) {
			return fmt.Errorf("git hash-object gave %d hashes for %d files", len(sums), len(part))
		}
		for j, p := range part {
			t.blobs[p] = sums[j]
		}
	}
	return nil
}

func (t *Tree) index() {
	t.files = make([]string, 0, len(t.blobs))
	t.dirs = map[string][]string{}
	for p := range t.blobs {
		t.files = append(t.files, p)
	}
	slices.Sort(t.files)
	for _, p := range t.files {
		d := path.Dir(p)
		t.dirs[d] = append(t.dirs[d], p)
	}
}

// Files gives all paths, sorted.
func (t *Tree) Files() []string { return t.files }

// Has tells if the tree holds the file p.
func (t *Tree) Has(p string) bool { _, ok := t.blobs[p]; return ok }

// Expand gives the files that the reads name. A read is a file, a folder (its files), or a deep folder (all files below it).
func (t *Tree) Expand(reads []checks.TestRead) []string {
	var out []string
	for _, r := range reads {
		p := strings.TrimSuffix(r.Path, "/")
		if p == "" {
			p = "."
		}
		if _, ok := t.blobs[p]; ok {
			out = append(out, p)
			continue
		}
		if !r.Deep {
			out = append(out, t.dirs[p]...)
			continue
		}
		if p == "." {
			return slices.Clone(t.files)
		}
		lo, _ := slices.BinarySearch(t.files, p+"/")
		for _, f := range t.files[lo:] {
			if !strings.HasPrefix(f, p+"/") {
				break
			}
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Hash is the sha256 over the sorted (path, blob hash) pairs of the reads and the files. A missing file counts with no hash.
func (t *Tree) Hash(reads []checks.TestRead, files []string) string {
	all := append(t.Expand(reads), files...)
	slices.Sort(all)
	h := sha256.New()
	for _, p := range slices.Compact(all) {
		h.Write([]byte(p))
		h.Write([]byte{0})
		h.Write([]byte(t.blobs[p]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Changed gives the paths that changed since the commit since: the diff to the work tree plus the untracked files.
func (t *Tree) Changed(ctx context.Context, since string) ([]string, error) {
	if t.git == nil || since == "" {
		return nil, fmt.Errorf("no base commit")
	}
	diff, err := t.git.Run(ctx, t.root, "diff", "--name-only", "--no-renames", "-z", since)
	if err != nil {
		return nil, err
	}
	other, err := t.git.Run(ctx, t.root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range slices.Concat(strings.Split(diff, "\x00"), strings.Split(other, "\x00")) {
		if p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
