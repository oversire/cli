//go:build !windows

package verify

import (
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const gb = 1 << 30

// fakeCache is a cleaner with a fake go, a fake free space and its Go cache in a temporary folder.
type fakeCache struct {
	*Cleaner
	root, dir string // dir is GOCACHE; root also holds what is outside of the cache
}

func newFakeCache(t *testing.T) *fakeCache {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	f := &fakeCache{Cleaner: NewCleaner(root, quiet), root: root, dir: filepath.Join(root, "cache")}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\necho \"$FAKE_GOCACHE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.env = func() []string { return []string{"PATH=" + bin, "FAKE_GOCACHE=" + f.dir} }
	f.free(500 * gb)
	return f
}

// free sets the free bytes of each disk, of 1000 GB.
func (f *fakeCache) free(n uint64) {
	f.space = func(string) (uint64, uint64, error) { return n, 1000 * gb, nil }
}

// add makes a sparse file of the size and the age. name is relative to the root.
func (f *fakeCache) add(t *testing.T, name string, size int64, age time.Duration) {
	t.Helper()
	p := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Truncate(p, size); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// names gives each file and symlink below the root.
func (f *fakeCache) names(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	err := filepath.WalkDir(f.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(f.root, p)
			out[rel] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fakeCache) run(t *testing.T) {
	t.Helper()
	var wg sync.WaitGroup
	select {
	case <-f.start(t.Context(), &wg):
	case <-time.After(30 * time.Second):
		t.Fatal("the clean did not end")
	}
	wg.Wait()
}

func TestCleanGoCache(t *testing.T) {
	for _, c := range []struct {
		name    string
		free    uint64
		setup   func(f *fakeCache)
		removed []string
	}{
		{"oldest first, to the limit", 500 * gb, nil, []string{"cache/00/oldest", "cache/0f/older"}},
		{"a disk with little space has a lower limit, and young files stay", 50 * gb, nil, []string{"cache/00/oldest", "cache/0f/older", "cache/ff/old"}},
		{"the cache is off", 500 * gb, func(f *fakeCache) { f.dir = "off" }, nil},
		{"no go", 500 * gb, func(f *fakeCache) { f.env = func() []string { return []string{"PATH="} } }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCache(t)
			f.free(c.free)
			if c.setup != nil {
				c.setup(f)
			}
			f.add(t, "cache/00/oldest", 30*gb, 5*time.Hour)
			f.add(t, "cache/0f/older", 30*gb, 4*time.Hour)
			f.add(t, "cache/ff/old", 25*gb, 3*time.Hour)
			f.add(t, "cache/a0/young", 25*gb, time.Hour)
			// None of these is a file of the cache.
			for _, name := range []string{"cache/README", "cache/fuzz/x", "cache/zz/x", "cache/abc/x", "cache/00/sub/x", "outside/x"} {
				f.add(t, name, 90*gb, 10*time.Hour)
			}
			for _, link := range []string{"cache/00/link", "cache/ab"} {
				target := filepath.Join(f.root, "outside")
				if link == "cache/00/link" {
					target = filepath.Join(target, "x")
				}
				if err := os.Symlink(target, filepath.Join(f.root, link)); err != nil {
					t.Fatal(err)
				}
			}
			before := f.names(t)
			f.run(t)
			var removed []string
			after := f.names(t)
			for _, name := range slices.Sorted(maps.Keys(before)) {
				if !after[name] {
					removed = append(removed, name)
				}
			}
			if !slices.Equal(removed, c.removed) {
				t.Fatalf("removed %v, want %v", removed, c.removed)
			}
		})
	}
}

func TestFullDiskTakesNoRun(t *testing.T) {
	r := newTargetRig(t)
	f := newFakeCache(t)
	r.n.b.Cleaner = f.Cleaner
	f.free(gb)
	f.add(t, "cache/00/old", 30*gb, 5*time.Hour)
	r.pushHead(t)
	const why = "The disk of mbt is almost full."
	if code, text := r.postPins(t, "vr_full"); code != http.StatusConflict || !strings.Contains(text, why) {
		t.Fatalf("%d %s", code, text)
	}
	if f.names(t)["cache/00/old"] {
		t.Fatal("no clean before the refusal")
	}
	if l := r.n.b.Load(); l.Refuses != why {
		t.Fatalf("load %+v", l)
	}
	f.free(500 * gb)
	if code, text := r.postPins(t, "vr_room"); code != http.StatusAccepted || r.n.b.Load().Refuses != "" {
		t.Fatalf("%d %s", code, text)
	}
	r.finish(t, "vr_room")
}

func TestBrokerCleansAtStart(t *testing.T) {
	r := newTargetRig(t)
	f := newFakeCache(t)
	r.n.b.Cleaner = f.Cleaner
	f.add(t, "cache/00/old", 90*gb, 5*time.Hour)
	go func() { _ = r.n.b.Run(t.Context()) }()
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(f.dir, "00", "old"))
		return errors.Is(err, fs.ErrNotExist)
	})
}

func TestSlotTemporaryFolder(t *testing.T) {
	r := newTargetRig(t)
	t.Setenv("TMPDIR", t.TempDir())
	r.pushHead(t)
	// The run leaves a read-only folder, as the module cache of go does.
	const script = `echo "tmp=$TMPDIR="; echo "in=$(ls -A "$TMPDIR")="; mkdir "$TMPDIR/ro" && touch "$TMPDIR/ro/f" && chmod 500 "$TMPDIR/ro"`
	line := regexp.MustCompile(`(?m)^tmp=(.+)=\nin=(.*)=$`)
	post := func(id string) {
		t.Helper()
		if code, text := r.postArgv(t, id, []string{"sh", "-c", script}); code != http.StatusAccepted {
			t.Fatalf("%d %s", code, text)
		}
	}
	run := func(id string) string {
		t.Helper()
		post(id)
		got := r.finish(t, id)
		m := line.FindStringSubmatch(r.logOf(t, id))
		if got.State != checks.VerifyPassed || m == nil || m[2] != "" {
			t.Fatalf("%+v %q", got, r.logOf(t, id))
		}
		if _, err := os.Lstat(m[1]); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s stays after the run: %v", m[1], err)
		}
		return m[1]
	}
	leave := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "left"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tmp := run("vr_one")
	leave(tmp) // as after a stop of the daemon
	if again := run("vr_two"); again != tmp || !strings.HasPrefix(tmp, os.TempDir()) {
		t.Fatalf("%s then %s", tmp, again)
	}

	leave(tmp)
	if err := r.n.target.Prune(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tmp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Prune left %s: %v", tmp, err)
	}

	outside := t.TempDir()
	leave(outside)
	if err := os.Symlink(outside, tmp); err != nil {
		t.Fatal(err)
	}
	post("vr_link")
	r.handedBack(t, "vr_link")
	if _, err := os.Stat(filepath.Join(outside, "left")); err != nil {
		t.Fatal("the run followed the symlink", err)
	}
}
