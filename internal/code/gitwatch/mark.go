package gitwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileMark is the size and the time of a file. The zero value is a file that is not there.
type FileMark struct {
	Size int64
	Mod  int64
}

// Mark is the state of the git files of a linked worktree: its HEAD, index and HEAD reflog, the ref of its
// base branch and the packed refs. A commit, a checkout, a reset or a staged change moves it. An edit that is not staged does not.
type Mark struct {
	Head, Index, Log, Base, Packed FileMark
}

// ReadMark reads the mark of wt with no git process. The error wraps fs.ErrNotExist when the folder of wt is gone.
func ReadMark(wt Worktree) (Mark, error) {
	dot := filepath.Join(wt.Path, ".git")
	b, err := os.ReadFile(dot)
	if err != nil {
		return Mark{}, fmt.Errorf("read the mark of %s: %w", wt.Path, err)
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return Mark{}, fmt.Errorf("read the mark of %s: %s is not a gitdir file", wt.Path, dot)
	}
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(wt.Path, admin)
	}
	common := admin
	if c, err := os.ReadFile(filepath.Join(admin, "commondir")); err == nil {
		common = strings.TrimSpace(string(c))
		if !filepath.IsAbs(common) {
			common = filepath.Join(admin, common)
		}
	}
	m := Mark{
		Head:   fileMark(filepath.Join(admin, "HEAD")),
		Index:  fileMark(filepath.Join(admin, "index")),
		Log:    fileMark(filepath.Join(admin, "logs", "HEAD")),
		Packed: fileMark(filepath.Join(common, "packed-refs")),
	}
	if wt.Base != "" {
		m.Base = fileMark(filepath.Join(common, "refs", "heads", wt.Base))
	}
	return m, nil
}

func fileMark(path string) FileMark {
	fi, err := os.Stat(path)
	if err != nil {
		return FileMark{}
	}
	return FileMark{Size: fi.Size(), Mod: fi.ModTime().UnixNano()}
}
