package artifact

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
)

// snapshotLabel is the label of a version that a snapshot made from the newest state.
const snapshotLabel = "snapshot"

// fileSum is the sum of one file of a draft, with the size and the mtime of its read.
type fileSum struct {
	size  int64
	mtime time.Time
	sum   string
}

// treeSums keeps the sum of each file of each saved version folder (the files never change),
// and the sums of the files of the drafts by path, size and mtime.
type treeSums struct {
	mu       sync.Mutex
	versions map[string]map[string]string
	drafts   map[string]fileSum
}

func newTreeSums() *treeSums {
	return &treeSums{versions: map[string]map[string]string{}, drafts: map[string]fileSum{}}
}

// saved gives the sum of each file of a saved version folder: path → SHA-256. The first read
// keeps the sums. Errors: the I/O errors of the walk.
func (t *treeSums) saved(dir string) (map[string]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if sums, ok := t.versions[dir]; ok {
		return sums, nil
	}
	sums, _, err := t.read(dir, nil)
	if err != nil {
		return nil, err
	}
	t.versions[dir] = sums
	return sums, nil
}

// folder gives the sum of each file of a draft folder: path → SHA-256. A file with the path,
// the size and the mtime of a past read keeps its sum. A file that left the folder drops its
// sum. Errors: the I/O errors of the walk.
func (t *treeSums) folder(dir string) (map[string]string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sums, seen, err := t.read(dir, t.drafts)
	if err != nil {
		return nil, err
	}
	prefix := dir + string(filepath.Separator)
	for p := range t.drafts {
		if !seen[p] && strings.HasPrefix(p, prefix) {
			delete(t.drafts, p)
		}
	}
	return sums, nil
}

// read walks dir and gives the sum of each file that is not a Skip path or under .build/, and
// the full paths that it saw. cache keeps the sum of a file by its path, size and mtime; nil
// reads each file. The caller holds t.mu.
func (t *treeSums) read(dir string, cache map[string]fileSum) (map[string]string, map[string]bool, error) {
	sums, seen := map[string]string{}, map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (d.Name() == ".build" || artifacts.Skip(rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		if artifacts.Skip(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sum, hit := "", false
		if old, ok := cache[p]; ok && old.size == info.Size() && old.mtime.Equal(info.ModTime()) {
			sum, hit = old.sum, true
		}
		if !hit {
			if sum, err = fileSumOf(p); err != nil {
				return err
			}
			if cache != nil {
				cache[p] = fileSum{size: info.Size(), mtime: info.ModTime(), sum: sum}
			}
		}
		seen[p] = true
		sums[rel] = sum
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return sums, seen, nil
}

// fileSumOf gives the SHA-256 of the file at p.
func fileSumOf(p string) (string, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// diffSums gives the sorted paths that a and b do not share with the same sum: added, removed
// or changed.
func diffSums(a, b map[string]string) []string {
	var out []string
	for p, sum := range a {
		if old, ok := b[p]; !ok || old != sum {
			out = append(out, p)
		}
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// changedSince gives the paths of dir that differ from the newest version of rec: added,
// removed or changed. With no version, each path of dir. Errors: the I/O errors of the walks.
func (s *Service) changedSince(rec Record, dir string) ([]string, error) {
	now, err := s.sums.folder(dir)
	if err != nil {
		return nil, err
	}
	then := map[string]string{}
	if n := latestVersion(rec); n > 0 {
		if then, err = s.sums.saved(s.versionPath(rec, n)); err != nil {
			return nil, err
		}
	}
	return diffSums(now, then), nil
}

// timeline gives the saved versions of rec, newest first, and Changed: the count of files of
// its draft that differ from the newest version. No draft folder, or a read error, gives 0.
func (s *Service) timeline(rec Record) artifacts.HostTimeline {
	t := artifacts.HostTimeline{Versions: make([]artifacts.HostVersion, 0, len(rec.Versions))}
	for _, v := range rec.Versions {
		t.Versions = append(t.Versions, artifacts.HostVersion{N: v.N, At: v.At, By: v.By, Label: v.Label})
	}
	slices.SortFunc(t.Versions, func(a, b artifacts.HostVersion) int { return cmp.Compare(b.N, a.N) })
	if s.hasDraft(rec.ID) {
		if changed, err := s.changedSince(rec, s.draftDir(rec.ID)); err == nil {
			t.Changed = len(changed)
		}
	}
	return t
}

// pushTimeline sends the timeline of rec to the viewers of its draft, when one listens.
func (s *Service) pushTimeline(rec Record) {
	s.hubs.mu.Lock()
	e := s.hubs.entries[rec.ID]
	s.hubs.mu.Unlock()
	if e != nil {
		e.hub.SendTimeline(s.timeline(rec))
	}
}
