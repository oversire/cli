package backup_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// fixture is a data folder with a database of two tables, and a backup folder.
type fixture struct {
	t                    *testing.T
	data, folder, chosen string
	db                   *store.DB
	log                  *event.Log
	now                  time.Time
	known                map[string]int // nil: the schema of the database
	readFault            error
	b                    *backup.Backup
}

// newFixture puts the data folder and the backup folder in folders with the name sub, when it is set.
func newFixture(t *testing.T, sub ...string) *fixture {
	t.Helper()
	dir := func() string {
		d := filepath.Join(append([]string{t.TempDir()}, sub...)...)
		must(t, os.MkdirAll(d, 0o700))
		return d
	}
	f := &fixture{t: t, data: dir(), folder: dir(), now: time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)}
	f.chosen = f.folder
	f.open()
	must(t, f.db.Migrate(t.Context(), "tickets", []store.Step{{Name: "tables",
		SQL: "CREATE TABLE items (name TEXT NOT NULL); CREATE TABLE files (sha256 TEXT NOT NULL)"}}))
	f.b = backup.New(backup.Options{
		DB: f.db, Files: f.files(), State: filepath.Join(f.data, "backup.json"), Machine: "mbp", Version: "1.0.0",
		Folder: func() string { return f.chosen }, KeepDays: func() int { return 14 },
		Read: func(_ context.Context, path string) (map[string]int, []string, error) {
			if f.readFault != nil {
				return nil, nil, f.readFault
			}
			hashes := query(t, path, "SELECT sha256 FROM files")
			return map[string]int{"items": len(query(t, path, "SELECT name FROM items")), "files": len(hashes)}, hashes, nil
		},
		Schema: func(context.Context) (map[string]int, error) {
			if f.known != nil {
				return f.known, nil
			}
			return map[string]int{"tickets": 1, "event": 1, "store": 1}, nil
		},
		HasItems: func(ctx context.Context) (bool, error) {
			var has bool
			err := f.db.Read(ctx).QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM items)").Scan(&has)
			return has, err
		},
		Now: func() time.Time { return f.now },
	})
	return f
}

func (f *fixture) open() {
	f.t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(f.data, "core.db"))
	must(f.t, err)
	f.t.Cleanup(func() { _ = db.Close() })
	f.db = db
	f.log, err = event.New(context.Background(), db)
	must(f.t, err)
}

func (f *fixture) files() string { return filepath.Join(f.data, "tickets", "files") }

// add writes one item with one file, and gives the hash of the file.
func (f *fixture) add(name string) string {
	f.t.Helper()
	sum := sha256.Sum256([]byte("bytes of " + name))
	sha := hex.EncodeToString(sum[:])
	must(f.t, os.MkdirAll(filepath.Join(f.files(), sha[:2]), 0o700))
	must(f.t, os.WriteFile(filepath.Join(f.files(), sha[:2], sha), []byte("bytes of "+name), 0o600))
	must(f.t, f.db.Tx(f.t.Context(), func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), "INSERT INTO items VALUES (?)", name); err != nil {
			return err
		}
		_, err := tx.ExecContext(tx.Context(), "INSERT INTO files VALUES (?)", sha)
		return err
	}))
	return sha
}

func (f *fixture) run() backup.Report {
	f.t.Helper()
	r, err := f.b.Run(f.t.Context())
	must(f.t, err)
	return r
}

func (f *fixture) names() []string {
	f.t.Helper()
	list, err := f.b.List(f.t.Context())
	must(f.t, err)
	var out []string
	for _, r := range list {
		out = append(out, r.Name)
	}
	return out
}

// copied gives the path of the bytes of a file in the backup folder.
func (f *fixture) copied(sha string) string {
	return filepath.Join(f.folder, "files", sha[:2], sha)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func query(t *testing.T, path, q string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", store.URI(path)+"?mode=ro&immutable=1")
	must(t, err)
	defer db.Close()
	rows, err := db.Query(q)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		must(t, rows.Scan(&s))
		out = append(out, s)
	}
	must(t, rows.Err())
	return out
}

const (
	items = "SELECT name FROM items ORDER BY name"
	epoch = "SELECT value FROM event_meta WHERE name = 'epoch'"
)

func TestRestoreRoundTrip(t *testing.T) {
	t.Parallel()
	odd := "a b #1 %41 ?x=1"
	if runtime.GOOS == "windows" {
		odd = "a b #1 %41" // no "?" in a name there
	}
	for name, sub := range map[string]string{"plain": "", "odd folder names": odd} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			restoreRoundTrip(t, newFixture(t, sub))
		})
	}
}

func restoreRoundTrip(t *testing.T, f *fixture) {
	sha := f.add("one")
	r := f.run()
	if r.Counts["items"] != 1 || r.Files != 1 || r.Bytes == 0 {
		t.Fatalf("report %+v", r)
	}
	page, err := f.log.Page(t.Context(), event.Query{Kinds: []string{"backup.done"}})
	must(t, err)
	if len(page.Rows) != 1 || page.Rows[0].Summary != r.Name {
		t.Fatalf("events %+v", page.Rows)
	}

	f.add("two")
	must(t, os.Remove(filepath.Join(f.files(), sha[:2], sha)))
	must(t, f.db.Close())
	got, err := f.b.Restore(t.Context(), r.Name, f.data)
	must(t, err)

	db := filepath.Join(f.data, "core.db")
	if names := query(t, db, items); !slices.Equal(names, []string{"one"}) {
		t.Errorf("items %q", names)
	}
	data, err := os.ReadFile(filepath.Join(f.files(), sha[:2], sha))
	if err != nil || string(data) != "bytes of one" {
		t.Errorf("file %q %v", data, err)
	}
	f.data = filepath.Dir(got.Aside) // the database from before stays
	aside, err := store.Open(t.Context(), got.Aside)
	must(t, err)
	defer aside.Close()
	var n int
	must(t, aside.Read(t.Context()).QueryRowContext(t.Context(), "SELECT COUNT(*) FROM items").Scan(&n))
	if n != 2 {
		t.Errorf("the database from before has %d items", n)
	}
}

func TestRestoreNewEpoch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.add("one")
	r := f.run()
	copied := query(t, filepath.Join(f.folder, r.Name, "core.db"), epoch)[0]
	must(t, event.NewEpoch(t.Context(), f.db))
	db := filepath.Join(f.data, "core.db")
	must(t, f.db.Close())
	before := query(t, db, epoch)[0]

	f.known = map[string]int{} // the restore fails
	if _, err := f.b.Restore(t.Context(), r.Name, f.data); !errors.Is(err, backup.ErrNewer) {
		t.Fatal(err)
	}
	if got := query(t, db, epoch)[0]; got != before {
		t.Fatalf("a failed restore changed the epoch from %s to %s", before, got)
	}
	f.known = nil
	_, err := f.b.Restore(t.Context(), r.Name, f.data)
	must(t, err)
	f.open()
	if got := f.log.Epoch(); got == before || got == copied {
		t.Errorf("epoch %s, before %s, copy %s", got, before, copied)
	}
}

func TestRestoreRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		harm    func(f *fixture)
		copyAs  string
		want    error
		running bool
	}{
		{name: "the daemon runs", running: true, want: backup.ErrInUse},
		{name: "a newer schema", harm: func(f *fixture) { f.known = map[string]int{"event": 1} }, want: backup.ErrNewer},
		{name: "no such copy", copyAs: "../x", want: backup.ErrNoCopy},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.add("one")
			name := f.run().Name
			f.add("two")
			if !c.running {
				must(t, f.db.Close())
			}
			if c.harm != nil {
				c.harm(f)
			}
			if c.copyAs != "" {
				name = c.copyAs
			}
			if _, err := f.b.Restore(t.Context(), name, f.data); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if !c.running {
				f.open()
			}
			var n int
			must(t, f.db.Read(t.Context()).QueryRowContext(t.Context(), "SELECT COUNT(*) FROM items").Scan(&n))
			if n != 2 {
				t.Errorf("%d items", n)
			}
		})
	}
}

func TestBackupCheckFails(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		harm func(f *fixture, copyDir, sha string)
		want string
	}{
		{"a cut database", func(f *fixture, dir, _ string) {
			info, err := os.Stat(filepath.Join(dir, "core.db"))
			must(f.t, err)
			must(f.t, os.Truncate(filepath.Join(dir, "core.db"), info.Size()/2))
		}, "damaged"},
		{"a wrong count", func(f *fixture, dir, _ string) {
			path := filepath.Join(dir, "manifest.json")
			var m map[string]any
			data, err := os.ReadFile(path)
			must(f.t, err)
			must(f.t, json.Unmarshal(data, &m))
			m["counts"] = map[string]int{"items": 7, "files": 2}
			data, err = json.Marshal(m)
			must(f.t, err)
			must(f.t, os.WriteFile(path, data, 0o600))
		}, "counts differ"},
		{"a lost file", func(f *fixture, _, sha string) { must(f.t, os.Remove(f.copied(sha))) }, "lost or cut"},
		{"changed bytes a week later", func(f *fixture, _, sha string) {
			must(f.t, os.WriteFile(f.copied(sha), []byte("bytes of TWO"), 0o600))
			f.now = f.now.Add(8 * 24 * time.Hour)
		}, "is damaged"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.add("one")
			first := f.run()
			sha := f.add("two")
			f.now = f.now.Add(time.Hour)
			second := f.run()
			if _, err := f.b.Check(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
			c.harm(f, filepath.Join(f.folder, second.Name), sha)
			if _, err := f.b.Check(t.Context(), ""); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if fault := f.b.Status().Fault; !strings.Contains(fault, c.want) {
				t.Errorf("fault %q", fault)
			}
			if names := f.names(); !slices.Contains(names, first.Name) {
				t.Errorf("the older copy is gone: %q", names)
			}
			// The next run makes a good copy again.
			f.now = f.now.Add(time.Hour)
			must(t, f.b.Daily(t.Context()))
			if s := f.b.Status(); s.Fault != "" || s.LastName == second.Name {
				t.Errorf("status %+v", s)
			}
		})
	}
}

// A file of the database with no bytes at the source does not stop the backup. Bytes that an older copy has stay.
func TestBackupLostFile(t *testing.T) {
	t.Parallel()
	for name, harm := range map[string]func(path string) error{
		"gone":    os.Remove,
		"damaged": func(path string) error { return os.WriteFile(path, []byte("other"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			kept := f.add("one")
			f.run()
			lost := f.add("two")
			must(t, harm(filepath.Join(f.files(), kept[:2], kept)))
			must(t, harm(filepath.Join(f.files(), lost[:2], lost)))
			f.now = f.now.Add(time.Hour)
			r := f.run()
			if r.Lost != 1 || r.Files != 1 {
				t.Fatalf("report %+v", r)
			}
			if problem := f.b.Status().Problem(f.now, true); !strings.Contains(problem, "no bytes: 1.") {
				t.Errorf("problem %q", problem)
			}
			if _, err := os.Stat(f.copied(kept)); err != nil {
				t.Errorf("the bytes of the older copy: %v", err)
			}
			if _, err := f.b.Check(t.Context(), r.Name); err != nil {
				t.Errorf("check: %v", err)
			}
			// The bytes come back at the source: the check of this copy fails, and the next copy has them.
			must(t, os.WriteFile(filepath.Join(f.files(), lost[:2], lost), []byte("bytes of two"), 0o600))
			if _, err := f.b.Check(t.Context(), r.Name); err == nil || !strings.Contains(err.Error(), "lacks the file") {
				t.Errorf("check: %v", err)
			}
			f.now = f.now.Add(time.Hour)
			if r := f.run(); r.Lost != 0 || r.Files != 2 {
				t.Errorf("report %+v", r)
			}
		})
	}
}

func TestFailedRunKeepsTheCopies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.add("one")
	first := f.run()
	f.now = f.now.Add(30 * 24 * time.Hour)
	f.readFault = errors.New("the tables do not read")
	for range 2 {
		if _, err := f.b.Run(t.Context()); err == nil {
			t.Fatal("no error")
		}
	}
	entries, err := os.ReadDir(f.folder)
	must(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{first.Name, "files"}) {
		t.Errorf("folder %q", names)
	}
	page, err := f.log.Page(t.Context(), event.Query{Kinds: []string{"backup.failed"}})
	must(t, err)
	if len(page.Rows) != 1 {
		t.Errorf("%d rows of the same fault", len(page.Rows))
	}
}

func TestBackupDiskAway(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.add("one")
	first := f.run()
	away := f.folder + "-away"
	must(t, os.Rename(f.folder, away))
	f.now = f.now.Add(25 * time.Hour)
	if err := f.b.Daily(t.Context()); !errors.Is(err, backup.ErrAway) {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder was made: %v", err)
	}
	s := f.b.Status()
	if !s.LastGood.Equal(first.At) || !strings.Contains(s.Fault, "not there") {
		t.Errorf("status %+v", s)
	}
}

func TestBackupProblem(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	good := backup.Status{Folder: "/x", LastGood: now.Add(-47 * time.Hour)}
	for _, c := range []struct {
		name   string
		status backup.Status
		items  bool
		want   string
	}{
		{"no folder", backup.Status{}, true, "no backup"},
		{"no folder and no item", backup.Status{}, false, ""},
		{"good", good, true, ""},
		{"not run yet", backup.Status{Folder: "/x"}, true, ""},
		{"48 hours", backup.Status{Folder: "/x", LastGood: now.Add(-49 * time.Hour)}, true, "48 hours"},
		{"a failed check", backup.Status{Folder: "/x", LastGood: now, Fault: "the counts differ"}, true, "the counts differ"},
		{"the same disk", backup.Status{Folder: "/x", LastGood: now, SameDisk: true}, true, "disk of the data"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := c.status.Problem(now, c.items)
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	// The temporary folders of a test are on one disk.
	f := newFixture(t)
	f.add("one")
	f.run()
	if s := f.b.Status(); !s.SameDisk {
		t.Errorf("status %+v", s)
	}
}

// A copy of each of 14 days and one of each of 8 weeks stay, with the files that they name.
// A new home that gets the folder of the old home must not add its empty copy.
func TestDailyOfEmptyHome(t *testing.T) {
	old := newFixture(t)
	old.add("a")
	old.run()
	fresh := newFixture(t)
	fresh.chosen, fresh.now = old.folder, old.now.Add(time.Hour)
	must(t, fresh.b.Daily(t.Context()))
	if got := fresh.names(); len(got) != 1 {
		t.Fatalf("copies after the daily run of an empty home: %v", got)
	}
	fresh.add("b")
	must(t, fresh.b.Daily(t.Context()))
	if got := fresh.names(); len(got) != 2 {
		t.Fatalf("copies after the daily run with an item: %v", got)
	}
}

func TestKeeps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.add("old")
	f.run()
	start := f.now // a Tuesday
	for i := range 70 {
		if i == 5 { // the copies of the first week have the file
			must(t, os.Remove(filepath.Join(f.files(), old[:2], old)))
			must(t, f.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.ExecContext(tx.Context(), "DELETE FROM files WHERE sha256 = ?", old)
				return err
			}))
			f.add("new")
		}
		f.now = f.now.Add(25 * time.Hour)
		must(t, f.b.Daily(t.Context()))
		must(t, f.b.Daily(t.Context())) // the same day: no second copy
		if f.now.Sub(start) < 50*24*time.Hour {
			if _, err := os.Stat(f.copied(old)); err != nil {
				t.Fatalf("the file of a kept copy is gone after %s: %v", f.now.Sub(start), err)
			}
		}
	}
	names := f.names()
	daily, weeks := 0, map[[2]int]int{}
	for _, name := range names {
		at, err := time.Parse("2006-01-02T15-04-05", name)
		must(t, err)
		age := f.now.Sub(at)
		if age < 14*24*time.Hour {
			daily++
			continue
		}
		if age >= 8*7*24*time.Hour {
			t.Errorf("%s is too old", name)
		}
		year, week := at.ISOWeek()
		weeks[[2]int{year, week}]++
	}
	if daily != 14 || len(weeks) < 5 || len(names) != daily+len(weeks) {
		t.Errorf("%d daily copies and weeks %v: %q", daily, weeks, names)
	}
	if _, err := os.Stat(f.copied(old)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file of no copy stays: %v", err)
	}
}
