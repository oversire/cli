package artifact

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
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

// snapshot saves the draft folder of an artifact as a new version with the label snapshot and
// by the caller, when the draft differs from the newest version. It does not publish: the
// copies stay on their versions. With no change, it answers the newest version with Unchanged
// and writes no event. Errors: Refuse NotFound for an unknown artifact; Refuse Invalid for no
// draft, a draft that waits, or a draft that is not a bundle or is too big; the errors of the
// store.
func (s *Service) snapshot(ctx context.Context, ref string, by Actor) (wire.ArtifactAnswer, error) {
	rec, ok := s.book.Resolve(ref)
	if !ok {
		return wire.ArtifactAnswer{}, server.Refuse(server.NotFound, "No artifact %s.", ref)
	}
	if !s.hasDraft(rec.ID) {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The artifact has no draft.")
	}
	if s.waiting(rec) {
		return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "The draft has no content yet.")
	}
	dir := s.draftDir(rec.ID)
	rep, err := artifacts.Check(ctx, os.DirFS(dir), artifacts.CheckOptions{MaxBytes: s.max})
	if err != nil {
		var limit *artifacts.LimitError
		var invalid *artifacts.InvalidError
		if errors.As(err, &limit) || errors.As(err, &invalid) {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", err)
		}
		return wire.ArtifactAnswer{}, err
	}
	if rec.Kind == KindDesignSystem {
		if errs := CheckSystem(os.DirFS(dir)); len(errs) > 0 {
			return wire.ArtifactAnswer{}, server.Refuse(server.Invalid, "%s", &artifacts.InvalidError{Fields: errs})
		}
	}
	n := latestVersion(rec)
	if changed, err := s.changedSince(rec, dir); err == nil && len(changed) == 0 {
		return wire.ArtifactAnswer{
			Artifact: s.row(rec), Version: n, Next: wire.ArtifactNext{Next: "done", Link: s.versionLink(rec.LinkToken, n)}, Unchanged: true,
		}, nil
	}
	v, err := s.store.Put(ctx, rec.ID, os.DirFS(dir))
	if err != nil {
		return wire.ArtifactAnswer{}, err
	}
	now := s.now().UTC()
	ver := wire.ArtifactVersion{N: v.N, At: now, By: by.Name, Files: rep.Files, Bytes: rep.Bytes, Tier: string(rep.Tier), Label: snapshotLabel}
	ver.Local = s.versionLink(rec.LinkToken, v.N)
	rec.Versions = append(rec.Versions, ver)
	slices.SortFunc(rec.Versions, func(a, b wire.ArtifactVersion) int { return cmp.Compare(b.N, a.N) })
	rec.takeReport(v, rep)
	rec.UpdatedAt = now
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactAnswer{}, err
	}
	s.event(ctx, rec, wire.ArtifactPut{}, "artifact.saved", by.Type, by.Name, by.Via,
		fmt.Sprintf("Saved %s v%d of %s (%s)", rec.Name, v.N, firstTicket(rec), snapshotLabel),
		map[string]any{"id": rec.ID, "name": rec.Name, "version": v.N, "target": rec.Target, "tier": rec.Tier, "from": "draft", "label": snapshotLabel})
	s.changed(rec)
	s.pushTimeline(rec)
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: v.N, Next: wire.ArtifactNext{Next: "done", Link: ver.Local}}, nil
}
