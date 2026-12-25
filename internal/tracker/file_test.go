package tracker_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

func (f *fixture) put(text string) string {
	f.t.Helper()
	sha, size, err := f.s.PutBytes(f.ctx(), strings.NewReader(text))
	f.ok(err)
	if size != int64(len(text)) {
		f.t.Fatalf("size = %d", size)
	}
	return sha
}

// stored gives the number of the files in the folder.
func (f *fixture) stored() (n int) {
	f.t.Helper()
	f.ok(filepath.WalkDir(f.dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	}))
	return n
}

// clean runs the daily job when each byte file is old.
func (f *fixture) clean() {
	f.t.Helper()
	old := f.now.Add(-25 * time.Hour)
	f.ok(filepath.WalkDir(f.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Chtimes(p, old, old)
	}))
	f.ok(f.s.Module().Jobs[0].Run(context.Background()))
}

func TestAddFileOnePerHash(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.create(f.project, "a"), f.create(f.project, "b")
	sha := f.put("same bytes")
	if f.put("same bytes") != sha {
		t.Fatal("two hashes for the same bytes")
	}
	f.put("no file names these")
	r := f.apply(tracker.AddFile{Item: a.ID, Name: "one.txt", Mime: "text/plain", SHA256: sha},
		tracker.AddFile{Item: b.ID, Name: "two.txt", SHA256: sha, Inline: true})
	if f.stored() != 2 {
		t.Errorf("%d byte files, want 2", f.stored())
	}
	body, file, err := f.s.OpenFile(f.ctx(), r[0].ID)
	f.ok(err)
	defer body.Close()
	got, err := io.ReadAll(body)
	f.ok(err)
	if string(got) != "same bytes" || file.Name != "one.txt" || file.Size != 10 || file.Item != a.ID {
		t.Errorf("file = %+v %q", file, got)
	}
	same(t, "rows", said(f.rows(a.Key))[1:], []string{
		`item.attachment_added | one.txt | {"attachment":"` + r[0].ID + `","name":"one.txt","size":10,"mimeType":"text/plain"}`,
	})
	f.refused(tracker.ErrNotFound, tracker.AddFile{Item: a.ID, Name: "n", SHA256: strings.Repeat("0", 64)})
	f.refused(tracker.ErrInvalid, tracker.AddFile{Item: a.ID, Name: "n", SHA256: "../x"})

	// The clean keeps the bytes of a file, and removes the other bytes.
	f.clean()
	if f.stored() != 1 {
		t.Errorf("%d byte files after the clean, want 1", f.stored())
	}
	f.apply(tracker.RemoveFile{ID: r[0].ID}, tracker.DeleteItem{Item: b.ID})
	files, err := f.s.Files(f.ctx(), []string{a.ID, b.ID})
	f.ok(err)
	if len(files[a.ID]) != 0 || len(files[b.ID]) != 1 || !files[b.ID][0].Inline {
		t.Errorf("files = %+v", files)
	}
	if _, _, err := f.s.OpenFile(f.ctx(), r[0].ID); err == nil {
		t.Error("a removed file opens")
	}
	// After 30 days the rows go, and then the bytes.
	f.clean()
	if f.stored() != 1 {
		t.Errorf("%d byte files, want the one in its 30 days", f.stored())
	}
	f.now = f.now.Add(31 * 24 * time.Hour)
	f.clean()
	if f.stored() != 0 {
		t.Errorf("%d byte files, want 0", f.stored())
	}
	if _, err := f.s.Items(f.ctx(), tracker.ItemFilter{IDs: []string{b.ID}, Deleted: true}); err != nil {
		t.Fatal(err)
	}
	f.refused(tracker.ErrNotFound, tracker.RestoreItem{Item: b.ID})
}

// HasBytes keeps old bytes with no row for another day.
func TestHasBytes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	sha := f.put("no file names these yet")
	old := f.now.Add(-25 * time.Hour)
	f.ok(os.Chtimes(f.s.Path(sha), old, old))
	has, err := f.s.HasBytes(f.ctx(), sha)
	f.ok(err)
	f.ok(f.s.Module().Jobs[0].Run(f.ctx()))
	if !has || f.stored() != 1 {
		t.Errorf("has = %t with %d files", has, f.stored())
	}
	if has, err := f.s.HasBytes(f.ctx(), strings.Repeat("0", 64)); has || err != nil {
		t.Errorf("an unknown hash: %t, %v", has, err)
	}
	if _, err := f.s.HasBytes(f.ctx(), ".."); !errors.Is(err, tracker.ErrInvalid) {
		t.Errorf("a bad hash: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestAddFileTooLarge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, _, err := f.s.PutBytes(f.ctx(), io.LimitReader(zeros{}, 100<<20+1))
	if !errors.Is(err, tracker.ErrTooLarge) || f.stored() != 0 {
		t.Errorf("error = %v with %d files", err, f.stored())
	}
}
